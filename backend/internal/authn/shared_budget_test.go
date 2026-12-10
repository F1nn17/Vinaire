package authn

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// Roadmap Phase 116 (VAI-06): a renewal is held to the same byte budget as a login.

func TestARenewalThatWouldPassTheSecretsBudgetIsRefusedAndTheOldStateStays(t *testing.T) {
	fast(t)
	kv := newFakeKV()
	s := NewSharedStore(kv, fakeSealer{})
	big := strings.Repeat("y", 100<<10)
	var victim *Session
	for i := 0; i < 20; i++ {
		sess := &Session{ID: NewSessionID(), K8sToken: big, ExpiresAt: time.Now().Add(time.Hour)}
		if err := s.Create(sess); err != nil {
			break
		}
		victim = sess
	}
	if victim == nil {
		t.Fatal("no session was stored")
	}
	// a lease key is in the Secret too: it counts, and is never touched
	kv.data["l-abc"] = []byte("holder|1")
	// leave about 1 KiB of room, so that growing a session by 20 KiB cannot fit
	used := 0
	for k, v := range kv.data {
		used += len(k) + len(v)
	}
	kv.data["x-filler"] = make([]byte, maxSharedBytes-used-1024)
	before := map[string]string{}
	for k, v := range kv.data {
		before[k] = string(v)
	}
	enlarged := *victim
	enlarged.K8sToken = big + strings.Repeat("z", 20<<10) // still under the per-session cap
	if err := s.Update(&enlarged); !errors.Is(err, ErrSessionStoreFull) {
		t.Fatalf("an enlarging renewal at the limit: %v", err)
	}
	for k, v := range kv.data {
		if before[k] != string(v) {
			t.Fatalf("key %q changed by a refused renewal", k)
		}
	}
	if len(kv.data) != len(before) {
		t.Fatal("a refused renewal added or removed keys")
	}
	// a renewal that does not grow the session still goes through at the limit
	same := *victim
	same.TokenExpiresAt = time.Now().Add(time.Hour)
	if err := s.Update(&same); err != nil {
		t.Fatalf("a same-size renewal at the limit: %v", err)
	}
	total := 0
	for k, v := range kv.data {
		total += len(k) + len(v)
	}
	if total > maxSharedBytes {
		t.Fatalf("the Secret holds %d bytes, over %d", total, maxSharedBytes)
	}
}

func TestARenewalOverThePerSessionCapIsRefused(t *testing.T) {
	fast(t)
	kv := newFakeKV()
	s := NewSharedStore(kv, fakeSealer{})
	sess := liveSession(1)
	if err := s.Create(sess); err != nil {
		t.Fatal(err)
	}
	old := string(kv.data[storeKey(sess.ID)])
	huge := *sess
	huge.K8sToken = strings.Repeat("x", maxSessionBytes+1)
	if err := s.Update(&huge); !errors.Is(err, ErrSessionTooLarge) {
		t.Fatalf("a huge renewed token: %v", err)
	}
	if string(kv.data[storeKey(sess.ID)]) != old {
		t.Fatal("the stored session changed")
	}
	if got, ok := s.Get(sess.ID); !ok || got.K8sToken != "t1" {
		t.Fatalf("the old credential must still be served: %+v %v", got, ok)
	}
}

func TestARefusedRenewalOfARevokedSessionStillReportsNoSession(t *testing.T) {
	fast(t)
	kv := newFakeKV()
	s := NewSharedStore(kv, fakeSealer{})
	sess := liveSession(2)
	if err := s.Create(sess); err != nil {
		t.Fatal(err)
	}
	s.Delete(sess.ID)
	again := *sess
	again.K8sToken = "renewed"
	if err := s.Update(&again); !errors.Is(err, ErrNoSession) {
		t.Fatalf("revoked meanwhile: %v", err)
	}
	if _, ok := kv.data[storeKey(sess.ID)]; ok {
		t.Fatal("a revoked session was brought back")
	}
}
