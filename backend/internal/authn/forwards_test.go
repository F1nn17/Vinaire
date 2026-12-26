package authn

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Roadmap Phase 170: codes and grants of the port-forward hosts, in memory and shared between replicas.

func forwardStores(t *testing.T) map[string][2]ForwardStore {
	t.Helper()
	mem := NewMemoryStore()
	kv := newFakeKV()
	return map[string][2]ForwardStore{
		"memory": {mem, mem},
		"shared": {NewSharedStore(kv, fakeSealer{}), NewSharedStore(kv, fakeSealer{})},
	}
}

func aForward(session, label string, ttl time.Duration) Forward {
	return Forward{Session: session, Label: label, Cluster: "c", Namespace: "n", Pod: "p", Scheme: "http", Port: 80,
		Issued: time.Now(), Expires: time.Now().Add(ttl)}
}

func TestACodeIsRedeemedOnceAcrossReplicas(t *testing.T) {
	for name, s := range forwardStores(t) {
		t.Run(name, func(t *testing.T) {
			a, b := s[0], s[1]
			if err := a.PutCode("the-code", aForward("sid", "l", time.Minute)); err != nil {
				t.Fatal(err)
			}
			if f, ok := b.Code("the-code"); !ok || f.Session != "sid" {
				t.Fatal("the other replica does not have the code")
			}
			var won atomic.Int32
			var wg sync.WaitGroup
			for i := range 10 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					if f, ok := s[i%2].TakeCode("the-code"); ok && f.Session == "sid" {
						won.Add(1)
					}
				}()
			}
			wg.Wait()
			if won.Load() != 1 {
				t.Errorf("redeemed %d times", won.Load())
			}
			if err := a.PutCode("old", aForward("sid", "l", -time.Second)); err != nil {
				t.Fatal(err)
			}
			if _, ok := a.TakeCode("old"); ok {
				t.Error("an expired code was redeemed")
			}
			if _, ok := a.Grant("the-code"); ok {
				t.Error("a code stands as a grant")
			}
		})
	}
}

func TestGrantsReplaceAndAreBounded(t *testing.T) {
	for name, s := range forwardStores(t) {
		t.Run(name, func(t *testing.T) {
			a := s[0]
			put := func(token, label string) {
				t.Helper()
				if err := a.PutGrant(token, aForward("sid", label, time.Hour)); err != nil {
					t.Fatal(err)
				}
				time.Sleep(time.Millisecond)
			}
			put("first", "same")
			put("second", "same")
			if _, ok := a.Grant("first"); ok {
				t.Error("the earlier grant of the same app still stands")
			}
			for i := range forwardsPerSession {
				put(fmt.Sprintf("t%d", i), fmt.Sprintf("l%d", i))
			}
			if _, ok := a.Grant("second"); ok {
				t.Error("a session holds more grants than the cap")
			}
			if _, ok := a.Grant("t0"); !ok {
				t.Error("a grant within the cap is gone")
			}
		})
	}
}

