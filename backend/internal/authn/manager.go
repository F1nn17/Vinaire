package authn

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/sync/singleflight"

	"github.com/f1nn17/vinaire/backend/internal/trustedproxy"
	"time"
)

// ErrInvalidToken is what a TokenValidator returns for a token the cluster
// rejects, as opposed to a cluster that couldn't be asked.
var ErrInvalidToken = errors.New("the cluster doesn't accept this token")

// TokenValidator asks the cluster whether a token is accepted. A token it
// refuses never gets a session, so the session store can't be filled by someone
// with no credentials, and a typo shows up at login instead of as 401s later.
type TokenValidator func(ctx context.Context, token string) error

// Mode selects which AuthProvider implementation is active, via the
// AUTH_MODE env var (see internal/config).
type Mode string

const (
	// ModeToken (the default): log in by pasting a Kubernetes
	// ServiceAccount token directly.
	ModeToken Mode = "token"
	// ModeOIDC: log in via Keycloak (or any OIDC provider) once one is
	// deployed in the cluster — see oidc.go.
	ModeOIDC Mode = "oidc"
	// ModeDisabled: no login at all, for local k3d development. Every
	// request uses the backend's own kubeconfig-derived credentials,
	// exactly like every phase before this one.
	ModeDisabled Mode = "disabled"
)

// sessionCookie is the browser's only artifact of being logged in — an
// opaque session ID, never the real K8s bearer token it stands in for.
const sessionCookie = "vinaire_session"

// defaultTokenSessionTTL is used when a pasted token isn't a JWT with a
// readable "exp" claim (e.g. an opaque/legacy K8s token) — falls back to
// a conservative session lifetime rather than refusing the login outright.
const defaultTokenSessionTTL = time.Hour

// Manager is the single AuthProvider entry point: it owns the session
// store, knows which Mode is active, and provides both the HTTP handlers
// for /api/v1/auth/* and the Middleware every other protected route goes
// through.
type Manager struct {
	Mode           Mode
	Sessions       Store
	Hooks          Hooks              // optional observers (hooks.go); nil funcs are skipped
	logouts        logoutSeen         // jtis of back-channel logout tokens already used (backchannel.go)
	renewals       singleflight.Group // one renewal of a session at a time in this process (renew.go)
	CookieSecure   bool
	CookieSameSite http.SameSite
	FrontendURL    string
	// HostOnlyCookies gives Vinaire's own cookies the __Host- prefix and reads them only when there is exactly one (set
	// when forwarded apps have hosts of their own, Roadmap Phase 170: such an app may share the registrable domain and
	// set a "Domain=" cookie of any name, which a browser does not let it do under __Host-). Set before the server starts.
	HostOnlyCookies bool

	// ValidateToken, when set, is asked about every pasted token before a session
	// is created (token mode).
	ValidateToken TokenValidator
	// ResolveUsername, when set, tells who a pasted token is (the cluster's own name for it, e.g.
	// system:serviceaccount:ns:name); best effort, "" when unknown. It is what the audit trail names.
	ResolveUsername func(ctx context.Context, token string) string
	// LoginCluster names the cluster that validates a login (the registry's default); a session is bound to it
	// (see TokenForCluster). TokenAcrossClusters lifts that for deployments whose identity is valid on every cluster.
	LoginCluster        func() string
	TokenAcrossClusters bool
	// AllowInsecureLogin accepts a pasted token over plain http (PROVISION_ALLOW_INSECURE; development only).
	AllowInsecureLogin bool
	// MaxSessionsPerIdentity: sessions one identity may hold at once (0: defaultMaxSessionsPerIdentity).
	MaxSessionsPerIdentity int
	// MaxSessionTTL caps a session's life however long the token it holds lives
	// (a ServiceAccount token can be valid for a year).
	MaxSessionTTL time.Duration
	// TokenTTL is the lifetime of the Kubernetes credential of a renewable session (0: RenewableTokenTTL); see tokenTTL.
	TokenTTL time.Duration
	// TrustForwardedFor makes the login throttle count X-Forwarded-For's first
	// address instead of the connection's peer — only for a deployment where a
	// trusted proxy sets it.
	TrustForwardedFor bool
	// TrustedProxies: the proxies whose X-Forwarded-For is believed. TrustForwardedFor with no proxy listed counts the
	// connection's own address (Roadmap Phase 102).
	TrustedProxies trustedproxy.Set

	// BreakGlassTokenLogin (AUTH_BREAK_GLASS_TOKEN_LOGIN) lets a pasted token sign in even though an administrator turned
	// that off (an emergency way back in when Keycloak is down). Off by default; reported by the installation checks.
	BreakGlassTokenLogin bool
	// SettingsStale, when set, says that this replica could not refresh its saved security settings within the
	// configured limit (CONFIG_MAX_STALENESS): every NEW sign-in is then refused with 503. Sessions that already exist are
	// not touched. nil: never.
	SettingsStale func() bool

	limiter *loginLimiter
	// oidc is the OIDC client: set at startup when Mode == ModeOIDC, or switched on
	// and off at run time by the Keycloak setup (Roadmap Phase 47) in token mode.
	oidcMu sync.RWMutex
	oidc   *oidcClient
	// broker, when set, gives OIDC sessions a ServiceAccount token instead of the ID token (broker.go)
	broker IdentityBroker

	// UsernameClaim is the ID-token claim the operator named (OIDC_USERNAME_CLAIM) for the name a person is shown under; empty means
	// preferred_username, then name, then email (username.go).
	UsernameClaim string
	// GroupsClaim is the ID-token claim that lists the person's groups (OIDC_GROUPS_CLAIM; empty: "groups"). Read only when an
	// identity broker is in use, to turn groups into RoleBindings by the rules an administrator saved (Roadmap Phase 127).
	GroupsClaim string
	// tokenLoginOff is the saved policy "pasting a token is turned off". It is kept independently of whether the OIDC
	// client is running here: a replica that could not switch Keycloak on must not reopen what an administrator closed.
	tokenLoginOff bool
}

