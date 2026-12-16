package authn

import (
	"strings"
	"testing"
	"time"
)

func twoReplicas(t *testing.T) (a, b *loginLimiter, kv *fakeKV) {
	t.Helper()
	kv = newFakeKV()
	sa, sb := NewSharedStore(kv, fakeSealer{}), NewSharedStore(kv, fakeSealer{})
	a, b = newLoginLimiter(), newLoginLimiter()
	a.shared, b.shared = sa, sb
	return
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for i := 0; i < 200; i++ {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out: %s", what)
}

func TestABlockOneReplicaSetsHoldsOnTheOther(t *testing.T) {
	a, b, _ := twoReplicas(t)
	for i := 0; i < tokenFailLimit; i++ {
		a.fail("10.0.0.1", "tok-x")
	}
	if ok, _ := a.allowed("10.0.0.9", "tok-x"); ok {
		t.Fatal("the replica that counted the failures did not block")
	}
	waitFor(t, "the block reaches the other replica", func() bool {
		b.shared.(*SharedStore).refresh(0)
		ok, _ := b.allowed("10.0.0.9", "tok-x")
		return !ok
	})
	if ok, _ := b.allowed("10.0.0.9", "another-token"); !ok {
		t.Error("an unrelated token was blocked")
	}
}

func TestTheSecretHoldsNeitherAddressNorToken(t *testing.T) {
	a, _, kv := twoReplicas(t)
	for i := 0; i < tokenFailLimit; i++ {
		a.fail("203.0.113.7", "secret-token-hash")
	}
	waitFor(t, "the block is written", func() bool { return func() int { kv.mu.Lock(); defer kv.mu.Unlock(); return len(kv.data) }() > 0 })
	kv.mu.Lock()
	defer kv.mu.Unlock()
	for k, v := range kv.data {
		if !strings.HasPrefix(k, blockPrefix) || strings.Contains(k+string(v), "203.0.113.7") || strings.Contains(k+string(v), "secret-token-hash") {
			t.Errorf("key %q holds more than a hash", k)
		}
	}
}

func TestAnExpiredBlockIsNotHonouredAndTheNumberOfBlocksIsCapped(t *testing.T) {
	_, _, kv := twoReplicas(t)
	s := NewSharedStore(kv, fakeSealer{})
	s.ShareBlock("ip:1.1.1.1", time.Now().Add(-time.Minute))
	if !s.BlockedUntil("ip:1.1.1.1").IsZero() {
		t.Error("an expired block is still honoured")
	}
	for i := 0; i < maxSharedBlocks+20; i++ {
		s.ShareBlock("ip:"+time.Duration(i).String(), time.Now().Add(time.Hour))
	}
	kv.mu.Lock()
	n := 0
	for k := range kv.data {
		if strings.HasPrefix(k, blockPrefix) {
			n++
		}
	}
	kv.mu.Unlock()
	if n > maxSharedBlocks+1 { // +1: the expired one written first
		t.Errorf("%d block keys kept, the cap is %d", n, maxSharedBlocks)
	}
}

func TestBlocksNeverShowUpAsSessions(t *testing.T) {
	a, _, kv := twoReplicas(t)
	for i := 0; i < tokenFailLimit; i++ {
		a.fail("10.0.0.1", "tok-y")
	}
	waitFor(t, "written", func() bool {
		kv.mu.Lock()
		defer kv.mu.Unlock()
		return len(kv.data) > 0
	})
	s := NewSharedStore(kv, fakeSealer{})
	if got := s.List(); len(got) != 0 {
		t.Errorf("a block was listed as a session: %v", got)
	}
}
