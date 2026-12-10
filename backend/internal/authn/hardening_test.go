package authn

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/f1nn17/vinaire/backend/internal/trustedproxy"
)

func okValidator(context.Context, string) error { return nil }

// A pasted token is a password: refused over plain http, accepted over TLS, from a named TLS-terminating proxy, from
// loopback to localhost (development) and with the operator's explicit opt-out.
func TestTokenLoginNeedsTLS(t *testing.T) {
	m := newTestManager(t, okValidator)
	m.AllowInsecureLogin = false

	if w := login(m, "tok", nil); w.Code != http.StatusBadRequest || sessionCookieOf(w) != nil {
		t.Fatalf("plain http from a remote address: %d", w.Code)
	}
	// a forged header from an address nobody named is ignored
	if w := login(m, "tok", func(r *http.Request) { r.Header.Set("X-Forwarded-Proto", "https") }); w.Code != http.StatusBadRequest {
		t.Fatalf("X-Forwarded-Proto from an unnamed address: %d", w.Code)
	}
	// loopback to localhost: local development
	if w := login(m, "tok", func(r *http.Request) { r.RemoteAddr = "127.0.0.1:5000"; r.Host = "localhost:3100" }); w.Code != http.StatusOK {
		t.Fatalf("loopback: %d", w.Code)
	}
	// loopback peer but a public Host (a proxy on the same machine that did not say it ended TLS): refused
	if w := login(m, "tok", func(r *http.Request) { r.RemoteAddr = "127.0.0.1:5000"; r.Host = "vinaire.example.com" }); w.Code != http.StatusBadRequest {
		t.Fatalf("loopback peer, public host: %d", w.Code)
	}
	// TLS ended here
	if w := login(m, "tok", func(r *http.Request) { r.TLS = nonNilTLS() }); w.Code != http.StatusOK {
		t.Fatalf("TLS: %d", w.Code)
	}
	// a proxy the operator named, which says it ended TLS
	set, _, err := trustedproxy.Parse("203.0.113.0/24")
	if err != nil {
		t.Fatal(err)
	}
	m.TrustedProxies = set
	if w := login(m, "tok", func(r *http.Request) { r.Header.Set("X-Forwarded-Proto", "https") }); w.Code != http.StatusOK {
		t.Fatalf("named proxy: %d", w.Code)
	}
	m.TrustedProxies = trustedproxy.Set{}
	m.AllowInsecureLogin = true
	if w := login(m, "tok", nil); w.Code != http.StatusOK {
		t.Fatalf("opt-out: %d", w.Code)
	}
}

func TestASessionsTokenIsNotPresentedToAnotherCluster(t *testing.T) {
	m := newTestManager(t, okValidator)
	bound := &Session{K8sToken: "secret", Cluster: "home"}
	if tok, err := m.TokenForCluster(bound, "home"); err != nil || tok != "secret" {
		t.Fatalf("its own cluster: %q %v", tok, err)
	}
	if tok, err := m.TokenForCluster(bound, "edge"); !errors.Is(err, ErrWrongCluster) || tok != "" {
		t.Fatalf("another cluster got the token: %q %v", tok, err)
	}
	if _, err := m.TokenForCluster(&Session{K8sToken: "secret"}, "edge"); err != nil {
		t.Fatalf("a session with no recorded cluster is not bound: %v", err)
	}
	m.TokenAcrossClusters = true
	if _, err := m.TokenForCluster(bound, "edge"); err != nil {
		t.Fatalf("the operator's opt-out: %v", err)
	}
}

func TestLoginRecordsTheClusterAndTheUsername(t *testing.T) {
	m := newTestManager(t, okValidator)
	m.LoginCluster = func() string { return "home" }
	m.ResolveUsername = func(_ context.Context, tok string) string { return "system:serviceaccount:ns:" + tok }
	w := login(m, "alice", nil)
	c := sessionCookieOf(w)
	if c == nil {
		t.Fatalf("no session: %d", w.Code)
	}
	sess, ok := m.Sessions.Get(c.Value)
	if !ok || sess.Cluster != "home" || sess.Username != "system:serviceaccount:ns:alice" {
		t.Fatalf("session: %+v", sess)
	}
}

