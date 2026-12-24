package api

import (
	"math"
	"testing"
	"time"
)

// A du that Vinaire stopped waiting for is still running in the pod: the same claim is not measured again for a
// while, and never twice at once (audit VNR-23).
func TestAClaimIsNotMeasuredAgainWhileItsDuMayStillRun(t *testing.T) {
	now := time.Unix(0, 0)
	g := newClaimGate(func() time.Time { return now })
	done, refused := g.take("c/ns/data")
	if refused != "" {
		t.Fatal(refused)
	}
	if _, refused := g.take("c/ns/data"); refused == "" {
		t.Fatal("twice at once")
	}
	done(false)
	done, refused = g.take("c/ns/data")
	if refused != "" {
		t.Fatal("a finished measurement must not hold the next one back")
	}
	done(true)
	now = now.Add(measureCooldown - time.Second)
	if _, refused := g.take("c/ns/data"); refused == "" {
		t.Fatal("measured again while du may still be running")
	}
	if _, refused := g.take("c/ns/other"); refused != "" {
		t.Fatal("another claim is not affected")
	}
	now = now.Add(2 * time.Second)
	if _, refused := g.take("c/ns/data"); refused != "" {
		t.Fatal("the hold must end")
	}
}

func TestUsedPercentDoesNotOverflow(t *testing.T) {
	for _, c := range []struct {
		used, total int64
		want        int
	}{{50, 100, 50}, {0, 100, 0}, {100, 0, 0}, {math.MaxInt64, math.MaxInt64, 100}, {math.MaxInt64, 1, math.MaxInt32}} {
		if got := usedPercent(c.used, c.total); got != c.want {
			t.Errorf("%d of %d: %d, want %d", c.used, c.total, got, c.want)
		}
	}
}
