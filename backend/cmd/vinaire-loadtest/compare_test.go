package main

import (
	"io"
	"testing"
)

func rep(p50, p95, rps float64, failed int) report {
	return report{Requests: 1000, P50: p50, P95: p95, RPS: rps, Non2xx: failed}
}

func TestCompareFailsOnlyOnARealRegression(t *testing.T) {
	base := []report{rep(100, 400, 200, 0), rep(110, 420, 190, 0), rep(105, 410, 195, 0)}
	for name, c := range map[string]struct {
		head []report
		want int
	}{
		"the same":                     {base, 0},
		"one noisy run out of three":   {[]report{rep(100, 400, 200, 0), rep(900, 4000, 20, 0), rep(105, 410, 195, 0)}, 0},
		"p95 30% worse":                {[]report{rep(105, 540, 195, 0)}, 1},
		"throughput 30% lower":         {[]report{rep(105, 410, 130, 0)}, 1},
		"requests start to fail":       {[]report{rep(105, 410, 195, 30)}, 1},
		"a few milliseconds are noise": {[]report{rep(130, 440, 195, 0)}, 0},
		"faster":                       {[]report{rep(10, 40, 900, 0)}, 0},
	} {
		if got := judge(base, c.head, 20, 50, io.Discard); got != c.want {
			t.Errorf("%s: exit %d, want %d", name, got, c.want)
		}
	}
}

func TestCompareRefusesEmptyInput(t *testing.T) {
	if got := runCompare([]string{"-base", "", "-head", ""}, io.Discard); got != 2 {
		t.Fatalf("exit %d: nothing to compare must not pass", got)
	}
}