func TestSessionActiveFollowsTheSession(t *testing.T) {
	m := newTestManager(t, okValidator)
	c := sessionCookieOf(login(m, "tok", nil))
	sess, _ := m.Sessions.Get(c.Value)
	if !m.SessionActive(sess) {
		t.Fatal("a live session is not active")
	}
	m.Sessions.Delete(c.Value) // sign-out or an administrator's revoke
	if m.SessionActive(sess) {
		t.Fatal("an ended session is still active: an open stream would outlive it")
	}
	if m.SessionActive(&Session{ID: "never-existed"}) || m.SessionActive(nil) {
		t.Fatal("an unknown session is active")
	}
	m.Mode = ModeDisabled
	if !m.SessionActive(&Session{}) {
		t.Fatal("disabled mode has no sessions to end")
	}
}

func countOwner(m *Manager, owner string) int {
	n := 0
	for _, i := range m.Sessions.(Lister).List() {
		if i.Owner == owner {
			n++
		}
	}
	return n
}

// One identity can't fill the store: its oldest session is ended instead, and nobody else's is touched.
func TestAnIdentityAtItsLimitLosesItsOldestSessionNotSomeoneElses(t *testing.T) {
	m := newTestManager(t, okValidator)
	m.MaxSessionsPerIdentity = 3
	other := sessionCookieOf(login(m, "someone-else", nil))

	var cookies []*http.Cookie
	for i := 0; i < 5; i++ {
		time.Sleep(3 * time.Millisecond) // expiry is the login time plus a fixed lifetime: keep the order clear
		c := sessionCookieOf(login(m, "same-token", nil))
		if c == nil {
			t.Fatalf("login %d refused", i)
		}
		cookies = append(cookies, c)
	}
	owner := (&Session{K8sToken: "same-token"}).OwnerKey()
	if n := countOwner(m, owner); n != 3 {
		t.Fatalf("the identity holds %d sessions, want 3", n)
	}
	for i, c := range cookies {
		_, alive := m.Sessions.Get(c.Value)
		if want := i >= 2; alive != want {
			t.Errorf("login %d alive=%v want %v (the oldest must be the ones ended)", i, alive, want)
		}
	}
	if _, ok := m.Sessions.Get(other.Value); !ok {
		t.Fatal("another identity's session was ended")
	}
}

// Successful logins are limited too, per token and per address.
func TestSuccessfulLoginsAreRateLimited(t *testing.T) {
	m := newTestManager(t, okValidator)
	now := time.Now()
	m.limiter.now = func() time.Time { return now }

	for i := 0; i < tokenLoginLimit; i++ {
		if w := login(m, "busy-token", nil); w.Code != http.StatusOK {
			t.Fatalf("login %d: %d", i, w.Code)
		}
	}
	w := login(m, "busy-token", nil)
	if w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") == "" {
		t.Fatalf("one token logging in endlessly: %d", w.Code)
	}
	now = now.Add(failWindow + time.Second)
	if w := login(m, "busy-token", nil); w.Code != http.StatusOK {
		t.Fatalf("after the window: %d", w.Code)
	}

	// many different tokens from one address
	m2 := newTestManager(t, okValidator)
	m2.limiter.now = func() time.Time { return now }
	for i := 0; i < ipLoginLimit; i++ {
		if w := login(m2, fmt.Sprintf("tok-%d", i), nil); w.Code != http.StatusOK {
			t.Fatalf("login %d: %d", i, w.Code)
		}
	}
	if w := login(m2, "one-more", nil); w.Code != http.StatusTooManyRequests {
		t.Fatalf("one address logging in endlessly: %d", w.Code)
	}
	if w := login(m2, "one-more", func(r *http.Request) { r.RemoteAddr = "198.51.100.9:1" }); w.Code != http.StatusOK {
		t.Fatalf("another address is not affected: %d", w.Code)
	}
}

// ---- the shared store: the limits are checked together with the write (VAI-03) ----

func liveSession(i int) *Session {
	return &Session{ID: NewSessionID(), K8sToken: fmt.Sprintf("t%d", i), ExpiresAt: time.Now().Add(time.Hour)}
}

