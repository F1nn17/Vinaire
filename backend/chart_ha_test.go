package main

import (
	"os"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

func haValues(t *testing.T) map[string]any {
	t.Helper()
	raw, err := os.ReadFile("../charts/vinaire/examples/values-ha.yaml")
	if err != nil {
		t.Fatal(err)
	}
	vals := map[string]any{}
	if err := yaml.Unmarshal(raw, &vals); err != nil {
		t.Fatal(err)
	}
	return vals
}

// Roadmap Phase 141: the HA profile keeps what makes it one.
func TestTheHAProfileRendersWhatItPromises(t *testing.T) {
	out, err := renderChartWithAPIs(t, haValues(t), "monitoring.coreos.com/v1")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"replicas: 3", "kind: PodDisruptionBudget", "kind: NetworkPolicy", "kind: PrometheusRule", "kind: ServiceMonitor",
		"podAntiAffinity", "topologyKey: kubernetes.io/hostname", "name: REDIS_SENTINEL_ADDRS", "name: REDIS_SENTINEL_MASTER",
		`value: "redis"`, "{port: 26379, protocol: TCP}", "{port: 6379, protocol: TCP}", "name: LEADER_ELECTION", "name: CONFIG_MAX_STALENESS",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("values-ha.yaml does not render %q", want)
		}
	}
	for _, bad := range []string{"name: REDIS_ADDR", "REDIS_ALLOW_INSECURE"} {
		if strings.Contains(out, bad) {
			t.Errorf("values-ha.yaml renders %q", bad)
		}
	}
}

func TestChartRefusesBothRedisAddressAndSentinels(t *testing.T) {
	sessions := func(redis map[string]any) map[string]any {
		return map[string]any{"replicaCount": 2, "sessions": map[string]any{"store": "redis", "redis": redis}}
	}
	for name, redis := range map[string]map[string]any{
		"both":      {"addr": "r:6379", "sentinel": map[string]any{"addrs": []any{"s:26379"}, "master": "m"}},
		"no master": {"sentinel": map[string]any{"addrs": []any{"s:26379"}}},
		"neither":   {},
		"a URL":     {"sentinel": map[string]any{"addrs": []any{"redis://s:26379"}, "master": "m"}},
	} {
		if _, err := renderChartWithAPIs(t, sessions(redis)); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}
