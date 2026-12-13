package authn

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// the shared Secret, as two replicas see it
type fakeKV struct {
	mu         sync.Mutex
	data       map[string][]byte
	fail       bool
	failRemove bool
	// failClaim makes only Claim fail (Phase 95)
	failClaim bool
	// failPut makes only PutIfPresent fail (a renewal that cannot save its result), after hangPut (the store call that hangs)
	failPut  bool
	hangPut  time.Duration
	putCalls int
}

func (f *fakeKV) setFail(v bool) {
	f.mu.Lock()
	f.fail = v
	f.mu.Unlock()
}

func newFakeKV() *fakeKV { return &fakeKV{data: map[string][]byte{}} }

func (f *fakeKV) Snapshot(context.Context) (map[string][]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail {
		return nil, errors.New("api down")
	}
	out := map[string][]byte{}
	for k, v := range f.data {
		out[k] = append([]byte(nil), v...)
	}
	return out, nil
}
func (f *fakeKV) Put(_ context.Context, k string, v []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail {
		return errors.New("api down")
	}
	f.data[k] = append([]byte(nil), v...)
	return nil
}

// PutGuarded models the version-checked write: build and the store happen under one lock.
func (f *fakeKV) PutGuarded(_ context.Context, k string, build func(map[string][]byte) ([]byte, error)) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail {
		return errors.New("api down")
	}
	v, err := build(f.data)
	if err != nil {
		return err
	}
	f.data[k] = append([]byte(nil), v...)
	return nil
}
func (f *fakeKV) PutIfPresent(ctx context.Context, k string, v []byte) (bool, error) {
	return f.ReplaceGuarded(ctx, k, func(map[string][]byte) ([]byte, error) { return v, nil })
}
func (f *fakeKV) ReplaceGuarded(_ context.Context, k string, build func(map[string][]byte) ([]byte, error)) (bool, error) {
	f.mu.Lock()
	hang, failing := f.hangPut, f.failPut
	f.putCalls++
	f.mu.Unlock()
	if failing {
		time.Sleep(hang)
		return false, errors.New("api down")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail {
		return false, errors.New("api down")
	}
	if _, ok := f.data[k]; !ok {
		return false, nil
	}
	v, err := build(f.data)
	if err != nil {
		return false, err
	}
	f.data[k] = append([]byte(nil), v...)
	return true, nil
}
func (f *fakeKV) Remove(_ context.Context, k string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failRemove {
		return errors.New("api down")
	}
	delete(f.data, k)
	return nil
}

// a recognisable "encryption": the plain text is not in the output
type fakeSealer struct{}

func (fakeSealer) Seal(p []byte) []byte {
	out := make([]byte, len(p))
	for i, b := range p {
		out[i] = b ^ 0x5a
	}
	return append([]byte("sealed:"), out...)
}
func (fakeSealer) Open(s []byte) ([]byte, error) {
	if !bytes.HasPrefix(s, []byte("sealed:")) {
		return nil, errors.New("not sealed with this key")
	}
	s = s[len("sealed:"):]
	out := make([]byte, len(s))
	for i, b := range s {
		out[i] = b ^ 0x5a
	}
	return out, nil
}

func fast(t *testing.T) {
	a, b := snapshotTTL, missRefreshGap
	snapshotTTL, missRefreshGap = 0, 0
	t.Cleanup(func() { snapshotTTL, missRefreshGap = a, b })
}

func TestTwoReplicasShareLogins(t *testing.T) {
	fast(t)
	kv := newFakeKV()
	a, b := NewSharedStore(kv, fakeSealer{}), NewSharedStore(kv, fakeSealer{})
	id := NewSessionID()
	if err := a.Create(&Session{ID: id, K8sToken: "TOKEN-SECRET-VALUE", Username: "alice", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	// logged in on A, the next request lands on B
	got, ok := b.Get(id)
	if !ok || got.K8sToken != "TOKEN-SECRET-VALUE" || got.Username != "alice" || got.ID != id {
		t.Fatalf("replica B: %+v %v", got, ok)
	}
	// a restart: a new replica with an empty memory still knows the login
	if _, ok := NewSharedStore(kv, fakeSealer{}).Get(id); !ok {
		t.Error("the login didn't survive a new process")
	}
	// the Secret holds neither the token nor the cookie
	for k, v := range kv.data {
		if strings.Contains(k, id) || bytes.Contains(v, []byte("TOKEN-SECRET-VALUE")) || bytes.Contains(v, []byte("alice")) {
			t.Errorf("the shared store holds readable data under %q", k)
		}
	}
	// signing out on B ends it on A
	b.Delete(id)
	if _, ok := a.Get(id); ok {
		t.Error("the session outlived its logout on another replica")
	}
	if _, ok := a.Get("junk-cookie"); ok {
		t.Error("an unknown cookie was accepted")
	}
}

func TestSharedStoreExpiryCapAndFailures(t *testing.T) {
	fast(t)
	kv := newFakeKV()
	s := NewSharedStore(kv, fakeSealer{})
	old := NewSessionID()
	_ = s.Create(&Session{ID: old, K8sToken: "t", ExpiresAt: time.Now().Add(-time.Minute)})
	if _, ok := s.Get(old); ok {
		t.Error("an expired session was returned")
	}
	for i := 0; i < maxSharedSessions; i++ {
		if err := s.Create(&Session{ID: NewSessionID(), K8sToken: "t", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
			t.Fatalf("session %d: %v", i, err)
		}
	}
	if err := s.Create(&Session{ID: NewSessionID(), K8sToken: "t", ExpiresAt: time.Now().Add(time.Hour)}); !errors.Is(err, ErrTooManySessions) {
		t.Errorf("past the cap: %v", err)
	}
	kv.setFail(true)
	if err := s.Create(&Session{ID: NewSessionID(), K8sToken: "t", ExpiresAt: time.Now().Add(time.Hour)}); !errors.Is(err, ErrTooManySessions) && !errors.Is(err, ErrStoreUnavailable) {
		t.Errorf("store down: %v", err)
	}
}

func TestStoreDownKeepsTheLastView(t *testing.T) {
	fast(t)
	kv := newFakeKV()
	s := NewSharedStore(kv, fakeSealer{})
	id := NewSessionID()
	_ = s.Create(&Session{ID: id, K8sToken: "t", ExpiresAt: time.Now().Add(time.Hour)})
	kv.setFail(true)
	if _, ok := s.Get(id); !ok {
		t.Error("a store outage logged everyone out")
	}
	other := NewSharedStore(kv, fakeSealer{})
	if err := other.Create(&Session{ID: NewSessionID(), K8sToken: "t", ExpiresAt: time.Now().Add(time.Hour)}); !errors.Is(err, ErrStoreUnavailable) {
		t.Errorf("a login while the store is down must fail loudly, got %v", err)
	}
}

// With a stale limit the replica that can't read the Secret stops admitting sessions once its last good view is older
// than the limit — a session revoked meanwhile on another replica is then not honoured past the stated bound — and
// admits them again, unchanged, as soon as a read succeeds. Without a limit the last view is kept (the test above).
func TestStaleLimitFailsClosedDuringAnOutageAndRecovers(t *testing.T) {
	fast(t)
	kv := newFakeKV()
	s := NewSharedStore(kv, fakeSealer{})
	s.SetStaleLimit(150 * time.Millisecond)
	id := NewSessionID()
	_ = s.Create(&Session{ID: id, K8sToken: "t", ExpiresAt: time.Now().Add(time.Hour)})
	if _, ok := s.Get(id); !ok {
		t.Fatal("a healthy store must admit the session")
	}
	kv.setFail(true)
	time.Sleep(40 * time.Millisecond)
	if _, ok := s.Get(id); !ok {
		t.Error("an outage shorter than the limit must keep the last view")
	}
	time.Sleep(250 * time.Millisecond)
	if _, ok := s.Get(id); ok {
		t.Fatal("an outage longer than the limit must refuse the session (fail closed)")
	}
	kv.setFail(false)
	deadline := time.Now().Add(2 * time.Second) // the retry runs in the background
	for {
		if _, ok := s.Get(id); ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the session must work again once the store can be read — nothing was deleted")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestListAndRevokeNeverExposeTheSession(t *testing.T) {
	fast(t)
	kv := newFakeKV()
	a, b := NewSharedStore(kv, fakeSealer{}), NewSharedStore(kv, fakeSealer{})
	id := NewSessionID()
	_ = a.Create(&Session{ID: id, K8sToken: "TOKEN-X", Username: "bob", ExpiresAt: time.Now().Add(time.Hour)})
	list := b.List()
	if len(list) != 1 || list[0].Username != "bob" || list[0].Ref != Ref(id) {
		t.Fatalf("list: %+v", list)
	}
	if strings.Contains(list[0].Ref+list[0].Owner, id) || strings.Contains(list[0].Owner, "TOKEN-X") {
		t.Error("the list leaks the id or the token")
	}
	if ok, _ := b.Revoke("short"); ok {
		t.Error("a too-short reference matched")
	}
	if ok, err := b.Revoke(list[0].Ref); !ok || err != nil {
		t.Fatal("revoke found nothing")
	}
	if _, ok := a.Get(id); ok {
		t.Error("a revoked session still works on another replica")
	}
}

func TestMemoryStoreListsAndRevokes(t *testing.T) {
	m := NewMemoryStore()
	id := NewSessionID()
	_ = m.Create(&Session{ID: id, K8sToken: "t", ExpiresAt: time.Now().Add(time.Hour)})
	l := m.List()
	if len(l) != 1 || l[0].Ref != Ref(id) {
		t.Fatalf("%+v", l)
	}
	if ok, err := m.Revoke(l[0].Ref); !ok || err != nil {
		t.Error("revoke")
	}
	if _, ok := m.Get(id); ok {
		t.Error("still there")
	}
}

// Roadmap Phase 105: an administrator is never told a session is gone while the shared Secret still holds it.
func TestRevokeFailsWhenSharedStoreCannotPersistDeletion(t *testing.T) {
	fast(t)
	kv := newFakeKV()
	a, b := NewSharedStore(kv, fakeSealer{}), NewSharedStore(kv, fakeSealer{})
	id := NewSessionID()
	_ = a.Create(&Session{ID: id, K8sToken: "t", Username: "bob", ExpiresAt: time.Now().Add(time.Hour)})
	ref := b.List()[0].Ref
	kv.mu.Lock()
	kv.failRemove = true
	kv.mu.Unlock()
	if ok, err := b.Revoke(ref); ok || !errors.Is(err, ErrStoreUnavailable) {
		t.Fatalf("a revoke the store refused was reported as done: %v %v", ok, err)
	}
	if _, ok := a.Get(id); !ok {
		t.Fatal("the session vanished although the deletion was not saved")
	}
	if len(b.List()) != 1 {
		t.Error("the replica that failed to revoke forgot the session")
	}
	kv.mu.Lock()
	kv.failRemove = false
	kv.mu.Unlock()
	if ok, err := b.Revoke(ref); !ok || err != nil {
		t.Fatalf("the retry: %v %v", ok, err)
	}
	if _, ok := a.Get(id); ok {
		t.Error("the revoked session still works on another replica")
	}
}

// Roadmap Phase 107: how long another replica may still honour a revoked session is a stated, tested bound — not "some
// seconds". It is snapshotTTL; docs/security names it (at most 5 s in normal operation).
func TestARevokedSessionStopsWorkingOnOtherReplicasWithinTheStatedBound(t *testing.T) {
	if snapshotTTL > 5*time.Second {
		t.Fatalf("snapshotTTL is %v: the documented revoke bound (5 s) no longer holds — change docs/security with it", snapshotTTL)
	}
	old := snapshotTTL
	snapshotTTL = 300 * time.Millisecond
	t.Cleanup(func() { snapshotTTL = old })
	kv := newFakeKV()
	a, b := NewSharedStore(kv, fakeSealer{}), NewSharedStore(kv, fakeSealer{})
	id := NewSessionID()
	_ = a.Create(&Session{ID: id, K8sToken: "t", Username: "bob", ExpiresAt: time.Now().Add(time.Hour)})
	if _, ok := b.Get(id); !ok { // B has read the shared view now
		t.Fatal("the session is not known to the second replica")
	}
	ref := a.List()[0].Ref
	if ok, err := a.Revoke(ref); !ok || err != nil {
		t.Fatalf("revoke: %v %v", ok, err)
	}
	deadline := time.Now().Add(snapshotTTL + 500*time.Millisecond)
	for {
		if _, ok := b.Get(id); !ok {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the revoked session still works on another replica after %v", snapshotTTL+500*time.Millisecond)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// Roadmap Phase 109: a person's sign-out is "ok" only when the shared Secret really lost the session.
func TestLogoutFailsWhenSharedStoreCannotPersistDeletion(t *testing.T) {
	fast(t)
	kv := newFakeKV()
	shared := NewSharedStore(kv, fakeSealer{})
	m := newTestManager(t, func(context.Context, string) error { return nil })
	m.Sessions = shared
	id := NewSessionID()
	_ = shared.Create(&Session{ID: id, K8sToken: "t", Username: "bob", ExpiresAt: time.Now().Add(time.Hour)})
	logout := func() *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/api/v1/auth/logout", nil)
		r.AddCookie(&http.Cookie{Name: sessionCookie, Value: id})
		w := httptest.NewRecorder()
		m.HandleLogout(w, r)
		return w
	}
	kv.mu.Lock()
	kv.failRemove = true
	kv.mu.Unlock()
	w := logout()
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("the store refused the deletion but sign-out answered %d", w.Code)
	}
	for _, c := range w.Result().Cookies() {
		if c.Name == sessionCookie && c.MaxAge < 0 {
			t.Error("the cookie was cleared although the session is still valid")
		}
	}
	if _, ok := shared.Get(id); !ok {
		t.Fatal("the session is gone although the deletion was not saved")
	}
	kv.mu.Lock()
	kv.failRemove = false
	kv.mu.Unlock()
	if w := logout(); w.Code != 200 {
		t.Fatalf("the retry: %d", w.Code)
	}
	if _, ok := shared.Get(id); ok {
		t.Error("the session still works after a confirmed sign-out")
	}
}