func TestTwoReplicasRacingForTheLastPlaceOnlyOneGetsIt(t *testing.T) {
	fast(t)
	kv := newFakeKV()
	a, b := NewSharedStore(kv, fakeSealer{}), NewSharedStore(kv, fakeSealer{})
	for i := 0; i < maxSharedSessions-1; i++ {
		if err := a.Create(liveSession(i)); err != nil {
			t.Fatal(err)
		}
	}
	// both replicas' own view says there is one place left
	a.refresh(0)
	b.refresh(0)
	var wg sync.WaitGroup
	results := make([]error, 2)
	start := make(chan struct{})
	for i, s := range []*SharedStore{a, b} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			results[i] = s.Create(liveSession(1000 + i))
		}()
	}
	close(start)
	wg.Wait()

	ok, full := 0, 0
	for _, err := range results {
		switch {
		case err == nil:
			ok++
		case errors.Is(err, ErrTooManySessions):
			full++
		default:
			t.Fatalf("unexpected: %v", err)
		}
	}
	if ok != 1 || full != 1 {
		t.Fatalf("succeeded=%d refused=%d, want exactly one of each", ok, full)
	}
	keys := 0
	for k := range kv.data {
		if strings.HasPrefix(k, "s-") {
			keys++
		}
	}
	if keys != maxSharedSessions {
		t.Fatalf("the Secret holds %d sessions, the cap is %d", keys, maxSharedSessions)
	}
}

func TestAnOversizedSessionIsRefusedWithoutAPartialWrite(t *testing.T) {
	fast(t)
	kv := newFakeKV()
	s := NewSharedStore(kv, fakeSealer{})
	huge := &Session{ID: NewSessionID(), K8sToken: strings.Repeat("x", maxSessionBytes+1), ExpiresAt: time.Now().Add(time.Hour)}
	if err := s.Create(huge); !errors.Is(err, ErrSessionTooLarge) {
		t.Fatalf("a huge token: %v", err)
	}
	if len(kv.data) != 0 {
		t.Fatal("a refused session left something in the Secret")
	}
}

// Few sessions, but so big that the Secret would pass its size limit: refused, clearly, before anything is written.
func TestTheSecretsSizeLimitIsAClearRefusal(t *testing.T) {
	fast(t)
	kv := newFakeKV()
	s := NewSharedStore(kv, fakeSealer{})
	big := strings.Repeat("y", 100<<10)
	n := 0
	for ; n < 20; n++ {
		err := s.Create(&Session{ID: NewSessionID(), K8sToken: big, ExpiresAt: time.Now().Add(time.Hour)})
		if errors.Is(err, ErrSessionStoreFull) {
			break
		}
		if err != nil {
			t.Fatalf("session %d: %v", n, err)
		}
	}
	if n == 0 || n >= 20 {
		t.Fatalf("expected the byte limit to be hit after a few big sessions, n=%d", n)
	}
	total := 0
	for k, v := range kv.data {
		total += len(k) + len(v)
	}
	if total > maxSharedBytes {
		t.Fatalf("the Secret holds %d bytes, over the %d limit", total, maxSharedBytes)
	}
}

func TestACreateThatCouldNotBeSavedIsNotRemembered(t *testing.T) {
	fast(t)
	kv := newFakeKV()
	s := NewSharedStore(kv, fakeSealer{})
	kv.setFail(true)
	sess := liveSession(1)
	if err := s.Create(sess); !errors.Is(err, ErrStoreUnavailable) {
		t.Fatalf("store down: %v", err)
	}
	if len(s.snap) != 0 {
		t.Fatal("a login that was not saved is in the replica's view")
	}
}

// A refusal at the limit is reported by the login endpoint, not a crash or a half-made session.
func TestLoginAtTheStoreLimitIsRefusedCleanly(t *testing.T) {
	m := newTestManager(t, okValidator)
	m.UseStore(NewSharedStore(newFakeKV(), fakeSealer{}))
	body, _ := json.Marshal(map[string]string{"token": strings.Repeat("z", maxSessionBytes+10)})
	r := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(string(body)))
	r.RemoteAddr = "203.0.113.7:1"
	w := httptest.NewRecorder()
	m.HandleTokenLogin(w, r)
	if w.Code < 400 || sessionCookieOf(w) != nil {
		t.Fatalf("%d, cookie %v", w.Code, sessionCookieOf(w))
	}
}
