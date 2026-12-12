package main

import (
	"regexp"
	"testing"
)

// Roadmap Phase 118 (audit 2026-12-11, recommendation): with more than one replica the chart bounds the freshness of the applied settings by
// default ("auto"); with one replica nothing changes; an explicit value, including "0" (off), always wins.
func TestChartConfigMaxStalenessDefaultsToAutoWithSeveralReplicas(t *testing.T) {
	re := regexp.MustCompile(`(?m)- name: CONFIG_MAX_STALENESS\s+value: "([^"]*)"`)
	cases := []struct {
		name string
		vals map[string]any
		want string // "" = the variable is absent
	}{
		{"one replica, nothing set", nil, ""},
		{"two replicas, nothing set", map[string]any{"replicaCount": 2}, "auto"},
		{"three replicas, set to 3m", map[string]any{"replicaCount": 3, "configMaxStaleness": "3m"}, "3m"},
		{"two replicas, switched off", map[string]any{"replicaCount": 2, "configMaxStaleness": "0"}, ""},
		{"one replica, set", map[string]any{"configMaxStaleness": "2m"}, "2m"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out, err := renderChartWithAPIs(t, c.vals)
			if err != nil {
				t.Fatal(err)
			}
			m := re.FindStringSubmatch(out)
			switch {
			case c.want == "" && m != nil:
				t.Fatalf("CONFIG_MAX_STALENESS=%q is set, want it absent", m[1])
			case c.want != "" && (m == nil || m[1] != c.want):
				t.Fatalf("CONFIG_MAX_STALENESS = %v, want %q", m, c.want)
			}
		})
	}
}
