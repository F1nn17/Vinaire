// Package authn implements Roadmap Phase 10's authentication: the browser
// never holds a raw Kubernetes token, only an opaque session-ID cookie.
// The server-side Session behind that cookie carries the real K8s bearer
// token (pasted directly in "token" mode, or the ID token from a Keycloak
// login in "oidc" mode) and is what every handler actually authenticates
// to the Kubernetes API with — see internal/clusters.Entry.ClientsetForToken.
package authn

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/f1nn17/vinaire/backend/internal/safego"
)

// NewSessionID returns 256 bits from crypto/rand, URL-safe. It is the only thing
// the browser holds, so it must be unguessable; a fresh one is issued at every
// login (never reusing whatever cookie the browser arrived with), which is what
// rules out session fixation.
func NewSessionID() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic("crypto/rand failed: " + err.Error())
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// ErrNoSession is returned when a session to update no longer exists.
var ErrNoSession = errors.New("the session has ended")

// ErrTooManySessions is returned when the store is full.
var ErrTooManySessions = errors.New("too many active sessions")

// maxSessions bounds the in-memory store. Logins are validated against the
// cluster before a session exists, so this is defence in depth, not the first line.
const maxSessions = 5000

// Session is one logged-in user's server-side state.
type Session struct {
	ID       string
	K8sToken string
	Username string // best-effort: OIDC's preferred_username, empty in token mode
	// KubernetesUser is the name the cluster knows this session by when it is known to Vinaire (a brokered
	// OIDC login: system:serviceaccount:<ns>:<name>); empty otherwise. Not a secret.
	KubernetesUser string
	ExpiresAt      time.Time
	// SignedInAt is when the person signed in: what the limit per identity calls a session's age (ExpiresAt can't — every
	// sign-in with one pasted token ends at the token's exp). A renewal keeps it. Zero: stored before it was recorded,
	// and so older than any that has it.
	SignedInAt time.Time
	// Cluster is the registry name of the cluster whose API accepted this credential at sign-in; the token is not
	// presented to any other cluster (Manager.TokenForCluster). Empty: not recorded.
	Cluster string

	// What renewal needs (Roadmap Phase 84) — empty for a pasted token. RefreshToken is a secret like K8sToken:
	// kept in memory, or sealed in the shared store; never listed, logged or sent to the browser.
	RefreshToken string
	// Subject and Issuer are who the session was made for; a renewal that comes back for someone else ends it.
	Subject, Issuer string
	// Sid is the identity provider's id of the SSO session this sign-in belongs to (the ID token's `sid` claim); a back-channel
	// logout (backchannel.go) ends the sessions that carry it. Empty when the provider sends none.
	Sid string
	// TokenExpiresAt is when K8sToken stops working — earlier than ExpiresAt for a renewable session.
	TokenExpiresAt time.Time
	// ValidatedAt is when the identity provider last confirmed the person (at sign-in or at a renewal).
	ValidatedAt time.Time
}

// OwnerKey is a stable identifier for "who is this" that is safe to compare and
// store (it never contains the token itself) — used to scope long-running jobs
// (Roadmap Phase 30) to the identity that started them.
//
// A person who signed in through an identity provider is who the provider says: issuer + subject (Roadmap Phase 82
// made that the identity everywhere else; Phase 93 here). It must NOT be the display name — a preferred_username can
// be changed, and two realms can hold two different people of the same name, who would then share a key and so
// each other's background jobs. The key is a hash, so it also says nothing about the person; the audit trail names
// them separately. A pasted token is told apart by a hash of the token.
func (s *Session) OwnerKey() string {
	if s.Issuer != "" && s.Subject != "" {
		sum := sha256.Sum256([]byte(s.Issuer + "\x00" + s.Subject))
		return "oidc:" + hex.EncodeToString(sum[:8])
	}
	sum := sha256.Sum256([]byte(s.K8sToken))
	return "token:" + hex.EncodeToString(sum[:8])
}

