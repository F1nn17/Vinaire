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
