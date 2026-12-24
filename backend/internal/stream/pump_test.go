package stream

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/f1nn17/vinaire/backend/internal/rows"
)

// pumped runs pump for sub and returns what it writes; the returned stop waits for it to end.
func pumped(sub *subscriber, minInterval time.Duration, allow func(context.Context, Event) bool) (<-chan Event, func()) {
	ctx, cancel := context.WithCancel(context.Background())
	written := make(chan Event, 2*eventBufferSize)
	done := make(chan struct{})
	go func() {
		defer close(done)
		pump(ctx, sub, nil, minInterval, allow, func(e Event) error { written <- e; return nil })
	}()
	return written, func() { cancel(); <-done }
}

// until reads until match says yes and returns how many "resync" messages went by.
func until(t *testing.T, written <-chan Event, match func(Event) bool) (resyncs int) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case e := <-written:
			if e.Type == "resync" {
				resyncs++
			}
			if match(e) {
				return resyncs
			}
		case <-deadline:
			t.Fatal("the expected message never came")
		}
	}
}

func isResync(e Event) bool { return e.Type == "resync" }
func isPod(name string) func(Event) bool {
	return func(e Event) bool { row, ok := e.Row.(rows.WorkloadRow); return ok && row.Name == name }
}

// Roadmap Phase 144: an event that cannot be delivered must not just disappear; the page would show the old state
// for as long as it stayed open. The connection is told to reload, once, and what follows is delivered again.
func TestASlowClientIsToldToReloadInsteadOfSilentlyMissingEvents(t *testing.T) {
	hub := NewHub()
	sub := hub.subscribe()
	defer hub.unsubscribe(sub)
	before := Stats()
	for i := 0; i < eventBufferSize+10; i++ { // nobody is reading yet: ten do not fit
		hub.Broadcast(podEvent("team-a", "p"))
	}

	written, stop := pumped(sub, time.Hour, nil)
	until(t, written, isResync)
	hub.Broadcast(podEvent("team-a", "after"))
	if n := until(t, written, isPod("after")); n != 0 {
		t.Errorf("%d more resyncs for a loss that was already covered", n)
	}
	stop()
	after := Stats()
	if d := after.Dropped - before.Dropped; d != 10 {
		t.Errorf("dropped %d, want 10", d)
	}
	if r := after.Resyncs - before.Resyncs; r != 1 {
		t.Errorf("resyncs %d, want 1", r)
	}
}

// A second loss is not forgotten, but waits for the interval: a reload is a list of everything.
func TestReloadsOfOneConnectionAreSpacedApart(t *testing.T) {
	const interval = 200 * time.Millisecond
	sub := NewHub().subscribe()
	written, stop := pumped(sub, interval, nil)
	defer stop()
	sub.markLost()
	until(t, written, isResync)
	first := time.Now()
	sub.markLost()
	until(t, written, isResync)
	if gap := time.Since(first); gap < interval-50*time.Millisecond {
		t.Errorf("the second reload came after %s, want at least %s", gap, interval)
	}
}

// An event held back because the access question went unanswered is lost too; a plain "no" is not a loss.
func TestAnUnansweredAccessCheckAsksForAReloadAndARefusalDoesNot(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		lost bool
	}{"the cluster did not answer": {errors.New("timeout"), true}, "the cluster said no": {nil, false}} {
		t.Run(name, func(t *testing.T) {
			a := newEventAuthorizer(func(context.Context, string, string, string) (bool, error) { return false, tc.err })
			asked := false
			a.unanswered = func() { asked = true }
			if a.allow(context.Background(), podEvent("team-a", "p")) {
				t.Fatal("the event was allowed")
			}
			if asked != tc.lost {
				t.Errorf("unanswered called: %v, want %v", asked, tc.lost)
			}
		})
	}
}
