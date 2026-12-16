package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/f1nn17/vinaire/backend/internal/authn"
	"github.com/f1nn17/vinaire/backend/internal/clusters"
	"github.com/f1nn17/vinaire/backend/internal/keycloak"
	"github.com/f1nn17/vinaire/backend/internal/netguard"
	"github.com/f1nn17/vinaire/backend/internal/oidcbroker"
)

// Sign-in through Keycloak in one click (Roadmap Phase 47). A wizard on the
// Settings page takes a Keycloak administrator's credentials once, creates a realm,
// a confidential client for Vinaire and (optionally) a first user, and switches
// OIDC sign-in on — at run time, without a restart, with pasting a token kept as
// the way back in unless the administrator turns it off.
//
// What this changes is Vinaire's *own* configuration, so every handler asks the
// cluster (as the caller) for a right on the virtual resource auth.vinaire.io
// (requireVinaireRight). The administrator's password is used for one token request
// and never stored; the client secret that comes back is sealed in the same store as
// the cluster registry, which refuses to take it unless it is encrypted.

const authDocName = "auth-oidc"

// storedOIDC is the sealed document.
type storedOIDC struct {
	KeycloakURL  string `json:"keycloakUrl"`
	Realm        string `json:"realm"`
	Issuer       string `json:"issuer"`
	ClientID     string `json:"clientId"`
	ClientSecret string `json:"clientSecret"`
	RedirectURL  string `json:"redirectUrl"`
	AllowToken   bool   `json:"allowToken"`
	// IdentityMode: how a signed-in person reaches the cluster (Phase 80) — IdentityServiceAccount (Vinaire
	// verifies the sign-in and hands out a ServiceAccount token) or IdentityAPIServer (the ID token itself;
	// the cluster's API server must trust the issuer, which Kubernetes does over https only). Empty = the latter.
	IdentityMode string `json:"identityMode,omitempty"`
	// KeyedBy says how the people's accounts are keyed: keyedByIssuerSubject since Roadmap Phase 82 (the issuer and the
	// subject make an identity); empty on settings saved before, until the first start with this code pins them.
	KeyedBy string `json:"keyedBy,omitempty"`
	// LegacyAdoptIssuer is the one issuer whose people may claim the accounts made before the issuer counted — the
	// issuer Vinaire had configured when it first started with this code (see oidcbroker.Broker.AdoptLegacyIssuer).
	LegacyAdoptIssuer string    `json:"legacyAdoptIssuer,omitempty"`
	SetUpBy           string    `json:"setUpBy"`
	SetUpAt           time.Time `json:"setUpAt"`
}

const keyedByIssuerSubject = "issuer+subject"

// keycloakState is what the Keycloak endpoints share on the Handler.
type keycloakState struct {
	mu sync.Mutex
	// pending: a stored configuration that couldn't be switched on yet (Keycloak was
	// down at start); retried in the background.
	pendingErr string
}

func (h *Handler) authDocsAvailable(w http.ResponseWriter) bool {
	switch {
	case h.Auth.Mode == authn.ModeDisabled:
		respondError(w, http.StatusConflict, "sign-in is turned off for this deployment (AUTH_MODE=disabled), so there is nothing to put Keycloak in front of")
	case h.Auth.Mode == authn.ModeOIDC:
		respondError(w, http.StatusConflict, "this deployment already signs in through OIDC, configured by its operator (AUTH_MODE=oidc)")
	case h.AuthDocs == nil:
		respondError(w, http.StatusServiceUnavailable, "there is nowhere to keep the encrypted settings — run Vinaire in a cluster or set VINAIRE_DATA_DIR")
	default:
		return true
	}
	return false
}

func (h *Handler) oidcHTTPClient() *http.Client {
	return netguard.Client(netguard.Options{AllowLoopback: h.OIDCAllowInsecure, AllowHTTPOnPrivate: h.OIDCAllowHTTPPrivate, Timeout: 30 * time.Second, EgressAllow: netguard.EgressAllowlist()})
}

