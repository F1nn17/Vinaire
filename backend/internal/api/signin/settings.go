package signin

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/f1nn17/vinaire/backend/internal/api/respond"
	"github.com/f1nn17/vinaire/backend/internal/authn"
	"github.com/f1nn17/vinaire/backend/internal/clusters"
)

// Keycloak sign-in as it is now: restoring it at start, its status, the token sign-in switch, forgetting it, and who is signed in.

// RestoreOIDC switches a saved Keycloak sign-in back on after a restart. If
// Keycloak can't be reached yet it keeps trying in the background (a cluster that
// is starting up usually has Vinaire before Keycloak), while signing in with a
// token keeps working in the meantime.
func (h *Handler) RestoreOIDC(ctx context.Context) {
	if h.cfg.Auth.Mode != authn.ModeToken {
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
			if serr := h.cfg.Docs.SaveDoc(ctx, authDocName, doc); serr != nil {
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
	if on, _ := h.cfg.Auth.SignInMethods(); on {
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
	if !h.host.RequireRight(w, r, "auth", "get") {
		return
	}
	st := KeycloakStatus{Available: true, AllowHTTPPrivate: h.cfg.AllowHTTPPrivate}
	st.BrokerAvailable, st.BrokerReason = h.brokerAvailable()
	st.UserNamespace = h.cfg.BrokerNamespace
	st.RolePrefix = h.cfg.RolePrefix
	oidcOn, tokenOn := h.cfg.Auth.SignInMethods()
	st.Active, st.TokenLogin = oidcOn, tokenOn
	switch {
	case h.cfg.Auth.Mode == authn.ModeDisabled:
		st.Available, st.Reason = false, "sign-in is turned off for this deployment (AUTH_MODE=disabled)"
	case h.cfg.Auth.Mode == authn.ModeOIDC:
		st.Available, st.OperatorManaged = false, true
		st.Reason = "this deployment already signs in through OIDC, configured by its operator (AUTH_MODE=oidc)"
	case h.cfg.Docs == nil:
		st.Available, st.Reason = false, "there is nowhere to keep the encrypted settings — run Vinaire in a cluster or set VINAIRE_DATA_DIR"
	}
	if s, err := h.loadStoredOIDC(r.Context()); err == nil && s != nil {
		st.Configured, st.Issuer, st.Realm, st.ClientID, st.RedirectURL, st.SetUpBy =
			true, s.Issuer, s.Realm, s.ClientID, s.RedirectURL, s.SetUpBy
		st.IdentityMode = s.mode()
	}
	h.cfg.State.mu.Lock()
	st.PendingErr = h.cfg.State.pendingErr
	h.cfg.State.mu.Unlock()
	respond.JSON(w, st)
}

// KeycloakTokenLogin handles PUT /api/v1/auth/keycloak/token-login {"allow": bool}.
func (h *Handler) KeycloakTokenLogin(w http.ResponseWriter, r *http.Request) {
	if !h.host.RequireRight(w, r, "auth", "update") {
		return
	}
	if !h.authDocsAvailable(w) {
		return
	}
	var b struct {
		Allow bool `json:"allow"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&b); err != nil {
		respond.Error(w, http.StatusBadRequest, `request body must be {"allow": true|false}`)
		return
	}
	h.cfg.State.oidcMu.Lock()
	defer h.cfg.State.oidcMu.Unlock()
	s, err := h.loadStoredOIDC(r.Context())
	if err != nil || s == nil {
		respond.Error(w, http.StatusConflict, "Keycloak sign-in isn't set up")
		return
	}
	if err := h.cfg.Auth.SetTokenLogin(b.Allow); err != nil {
		respond.Error(w, http.StatusConflict, err.Error())
		return
	}
	// one version-checked read-modify-write of the document: only the flag changes, whatever else was saved meanwhile
	var doc []byte
	if err := clusters.UpdateDocument(r.Context(), h.cfg.Docs, authDocName, func(plain []byte) ([]byte, bool, error) {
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
		_ = h.cfg.Auth.SetTokenLogin(!b.Allow)
		respond.Error(w, http.StatusInternalServerError, "couldn't save the setting: "+err.Error())
		return
	}
	h.markOIDCApplied(doc, s)
	h.host.Audit(r, "keycloak-token-login", "", s.Realm, "allow", b.Allow)
	respond.JSON(w, map[string]bool{"tokenLogin": b.Allow})
}

// KeycloakDisable handles DELETE /api/v1/auth/keycloak. It only forgets Vinaire's
// side (the saved client and secret); Keycloak itself is not touched. Signing in
// with a token is open again.
func (h *Handler) KeycloakDisable(w http.ResponseWriter, r *http.Request) {
	if !h.host.RequireRight(w, r, "auth", "delete") {
		return
	}
	if !h.authDocsAvailable(w) {
		return
	}
	h.cfg.State.oidcMu.Lock()
	defer h.cfg.State.oidcMu.Unlock()
	s, _ := h.loadStoredOIDC(r.Context())
	if err := h.cfg.Docs.SaveDoc(r.Context(), authDocName, []byte("null")); err != nil {
		respond.Error(w, http.StatusInternalServerError, "couldn't save the setting: "+err.Error())
		return
	}
	h.cfg.Auth.DisableOIDC()
	h.markOIDCApplied([]byte("null"), nil)
	realm := ""
	if s != nil {
		realm = s.Realm
	}
	h.cfg.State.mu.Lock()
	h.cfg.State.pendingErr = ""
	h.cfg.State.mu.Unlock()
	h.host.Audit(r, "keycloak-disable", "", realm)
	respond.JSON(w, map[string]string{"status": "ok"})
}

// WhoAmI handles GET /api/v1/auth/me: how this session is known. KubernetesUser is the name the cluster sees
// when Vinaire knows it (a person signed in through Keycloak by ServiceAccount: system:serviceaccount:<ns>:<name>),
// which is what an administrator binds a role to. It carries no token.
func (h *Handler) WhoAmI(w http.ResponseWriter, r *http.Request) {
	sess, ok := authn.FromContext(r.Context())
	if !ok {
		respond.Error(w, http.StatusUnauthorized, "unauthenticated")
		return
	}
	respond.JSON(w, map[string]string{"username": sess.Username, "kubernetesUser": sess.KubernetesUser, "mode": string(h.cfg.Auth.Mode), "version": h.cfg.Version})
}
