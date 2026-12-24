package redisstore

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"
)

// Against a real Redis (REDIS_TEST_ADDR=host:port, no TLS, no password), because the optimistic transactions are the
// part a fake server can get wrong. Skipped when it is unset; the CI Go job starts one.
func realBackend(t *testing.T) *Backend {
	t.Helper()
	addr := os.Getenv("REDIS_TEST_ADDR")
	if addr == "" {
		t.Skip("REDIS_TEST_ADDR is not set")
	}
	b, err := Connect(context.Background(), Options{Addr: addr, AllowInsecure: true, KeyPrefix: fmt.Sprintf("test-%d", time.Now().UnixNano()), MaxSessions: 100})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		b.c.Del(context.Background(), b.hash, b.bytesKey(), b.countKey(), b.verKey())
		_ = b.Close()
	})
	return b
}

func TestRealRedisCapHoldsUnderRace(t *testing.T) {
	b := realBackend(t)
	ctx := context.Background()
	full := errors.New("full")
	var wg sync.WaitGroup
	var mu sync.Mutex
	won := 0
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			err := b.PutGuarded(ctx, fmt.Sprintf("s-%d", i), func(cur map[string][]byte) ([]byte, error) {
				if len(cur) >= 7 {
					return nil, full
				}
				return []byte("v"), nil
			})
			if err == nil {
				mu.Lock()
				won++
				mu.Unlock()
			}
		}(i)
	}
	wg.Wait()
	snap, err := b.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap) != 7 || won != 7 {
		t.Fatalf("a cap of 7 gave won=%d stored=%d", won, len(snap))
	}
}

func TestRealRedisLeaseAndReplace(t *testing.T) {
	b := realBackend(t)
	ctx := context.Background()
	var wg sync.WaitGroup
	var mu sync.Mutex
	holders := 0
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if ok, err := b.Claim(ctx, "l-x", fmt.Sprintf("h%d", i), time.Minute); err == nil && ok {
				mu.Lock()
				holders++
				mu.Unlock()
			}
		}(i)
	}
	wg.Wait()
	if holders != 1 {
		t.Fatalf("%d replicas hold one lease", holders)
	}
	_ = b.Put(ctx, "s-a", []byte("1"))
	_ = b.Remove(ctx, "s-a")
	if ok, _ := b.PutIfPresent(ctx, "s-a", []byte("2")); ok {
		t.Fatal("a removed session came back")
	}
}

// The failed-login script on a real Redis (miniredis only imitates Lua).
func TestRealRedisCountsFailedLogins(t *testing.T) {
	b := realBackend(t)
	ctx := context.Background()
	name := "count-test"
	_ = b.ForgetFailures(ctx, name)
	_ = b.c.Del(ctx, b.blockKey(name)).Err()
	var d time.Duration
	for i := 0; i < 5; i++ {
		var err error
		if d, err = b.CountFailure(ctx, name, 5, time.Minute, 2*time.Second, time.Minute); err != nil {
			t.Fatal(err)
		}
		if i < 4 && d != 0 {
			t.Fatalf("blocked after %d failures", i+1)
		}
	}
	if d != 2*time.Second {
		t.Fatalf("block %v", d)
	}
	left, err := b.CountFailure(ctx, name, 5, time.Minute, 2*time.Second, time.Minute)
	if err != nil || left <= 0 || left > 2*time.Second {
		t.Fatalf("while blocked: %v %v", left, err)
	}
	_ = b.c.Del(ctx, b.blockKey(name), b.blocksKey(name)).Err()
}