// settingsStaleMessage is the 503 a replica gives to a new sign-in while its settings are stale.
const settingsStaleMessage = "this replica could not refresh its security settings - try again shortly"

func (m *Manager) settingsStale() bool { return m.SettingsStale != nil && m.SettingsStale() }

// SettingsStaleNow reports whether new sign-ins are being refused because the replica's settings are stale.
func (m *Manager) SettingsStaleNow() bool { return m.Mode != ModeDisabled && m.settingsStale() }

// defaultMaxSessionTTL is how long a login lasts at most unless configured.
const defaultMaxSessionTTL = 12 * time.Hour

func (m *Manager) capExpiry(exp time.Time) time.Time {
	max := m.MaxSessionTTL
	if max <= 0 {
		max = defaultMaxSessionTTL
	}
	if limit := time.Now().Add(max); exp.After(limit) {
		return limit
	}
	return exp
}

// tokenTTL is the lifetime of the credential of a renewable session: the configured one, kept between what
// Kubernetes accepts (10 minutes) and two hours (a credential that long defeats the point of renewing).
func (m *Manager) tokenTTL() time.Duration {
	ttl := m.TokenTTL
	switch {
	case ttl <= 0:
		return RenewableTokenTTL
	case ttl < 10*time.Minute:
		return 10 * time.Minute
	case ttl > 2*time.Hour:
		return 2 * time.Hour
	}
	return ttl
}

// maxSessionTTL is the longest a session may live (the configured maximum, or the default).
func (m *Manager) maxSessionTTL() time.Duration {
	if m.MaxSessionTTL > 0 {
		return m.MaxSessionTTL
	}
	return defaultMaxSessionTTL
}

