package main

import (
	"context"
	"testing"
)

// A readiness check that panics means "not ready", not a dead process (audit 13, W-2).
func TestAPanickingReadinessCheckIsNotReady(t *testing.T) {
	if newReadiness(readyCheck{"broken", func(context.Context) error { panic("x") }}).evaluate(t.Context()) {
		t.Error("ready")
	}
}
