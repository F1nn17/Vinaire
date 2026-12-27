package authn

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strings"
	"time"
)

// ErrWrongCluster is what TokenForCluster says when a session is asked to act on a cluster other than the one that
// accepted its credential at sign-in.
var ErrWrongCluster = errors.New("this session was signed in to another cluster")

// defaultMaxSessionsPerIdentity is how many sessions one identity (the same pasted token, the same issuer+subject)
// may hold at once; a further login ends the oldest of them instead of filling the store for everybody.
const defaultMaxSessionsPerIdentity = 10

// SessionActive says whether the session behind an already-open stream still exists: it ends with a sign-out, an
// administrator's revoke or its expiry. ModeDisabled has no sessions.
func (m *Manager) SessionActive(sess *Session) bool {
	if m.Mode == ModeDisabled {
		return true
	}
	if sess == nil || sess.ID == "" {
		return false
	}
	_, ok := m.Sessions.Get(sess.ID)
	return ok
}

// Current is the session as it stands now — renewed if it is due, as for a request — for work that goes on after
// the request that started it (an open stream re-asking the cluster about its caller's rights). false: it has ended.
func (m *Manager) Current(ctx context.Context, sess *Session) (*Session, bool) {
	if m.Mode == ModeDisabled {
		return disabledSession, true
	}
	if sess == nil || sess.ID == "" {
		return nil, false
	}
	cur, ok := m.Sessions.Get(sess.ID)
	if !ok {
		return nil, false
	}
	return m.renewIfDue(ctx, cur)
}

// TokenForCluster is the credential a session may present to cluster (the name of a registry entry). A session's
// credential was accepted by one cluster at sign-in (Session.Cluster); sending it to any other registered cluster
// would hand a bearer token to an API server that never vouched for it — and, if that server is not what its owner
// thinks, to whoever runs it. So it is refused with ErrWrongCluster, unless the operator said the identity is shared by
// all the clusters (Manager.TokenAcrossClusters, SESSION_TOKEN_ALL_CLUSTERS). A session with no recorded cluster
// (signed in before this was recorded, or a Manager with no LoginCluster) is not bound.
func (m *Manager) TokenForCluster(sess *Session, cluster string) (string, error) {
	if sess.Cluster != "" && cluster != sess.Cluster && !m.TokenAcrossClusters {
		return "", ErrWrongCluster
	}
	return sess.K8sToken, nil
}

func (m *Manager) loginCluster() string {
	if m.LoginCluster == nil {
		return ""
	}
	return m.LoginCluster()
}

// SecureTransport reports whether a request that carries a credential arrived over TLS: TLS terminated here, a proxy
// the operator named in TRUSTED_PROXIES that says it ended TLS, a loopback-to-loopback request (local development),
// or the operator's explicit opt-out (AllowInsecureLogin, PROVISION_ALLOW_INSECURE).
func (m *Manager) SecureTransport(r *http.Request) bool {
	if m.AllowInsecureLogin || r.TLS != nil || m.TrustedProxies.IsHTTPS(r) {
		return true
	}
	remote, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil || !net.ParseIP(remote).IsLoopback() {
		return false
	}
	host := r.Host
	if hh, _, err := net.SplitHostPort(r.Host); err == nil {
		host = hh
	}
	return host == "localhost" || net.ParseIP(host).IsLoopback()
}

// makeRoomFor ends the oldest sessions of sess's identity so that, once sess is stored, the identity holds at most
// maxSessionsPerIdentity. It only ever touches the same identity's sessions, so one person logging in over and over
// can't push anybody else out (or fill the store). Best effort: a store that cannot list or revoke is left alone.
func (m *Manager) makeRoomFor(sess *Session) {
	lister, ok := m.Sessions.(Lister)
	if !ok {
		return
	}
	limit := m.MaxSessionsPerIdentity
	if limit <= 0 {
		limit = defaultMaxSessionsPerIdentity
	}
	owner := sess.OwnerKey()
	var mine []SessionInfo
	for _, info := range lister.List() {
		if info.Owner == owner {
			mine = append(mine, info)
		}
	}
	if len(mine) < limit {
		return
	}
	slices.SortFunc(mine, olderSession)
	for _, old := range mine[:len(mine)-limit+1] {
		if err := evict(lister, old.Ref); err != nil {
			slog.Warn("couldn't end an old session of the same identity", "owner", owner, "error", err)
			continue
		}
		slog.Info("ended the oldest session of an identity at its limit", "owner", owner, "limit", limit)
	}
}

// olderSession orders sessions by when they were signed in, oldest first. Those with no sign-in time (stored by an earlier
// version) come before all others; the expiry, then the Ref, settle a tie, so every replica picks the same one.
func olderSession(a, b SessionInfo) int {
	return cmp.Or(a.SignedInAt.Compare(b.SignedInAt), a.ExpiresAt.Compare(b.ExpiresAt), strings.Compare(a.Ref, b.Ref))
}

// evictor is a store that can end a session without waiting for its replicas (SharedStore): a sign-in must not wait for one.
type evictor interface{ Evict(ref string) error }

func evict(lister Lister, ref string) error {
	if e, ok := lister.(evictor); ok {
		return e.Evict(ref)
	}
	_, err := lister.Revoke(ref)
	return err
}

// create stores a new sign-in's session after making room for it within its identity's limit.
func (m *Manager) create(sess *Session) error {
	sess.SignedInAt = time.Now().Round(0) // wall clock only: it is compared with other replicas' times
	m.makeRoomFor(sess)
	return m.Sessions.Create(sess)
}

// usernameFor asks the cluster who a pasted token belongs to (best effort: empty when it can't be told), so the audit
// trail can name the person rather than only a hash.
func (m *Manager) usernameFor(ctx context.Context, token string) string {
	if m.ResolveUsername == nil {
		return ""
	}
	c, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return m.ResolveUsername(c, token)
}

// respondSessionStoreError says why a login could not be stored, plainly: the store is full, the credential is too
// large to keep, or the store could not be written.
func respondSessionStoreError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrSessionTooLarge):
		respondError(w, http.StatusRequestEntityTooLarge, "the credential is too large to keep in a session")
	case errors.Is(err, ErrSessionStoreFull), errors.Is(err, ErrTooManySessions):
		respondError(w, http.StatusServiceUnavailable, "the server can't take more logins right now (the session store is full) — try again later")
	default:
		respondError(w, http.StatusServiceUnavailable, "the server can't take more logins right now")
	}
}
