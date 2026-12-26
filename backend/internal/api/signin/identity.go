package signin

import (
	"errors"
	"net/url"

	"github.com/f1nn17/vinaire/backend/internal/authn"
	"github.com/f1nn17/vinaire/backend/internal/oidcbroker"
)

// How a person who signed in through Keycloak is known to the cluster (the two identity modes, Roadmap Phase 80).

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
	case h.cfg.BrokerClientset == nil:
		return false, "Vinaire needs to run inside the cluster to create accounts for the people who sign in"
	case h.cfg.BrokerNamespace == "":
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
	return &oidcbroker.Broker{Clientset: h.cfg.BrokerClientset, Namespace: h.cfg.BrokerNamespace, TTL: h.cfg.BrokerTTL, Audit: h.host.AuditBackground, AdoptLegacyIssuer: adoptLegacyIssuer,
		GroupRules: h.GroupRulesSource(), RolePrefix: h.cfg.RolePrefix}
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