func TestTheHostsKeyIsOneForAllReplicasAndNothingReadableIsStored(t *testing.T) {
	kv := newFakeKV()
	a, b := NewSharedStore(kv, fakeSealer{}), NewSharedStore(kv, fakeSealer{})
	ka, err := a.ForwardKey()
	if err != nil {
		t.Fatal(err)
	}
	kb, err := b.ForwardKey()
	if err != nil || string(ka) != string(kb) || len(ka) != 32 {
		t.Fatalf("keys differ: %v", err)
	}
	if err := a.Create(&Session{ID: "readable-session", K8sToken: "readable-token", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if err := a.PutCode("readable-code", aForward("readable-session", "l", time.Minute)); err != nil {
		t.Fatal(err)
	}
	for k, v := range kv.data {
		if strings.Contains(k, "readable") || strings.Contains(string(v), "readable") {
			t.Errorf("%s holds it in the clear", k)
		}
	}
	// the sweep leaves the session, its live code and the key, and removes the expired and the ended
	if err := a.PutCode("gone", aForward("s", "l2", -time.Second)); err != nil {
		t.Fatal(err)
	}
	a.sweep(t.Context())
	if len(kv.data) != 3 {
		t.Errorf("after the sweep: %d keys", len(kv.data))
	}
	kv.fail = true
	if err := a.PutCode("x", aForward("s", "l", time.Minute)); !errors.Is(err, ErrStoreUnavailable) {
		t.Errorf("a store that is down: %v", err)
	}
}

func TestAForwardStoreRefusesWhenItCannotKeepItsWord(t *testing.T) {
	mem := NewMemoryStore()
	k1, err := mem.ForwardKey()
	if err != nil || len(k1) != 32 {
		t.Fatalf("key: %v", err)
	}
	if k2, _ := mem.ForwardKey(); string(k1) != string(k2) {
		t.Error("the key changed")
	}

	kv := newFakeKV()
	s := NewSharedStore(kv, fakeSealer{})
	if err := s.PutCode("code", aForward("sid", "l", time.Minute)); err != nil {
		t.Fatal(err)
	}
	kv.setFail(true)
	if _, ok := s.TakeCode("code"); ok {
		t.Error("a code was redeemed without the store's word")
	}
	if _, err := NewSharedStore(kv, fakeSealer{}).ForwardKey(); !errors.Is(err, ErrStoreUnavailable) {
		t.Errorf("the key of a store that is down: %v", err)
	}
	kv.setFail(false)

	// a displaced grant (the same session's) that cannot be removed does not fail the new one; it goes at expiry
	if err := s.PutGrant("first", aForward("sid", "same", time.Hour)); err != nil {
		t.Fatal(err)
	}
	kv.failRemove = true
	if err := s.PutGrant("second", aForward("sid", "same", time.Hour)); err != nil {
		t.Fatal(err)
	}

	s.maxSessions = 1
	var full error
	for i := range 4 {
		if full = s.PutGrant(fmt.Sprintf("g%d", i), aForward(fmt.Sprintf("s%d", i), "l", time.Hour)); full != nil {
			break
		}
	}
	if !errors.Is(full, ErrTooManyForwards) {
		t.Errorf("a full store: %v", full)
	}
}

func TestOwnCookiesTakeTheHostPrefixAndAreNotChosenBetween(t *testing.T) {
	m := &Manager{Sessions: NewMemoryStore()}
	r := httptest.NewRequest("GET", "/", nil)
	r.AddCookie(&http.Cookie{Name: "c", Value: "plain"})
	if c, err := m.cookie(r, "c"); err != nil || c.Value != "plain" || m.cookieName("c") != "c" {
		t.Errorf("without the prefix: %v", err)
	}
	m.HostOnlyCookies = true
	if _, err := m.cookie(r, "c"); err == nil {
		t.Error("a cookie without the prefix was read")
	}
	r.AddCookie(&http.Cookie{Name: "__Host-c", Value: "own"})
	if c, err := m.cookie(r, "c"); err != nil || c.Value != "own" {
		t.Errorf("with the prefix: %v", err)
	}
	r.AddCookie(&http.Cookie{Name: "__Host-c", Value: "other"})
	if _, err := m.cookie(r, "c"); err == nil {
		t.Error("one of two cookies was chosen")
	}
}

func TestASessionNamedByIDIsRefusedWhenThereIsNone(t *testing.T) {
	m := &Manager{Sessions: NewMemoryStore()}
	for _, id := range []string{"", "no-such-session"} {
		if _, ok := m.SessionByID(t.Context(), id); ok {
			t.Errorf("%q named a session", id)
		}
	}
	live := &Session{ID: "sid", ExpiresAt: time.Now().Add(time.Hour)}
	if err := m.Sessions.Create(live); err != nil {
		t.Fatal(err)
	}
	if got, ok := m.SessionByID(t.Context(), "sid"); !ok || got.ID != "sid" {
		t.Error("a live session was not found")
	}
	m.Mode = ModeDisabled
	if _, ok := m.SessionByID(t.Context(), "sid"); ok {
		t.Error("a session was named with sign-in off")
	}
}
