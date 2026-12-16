package redisstore

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"

	"github.com/f1nn17/vinaire/backend/internal/authn"
)

// Roadmap Phase 129 (audit VNR-18): a login or a renewal no longer reads the whole hash. These tests pin what the counters
// promise: they match the hash after any mix of writes, a limit is never exceeded, and a drifted counter is put right.

func truth(t *testing.T, mr *miniredis.Miniredis) (bytes, sessions int) {
	t.Helper()
	keys, _ := mr.HKeys("t:sessions")
	for _, k := range keys {
		bytes += len(k) + len(mr.HGet("t:sessions", k))
		if len(k) > 1 && k[:2] == "s-" {
			sessions++
		}
	}
	return
}

func counter(t *testing.T, mr *miniredis.Miniredis, name string) int {
	t.Helper()
	v, err := mr.Get("t:sessions:" + name)
	if err != nil {
		t.Fatalf("counter %s: %v", name, err)
	}
	n, _ := strconv.Atoi(v)
	return n
}

func checkCounters(t *testing.T, mr *miniredis.Miniredis) {
	t.Helper()
	b, n := truth(t, mr)
	if got := counter(t, mr, "bytes"); got != b {
		t.Errorf("bytes counter %d, hash holds %d", got, b)
	}
	if got := counter(t, mr, "count"); got != n {
		t.Errorf("count counter %d, hash holds %d sessions", got, n)
	}
}

func TestManyReplicasWritingAtOnceKeepTheCountersAndTheCapExact(t *testing.T) {
	const maxSessions = 1500
	b, mr := newBackend(t, maxSessions)
	store := authn.NewSharedStore(b, sealer(t))
	var wg sync.WaitGroup
	var mu sync.Mutex
	var ids []*authn.Session
	var refused int
	// 50 goroutines log in 2000 times in all (more than the cap), renew and sign out some of them meanwhile
	for g := 0; g < 50; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 40; i++ {
				s := &authn.Session{ID: authn.NewSessionID(), K8sToken: "tok", Username: "u", ExpiresAt: time.Now().Add(time.Hour)}
				err := store.Create(s)
				switch {
				case err == nil:
					mu.Lock()
					ids = append(ids, s)
					mu.Unlock()
				case errors.Is(err, authn.ErrTooManySessions):
					mu.Lock()
					refused++
					mu.Unlock()
				default:
					t.Errorf("login: %v", err)
				}
				if i%3 == 0 {
					mu.Lock()
					var pick *authn.Session
					if len(ids) > 0 {
						pick = ids[(g*7+i)%len(ids)]
					}
					mu.Unlock()
					if pick != nil {
						c := *pick
						c.ExpiresAt = time.Now().Add(2 * time.Hour)
						if err := store.Update(&c); err != nil && !errors.Is(err, authn.ErrNoSession) {
							t.Errorf("renew: %v", err)
						}
					}
				}
				if i%5 == 0 {
					mu.Lock()
					var pick *authn.Session
					if len(ids) > 0 {
						pick = ids[(g*3+i)%len(ids)]
					}
					mu.Unlock()
					if pick != nil {
						store.Delete(pick.ID)
					}
				}
			}
		}(g)
	}
	wg.Wait()
	_, n := truth(t, mr)
	if n > maxSessions {
		t.Fatalf("%d sessions stored, the cap is %d", n, maxSessions)
	}
	if n == 0 {
		t.Fatal("nothing stored")
	}
	checkCounters(t, mr)
	t.Logf("stored %d sessions, %d logins refused at the cap", n, refused)
}

