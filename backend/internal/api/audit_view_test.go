package api

import (
	"os"
	"testing"
	"time"
)

func TestParseAuditTime(t *testing.T) {
	now := time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)
	good := map[string]time.Time{
		"":                     {},
		"90m":                  now.Add(-90 * time.Minute),
		"24h":                  now.Add(-24 * time.Hour),
		"7d":                   now.Add(-7 * 24 * time.Hour),
		"2026-10-01T00:00:00Z": time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC),
	}
	for in, want := range good {
		got, ok := parseAuditTime(in, now)
		if !ok || !got.Equal(want) {
			t.Errorf("%q = %v %v, want %v", in, got, ok, want)
		}
	}
	for _, bad := range []string{"yesterday", "-5h", "7dd", "99999d", "1 hour"} {
		if _, ok := parseAuditTime(bad, now); ok {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestAuditScopeNamesTheReplicaAndFlagsSeveral(t *testing.T) {
	t.Setenv("INSTALL_REPLICAS", "3")
	sc := auditScope()
	if sc["partial"] != true || sc["replicas"] != 3 {
		t.Fatalf("three replicas: %v", sc)
	}
	if host, _ := os.Hostname(); sc["replica"] != host {
		t.Fatalf("replica id %v, want %q", sc["replica"], host)
	}
	for _, v := range []string{"", "1", "0", "x"} {
		t.Setenv("INSTALL_REPLICAS", v)
		if sc := auditScope(); sc["partial"] != false || sc["replicas"] != 1 {
			t.Fatalf("INSTALL_REPLICAS=%q: %v", v, sc)
		}
	}
	if m := withAuditScope(map[string]any{"available": false}); m["replica"] == nil {
		t.Fatal("the unavailable answer carries no replica")
	}
}