// ManagerConfig is the subset of internal/config.Config NewManager needs —
// kept as its own small struct so this package doesn't import
// internal/config (avoiding a needless dependency edge).
type ManagerConfig struct {
	AuthMode         string
	CookieSecure     bool
	CookieSameSite   string // "none", "lax", or "strict" — see internal/config.Config
	FrontendURL      string
	OIDCIssuerURL    string
	OIDCClientID     string
	OIDCClientSecret string
	OIDCRedirectURL  string
	// OIDCUsernameClaim: see Manager.UsernameClaim.
	OIDCUsernameClaim string
	// OIDCGroupsClaim: see Manager.GroupsClaim.
	OIDCGroupsClaim string
	// OIDCOfflineAccess asks the provider for the scope offline_access (AUTH_MODE=oidc); see OfflineScope.
	OIDCOfflineAccess bool
	// OIDCExtraScopes are asked for in addition to openid/profile/email (AUTH_MODE=oidc), e.g. "groups" for Dex and Okta.
	OIDCExtraScopes []string
	// SessionMaxTTL and TrustForwardedFor: see Manager.
	SessionMaxTTL     time.Duration
	SessionTokenTTL   time.Duration
	TrustForwardedFor bool
}

func parseSameSite(s string) http.SameSite {
	switch strings.ToLower(s) {
	case "strict":
		return http.SameSiteStrictMode
	case "lax":
		return http.SameSiteLaxMode
	case "none":
		return http.SameSiteNoneMode
	default:
		return http.SameSiteStrictMode // the safe reading of anything unrecognised
	}
}

// NewManager builds the Manager for cfg.AuthMode. When AuthMode is "oidc",
// it discovers the OIDC provider immediately and returns an error if that
// fails — main.go treats this as fatal, per this phase's own risk note: a
// misconfigured/unreachable issuer must fail loudly at boot, not silently
// leave login broken.
func NewManager(ctx context.Context, cfg ManagerConfig) (*Manager, error) {
	m := &Manager{
		Mode:           Mode(cfg.AuthMode),
		Sessions:       NewMemoryStore(),
		CookieSecure:   cfg.CookieSecure,
		CookieSameSite: parseSameSite(cfg.CookieSameSite),
		FrontendURL:    cfg.FrontendURL,
		UsernameClaim:  cfg.OIDCUsernameClaim,
		GroupsClaim:    cfg.OIDCGroupsClaim,

		MaxSessionTTL:     cfg.SessionMaxTTL,
		TokenTTL:          cfg.SessionTokenTTL,
		TrustForwardedFor: cfg.TrustForwardedFor,
		limiter:           newLoginLimiter(),
	}
	if ms, ok := m.Sessions.(*MemoryStore); ok {
		ms.StartJanitor(ctx)
	}

	switch m.Mode {
	case ModeToken, ModeDisabled:
		// Nothing further to set up.
	case ModeOIDC:
		client, err := NewOIDCClient(ctx, cfg.OIDCIssuerURL, cfg.OIDCClientID, cfg.OIDCClientSecret, cfg.OIDCRedirectURL)
		if err != nil {
			return nil, err
		}
		if cfg.OIDCOfflineAccess {
			client.oauth2Config.Scopes = append(client.oauth2Config.Scopes, OfflineScope)
		}
		for _, sc := range cfg.OIDCExtraScopes {
			if !slices.Contains(client.oauth2Config.Scopes, sc) {
				client.oauth2Config.Scopes = append(client.oauth2Config.Scopes, sc)
			}
		}
		m.oidc = client
	default:
		return nil, fmt.Errorf("unknown AUTH_MODE %q (want %q, %q, or %q)", cfg.AuthMode, ModeToken, ModeOIDC, ModeDisabled)
	}

	return m, nil
}

// disabledSession is the fixed pseudo-identity used in ModeDisabled — no
// per-user K8s token exists in this mode, so
// internal/clusters.Entry.ClientsetForToken is never called; handlers use
// the entry's own backend-credentialed Clientset instead (see
// internal/api's resolveCluster).
var disabledSession = &Session{Username: "local"}

