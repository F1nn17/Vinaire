package signin

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/f1nn17/vinaire/backend/internal/api/respond"
	"github.com/f1nn17/vinaire/backend/internal/keycloak"
	"github.com/f1nn17/vinaire/backend/internal/netguard"
)

// The setup wizard: a realm, a client and a first user in a Keycloak (Roadmap Phase 47).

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

// KeycloakSetup handles POST /api/v1/auth/keycloak/setup.
func (h *Handler) KeycloakSetup(w http.ResponseWriter, r *http.Request) {
	if !h.host.RequireRight(w, r, "auth", "create") {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if !h.authDocsAvailable(w) || !h.requireSecureTransportOrPrivate(w, r) {
		return
	}
	if !h.cfg.Docs.Encrypted() {
		respond.Error(w, http.StatusConflict, "the settings store isn't encrypted, and this would put a client secret in it — set CLUSTER_STORE_KEY (or give Vinaire access to its key Secret) first")
		return
	}
	var b keycloakSetupBody
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&b); err != nil {
		respond.Error(w, http.StatusBadRequest, "invalid request body: "+err.Error())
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
		respond.Error(w, http.StatusBadRequest, err.Error())
		return
	}
	// A Keycloak URL comes from the request, so it is held to the same rules as any
	// other server-side fetch: https, no loopback/link-local — unless the operator
	// opted into local development.
	if u, _ := url.Parse(p.BaseURL); u != nil && u.Scheme != "https" && !h.cfg.AllowInsecure {
		if !h.cfg.AllowHTTPPrivate {
			respond.Error(w, http.StatusBadRequest, "the Keycloak URL must be https — for a home server on a private network the operator can allow http (OIDC_ALLOW_HTTP_PRIVATE_NETWORK=true, chart value auth.allowHttpPrivateNetwork)")
			return
		}
		// an address typed as a literal is checked here for a clear message; a name is checked on the
		// address the connection actually goes to
		if ip := net.ParseIP(u.Hostname()); ip != nil && !netguard.IsPrivate(ip) {
			respond.Error(w, http.StatusBadRequest, "plain http is only allowed to an address on a private network (10.x, 172.16-31.x, 192.168.x, 100.64-127.x); use https for this Keycloak")
			return
		}
	}

	mode, err := h.chooseIdentityMode(b.IdentityMode, p.BaseURL)
	if err != nil {
		respond.Error(w, http.StatusBadRequest, err.Error())
		return
	}

	hc := h.oidcHTTPClient()
	ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
	defer cancel()
	res, err := keycloak.Setup(ctx, hc, p)
	if err != nil {
		h.host.Audit(r, "keycloak-setup-failed", "", p.Realm, "keycloak", hostOf(p.BaseURL), "error", truncate(err.Error(), 300))
		switch {
		case errors.Is(err, keycloak.ErrInvalid):
			respond.Error(w, http.StatusBadRequest, err.Error())
		case errors.Is(err, keycloak.ErrAuth):
			respond.Error(w, http.StatusUnauthorized, err.Error())
		default:
			respond.Error(w, http.StatusBadGateway, err.Error())
		}
		return
	}

	// switch it on — discovery proves the realm and the secret work before anything is saved
	// (the reconcile loop must not apply the old saved settings between this switch and the save)
	h.cfg.State.oidcMu.Lock()
	defer h.cfg.State.oidcMu.Unlock()
	previousBroker := h.cfg.Auth.IdentityBroker()
	// Reconfiguring keeps the pinned issuer of the accounts made before the issuer counted.
	adopt := ""
	if prev, _ := h.loadStoredOIDC(r.Context()); prev != nil {
		adopt = prev.LegacyAdoptIssuer
		if adopt == "" && prev.KeyedBy == "" {
			adopt = prev.Issuer
		}
	}
	h.cfg.Auth.SetIdentityBroker(h.brokerFor(mode, adopt))
	if err := h.cfg.Auth.ConfigureOIDC(ctx, hc, res.IssuerURL, res.ClientID, res.ClientSecret.Reveal(), redirect, b.AllowTokenLogin); err != nil {
		h.cfg.Auth.SetIdentityBroker(previousBroker)
		h.host.Audit(r, "keycloak-setup-failed", "", p.Realm, "keycloak", hostOf(p.BaseURL), "error", "keycloak answered but Vinaire can't use it: "+truncate(err.Error(), 250))
		respond.Error(w, http.StatusBadGateway, "Keycloak was set up, but Vinaire couldn't start using it: "+err.Error()+" — the URL Vinaire reaches Keycloak on must be the one the realm's issuer reports")
		return
	}
	saved := storedOIDC{
		KeycloakURL: strings.TrimRight(p.BaseURL, "/"), Realm: p.Realm, Issuer: res.IssuerURL, ClientID: res.ClientID,
		ClientSecret: res.ClientSecret.Reveal(), RedirectURL: redirect, AllowToken: b.AllowTokenLogin, IdentityMode: mode, KeyedBy: keyedByIssuerSubject, LegacyAdoptIssuer: adopt,
		SetUpBy: h.host.CallerName(r), SetUpAt: time.Now().UTC(),
	}
	doc, _ := json.Marshal(saved) // #nosec G117 -- sealed by the store, see above
	if err := h.cfg.Docs.SaveDoc(r.Context(), authDocName, doc); err != nil {
		h.cfg.Auth.DisableOIDC()            // never leave a setting on that wouldn't survive a restart
		h.cfg.State.applied = oidcApplied{} // the reconcile loop re-applies what is really saved
		respond.Error(w, http.StatusInternalServerError, "couldn't save the settings: "+err.Error())
		return
	}
	h.markOIDCApplied(doc, &saved)
	h.cfg.State.mu.Lock()
	h.cfg.State.pendingErr = ""
	h.cfg.State.mu.Unlock()
	h.host.Audit(r, "keycloak-setup", "", p.Realm, "keycloak", hostOf(p.BaseURL), "client", res.ClientID,
		"firstUser", p.User != "", "allowTokenLogin", b.AllowTokenLogin, "steps", stepSummary(res.Steps))
	out := KeycloakSetupResult{Steps: res.Steps, Issuer: res.IssuerURL, RedirectURL: redirect, IdentityMode: mode}
	if mode == IdentityServiceAccount {
		out.UserNamespace = h.cfg.BrokerNamespace
	} else {
		// Only for a cluster that trusts the issuer itself — and Kubernetes accepts an https issuer only.
		out.APIServerFlags = []string{
			"--oidc-issuer-url=" + res.IssuerURL,
			"--oidc-client-id=" + res.ClientID,
			"--oidc-username-claim=preferred_username",
			"--oidc-username-prefix=oidc:",
		}
	}
	respond.JSON(w, out)
}