func (h *Handler) loadStoredOIDC(ctx context.Context) (*storedOIDC, error) {
	if h.AuthDocs == nil {
		return nil, nil
	}
	raw, err := h.AuthDocs.LoadDoc(ctx, authDocName)
	if err != nil || raw == nil {
		return nil, err
	}
	var s storedOIDC
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, err
	}
	if s.Issuer == "" { // removed (the document holds null)
		return nil, nil
	}
	return &s, nil
}

// RestoreOIDC switches a saved Keycloak sign-in back on after a restart. If
// Keycloak can't be reached yet it keeps trying in the background (a cluster that
// is starting up usually has Vinaire before Keycloak), while signing in with a
// token keeps working in the meantime.
func (h *Handler) RestoreOIDC(ctx context.Context) {
	if h.Auth.Mode != authn.ModeToken {
		return
	}
	s, err := h.loadStoredOIDC(ctx)
	if err != nil {
		slog.Warn("keycloak sign-in: couldn't read the saved settings", "error", err)
		return
	}
	if s == nil {
		return
	}
	// Settings saved before the issuer was part of a person's identity: the accounts they made are claimed for
	// this issuer and no other — pin it, once, now (a failure to save leaves it pinned for this run only).
	if s.KeyedBy == "" {
		s.KeyedBy, s.LegacyAdoptIssuer = keyedByIssuerSubject, s.Issuer
		if doc, merr := json.Marshal(s); merr == nil { // #nosec G117 -- handed to the sealed store, never to a response
			if serr := h.AuthDocs.SaveDoc(ctx, authDocName, doc); serr != nil {
				slog.Warn("keycloak sign-in: couldn't record which issuer may claim the accounts made before; it is kept for this run only", "error", serr)
			} else {
				slog.Info("keycloak sign-in: accounts made before the issuer counted can be claimed by people signing in under this issuer", "issuer", s.Issuer)
			}
		}
	}
	// The settings are applied by the same reconcile pass that keeps every replica in step with the saved
	// document (configsync.go); a Keycloak that doesn't answer yet is retried there, while signing in with a
	// token keeps working in the meantime.
	h.ReconcileOIDC(ctx)
	if on, _ := h.Auth.SignInMethods(); on {
		slog.Info("keycloak sign-in restored", "issuer", s.Issuer)
	}
}

// KeycloakStatus is GET /api/v1/auth/keycloak.
type KeycloakStatus struct {
	Available bool `json:"available"`
	// Reason: why it isn't available.
	Reason string `json:"reason,omitempty"`
	// Active: sign-in through Keycloak is on right now.
	Active      bool   `json:"active"`
	Configured  bool   `json:"configured"` // saved settings exist
	Issuer      string `json:"issuer,omitempty"`
	Realm       string `json:"realm,omitempty"`
	ClientID    string `json:"clientId,omitempty"`
	RedirectURL string `json:"redirectUrl,omitempty"`
	TokenLogin  bool   `json:"tokenLogin"`
	SetUpBy     string `json:"setUpBy,omitempty"`
	PendingErr  string `json:"pendingError,omitempty"`
	// OperatorManaged: AUTH_MODE=oidc, set by the deployment, not by this wizard.
	OperatorManaged bool `json:"operatorManaged,omitempty"`
	// AllowHTTPPrivate: the operator allowed plain http to a Keycloak on a private network.
	AllowHTTPPrivate bool `json:"allowHttpPrivateNetwork"`
	// IdentityMode of the saved setting; BrokerAvailable says whether "serviceaccount" can be used here, and
	// BrokerReason why not.
	IdentityMode    string `json:"identityMode,omitempty"`
	UserNamespace   string `json:"userNamespace,omitempty"`
	BrokerAvailable bool   `json:"brokerAvailable"`
	// RolePrefix: the chart's roles are <rolePrefix>-viewer, -admin… (empty when Vinaire wasn't installed by the chart).
	RolePrefix   string `json:"rolePrefix,omitempty"`
	BrokerReason string `json:"brokerReason,omitempty"`
}

