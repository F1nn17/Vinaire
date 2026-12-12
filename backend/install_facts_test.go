package main

import (
	"strings"
	"testing"
	"time"

	"github.com/f1nn17/vinaire/backend/internal/config"
	"github.com/f1nn17/vinaire/backend/internal/trustedproxy"
)

func TestInstallationFactsReadTheSettingsAndTheChartsHints(t *testing.T) {
	cfg := config.Config{AuthMode: "oidc", CookieSecure: false, SessionStore: "memory"}
	t.Setenv("OIDC_ALLOW_HTTP_PRIVATE_NETWORK", "true")
	t.Setenv("VAULT_ALLOW_INSECURE", "true")
	t.Setenv("AUTH_ALLOW_INSECURE_TOKEN_LOGIN", "true")
	t.Setenv("INSTALL_AUDIT_PERSISTENT", "false")
	t.Setenv("INSTALL_NETWORK_POLICY", "true")
	i := installationFacts(cfg, trustedproxy.Set{})
	if i.AuthMode != "oidc" || i.CookieSecure || i.SessionStore != "memory" || !i.HTTPKeycloakAllowed {
		t.Fatalf("%+v", i)
	}
	if !i.Chart || i.AuditOnVolume || !i.NetworkPolicy {
		t.Fatalf("chart hints: %+v", i)
	}
	if strings.Join(i.DevOptOuts, ",") != "VAULT_ALLOW_INSECURE=true,AUTH_ALLOW_INSECURE_TOKEN_LOGIN=true" {
		t.Fatalf("%v", i.DevOptOuts)
	}
}

func TestWithoutTheChartsHintsTheChartFactsAreNotKnown(t *testing.T) {
	t.Setenv("INSTALL_AUDIT_PERSISTENT", "")
	t.Setenv("INSTALL_NETWORK_POLICY", "true") // meaningless alone
	if i := installationFacts(config.Config{}, trustedproxy.Set{}); i.Chart || i.NetworkPolicy {
		t.Fatalf("%+v", i)
	}
}

func TestWideTrustedProxyRangesAreReportedButAProxysOwnAddressIsNot(t *testing.T) {
	set, _, err := trustedproxy.Parse("10.0.0.0/8, 192.168.88.10/32")
	if err != nil {
		t.Fatal(err)
	}
	i := installationFacts(config.Config{}, set)
	if strings.Join(i.BroadTrustedProxies, ",") != "10.0.0.0/8" {
		t.Fatalf("%v", i.BroadTrustedProxies)
	}
}

func TestAnOpenNetworkPolicyIsAFactOnlyWhenThePolicyIsOn(t *testing.T) {
	t.Setenv("INSTALL_AUDIT_PERSISTENT", "true")
	t.Setenv("INSTALL_NETWORK_POLICY", "true")
	t.Setenv("INSTALL_NETWORK_POLICY_OPEN", "true")
	if i := installationFacts(config.Config{}, trustedproxy.Set{}); !i.NetworkPolicyOpen {
		t.Fatalf("%+v", i)
	}
	t.Setenv("INSTALL_NETWORK_POLICY", "false")
	if i := installationFacts(config.Config{}, trustedproxy.Set{}); i.NetworkPolicyOpen {
		t.Fatalf("an open flag without a policy: %+v", i)
	}
}

func TestBreakGlassTokenLoginAndTheStalenessLimitAreReportedAsFacts(t *testing.T) {
	t.Setenv("AUTH_BREAK_GLASS_TOKEN_LOGIN", "true")
	t.Setenv("CONFIG_MAX_STALENESS", "2m")
	i := installationFacts(config.Config{AuthMode: "token"}, trustedproxy.Set{})
	if strings.Join(i.DevOptOuts, ",") != "AUTH_BREAK_GLASS_TOKEN_LOGIN=true" || i.ConfigMaxStalenessSeconds != 120 {
		t.Fatalf("%+v", i)
	}
	t.Setenv("AUTH_BREAK_GLASS_TOKEN_LOGIN", "")
	t.Setenv("CONFIG_MAX_STALENESS", "")
	if i := installationFacts(config.Config{AuthMode: "token"}, trustedproxy.Set{}); len(i.DevOptOuts) != 0 || i.ConfigMaxStalenessSeconds != 0 {
		t.Fatalf("%+v", i)
	}
}

func TestConfigMaxStalenessIsValidatedStrictly(t *testing.T) {
	five := 5 * time.Second
	for raw, want := range map[string]time.Duration{"": 0, "0": 0, "2m": 2 * time.Minute, "15s": 15 * time.Second, "1h": time.Hour} {
		if d, err := parseConfigMaxStaleness(raw, five); err != nil || d != want {
			t.Errorf("%q: %v %v", raw, d, err)
		}
	}
	// "auto": two minutes, or four sync intervals when that is longer, never over an hour
	for sync, want := range map[time.Duration]time.Duration{5 * time.Second: 2 * time.Minute, time.Minute: 4 * time.Minute, 5 * time.Minute: 20 * time.Minute, 30 * time.Minute: time.Hour} {
		if d, err := parseConfigMaxStaleness("auto", sync); err != nil || d != want {
			t.Errorf("auto with sync %s: %v %v, want %s", sync, d, err, want)
		}
	}
	for _, raw := range []string{"14s", "61m", "soon", "-1m"} {
		if _, err := parseConfigMaxStaleness(raw, five); err == nil {
			t.Errorf("%q must be refused", raw)
		}
	}
}
