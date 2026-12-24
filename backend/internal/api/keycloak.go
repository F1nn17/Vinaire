package api

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/f1nn17/vinaire/backend/internal/authn"
	"github.com/f1nn17/vinaire/backend/internal/keycloak"
	"github.com/f1nn17/vinaire/backend/internal/netguard"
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
