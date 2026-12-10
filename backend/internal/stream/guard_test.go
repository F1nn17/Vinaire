package stream

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

func shortChecks(t *testing.T) {
	old := sessionCheckInterval
	sessionCheckInterval = 10 * time.Millisecond
	t.Cleanup(func() { sessionCheckInterval = old })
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
