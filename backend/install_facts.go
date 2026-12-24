package main

import (
	"os"
	"strings"

	"github.com/f1nn17/vinaire/backend/internal/config"
	"github.com/f1nn17/vinaire/backend/internal/securitychecks"
	"github.com/f1nn17/vinaire/backend/internal/trustedproxy"
)

// devOptOuts are the switches that turn a safety check off for local development; none is meant for a real
// deployment (AGENTS.md names each). The "This installation" security checks warn when one is on.
var devOptOuts = []string{
	"PROVISION_ALLOW_INSECURE",
	"OIDC_ALLOW_INSECURE",
	"GITOPS_ALLOW_INSECURE_GIT",
	"VAULT_ALLOW_INSECURE",
	"AUTH_ALLOW_INSECURE_TOKEN_LOGIN", // a pasted token over plain http (home network without TLS)
	"AUTH_BREAK_GLASS_TOKEN_LOGIN",    // a pasted token even where an administrator turned that off (emergency way in)
}

// installationFacts is what Vinaire says about its own installation (Roadmap Phase 86). The Helm chart sets
// INSTALL_AUDIT_PERSISTENT and INSTALL_NETWORK_POLICY ("true"/"false") — pure information for the checks, not
// settings: without them the two facts they carry are "not known".
func installationFacts(cfg config.Config, proxies trustedproxy.Set) *securitychecks.Installation {
	inst := &securitychecks.Installation{
		AuthMode:            cfg.AuthMode,
		CookieSecure:        cfg.CookieSecure,
		SessionStore:        cfg.SessionStore,
		StaleLimitSeconds:   int(cfg.SessionStaleLimit.Seconds()),
		HTTPKeycloakAllowed: os.Getenv("OIDC_ALLOW_HTTP_PRIVATE_NETWORK") == "true",
		BroadTrustedProxies: proxies.Broad(),
		ForwardedForIgnored: cfg.TrustForwardedFor && proxies.Empty(),
		NodeTerminal:        os.Getenv("NODE_TERMINAL_ENABLED") == "true",
		NodeTerminalCIDRs:   strings.TrimSpace(os.Getenv("NODE_TERMINAL_ALLOWED_CIDRS")),
	}
	if d, err := parseConfigMaxStaleness(os.Getenv("CONFIG_MAX_STALENESS"), configSyncInterval()); err == nil {
		inst.ConfigMaxStalenessSeconds = int(d.Seconds())
	}
	for _, name := range devOptOuts {
		if os.Getenv(name) == "true" {
			inst.DevOptOuts = append(inst.DevOptOuts, name+"=true")
		}
	}
	if v := os.Getenv("INSTALL_AUDIT_PERSISTENT"); v != "" {
		inst.Chart = true
		inst.AuditOnVolume = v == "true"
		inst.NetworkPolicy = os.Getenv("INSTALL_NETWORK_POLICY") == "true"
		inst.NetworkPolicyOpen = inst.NetworkPolicy && os.Getenv("INSTALL_NETWORK_POLICY_OPEN") == "true"
		inst.GroupRolesNoPolicy = os.Getenv("INSTALL_GROUP_ROLES_POLICY") == "missing"
	}
	return inst
}