// Authenticate resolves r's session (or, in ModeDisabled, the fixed
// pseudo-session) from its session cookie. Shared by Middleware (for plain
// REST handlers) and internal/stream's WebSocket handlers, which perform
// their own upgrade and so can't just wrap a plain http.Handler.
func (m *Manager) Authenticate(r *http.Request) (*Session, bool) {
	if m.Mode == ModeDisabled {
		return disabledSession, true
	}
	cookie, err := m.cookie(r, sessionCookie)
	if err != nil {
		return nil, false
	}
	return m.sessionByID(r.Context(), cookie.Value)
}

func (m *Manager) sessionByID(ctx context.Context, id string) (*Session, bool) {
	sess, ok := m.Sessions.Get(id)
	if !ok {
		return nil, false
	}
	// shortly before its Kubernetes credential runs out, a session of a person signed in through the
	// identity provider is renewed (renew.go) — or ended, if the provider no longer vouches for them
	return m.renewIfDue(ctx, sess)
}

// Middleware resolves the caller's session via Authenticate and stores it
// in the request context — see FromContext. Requests without a valid
// session get 401 and never reach the wrapped handler.
func (m *Manager) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sess, ok := m.Authenticate(r)
		if !ok {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r.WithContext(withSession(r.Context(), sess)))
	})
}

// HandleConfig handles GET /api/v1/auth/config — tells the frontend which
// login screen to show.
func (m *Manager) HandleConfig(w http.ResponseWriter, r *http.Request) {
	oidcOn, tokenOn := m.SignInMethods()
	respondJSON(w, map[string]any{
		"mode": string(m.Mode), "oidc": oidcOn, "tokenLogin": tokenOn,
		// token sign-in was turned off by an administrator and this replica has no Keycloak to offer instead
		"tokenLoginBlockedByPolicy": m.TokenLoginBlockedByPolicy(),
		// this replica could not refresh its settings in time: new sign-ins are refused for now
		"settingsStale": m.SettingsStaleNow(),
	})
}

// UseStore replaces the (in-memory) session store — done once at start, before any
// login, when the sessions are shared between replicas (Roadmap Phase 48).
func (m *Manager) UseStore(st Store) {
	m.Sessions = st
	// shared sessions: a login block one replica sets holds on all of them (sharedblocks.go)
	if bs, ok := st.(BlockShare); ok {
		m.limiter.mu.Lock()
		m.limiter.shared = bs
		m.limiter.mu.Unlock()
	}
	// a store that can count (Redis) counts the failed logins of all replicas together (failures.go)
	if fs, ok := st.(FailureShare); ok {
		m.limiter.mu.Lock()
		m.limiter.counts = fs
		m.limiter.mu.Unlock()
	}
}

func (m *Manager) getOIDC() *oidcClient {
	m.oidcMu.RLock()
	defer m.oidcMu.RUnlock()
	return m.oidc
}

// SignInMethods says which ways of signing in are open: through the OIDC provider
// (always in oidc mode; in token mode once Keycloak has been set up) and by pasting
// a token (token mode, unless it was turned off).
func (m *Manager) SignInMethods() (oidcOn, tokenOn bool) {
	if m.Mode == ModeDisabled {
		return false, false
	}
	oidcOn = m.getOIDC() != nil
	m.oidcMu.RLock()
	off := m.tokenLoginOff
	m.oidcMu.RUnlock()
	tokenOn = m.Mode == ModeToken && (!off || m.BreakGlassTokenLogin)
	return oidcOn, tokenOn
}

// TokenLoginBlockedByPolicy: an administrator turned pasting a token off, and this replica is not running the Keycloak
// sign-in that was meant to replace it (it could not reach Keycloak yet). Nobody can sign in here until it can.
func (m *Manager) TokenLoginBlockedByPolicy() bool {
	if m.Mode != ModeToken || m.BreakGlassTokenLogin {
		return false
	}
	m.oidcMu.RLock()
	defer m.oidcMu.RUnlock()
	return m.tokenLoginOff && m.oidc == nil
}

