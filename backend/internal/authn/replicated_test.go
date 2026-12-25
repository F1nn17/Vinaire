package authn

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// unconfirmedKV is a store with replicas that never confirm (owner decision of 2026-12-25).
type unconfirmedKV struct {
	*fakeKV
	confirmed bool
}

func (u unconfirmedKV) RemoveReplicated(ctx context.Context, key string) (bool, error) {
	if err := u.Remove(ctx, key); err != nil {
		return false, err
	}
	return u.confirmed, nil
}

func (u unconfirmedKV) ConfirmRemovals(context.Context, ...string) bool { return u.confirmed }

func storedOne(t *testing.T, confirmed bool) (*SharedStore, string) {
	t.Helper()
	fast(t)
	s := NewSharedStore(unconfirmedKV{newFakeKV(), confirmed}, fakeSealer{})
	id := NewSessionID()
	if err := s.Create(&Session{ID: id, K8sToken: "t", Username: "bob", Issuer: "i", Subject: "bob", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	return s, id
}

func TestAnUnconfirmedRemovalEndsTheSessionAndSaysSo(t *testing.T) {
	for _, confirmed := range []bool{true, false} {
		want := error(nil)
		if !confirmed {
			want = ErrNotReplicated
		}
		s, id := storedOne(t, confirmed)
		if ok, err := s.Revoke(Ref(id)); !ok || !errors.Is(err, want) {
			t.Errorf("confirmed=%v revoke: %v %v", confirmed, ok, err)
		}
		if _, still := s.Get(id); still {
			t.Errorf("confirmed=%v: the revoked session still works", confirmed)
		}
		s, id = storedOne(t, confirmed)
		if err := s.DeleteStrict(id); !errors.Is(err, want) {
			t.Errorf("confirmed=%v sign-out: %v", confirmed, err)
		}
		if _, still := s.Get(id); still {
			t.Errorf("confirmed=%v: the signed-out session still works", confirmed)
		}
		s, _ = storedOne(t, confirmed)
		if n, err := s.RevokeMatching(LogoutMatch{Issuer: "i", Subject: "bob"}); n != 1 || !errors.Is(err, want) {
			t.Errorf("confirmed=%v back-channel: %d %v", confirmed, n, err)
		}
	}
}

func TestSignOutSaysWhenNoReplicaConfirmedIt(t *testing.T) {
	for _, confirmed := range []bool{true, false} {
		s, id := storedOne(t, confirmed)
		m := newTestManager(t, func(context.Context, string) error { return nil })
		m.Sessions = s
		r := httptest.NewRequest("POST", "/api/v1/auth/logout", nil)
		r.AddCookie(&http.Cookie{Name: sessionCookie, Value: id})
		w := httptest.NewRecorder()
		m.HandleLogout(w, r)
		status := `"status":"ok"`
		if !confirmed {
			status = `"status":"unconfirmed"`
		}
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), status) {
			t.Errorf("confirmed=%v: %d %s", confirmed, w.Code, w.Body)
		}
		cleared := false
		for _, c := range w.Result().Cookies() {
			cleared = cleared || c.Name == sessionCookie && c.MaxAge < 0
		}
		if !cleared {
			t.Errorf("confirmed=%v: the cookie was kept for an ended session", confirmed)
		}
	}
}

// slowKV is a store whose replicas take their time to confirm (audit VNR-27): it counts the waits and remembers how many
// sessions were still stored when each one began.
type slowKV struct {
	*fakeKV
	waits *[]int
}

func (s slowKV) wait() {
	s.mu.Lock()
	left := 0
	for k := range s.data {
		if strings.HasPrefix(k, "s-") {
			left++
		}
	}
	*s.waits = append(*s.waits, left)
	s.mu.Unlock()
	time.Sleep(10 * time.Millisecond)
}

func (s slowKV) RemoveReplicated(ctx context.Context, key string) (bool, error) {
	if err := s.Remove(ctx, key); err != nil {
		return false, err
	}
	s.wait()
	return false, nil
}

func (s slowKV) ConfirmRemovals(context.Context, ...string) bool {
	s.wait()
	return false
}

func tenSessions(t *testing.T, kv KV) (*SharedStore, []string) {
	t.Helper()
	fast(t)
	s := NewSharedStore(kv, fakeSealer{})
	var ids []string
	for i := 0; i < 10; i++ {
		id := NewSessionID()
		if err := s.Create(&Session{ID: id, K8sToken: "t", Username: "bob", Issuer: "i", Subject: "bob", ExpiresAt: time.Now().Add(time.Duration(i+1) * time.Hour)}); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	return s, ids
}

func TestAGroupRevocationRemovesEverySessionBeforeOneWait(t *testing.T) {
	var waits []int
	s, ids := tenSessions(t, slowKV{newFakeKV(), &waits})
	n, err := s.RevokeMatching(LogoutMatch{Issuer: "i", Subject: "bob"})
	if n != 10 || !errors.Is(err, ErrNotReplicated) {
		t.Fatalf("%d %v", n, err)
	}
	if len(waits) != 1 || waits[0] != 0 {
		t.Fatalf("want one wait with nothing left stored, got sessions left at each wait: %v", waits)
	}
	for _, id := range ids {
		if _, still := s.Get(id); still {
			t.Fatal("a revoked session still works")
		}
	}
}

// pickyKV refuses to remove one key.
type pickyKV struct {
	slowKV
	refuse *string
}

func (p pickyKV) Remove(ctx context.Context, key string) error {
	if key == *p.refuse {
		return errors.New("api down")
	}
	return p.slowKV.Remove(ctx, key)
}

func TestAGroupRevocationThatFailsInPartForgetsWhatItRemoved(t *testing.T) {
	var waits []int
	refuse := ""
	s, ids := tenSessions(t, pickyKV{slowKV{newFakeKV(), &waits}, &refuse})
	refuse = storeKey(ids[3])
	n, err := s.RevokeMatching(LogoutMatch{Issuer: "i", Subject: "bob"})
	if n != 9 || !errors.Is(err, ErrStoreUnavailable) {
		t.Fatalf("%d %v", n, err)
	}
	if len(waits) != 1 || waits[0] != 1 {
		t.Fatalf("the removed ones are waited for once: %v", waits)
	}
	if left := s.List(); len(left) != 1 || left[0].Ref != Ref(ids[3]) {
		t.Fatalf("only the refused session may remain: %v", left)
	}
	refuse = ""
	if n, _ := s.RevokeMatching(LogoutMatch{Issuer: "i", Subject: "bob"}); n != 1 {
		t.Fatalf("the retry ended %d", n)
	}
}

// A sign-in above the person's session limit ends the oldest session without waiting for a replica.
func TestSignInAtTheSessionLimitDoesNotWaitForReplicas(t *testing.T) {
	var waits []int
	s, ids := tenSessions(t, slowKV{newFakeKV(), &waits})
	m := newTestManager(t, func(context.Context, string) error { return nil })
	m.Sessions, m.MaxSessionsPerIdentity = s, 10
	next := &Session{ID: NewSessionID(), K8sToken: "t", Username: "bob", Issuer: "i", Subject: "bob", ExpiresAt: time.Now().Add(24 * time.Hour)}
	if err := m.create(next); err != nil {
		t.Fatal(err)
	}
	if len(waits) != 0 {
		t.Fatalf("the sign-in waited for a replica: %v", waits)
	}
	if _, still := s.Get(ids[0]); still {
		t.Fatal("the oldest session was not ended")
	}
	if len(s.List()) != 10 {
		t.Fatalf("%d sessions", len(s.List()))
	}
}
