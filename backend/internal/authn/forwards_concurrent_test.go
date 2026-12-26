package authn

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// laggingKV reads the store as it is when the read starts and answers a while later, like a real one.
type laggingKV struct {
	*fakeKV
	delay time.Duration
	reads atomic.Int32
}

func (k *laggingKV) Snapshot(ctx context.Context) (map[string][]byte, error) {
	k.reads.Add(1)
	out, err := k.fakeKV.Snapshot(ctx)
	time.Sleep(k.delay)
	return out, err
}

// twoForwardReplicas: b has just read the store, so what a writes from now on is not in its view.
func twoForwardReplicas(t *testing.T) (a, b *SharedStore, kv *laggingKV) {
	t.Helper()
	kv = &laggingKV{fakeKV: newFakeKV(), delay: 100 * time.Millisecond}
	a, b = NewSharedStore(kv.fakeKV, fakeSealer{}), NewSharedStore(kv, fakeSealer{})
	b.Grant("warm-up")
	return a, b, kv
}

func put(t *testing.T, s *SharedStore, token, session string) {
	t.Helper()
	if err := s.PutGrant(token, aForward(session, "l", time.Hour)); err != nil {
		t.Fatal(err)
	}
}

// Two apps opened at the same moment, each first request on the other replica: neither is told "not opened" because the
// other's look at the store was under way (found by a live check with two replicas).
func TestConcurrentMissesOfAForwardWaitForTheLookAtTheStore(t *testing.T) {
	a, b, _ := twoForwardReplicas(t)
	const n = 10
	for i := range n {
		put(t, a, fmt.Sprintf("t%d", i), fmt.Sprintf("s%d", i))
	}
	var wg sync.WaitGroup
	var missed atomic.Int32
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, ok := b.Grant(fmt.Sprintf("t%d", i)); !ok {
				missed.Add(1)
			}
		}()
	}
	wg.Wait()
	if missed.Load() != 0 {
		t.Errorf("%d of %d were not found", missed.Load(), n)
	}
}

// A read that started before the grant was written cannot answer for it.
func TestAMissIsNotAnsweredByAReadOlderThanTheForward(t *testing.T) {
	a, b, kv := twoForwardReplicas(t)
	time.Sleep(missRefreshGap)
	before := kv.reads.Load()
	done := make(chan struct{})
	go func() {
		defer close(done)
		b.Grant("junk")
	}()
	for kv.reads.Load() == before {
		time.Sleep(time.Millisecond)
	}
	put(t, a, "new", "s")
	if _, ok := b.Grant("new"); !ok {
		t.Error("not found while an older read was under way")
	}
	<-done
}

// However many unknown cookies arrive, the store is read at most once a missRefreshGap for them.
func TestAFloodOfUnknownForwardsReadsTheStoreRarely(t *testing.T) {
	_, b, kv := twoForwardReplicas(t)
	before, start := kv.reads.Load(), time.Now()
	var wg sync.WaitGroup
	for i := range 300 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			b.Grant(fmt.Sprintf("junk%d", i))
		}()
		time.Sleep(3 * time.Millisecond)
	}
	wg.Wait()
	allowed := int32(time.Since(start)/missRefreshGap) + 2
	if got := kv.reads.Load() - before; got > allowed {
		t.Errorf("%d reads, at most %d", got, allowed)
	}
}