// KeycloakStatus handles GET /api/v1/auth/keycloak.
func (h *Handler) KeycloakStatus(w http.ResponseWriter, r *http.Request) {
	if !h.requireVinaireRight(w, r, "auth", "get") {
		return
	}
	st := KeycloakStatus{Available: true, AllowHTTPPrivate: h.OIDCAllowHTTPPrivate}
	st.BrokerAvailable, st.BrokerReason = h.brokerAvailable()
	st.UserNamespace = h.BrokerNamespace
	st.RolePrefix = h.RolePrefix
	oidcOn, tokenOn := h.Auth.SignInMethods()
	st.Active, st.TokenLogin = oidcOn, tokenOn
	switch {
	case h.Auth.Mode == authn.ModeDisabled:
		st.Available, st.Reason = false, "sign-in is turned off for this deployment (AUTH_MODE=disabled)"
	case h.Auth.Mode == authn.ModeOIDC:
		st.Available, st.OperatorManaged = false, true
		st.Reason = "this deployment already signs in through OIDC, configured by its operator (AUTH_MODE=oidc)"
	case h.AuthDocs == nil:
		st.Available, st.Reason = false, "there is nowhere to keep the encrypted settings — run Vinaire in a cluster or set VINAIRE_DATA_DIR"
	}
	if s, err := h.loadStoredOIDC(r.Context()); err == nil && s != nil {
		st.Configured, st.Issuer, st.Realm, st.ClientID, st.RedirectURL, st.SetUpBy =
			true, s.Issuer, s.Realm, s.ClientID, s.RedirectURL, s.SetUpBy
		st.IdentityMode = s.mode()
	}
	h.keycloak.mu.Lock()
	st.PendingErr = h.keycloak.pendingErr
	h.keycloak.mu.Unlock()
	respondJSON(w, st)
}

// KeycloakThemeCheckResult is GET /api/v1/auth/keycloak/theme-check (Roadmap Phase 99).
type KeycloakThemeCheckResult struct {
	// Checked: the sign-in page was loaded and read; false with Error when it could not be.
	Checked bool     `json:"checked"`
	Active  bool     `json:"active"`
	Themes  []string `json:"themes,omitempty"`
	Error   string   `json:"error,omitempty"`
	Realm   string   `json:"realm,omitempty"`
}