func TestACounterAtTheCapDefersToTheExactCountOfLiveSessions(t *testing.T) {
	b, mr := newBackend(t, 3)
	store := authn.NewSharedStore(b, sealer(t))
	// three sessions that have already expired still sit in the hash (the janitor has not run): the counter says full, the exact
	// path counts only live ones, so a new login is accepted
	for i := 0; i < 3; i++ {
		if err := store.Create(&authn.Session{ID: authn.NewSessionID(), K8sToken: "t", ExpiresAt: time.Now().Add(300 * time.Millisecond)}); err != nil {
			t.Fatal(err)
		}
	}
	time.Sleep(1100 * time.Millisecond)
	if err := store.Create(&authn.Session{ID: authn.NewSessionID(), K8sToken: "t", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatalf("a login was refused because of expired sessions: %v", err)
	}
	checkCounters(t, mr)
}

func TestMissingCountersAreRebuiltFromTheHash(t *testing.T) {
	b, mr := newBackend(t, 100)
	// a hash written by a Vinaire that had no counters
	mr.HSet("t:sessions", "s-aaaa", "value-1", "s-bbbb", "value-22", "l-lease", "x|1")
	ctx := context.Background()
	if err := b.Put(ctx, "s-cccc", []byte("v")); err != nil {
		t.Fatal(err)
	}
	checkCounters(t, mr)
	if got := counter(t, mr, "count"); got != 3 {
		t.Fatalf("count %d, want 3", got)
	}
}

func TestADriftedCounterIsPutRightByTheExactPath(t *testing.T) {
	b, mr := newBackend(t, 100)
	ctx := context.Background()
	if err := b.Put(ctx, "s-1", []byte("v")); err != nil {
		t.Fatal(err)
	}
	// another (older) writer changed the hash without the counters
	mr.HSet("t:sessions", "s-2", "vvvvvvvv")
	if err := b.PutGuarded(ctx, "s-3", func(map[string][]byte) ([]byte, error) { return []byte("w"), nil }); err != nil {
		t.Fatal(err)
	}
	checkCounters(t, mr)
}

func TestSnapshotReadsTheHashOnlyWhenSomethingChanged(t *testing.T) {
	b, mr := newBackend(t, 100)
	ctx := context.Background()
	_ = b.Put(ctx, "s-1", []byte("one"))
	first, err := b.Snapshot(ctx)
	if err != nil || len(first) != 1 {
		t.Fatalf("%v %v", first, err)
	}
	// change the hash behind the cache's back WITHOUT bumping the version: the cached copy is returned (nothing changed as far as
	// the version knows) - this proves the hash is not read again
	mr.HSet("t:sessions", "s-sneaky", "x")
	second, _ := b.Snapshot(ctx)
	if len(second) != 1 {
		t.Fatalf("the hash was read again although the version did not move: %d keys", len(second))
	}
	// a real write moves the version, and the next snapshot sees everything
	_ = b.Put(ctx, "s-2", []byte("two"))
	third, _ := b.Snapshot(ctx)
	if len(third) != 3 {
		t.Fatalf("after a write the snapshot has %d keys, want 3", len(third))
	}
	// a caller changing its copy does not change the cache
	delete(third, "s-1")
	fourth, _ := b.Snapshot(ctx)
	if len(fourth) != 3 {
		t.Fatal("the cache was changed through a returned map")
	}
	_ = b.Remove(ctx, "s-2")
	fifth, _ := b.Snapshot(ctx)
	if _, ok := fifth["s-2"]; ok {
		t.Fatal("a removed key is still in the snapshot")
	}
	mr.HDel("t:sessions", "s-sneaky") // the write the counters never heard of
	checkCounters(t, mr)
}

func TestLeasesKeepTheByteCounter(t *testing.T) {
	b, mr := newBackend(t, 100)
	ctx := context.Background()
	for i := 0; i < 5; i++ {
		ok, err := b.Claim(ctx, "l-x", fmt.Sprintf("h%d", i%2), time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		if want := i%2 == 0; ok != want { // h0 takes it and keeps it; h1 is refused
			t.Fatalf("claim %d by h%d: got %v, want %v", i, i%2, ok, want)
		}
	}
	checkCounters(t, mr)
	_ = b.Release(ctx, "l-x", "h0")
	_ = b.Release(ctx, "l-x", "h1")
	checkCounters(t, mr)
}
