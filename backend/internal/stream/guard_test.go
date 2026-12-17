package stream

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/f1nn17/vinaire/backend/internal/authn"
	"github.com/f1nn17/vinaire/backend/internal/clusters"
)

func shortChecks(t *testing.T) {
	t.Cleanup(setSessionCheckInterval(10 * time.Millisecond))
}

func waitDone(t *testing.T, ctx context.Context, what string) {
	t.Helper()
	select {
	case <-ctx.Done():
	case <-time.After(3 * time.Second):
		t.Fatalf("%s: the stream was not closed", what)
	}
}

// An open stream ends when its session does (sign-out, revoke, expiry) — not only when the client leaves.
func TestAStreamEndsWhenItsSessionDoes(t *testing.T) {
	shortChecks(t)
	var alive atomic.Bool
	alive.Store(true)
	ctx, g := newGuard(context.Background(), alive.Load, 0, 0)
	defer g.cancel()
	time.Sleep(50 * time.Millisecond)
	if ctx.Err() != nil {
		t.Fatal("closed while the session was alive")
	}
	alive.Store(false)
	waitDone(t, ctx, "session ended")
	if g.Reason() != ReasonSessionEnded {
		t.Fatalf("reason %q", g.Reason())
	}
}

func TestATerminalIsClosedAfterItsIdleTimeoutAndInputKeepsItOpen(t *testing.T) {
	shortChecks(t)
	ctx, g := newGuard(context.Background(), func() bool { return true }, 200*time.Millisecond, 0)
	defer g.cancel()
	for i := 0; i < 6; i++ { // 300 ms of typing: longer than the idle limit, so only the typing keeps it open
		time.Sleep(50 * time.Millisecond)
		g.Touch()
		if ctx.Err() != nil {
			t.Fatal("closed while the user was typing")
		}
	}
	waitDone(t, ctx, "idle")
	if g.Reason() != ReasonIdle {
		t.Fatalf("reason %q", g.Reason())
	}
}

func TestATerminalIsClosedAtItsMaximumLifetimeEvenIfBusy(t *testing.T) {
	shortChecks(t)
	ctx, g := newGuard(context.Background(), func() bool { return true }, time.Hour, 150*time.Millisecond)
	defer g.cancel()
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(10 * time.Millisecond):
				g.Touch()
			}
		}
	}()
	waitDone(t, ctx, "max lifetime")
	if g.Reason() != ReasonMaxLifetime {
		t.Fatalf("reason %q", g.Reason())
	}
}

func TestExecLimitsDefaultsAndEnv(t *testing.T) {
	t.Setenv("EXEC_IDLE_TIMEOUT", "")
	t.Setenv("EXEC_MAX_LIFETIME", "")
	if i, m := execLimits(); i != 15*time.Minute || m != 4*time.Hour {
		t.Fatalf("defaults %s %s", i, m)
	}
	t.Setenv("EXEC_IDLE_TIMEOUT", "2m")
	t.Setenv("EXEC_MAX_LIFETIME", "0")
	if i, m := execLimits(); i != 2*time.Minute || m != 0 {
		t.Fatalf("env %s %s", i, m)
	}
	t.Setenv("EXEC_IDLE_TIMEOUT", "soon")
	t.Setenv("EXEC_MAX_LIFETIME", "-5m")
	if i, m := execLimits(); i != 15*time.Minute || m != 4*time.Hour {
		t.Fatalf("invalid values must fall back to the defaults: %s %s", i, m)
	}
}

// A stream is bound to the registry entry it was opened on (Roadmap Phase 121, audits VNR-16 / VAI-07): it ends when the
// cluster is removed, when the name now belongs to a rebuilt entry (credentials replaced, or removed and re-added between
// two checks) and when the default cluster is another one - and only then.
func openedOn(t *testing.T, reg *clusters.Registry, name string) (context.Context, *guard) {
	t.Helper()
	opened, ok := reg.Resolve(name)
	if !ok {
		t.Fatal("no such cluster")
	}
	auth := &authn.Manager{Mode: authn.ModeDisabled}
	ctx, g := newGuardReason(context.Background(), streamCheck(auth, nil, reg, name, opened), 0, 0)
	t.Cleanup(g.cancel)
	return ctx, g
}

func stillOpen(t *testing.T, ctx context.Context) {
	t.Helper()
	time.Sleep(60 * time.Millisecond)
	if ctx.Err() != nil {
		t.Fatal("the stream was closed although nothing changed")
	}
}

func TestAStreamEndsWhenItsClusterIsRemoved(t *testing.T) {
	shortChecks(t)
	reg := clusters.NewRegistry()
	reg.AddDynamic(&clusters.Entry{Name: "edge"})
	ctx, g := openedOn(t, reg, "edge")
	stillOpen(t, ctx)
	reg.Remove("edge")
	waitDone(t, ctx, "cluster removed")
	if g.Reason() != ReasonClusterGone {
		t.Fatalf("reason %q", g.Reason())
	}
}

func TestAStreamEndsWhenItsClustersCredentialsAreReplaced(t *testing.T) {
	shortChecks(t)
	reg := clusters.NewRegistry()
	reg.AddDynamic(&clusters.Entry{Name: "edge"})
	reg.AddDynamic(&clusters.Entry{Name: "other"})
	ctx, g := openedOn(t, reg, "edge")
	healthy, hg := openedOn(t, reg, "other")
	stillOpen(t, ctx)
	// what ReconcileClusters does: the old entry goes, a new one with the same name comes - faster than a check interval
	reg.Remove("edge")
	reg.AddDynamic(&clusters.Entry{Name: "edge"})
	waitDone(t, ctx, "credentials replaced")
	// Remove and AddDynamic are two steps: a check that lands between them sees the cluster gone (found as a flake in the
	// race run of 2026-12-17). Either way the stream ends and names a reason; what must never happen is that it stays open.
	if r := g.Reason(); r != ReasonClusterSwap && r != ReasonClusterGone {
		t.Fatalf("reason %q", g.Reason())
	}
	if healthy.Err() != nil || hg.Reason() != "" {
		t.Fatal("a stream into another, untouched cluster was closed")
	}
}

func TestAStreamOnTheDefaultClusterFollowsTheActualDefault(t *testing.T) {
	shortChecks(t)
	reg := clusters.NewRegistry()
	reg.AddDynamic(&clusters.Entry{Name: "first"})
	reg.AddDynamic(&clusters.Entry{Name: "second"})
	ctx, g := openedOn(t, reg, "") // "" = whichever cluster is the default now
	stillOpen(t, ctx)
	reg.Remove("first") // "second" becomes the default: the stream's cluster is gone
	waitDone(t, ctx, "default removed")
	if g.Reason() != ReasonClusterSwap {
		t.Fatalf("reason %q", g.Reason())
	}
}