// KeycloakThemeCheck handles GET /api/v1/auth/keycloak/theme-check: which login theme the saved realm's sign-in page
// really serves. A read of a public page, needing no password; the address is the saved one, never the request's.
func (h *Handler) KeycloakThemeCheck(w http.ResponseWriter, r *http.Request) {
	if !h.requireVinaireRight(w, r, "auth", "get") {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	s, err := h.loadStoredOIDC(r.Context())
	if err != nil || s == nil {
		respondJSON(w, KeycloakThemeCheckResult{Error: "sign-in through Keycloak is not set up"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	pt, err := keycloak.CheckPage(ctx, h.oidcHTTPClient(), s.Issuer, s.ClientID, s.RedirectURL)
	if err != nil {
		respondJSON(w, KeycloakThemeCheckResult{Realm: s.Realm, Error: truncate(err.Error(), 300)})
		return
	}
	respondJSON(w, KeycloakThemeCheckResult{Checked: true, Active: pt.Active, Themes: pt.Themes, Realm: s.Realm})
}

type keycloakLoginThemeBody struct {
	AdminRealm    string `json:"adminRealm"`
	AdminUser     string `json:"adminUser"`
	AdminPassword string `json:"adminPassword"`
}

// KeycloakLoginTheme handles POST /api/v1/auth/keycloak/login-theme: switch the saved realm to the Vinaire sign-in
// theme with the administrator's login (used for this one request, never kept). Nothing else in Keycloak is touched
// and Vinaire's own settings do not change; the Keycloak address and realm are the saved ones.
func (h *Handler) KeycloakLoginTheme(w http.ResponseWriter, r *http.Request) {
	if !h.requireVinaireRight(w, r, "auth", "update") {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if !h.authDocsAvailable(w) || !h.requireSecureTransportOrPrivate(w, r) {
		return
	}
	var b keycloakLoginThemeBody
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&b); err != nil {
		respondError(w, http.StatusBadRequest, "invalid request body: "+err.Error())
		return
	}
	if b.AdminRealm == "" {
		b.AdminRealm = "master"
	}
	pass := keycloak.NewSecret(b.AdminPassword)
	b.AdminPassword = ""
	s, err := h.loadStoredOIDC(r.Context())
	if err != nil || s == nil || s.KeycloakURL == "" {
		respondError(w, http.StatusConflict, "sign-in through Keycloak is not set up here yet — run the setup first")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	status, err := keycloak.ApplyLoginTheme(ctx, h.oidcHTTPClient(), s.KeycloakURL, b.AdminRealm, b.AdminUser, pass, s.Realm)
	if err != nil {
		h.auditLog(r, "keycloak-login-theme-failed", "", s.Realm, "keycloak", hostOf(s.KeycloakURL), "error", truncate(err.Error(), 300))
		switch {
		case errors.Is(err, keycloak.ErrInvalid):
			respondError(w, http.StatusBadRequest, err.Error())
		case errors.Is(err, keycloak.ErrAuth):
			respondError(w, http.StatusUnauthorized, err.Error())
		default:
			respondError(w, http.StatusBadGateway, err.Error())
		}
		return
	}
	h.auditLog(r, "keycloak-login-theme", "", s.Realm, "keycloak", hostOf(s.KeycloakURL), "result", truncate(status, 120))
	respondJSON(w, map[string]string{"status": status, "realm": s.Realm})
}

type keycloakSetupBody struct {
	KeycloakURL   string `json:"keycloakUrl"`
	AdminRealm    string `json:"adminRealm"`
	AdminUser     string `json:"adminUser"`
	AdminPassword string `json:"adminPassword"`
	Realm         string `json:"realm"`
	ClientID      string `json:"clientId"`
	// the first user — optional
	User               string `json:"user"`
	UserEmail          string `json:"userEmail"`
	UserPassword       string `json:"userPassword"`
	UserChangePassword bool   `json:"userChangePassword"`
	// AllowTokenLogin keeps pasting a token as a way in next to Keycloak.
	AllowTokenLogin bool `json:"allowTokenLogin"`
	// IdentityMode: "serviceaccount" or "apiserver"; empty picks serviceaccount for an http Keycloak and
	// apiserver for an https one.
	IdentityMode string `json:"identityMode"`
	// LoginTheme asks Keycloak to show its sign-in page in Vinaire's look (the "vinaire" theme, if it is installed there).
	LoginTheme bool `json:"loginTheme"`
	// BackchannelLogout makes Keycloak tell Vinaire when a person's SSO session ends (Roadmap Phase 124); Keycloak must be able to reach Vinaire's public address.
	BackchannelLogout bool `json:"backchannelLogout"`
	// GroupsMapper adds a mapper that puts the person's Keycloak groups into the ID token (Roadmap Phase 127), as the claim Vinaire reads.
	GroupsMapper bool `json:"groupsMapper"`
}

// KeycloakSetupResult is the answer to a setup.
type KeycloakSetupResult struct {
	Steps       []keycloak.Step `json:"steps"`
	Issuer      string          `json:"issuer"`
	RedirectURL string          `json:"redirectUrl"`
	// APIServerFlags: what the cluster's API server needs so it accepts the ID tokens
	// Keycloak issues — a cluster setting Vinaire can't change.
	APIServerFlags []string `json:"apiServerFlags,omitempty"`
	// IdentityMode says which of the two was set up; UserNamespace is where the people's ServiceAccounts live.
	IdentityMode  string `json:"identityMode"`
	UserNamespace string `json:"userNamespace,omitempty"`
}

// publicOrigin is the scheme://host the browser reached Vinaire on — what Keycloak
// must send the browser back to. The browser's own Origin header is the best
// witness (the origin guard has already checked it); else the request's host.
func (h *Handler) publicOrigin(r *http.Request) string {
	if o := r.Header.Get("Origin"); o != "" && o != "null" {
		if u, err := url.Parse(o); err == nil && u.Host != "" && (u.Scheme == "https" || u.Scheme == "http") {
			return u.Scheme + "://" + u.Host
		}
	}
	scheme := "http"
	if h.TrustedProxies.IsHTTPS(r) {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

// KeycloakSetup handles POST /api/v1/auth/keycloak/setup.
func (h *Handler) KeycloakSetup(w http.ResponseWriter, r *http.Request) {
	if !h.requireVinaireRight(w, r, "auth", "create") {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if !h.authDocsAvailable(w) || !h.requireSecureTransportOrPrivate(w, r) {
		return
	}
	if !h.AuthDocs.Encrypted() {
		respondError(w, http.StatusConflict, "the settings store isn't encrypted, and this would put a client secret in it — set CLUSTER_STORE_KEY (or give Vinaire access to its key Secret) first")
		return
	}
	var b keycloakSetupBody
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&b); err != nil {
		respondError(w, http.StatusBadRequest, "invalid request body: "+err.Error())
		return
	}
	if b.AdminRealm == "" {
		b.AdminRealm = "master"
	}
	if b.Realm == "" {
		b.Realm = "vinaire"
	}
	if b.ClientID == "" {
		b.ClientID = "vinaire"
	}
	origin := h.publicOrigin(r)
	redirect := origin + "/api/v1/auth/oidc/callback"
	p := keycloak.Params{
		BaseURL: b.KeycloakURL, AdminRealm: b.AdminRealm, AdminUser: b.AdminUser, AdminPass: keycloak.NewSecret(b.AdminPassword),
		Realm: b.Realm, ClientID: b.ClientID, RedirectURL: redirect, Origin: origin,
		LoginTheme: b.LoginTheme,
		User:       b.User, UserEmail: b.UserEmail, UserPass: keycloak.NewSecret(b.UserPassword), UserMustChangePassword: b.UserChangePassword,
	}
	if b.BackchannelLogout {
		p.BackchannelLogoutURL = origin + "/api/v1/auth/oidc/backchannel-logout"
	}
	if b.GroupsMapper {
		p.GroupsClaim = h.groupsClaim()
	}
	b.AdminPassword, b.UserPassword = "", "" // out of the plain struct as soon as they're wrapped
	if err := p.Validate(); err != nil {
		respondError(w, http.StatusBadRequest, err.Error())
		return
	}
	// A Keycloak URL comes from the request, so it is held to the same rules as any
	// other server-side fetch: https, no loopback/link-local — unless the operator
	// opted into local development.
	if u, _ := url.Parse(p.BaseURL); u != nil && u.Scheme != "https" && !h.OIDCAllowInsecure {
		if !h.OIDCAllowHTTPPrivate {
			respondError(w, http.StatusBadRequest, "the Keycloak URL must be https — for a home server on a private network the operator can allow http (OIDC_ALLOW_HTTP_PRIVATE_NETWORK=true, chart value auth.allowHttpPrivateNetwork)")
			return
		}
		// an address typed as a literal is checked here for a clear message; a name is checked on the
		// address the connection actually goes to
		if ip := net.ParseIP(u.Hostname()); ip != nil && !netguard.IsPrivate(ip) {
			respondError(w, http.StatusBadRequest, "plain http is only allowed to an address on a private network (10.x, 172.16-31.x, 192.168.x, 100.64-127.x); use https for this Keycloak")
			return
		}
	}

	mode, err := h.chooseIdentityMode(b.IdentityMode, p.BaseURL)
	if err != nil {
		respondError(w, http.StatusBadRequest, err.Error())
		return
	}

	hc := h.oidcHTTPClient()
	ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
	defer cancel()
	res, err := keycloak.Setup(ctx, hc, p)
	if err != nil {
		h.auditLog(r, "keycloak-setup-failed", "", p.Realm, "keycloak", hostOf(p.BaseURL), "error", truncate(err.Error(), 300))
		switch {
		case errors.Is(err, keycloak.ErrInvalid):
			respondError(w, http.StatusBadRequest, err.Error())
		case errors.Is(err, keycloak.ErrAuth):
			respondError(w, http.StatusUnauthorized, err.Error())
		default:
			respondError(w, http.StatusBadGateway, err.Error())
		}
		return
	}

	// switch it on — discovery proves the realm and the secret work before anything is saved
	// (the reconcile loop must not apply the old saved settings between this switch and the save)
	h.cfgsync.oidcMu.Lock()
	defer h.cfgsync.oidcMu.Unlock()
	previousBroker := h.Auth.IdentityBroker()
	// Reconfiguring keeps the pinned issuer of the accounts made before the issuer counted.
	adopt := ""
	if prev, _ := h.loadStoredOIDC(r.Context()); prev != nil {
		adopt = prev.LegacyAdoptIssuer
		if adopt == "" && prev.KeyedBy == "" {
			adopt = prev.Issuer
		}
	}
	h.Auth.SetIdentityBroker(h.brokerFor(mode, adopt))
	if err := h.Auth.ConfigureOIDC(ctx, hc, res.IssuerURL, res.ClientID, res.ClientSecret.Reveal(), redirect, b.AllowTokenLogin); err != nil {
		h.Auth.SetIdentityBroker(previousBroker)
		h.auditLog(r, "keycloak-setup-failed", "", p.Realm, "keycloak", hostOf(p.BaseURL), "error", "keycloak answered but Vinaire can't use it: "+truncate(err.Error(), 250))
		respondError(w, http.StatusBadGateway, "Keycloak was set up, but Vinaire couldn't start using it: "+err.Error()+" — the URL Vinaire reaches Keycloak on must be the one the realm's issuer reports")
		return
	}
	saved := storedOIDC{
		KeycloakURL: strings.TrimRight(p.BaseURL, "/"), Realm: p.Realm, Issuer: res.IssuerURL, ClientID: res.ClientID,
		ClientSecret: res.ClientSecret.Reveal(), RedirectURL: redirect, AllowToken: b.AllowTokenLogin, IdentityMode: mode, KeyedBy: keyedByIssuerSubject, LegacyAdoptIssuer: adopt,
		SetUpBy: callerName(r), SetUpAt: time.Now().UTC(),
	}
	doc, _ := json.Marshal(saved) // #nosec G117 -- sealed by the store, see above
	if err := h.AuthDocs.SaveDoc(r.Context(), authDocName, doc); err != nil {
		h.Auth.DisableOIDC()           // never leave a setting on that wouldn't survive a restart
		h.cfgsync.oidc = oidcApplied{} // the reconcile loop re-applies what is really saved
		respondError(w, http.StatusInternalServerError, "couldn't save the settings: "+err.Error())
		return
	}
	h.markOIDCApplied(doc, &saved)
	h.keycloak.mu.Lock()
	h.keycloak.pendingErr = ""
	h.keycloak.mu.Unlock()
	h.auditLog(r, "keycloak-setup", "", p.Realm, "keycloak", hostOf(p.BaseURL), "client", res.ClientID,
		"firstUser", p.User != "", "allowTokenLogin", b.AllowTokenLogin, "steps", stepSummary(res.Steps))
	out := KeycloakSetupResult{Steps: res.Steps, Issuer: res.IssuerURL, RedirectURL: redirect, IdentityMode: mode}
	if mode == IdentityServiceAccount {
		out.UserNamespace = h.BrokerNamespace
	} else {
		// Only for a cluster that trusts the issuer itself — and Kubernetes accepts an https issuer only.
		out.APIServerFlags = []string{
			"--oidc-issuer-url=" + res.IssuerURL,
			"--oidc-client-id=" + res.ClientID,
			"--oidc-username-claim=preferred_username",
			"--oidc-username-prefix=oidc:",
		}
	}
	respondJSON(w, out)
}

// The two ways a person who signed in through Keycloak reaches the cluster (Roadmap Phase 80).
const (
	// IdentityServiceAccount: Vinaire verifies the sign-in and gives the person a ServiceAccount of their own
	// (internal/oidcbroker). Needs nothing from the API server, so it works with an http Keycloak.
	IdentityServiceAccount = "serviceaccount"
	// IdentityAPIServer: the ID token itself is the credential; the cluster's API server must be configured
	// to trust the issuer, and Kubernetes accepts only an https issuer.
	IdentityAPIServer = "apiserver"
)

// mode of a saved setting; settings saved before Phase 80 used the ID token.
func (s *storedOIDC) mode() string {
	if s.IdentityMode == IdentityServiceAccount {
		return IdentityServiceAccount
	}
	return IdentityAPIServer
}

// brokerAvailable says whether ServiceAccount sign-in can work here and, if not, why.
func (h *Handler) brokerAvailable() (bool, string) {
	switch {
	case h.BrokerClientset == nil:
		return false, "Vinaire needs to run inside the cluster to create accounts for the people who sign in"
	case h.BrokerNamespace == "":
		return false, "no namespace is set for the people's accounts (chart value keycloak.userNamespace, OIDC_USER_NAMESPACE)"
	}
	return true, ""
}

// brokerFor builds the broker for a mode: nil for the API-server mode.
func (h *Handler) brokerFor(mode, adoptLegacyIssuer string) authn.IdentityBroker {
	if mode != IdentityServiceAccount {
		return nil
	}
	if ok, _ := h.brokerAvailable(); !ok {
		return nil
	}
	return &oidcbroker.Broker{Clientset: h.BrokerClientset, Namespace: h.BrokerNamespace, TTL: h.BrokerTTL, Audit: h.AuditBackground, AdoptLegacyIssuer: adoptLegacyIssuer,
		GroupRules: h.GroupRulesSource(), RolePrefix: h.RolePrefix}
}

// chooseIdentityMode picks and checks the mode before anything is created in Keycloak. A Keycloak on plain
// http can only be used through ServiceAccounts: the API server would refuse the issuer, so every call would
// come back 401 while the wizard said all was well.
func (h *Handler) chooseIdentityMode(requested, keycloakURL string) (string, error) {
	u, _ := url.Parse(keycloakURL)
	plain := u != nil && u.Scheme != "https"
	mode := requested
	if mode == "" {
		mode = IdentityAPIServer
		if plain {
			mode = IdentityServiceAccount
		}
	}
	switch mode {
	case IdentityAPIServer:
		if plain {
			return "", errors.New("Kubernetes accepts only an https issuer, so the cluster's API server could never trust a Keycloak on http; choose signing in through ServiceAccounts (identityMode \"serviceaccount\") or give Keycloak an https address")
		}
	case IdentityServiceAccount:
		if ok, why := h.brokerAvailable(); !ok {
			return "", errors.New("signing in through ServiceAccounts isn't available here: " + why)
		}
	default:
		return "", errors.New(`identityMode must be "serviceaccount" or "apiserver"`)
	}
	return mode, nil
}

func hostOf(raw string) string {
	if u, err := url.Parse(raw); err == nil {
		return u.Host
	}
	return ""
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}

func stepSummary(steps []keycloak.Step) string {
	parts := make([]string, 0, len(steps))
	for _, s := range steps {
		parts = append(parts, s.What+": "+s.Status)
	}
	return strings.Join(parts, "; ")
}

// KeycloakTokenLogin handles PUT /api/v1/auth/keycloak/token-login {"allow": bool}.
func (h *Handler) KeycloakTokenLogin(w http.ResponseWriter, r *http.Request) {
	if !h.requireVinaireRight(w, r, "auth", "update") {
		return
	}
	if !h.authDocsAvailable(w) {
		return
	}
	var b struct {
		Allow bool `json:"allow"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&b); err != nil {
		respondError(w, http.StatusBadRequest, `request body must be {"allow": true|false}`)
		return
	}
	h.cfgsync.oidcMu.Lock()
	defer h.cfgsync.oidcMu.Unlock()
	s, err := h.loadStoredOIDC(r.Context())
	if err != nil || s == nil {
		respondError(w, http.StatusConflict, "Keycloak sign-in isn't set up")
		return
	}
	if err := h.Auth.SetTokenLogin(b.Allow); err != nil {
		respondError(w, http.StatusConflict, err.Error())
		return
	}
	// one version-checked read-modify-write of the document: only the flag changes, whatever else was saved meanwhile
	var doc []byte
	if err := clusters.UpdateDocument(r.Context(), h.AuthDocs, authDocName, func(plain []byte) ([]byte, bool, error) {
		var cur storedOIDC
		if err := json.Unmarshal(plain, &cur); err != nil || cur.Issuer == "" {
			return nil, false, errors.New("Keycloak sign-in isn't set up")
		}
		cur.AllowToken = b.Allow
		s = &cur
		out, err := json.Marshal(cur) // #nosec G117 -- the document is handed to the sealed store (it refuses an unencrypted one); it never reaches a response
		doc = out
		return out, err == nil, err
	}); err != nil {
		_ = h.Auth.SetTokenLogin(!b.Allow)
		respondError(w, http.StatusInternalServerError, "couldn't save the setting: "+err.Error())
		return
	}
	h.markOIDCApplied(doc, s)
	h.auditLog(r, "keycloak-token-login", "", s.Realm, "allow", b.Allow)
	respondJSON(w, map[string]bool{"tokenLogin": b.Allow})
}

// KeycloakDisable handles DELETE /api/v1/auth/keycloak. It only forgets Vinaire's
// side (the saved client and secret); Keycloak itself is not touched. Signing in
// with a token is open again.
func (h *Handler) KeycloakDisable(w http.ResponseWriter, r *http.Request) {
	if !h.requireVinaireRight(w, r, "auth", "delete") {
		return
	}
	if !h.authDocsAvailable(w) {
		return
	}
	h.cfgsync.oidcMu.Lock()
	defer h.cfgsync.oidcMu.Unlock()
	s, _ := h.loadStoredOIDC(r.Context())
	if err := h.AuthDocs.SaveDoc(r.Context(), authDocName, []byte("null")); err != nil {
		respondError(w, http.StatusInternalServerError, "couldn't save the setting: "+err.Error())
		return
	}
	h.Auth.DisableOIDC()
	h.markOIDCApplied([]byte("null"), nil)
	realm := ""
	if s != nil {
		realm = s.Realm
	}
	h.keycloak.mu.Lock()
	h.keycloak.pendingErr = ""
	h.keycloak.mu.Unlock()
	h.auditLog(r, "keycloak-disable", "", realm)
	respondJSON(w, map[string]string{"status": "ok"})
}

// clientOnPrivateNetwork reports whether the browser that sent the request is on a private network:
// the connection's peer and, when a proxy says who it forwarded for, every address it lists. A proxy
// that does not set X-Forwarded-For shows only itself, so the setting is meant for a deployment whose
// proxy does (Traefik and nginx do); it guards an administrator's mistake, not an attacker.
func clientOnPrivateNetwork(r *http.Request) bool {
	remote, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil || !netguard.IsPrivate(net.ParseIP(remote)) {
		return false
	}
	for _, v := range r.Header.Values("X-Forwarded-For") {
		for _, part := range strings.Split(v, ",") {
			if !netguard.IsPrivate(net.ParseIP(strings.TrimSpace(part))) {
				return false
			}
		}
	}
	return true
}

// requireSecureTransportOrPrivate is requireSecureTransport, except that when the operator allowed http on a
// private network (OIDC_ALLOW_HTTP_PRIVATE_NETWORK) the Keycloak administrator's password may also
// arrive over plain http from a client on a private network.
func (h *Handler) requireSecureTransportOrPrivate(w http.ResponseWriter, r *http.Request) bool {
	if h.OIDCAllowHTTPPrivate && clientOnPrivateNetwork(r) {
		return true
	}
	return h.requireSecureTransport(w, r)
}

// WhoAmI handles GET /api/v1/auth/me: how this session is known. KubernetesUser is the name the cluster sees
// when Vinaire knows it (a person signed in through Keycloak by ServiceAccount: system:serviceaccount:<ns>:<name>),
// which is what an administrator binds a role to. It carries no token.
func (h *Handler) WhoAmI(w http.ResponseWriter, r *http.Request) {
	sess, ok := authn.FromContext(r.Context())
	if !ok {
		respondError(w, http.StatusUnauthorized, "unauthenticated")
		return
	}
	respondJSON(w, map[string]string{"username": sess.Username, "kubernetesUser": sess.KubernetesUser, "mode": string(h.Auth.Mode), "version": h.Version})
}
