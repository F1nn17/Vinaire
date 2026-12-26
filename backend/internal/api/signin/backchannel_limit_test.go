package signin

import (
	"fmt"
	"testing"
	"time"
)

// Finding B of the audit of 2026-12-16: one shared bucket let anyone who could reach the route use up the allowance the identity
// provider needs. A source now has its own.
func TestAFloodFromOneAddressDoesNotStarveTheProvider(t *testing.T) {
	l := newSourceLimiter()
	now := time.Now()
	refused := 0
	for i := 0; i < 1000; i++ {
		if !l.allow("203.0.113.9", now) {
			refused++
		}
	}
	if refused < 900 {
		t.Fatalf("the flood was barely limited: %d refused of 1000", refused)
	}
	for i := 0; i < backchannelPerSourceBurst; i++ {
		if !l.allow("10.0.0.5", now) {
			t.Fatalf("the provider's own address was refused at call %d while another address flooded", i)
		}
	}
}

func TestTheWholeProcessStillHasACeiling(t *testing.T) {
	l := newSourceLimiter()
	now := time.Now()
	allowed := 0
	for i := 0; i < 5000; i++ {
		if l.allow(fmt.Sprintf("198.51.100.%d.%d", i/250, i%250), now) {
			allowed++
		}
	}
	if allowed > backchannelGlobalBurst+1 {
		t.Fatalf("%d calls from distinct addresses passed; the ceiling is %d", allowed, backchannelGlobalBurst)
	}
}

func TestTheSourceTableStaysBounded(t *testing.T) {
	l := newSourceLimiter()
	now := time.Now()
	for i := 0; i < backchannelMaxSources*3; i++ {
		l.allow(fmt.Sprintf("src-%d", i), now)
	}
	if n := len(l.sources); n > backchannelMaxSources {
		t.Fatalf("%d sources are tracked", n)
	}
}

func TestARefusedSourceDoesNotSpendTheSharedAllowance(t *testing.T) {
	l := newSourceLimiter()
	now := time.Now()
	for i := 0; i < 200; i++ {
		l.allow("203.0.113.9", now)
	}
	// 40 were let through of the 400 shared tokens; the other 160 were refused by their own bucket and cost the process nothing
	if got := l.global.TokensAt(now); got < float64(backchannelGlobalBurst-backchannelPerSourceBurst-2) {
		t.Fatalf("the shared allowance was spent by a refused source: %.0f left", got)
	}
}
