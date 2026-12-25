package stream

import (
	"context"
	"testing"
	"time"
)

// A guard that panics ends its stream: unwatched, the stream would outlive its session (audit 13, W-2).
func TestAPanicInTheSessionGuardEndsTheStream(t *testing.T) {
	defer setSessionCheckInterval(10 * time.Millisecond)()
	ctx, g := newGuardReason(context.Background(), func() string { panic("x") }, 0, 0)
	defer g.cancel()
	select {
	case <-ctx.Done():
		if g.Reason() != ReasonSessionEnded {
			t.Error(g.Reason())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the stream goes on without a guard")
	}
}