// Store is a server-side session store. MemoryStore is the only
// implementation for now — swappable for Redis later (per Roadmap
// Phase 10) without any caller needing to change.
type Store interface {
	Create(sess *Session) error
	Get(id string) (*Session, bool)
	// Update replaces an existing session (same ID) — a renewal. A *Session returned by Get is never changed
	// in place: readers may still hold it. Updating a session that has ended is an error.
	Update(sess *Session) error
	Delete(id string)
}

// StrictDeleter is a Store whose deletion can fail visibly (a store shared between replicas). A person's logout uses it:
// the server-side session is reported ended only when the deletion is saved (Roadmap Phase 109).
type StrictDeleter interface {
	DeleteStrict(id string) error
}

// MemoryStore is a process-local Store. Sessions are lost on restart —
// acceptable for now; there is no persistence requirement in Phase 10.
type MemoryStore struct {
	mu       sync.Mutex
	sessions map[string]*Session
	// codes and grants of the port-forward hosts, and the key of their labels (forwards.go)
	forwards   map[string]Forward
	forwardKey []byte
}

func NewMemoryStore() *MemoryStore {
	return &MemoryStore{sessions: make(map[string]*Session)}
}

func (s *MemoryStore) Create(sess *Session) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.sessions) >= maxSessions {
		s.purgeLocked(time.Now())
		if len(s.sessions) >= maxSessions {
			return ErrTooManySessions
		}
	}
	s.sessions[sess.ID] = sess
	return nil
}

func (s *MemoryStore) Update(sess *Session) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.sessions[sess.ID]; !ok {
		return ErrNoSession
	}
	cp := *sess
	s.sessions[sess.ID] = &cp
	return nil
}

func (s *MemoryStore) purgeLocked(now time.Time) {
	for id, sess := range s.sessions {
		if now.After(sess.ExpiresAt) {
			delete(s.sessions, id)
		}
	}
	s.purgeForwardsLocked(now)
	s.dropDeadForwardsLocked(now)
}

// StartJanitor removes expired sessions every minute until ctx ends. Get already
// refuses an expired session, but one that is never looked at again would sit in
// memory (holding a Kubernetes token) forever without this.
func (s *MemoryStore) StartJanitor(ctx context.Context) {
	go func() {
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-t.C:
				func() {
					defer safego.Recover(safego.SessionStore)
					s.mu.Lock()
					defer s.mu.Unlock()
					s.purgeLocked(now)
				}()
			}
		}
	}()
}

// Get returns the session for id, transparently deleting and reporting
// "not found" if it has expired — callers never see a stale session.
func (s *MemoryStore) Get(id string) (*Session, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[id]
	if !ok {
		return nil, false
	}
	if time.Now().After(sess.ExpiresAt) {
		delete(s.sessions, id)
		return nil, false
	}
	return sess, true
}

func (s *MemoryStore) Delete(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.sessions, id)
	s.dropForwardsOfLocked(id)
}

// Lister is what a store offers the administrator's sessions list. Both stores do.
type Lister interface {
	List() []SessionInfo
	// Revoke ends the session with this Ref: false if there is none, an error if it could not be ended (it is then still valid).
	Revoke(ref string) (bool, error)
}

func (s *MemoryStore) List() []SessionInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	out := make([]SessionInfo, 0, len(s.sessions))
	for id, sess := range s.sessions {
		if now.Before(sess.ExpiresAt) {
			out = append(out, SessionInfo{Ref: Ref(id), Owner: sess.OwnerKey(), Username: sess.Username, ExpiresAt: sess.ExpiresAt, SignedInAt: sess.SignedInAt})
		}
	}
	return out
}

func (s *MemoryStore) Revoke(ref string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id := range s.sessions {
		if len(ref) >= 8 && strings.HasPrefix(Ref(id), ref) {
			delete(s.sessions, id)
			s.dropForwardsOfLocked(id)
			return true, nil
		}
	}
	return false, nil
}

// RevokeMatching ends every session a back-channel logout names (backchannel.go).
func (s *MemoryStore) RevokeMatching(m LogoutMatch) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var ended []string
	for id, sess := range s.sessions {
		if m.matches(sess) {
			delete(s.sessions, id)
			ended = append(ended, id)
		}
	}
	s.dropForwardsOfLocked(ended...)
	return len(ended), nil
}
