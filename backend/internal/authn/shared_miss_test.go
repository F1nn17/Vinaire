package authn

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Roadmap Phase 173: with several replicas, the requests a page sends right after sign-in land on a replica that has not
// seen the login yet. All of them must wait for the read that will show it.

// gatedKV counts the reads and can hold one of them after it has taken its copy of the data.
type gatedKV struct {
	*fakeKV
	reads   atomic.Int64
	mu      sync.Mutex
	entered chan struct{}
	release chan struct{}
}

func (g *gatedKV) hold() (entered, release chan struct{}) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.entered, g.release = make(chan struct{}), make(chan struct{})
	return g.entered, g.release
}

func (g *gatedKV) Snapshot(ctx context.Context) (map[string][]byte, error) {
	g.reads.Add(1)
	out, err := g.fakeKV.Snapshot(ctx)
	g.mu.Lock()
	entered, release := g.entered, g.release
	g.entered, g.release = nil, nil
	g.mu.Unlock()
	if entered != nil {
		close(entered)
		<-release
	}
	return out, err
}

// twoViews: a is where people sign in; b has read the store once and then only on a miss.
func twoViews(t *testing.T, gap time.Duration) (a, b *SharedStore, kv *gatedKV) {
	t.Helper()
	ttl, g := snapshotTTL, missRefreshGap
	t.Cleanup(func() { snapshotTTL, missRefreshGap = ttl, g })
	snapshotTTL, missRefreshGap = time.Hour, gap
	kv = &gatedKV{fakeKV: newFakeKV()}
	a = NewSharedStore(kv.fakeKV, fakeSealer{})
	b = NewSharedStore(kv, fakeSealer{})
	b.refresh(snapshotTTL)
	return a, b, kv
}

func getMany(s *SharedStore, id string, n int) (found func() int) {
	var wg sync.WaitGroup
	var ok atomic.Int64
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, is := s.Get(id); is {
				ok.Add(1)
			}
		}()
	}
	return func() int { wg.Wait(); return int(ok.Load()) }
}

func TestRequestsThatArriveTogetherAllWaitForTheReadInFlight(t *testing.T) {
	a, b, kv := twoViews(t, 500*time.Millisecond)
	sess := liveSession(1)
	if err := a.Create(sess); err != nil {
		t.Fatal(err)
	}
	entered, release := kv.hold()
	found := getMany(b, sess.ID, 8)
	<-entered
	time.Sleep(50 * time.Millisecond) // the others reach the store's miss path
	close(release)
	if n := found(); n != 8 {
		t.Fatalf("%d of 8 requests of a new sign-in were accepted", n)
	}
}

func TestASignInJustAfterAnUnknownCookieIsStillFound(t *testing.T) {
	a, b, _ := twoViews(t, 200*time.Millisecond)
	b.Get("junk")
	sess := liveSession(1)
	if err := a.Create(sess); err != nil {
		t.Fatal(err)
	}
	if _, ok := b.Get(sess.ID); !ok {
		t.Fatal("refused because a read for another cookie had just been made")
	}
}

func TestAReadThatStartedBeforeTheSignInIsNotTheLastWord(t *testing.T) {
	a, b, kv := twoViews(t, 100*time.Millisecond)
	entered, release := kv.hold()
	junk := getMany(b, "junk", 1)
	<-entered // this read has its copy, without the session below
	sess := liveSession(1)
	if err := a.Create(sess); err != nil {
		t.Fatal(err)
	}
	found := getMany(b, sess.ID, 1)
	time.Sleep(50 * time.Millisecond)
	close(release)
	if found() != 1 || junk() != 0 {
		t.Fatal("the new session was not found, or junk was accepted")
	}
}

func TestAFloodOfUnknownCookiesStaysRateBounded(t *testing.T) {
	_, b, kv := twoViews(t, 200*time.Millisecond)
	before := kv.reads.Load()
	start := time.Now()
	var founds []func() int
	for range 10 {
		founds = append(founds, getMany(b, "junk", 20))
		time.Sleep(20 * time.Millisecond)
	}
	for _, f := range founds {
		if f() != 0 {
			t.Fatal("junk was accepted")
		}
	}
	// one read at the start and one per gap after it
	if n, most := kv.reads.Load()-before, int64(time.Since(start)/missRefreshGap)+1; n > most {
		t.Fatalf("%d reads of the store, at most %d expected", n, most)
	}
}

func TestAReadOlderThanARevocationDoesNotBringTheSessionBack(t *testing.T) {
	_, b, kv := twoViews(t, 0)
	sess := liveSession(1)
	if err := b.Create(sess); err != nil {
		t.Fatal(err)
	}
	entered, release := kv.hold()
	done := make(chan struct{})
	go func() { defer close(done); b.refresh(0) }()
	<-entered // its copy still holds the session
	if ok, err := b.Revoke(Ref(sess.ID)); !ok || err != nil {
		t.Fatalf("revoke: %v %v", ok, err)
	}
	close(release)
	<-done
	snapshotTTL = time.Hour
	b.mu.Lock()
	_, back := b.snap[storeKey(sess.ID)]
	b.mu.Unlock()
	if back {
		t.Fatal("a revoked session is in the view again")
	}
}
