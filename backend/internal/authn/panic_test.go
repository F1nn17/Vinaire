package authn

import (
	"context"
	"testing"
	"time"
)

// A shared store's client that panics must not end the process (audit 13, W-2).
func TestAPanicCountingFailedLoginsIsNotFatal(t *testing.T) {
	start := time.Now()
	if d := within(func(context.Context) (time.Duration, error) { panic("x") }); d != 0 {
		t.Error(d)
	}
	if time.Since(start) >= failureCallWait {
		t.Error("the caller waited out the limit instead of getting the answer")
	}
}
