package redisstore

import (
	"sync"
	"testing"
	"time"

	"github.com/f1nn17/vinaire/backend/internal/authn"
)

// Roadmap Phase 129 (VNR-18), against a real Redis (REDIS_TEST_ADDR): 2000 sessions, 50 goroutines logging in at once and renewing
// as they go. It must finish without a refusal; the time is logged so a regression shows (the audit's concern: every write read the
// whole hash, so the cost grew with the number of sessions).
func TestRealRedisTwoThousandSessionsLoginAndRenewUnderLoad(t *testing.T) {
	b := realBackend(t)
	b.maxSessions = 5000
	store := authn.NewSharedStore(b, sealer(t))
	const goroutines, each = 50, 40
	start := time.Now()
	var wg sync.WaitGroup
	var mu sync.Mutex
	var slowest time.Duration
	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < each; i++ {
				s := &authn.Session{ID: authn.NewSessionID(), K8sToken: "tok-tok-tok-tok", Username: "someone", ExpiresAt: time.Now().Add(time.Hour)}
				t0 := time.Now()
				if err := store.Create(s); err != nil {
					t.Errorf("login: %v", err)
					return
				}
				d := time.Since(t0)
				s.ExpiresAt = time.Now().Add(2 * time.Hour)
				if err := store.Update(s); err != nil {
					t.Errorf("renew: %v", err)
					return
				}
				mu.Lock()
				if d > slowest {
					slowest = d
				}
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	// counted by the administrator: the store itself never asks for HLEN
	keys, _ := adminClient(t).HLen(t.Context(), b.hash).Result()
	t.Logf("%d logins + renewals by %d goroutines: %v in all, slowest login %v, %d sessions stored", goroutines*each, goroutines, time.Since(start), slowest, keys)
	if keys != goroutines*each {
		t.Fatalf("stored %d, want %d", keys, goroutines*each)
	}
}