// ConfigureOIDC discovers the provider through hc and switches OIDC sign-in on in
// token mode, without a restart. allowToken says whether pasting a token keeps
// working next to it. A failure leaves the previous setting untouched. Not available
// when the deployment's own mode is oidc (set by the operator) or disabled.
func (m *Manager) ConfigureOIDC(ctx context.Context, hc *http.Client, issuer, clientID, clientSecret, redirectURL string, allowToken bool) error {
	if m.Mode != ModeToken {
		return fmt.Errorf("sign-in through Keycloak can only be switched on at run time when AUTH_MODE is %q (it is %q)", ModeToken, m.Mode)
	}
	c, err := newOIDCClient(ctx, hc, issuer, clientID, clientSecret, redirectURL)
	if err != nil {
		return err
	}
	m.oidcMu.Lock()
	m.oidc, m.tokenLoginOff = c, !allowToken
	m.oidcMu.Unlock()
	return nil
}

// SetTokenLoginPolicy records the saved policy of "pasting a token" whether or not the OIDC client is running (the
// reconcile loop calls it from the saved document, even when Keycloak could not be switched on). Unlike SetTokenLogin
// it does not refuse to turn it off without OIDC: the document is the administrator's decision, and failing open would
// bypass it.
func (m *Manager) SetTokenLoginPolicy(allow bool) {
	if m.Mode != ModeToken {
		return
	}
	m.oidcMu.Lock()
	m.tokenLoginOff = !allow
	m.oidcMu.Unlock()
}

// DisableOIDC switches run-time OIDC sign-in off again (token sign-in comes back).
func (m *Manager) DisableOIDC() {
	if m.Mode != ModeToken {
		return
	}
	m.oidcMu.Lock()
	m.oidc, m.tokenLoginOff, m.broker = nil, false, nil
	m.oidcMu.Unlock()
}

// SetTokenLogin turns pasting a token on or off while OIDC is active. Turning it
// off with no OIDC active is refused: that would lock everybody out.
func (m *Manager) SetTokenLogin(allow bool) error {
	m.oidcMu.Lock()
	defer m.oidcMu.Unlock()
	if m.Mode != ModeToken || m.oidc == nil {
		return errors.New("token sign-in can only be turned off while Keycloak sign-in is on")
	}
	m.tokenLoginOff = !allow
	return nil
}

type tokenLoginRequest struct {
	Token string `json:"token"`
}

// HandleTokenLogin handles POST /api/v1/auth/login (ModeToken only): takes
// a pasted Kubernetes ServiceAccount token, creates a session for it, and
// sets the session cookie. The token itself is never echoed back or
// logged — see AGENTS.md's core rule on treating it like a password.
func (m *Manager) handleTokenLogin(w http.ResponseWriter, r *http.Request) {
	if m.Mode != ModeToken {
		respondError(w, http.StatusBadRequest, "token login is not enabled (AUTH_MODE="+string(m.Mode)+")")
		return
	}
	if m.settingsStale() {
		respondError(w, http.StatusServiceUnavailable, settingsStaleMessage)
		return
	}
	if _, tokenOn := m.SignInMethods(); !tokenOn {
		if m.TokenLoginBlockedByPolicy() {
			respondError(w, http.StatusForbidden, "token sign-in was turned off by an administrator and Keycloak is not reachable from this replica right now")
			return
		}
		respondError(w, http.StatusForbidden, "signing in with a pasted token is turned off — sign in through Keycloak")
		return
	}

	// a pasted token is a password: never over plain http (same rule as every other credential-taking route)
	if !m.SecureTransport(r) {
		respondError(w, http.StatusBadRequest, "a token may only be sent over HTTPS — open Vinaire through a TLS URL (on a trusted home network without TLS the operator can set AUTH_ALLOW_INSECURE_TOKEN_LOGIN=true)")
		return
	}

	var req tokenLoginRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil || strings.TrimSpace(req.Token) == "" {
		respondError(w, http.StatusBadRequest, `request body must be {"token": "<service account token>"}`)
		return
	}

	ip, tkey := clientIP(r, m.TrustForwardedFor, m.TrustedProxies), tokenKey(req.Token)
	if ok, wait := m.limiter.allowed(ip, tkey); !ok {
		w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())+1))
		respondError(w, http.StatusTooManyRequests, "too many failed logins — try again in a little while")
		return
	}
	if m.ValidateToken != nil {
		vctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		err := m.ValidateToken(vctx, req.Token)
		cancel()
		switch {
		case errors.Is(err, ErrInvalidToken):
			m.limiter.fail(ip, tkey)
			respondError(w, http.StatusUnauthorized, "the cluster doesn't accept this token")
			return
		case err != nil:
			// the cluster couldn't be asked: not the user's mistake, so not counted
			respondError(w, http.StatusServiceUnavailable, "couldn't reach the cluster to check this token")
			return
		}
	}
	if ok, wait := m.limiter.recordSuccess(ip, tkey); !ok {
		w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())+1))
		respondError(w, http.StatusTooManyRequests, "too many logins — try again in a little while")
		return
	}

	expiry, err := tokenExpiry(req.Token)
	if err != nil {
		expiry = time.Now().Add(defaultTokenSessionTTL)
	}
	expiry = m.capExpiry(expiry)

	// a new login never inherits an existing session
	if old, err := m.cookie(r, sessionCookie); err == nil {
		m.Sessions.Delete(old.Value)
	}
	sess := &Session{ID: NewSessionID(), K8sToken: req.Token, ExpiresAt: expiry, Cluster: m.loginCluster(),
		Username: m.usernameFor(r.Context(), req.Token)}
	if err := m.create(sess); err != nil {
		respondSessionStoreError(w, err)
		return
	}
	m.setSessionCookie(w, sess.ID, expiry)
	respondJSON(w, map[string]string{"status": "ok"})
}

// StatusUnconfirmed is the "status" of an answer to a sign-out or a revocation that was made but that no replica of the
// session store confirmed: it is ended, and could come back after a failover.
const StatusUnconfirmed = "unconfirmed"

// HandleLogout handles POST /api/v1/auth/logout for every mode except
// ModeDisabled (which has no session to log out of).
func (m *Manager) HandleLogout(w http.ResponseWriter, r *http.Request) {
	if cookie, err := m.cookie(r, sessionCookie); err == nil {
		if sd, ok := m.Sessions.(StrictDeleter); ok {
			// shared sessions: "signed out" is said only once no replica can honour the cookie any more; the browser keeps
			// the cookie meanwhile so the person can press Sign out again
			if err := sd.DeleteStrict(cookie.Value); errors.Is(err, ErrNotReplicated) {
				// ended, so the cookie goes too; but the person is not told "done" (owner decision of 2026-12-25)
				slog.Warn("sign-out: the session was ended, but no replica of the session store confirmed it")
				m.clearSessionCookie(w)
				respondJSON(w, map[string]string{"status": StatusUnconfirmed})
				return
			} else if err != nil {
				respondError(w, http.StatusServiceUnavailable, "could not end the session on the server — you are still signed in; try again")
				return
			}
		} else {
			m.Sessions.Delete(cookie.Value)
		}
	}
	m.clearSessionCookie(w)
	respondJSON(w, map[string]string{"status": "ok"})
}

func (m *Manager) setSessionCookie(w http.ResponseWriter, sessionID string, expiry time.Time) {
	http.SetCookie(w, &http.Cookie{ // #nosec G124 -- HttpOnly always; Secure and SameSite come from configuration (defaults: Secure, Strict)
		Name:     m.cookieName(sessionCookie),
		Value:    sessionID,
		Path:     "/",
		HttpOnly: true,
		Secure:   m.CookieSecure,
		SameSite: m.CookieSameSite,
		Expires:  expiry,
	})
}

func (m *Manager) clearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{ // #nosec G124 -- clearing the session cookie, same attributes as when it was set
		Name:     m.cookieName(sessionCookie),
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   m.CookieSecure,
		SameSite: m.CookieSameSite,
	})
}

func respondJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func respondError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": message})
}
