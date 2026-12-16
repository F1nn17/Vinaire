package authn

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

// logoutProvider is an OIDC provider that publishes its keys and signs whatever claims a test asks for.
type logoutProvider struct {
	srv  *httptest.Server
	sign func(claims map[string]any, other bool) string
}

func newLogoutProvider(t *testing.T) *logoutProvider {
	t.Helper()
	mk := func() (*rsa.PrivateKey, jose.Signer) {
		k, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			t.Fatal(err)
		}
		s, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: jose.JSONWebKey{Key: k, KeyID: "k1"}}, (&jose.SignerOptions{}).WithType("JWT"))
		if err != nil {
			t.Fatal(err)
		}
		return k, s
	}
	key, signer := mk()
	_, stranger := mk() // a key the provider does not publish
	p := &logoutProvider{}
	p.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/realms/vinaire/.well-known/openid-configuration":
			_, _ = fmt.Fprintf(w, `{"issuer":%q,"authorization_endpoint":%q,"token_endpoint":%q,"jwks_uri":%q,"id_token_signing_alg_values_supported":["RS256"]}`,
				p.srv.URL+"/realms/vinaire", p.srv.URL+"/auth", p.srv.URL+"/token", p.srv.URL+"/jwks")
		case "/jwks":
			_ = json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, KeyID: "k1", Algorithm: "RS256", Use: "sig"}}})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(p.srv.Close)
	p.sign = func(claims map[string]any, other bool) string {
		s := signer
		if other {
			s = stranger
		}
		raw, err := jwt.Signed(s).Claims(claims).Serialize()
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	return p
}

var jtiSeq int

// logoutToken is a valid logout token for sub/sid; mutate to break it.
func (p *logoutProvider) logoutToken(sub, sid string, mutate func(map[string]any)) string {
	jtiSeq++
	c := map[string]any{
		"iss": p.srv.URL + "/realms/vinaire", "aud": "vinaire", "iat": time.Now().Unix(), "exp": time.Now().Add(2 * time.Minute).Unix(),
		"jti": fmt.Sprintf("jti-%d", jtiSeq), "events": map[string]any{logoutEvent: map[string]any{}},
	}
	if sub != "" {
		c["sub"] = sub
	}
	if sid != "" {
		c["sid"] = sid
	}
	if mutate != nil {
		mutate(c)
	}
	return p.sign(c, false)
}

func logoutManager(t *testing.T) (*Manager, *logoutProvider) {
	t.Helper()
	p := newLogoutProvider(t)
	m := newTokenManager(t)
	if err := m.ConfigureOIDC(context.Background(), http.DefaultClient, p.srv.URL+"/realms/vinaire", "vinaire", "s", "https://v/cb", true); err != nil {
		t.Fatal(err)
	}
	return m, p
}

func addSession(t *testing.T, m *Manager, issuer, sub, sid string) string {
	t.Helper()
	s := &Session{ID: NewSessionID(), K8sToken: "tok", Issuer: issuer, Subject: sub, Sid: sid, ExpiresAt: time.Now().Add(time.Hour)}
	if err := m.Sessions.Create(s); err != nil {
		t.Fatal(err)
	}
	return s.ID
}

func alive(m *Manager, id string) bool { _, ok := m.Sessions.Get(id); return ok }

func TestALogoutTokenEndsOnlyTheSessionsItNames(t *testing.T) {
	m, p := logoutManager(t)
	iss := p.srv.URL + "/realms/vinaire"
	a1 := addSession(t, m, iss, "alice", "sid-a1")
	a2 := addSession(t, m, iss, "alice", "sid-a2")
	b := addSession(t, m, iss, "bob", "sid-b")
	other := addSession(t, m, "https://other/realms/x", "alice", "sid-a1") // same subject and sid, another issuer

	_, n, err := m.BackchannelLogout(context.Background(), p.logoutToken("alice", "sid-a1", nil))
	if err != nil || n != 1 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	if alive(m, a1) || !alive(m, a2) || !alive(m, b) || !alive(m, other) {
		t.Errorf("a1=%v a2=%v b=%v other=%v — only a1 should have ended", alive(m, a1), alive(m, a2), alive(m, b), alive(m, other))
	}
	// a token naming the subject alone ends all of that person's sessions
	if _, n, err = m.BackchannelLogout(context.Background(), p.logoutToken("alice", "", nil)); err != nil || n != 1 {
		t.Fatalf("subject only: n=%d err=%v", n, err)
	}
	if alive(m, a2) || !alive(m, b) || !alive(m, other) {
		t.Error("the subject-only logout touched someone else")
	}
	// a token naming a sid only ends that provider session
	if _, n, err = m.BackchannelLogout(context.Background(), p.logoutToken("", "sid-b", nil)); err != nil || n != 1 || alive(m, b) {
		t.Errorf("sid only: n=%d err=%v alive=%v", n, err, alive(m, b))
	}
}

func TestASessionFromBeforeTheSidWasKeptIsEndedByItsSubjectAndNeverBySidAlone(t *testing.T) {
	m, p := logoutManager(t)
	iss := p.srv.URL + "/realms/vinaire"
	old := addSession(t, m, iss, "alice", "")
	if _, n, err := m.BackchannelLogout(context.Background(), p.logoutToken("", "sid-x", nil)); err != nil || n != 0 || !alive(m, old) {
		t.Errorf("a sid-only token ended a session whose sid is unknown: n=%d err=%v", n, err)
	}
	if _, n, err := m.BackchannelLogout(context.Background(), p.logoutToken("alice", "sid-x", nil)); err != nil || n != 1 || alive(m, old) {
		t.Errorf("sub+sid: n=%d err=%v alive=%v", n, err, alive(m, old))
	}
}

func TestABadLogoutTokenEndsNothing(t *testing.T) {
	m, p := logoutManager(t)
	iss := p.srv.URL + "/realms/vinaire"
	id := addSession(t, m, iss, "alice", "sid-a")
	cases := map[string]string{
		"signed with a key the provider does not publish": p.sign(map[string]any{"iss": iss, "aud": "vinaire", "iat": time.Now().Unix(), "exp": time.Now().Add(time.Minute).Unix(), "jti": "z1", "sub": "alice", "events": map[string]any{logoutEvent: map[string]any{}}}, true),
		"for another audience":                            p.logoutToken("alice", "", func(c map[string]any) { c["aud"] = "someone-else" }),
		"another issuer":                                  p.logoutToken("alice", "", func(c map[string]any) { c["iss"] = "https://evil/realms/vinaire" }),
		"expired":                                         p.logoutToken("alice", "", func(c map[string]any) { c["exp"] = time.Now().Add(-time.Minute).Unix() }),
		"issued long ago":                                 p.logoutToken("alice", "", func(c map[string]any) { c["iat"] = time.Now().Add(-time.Hour).Unix() }),
		"issued in the future":                            p.logoutToken("alice", "", func(c map[string]any) { c["iat"] = time.Now().Add(time.Hour).Unix() }),
		"an ID token (nonce)":                             p.logoutToken("alice", "", func(c map[string]any) { c["nonce"] = "n" }),
		"no events":                                       p.logoutToken("alice", "", func(c map[string]any) { delete(c, "events") }),
		"another event":                                   p.logoutToken("alice", "", func(c map[string]any) { c["events"] = map[string]any{"http://example/other": map[string]any{}} }),
		"neither sub nor sid":                             p.logoutToken("", "", nil),
		"no jti":                                          p.logoutToken("alice", "", func(c map[string]any) { delete(c, "jti") }),
		"not a token":                                     "garbage",
		"empty":                                           "",
	}
	for name, raw := range cases {
		_, n, err := m.BackchannelLogout(context.Background(), raw)
		if !errors.Is(err, ErrLogoutInvalid) || n != 0 {
			t.Errorf("%s: n=%d err=%v, want ErrLogoutInvalid", name, n, err)
		}
	}
	if !alive(m, id) {
		t.Fatal("a refused logout token ended the session")
	}
}

func TestALogoutTokenCannotBeUsedTwice(t *testing.T) {
	m, p := logoutManager(t)
	iss := p.srv.URL + "/realms/vinaire"
	addSession(t, m, iss, "alice", "s1")
	raw := p.logoutToken("alice", "", nil)
	if _, _, err := m.BackchannelLogout(context.Background(), raw); err != nil {
		t.Fatal(err)
	}
	id := addSession(t, m, iss, "alice", "s2") // signed in again
	if _, _, err := m.BackchannelLogout(context.Background(), raw); !errors.Is(err, ErrLogoutInvalid) || !alive(m, id) {
		t.Errorf("a replayed logout token ended the new session: err=%v", err)
	}
}

func TestWithoutAProviderThereIsNothingToLogOutOf(t *testing.T) {
	m := newTokenManager(t)
	if _, _, err := m.BackchannelLogout(context.Background(), "x"); !errors.Is(err, ErrLogoutNotConfigured) {
		t.Errorf("err=%v", err)
	}
}

func TestLogoutEndsSessionsInTheSharedStoreForEveryReplica(t *testing.T) {
	m, p := logoutManager(t)
	kv := newFakeKV()
	m.UseStore(NewSharedStore(kv, fakeSealer{}))
	other := NewSharedStore(kv, fakeSealer{})
	iss := p.srv.URL + "/realms/vinaire"
	id := addSession(t, m, iss, "alice", "sid-1")
	keep := addSession(t, m, iss, "bob", "sid-2")
	if _, ok := other.Get(id); !ok {
		t.Fatal("the second replica doesn't see the session")
	}
	if _, n, err := m.BackchannelLogout(context.Background(), p.logoutToken("alice", "sid-1", nil)); err != nil || n != 1 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	other.refresh(0)
	if _, ok := other.Get(id); ok {
		t.Error("the other replica still honours the session")
	}
	if _, ok := other.Get(keep); !ok {
		t.Error("another person's session ended")
	}
}

func TestTheSidSurvivesTheSharedStore(t *testing.T) {
	st := NewSharedStore(newFakeKV(), fakeSealer{})
	s := &Session{ID: NewSessionID(), K8sToken: "t", Issuer: "i", Subject: "s", Sid: "sid-9", ExpiresAt: time.Now().Add(time.Hour)}
	if err := st.Create(s); err != nil {
		t.Fatal(err)
	}
	got, ok := st.Get(s.ID)
	if !ok || got.Sid != "sid-9" {
		t.Errorf("sid = %q (ok=%v)", got.Sid, ok)
	}
}

func TestMatchingNeverEndsASessionOfAnotherIssuerOrWithoutAName(t *testing.T) {
	s := &Session{Issuer: "i", Subject: "s", Sid: "x"}
	for _, m := range []LogoutMatch{{}, {Issuer: "i"}, {Subject: "s"}, {Issuer: "j", Subject: "s"}, {Issuer: "i", Subject: "t"}, {Issuer: "i", Sid: "y"}} {
		if m.matches(s) {
			t.Errorf("%+v ended a session it should not", m)
		}
	}
}

func FuzzSidFromClaims(f *testing.F) {
	f.Add("sid-1")
	f.Add("")
	f.Fuzz(func(t *testing.T, sid string) {
		got := sidFromClaims(map[string]any{"sid": sid})
		if len(got) > 256 || (got != "" && got != sid) {
			t.Fatalf("sidFromClaims(%q) = %q", sid, got)
		}
	})
}

// A flaky store: the first RevokeMatching fails, then it works.
type flakyRevoker struct {
	Store
	fails int
}

func (f *flakyRevoker) RevokeMatching(m LogoutMatch) (int, error) {
	if f.fails > 0 {
		f.fails--
		return 0, errors.New("the store is down")
	}
	return f.Store.(MatchRevoker).RevokeMatching(m)
}

// The provider retries a 5xx with the very same token (it carries the same jti). A failure of the store must not use the jti up:
// the audit of 2026-12-16 (finding A) found the retry refused as "already used", leaving the person signed in.
func TestARetryAfterAStoreFailureStillEndsTheSession(t *testing.T) {
	m, p := logoutManager(t)
	iss := p.srv.URL + "/realms/vinaire"
	id := addSession(t, m, iss, "alice", "s1")
	m.Sessions = &flakyRevoker{Store: m.Sessions, fails: 1}
	raw := p.logoutToken("alice", "", nil)
	if _, _, err := m.BackchannelLogout(context.Background(), raw); !errors.Is(err, ErrLogoutStore) {
		t.Fatalf("the first attempt should report the store failure, got %v", err)
	}
	if !alive(m, id) {
		t.Fatal("a failed logout ended the session anyway")
	}
	if _, n, err := m.BackchannelLogout(context.Background(), raw); err != nil || n != 1 || alive(m, id) {
		t.Fatalf("the retry with the same token did not end the session: n=%d err=%v alive=%v", n, err, alive(m, id))
	}
	// and a success still uses the token up
	id2 := addSession(t, m, iss, "alice", "s2")
	if _, _, err := m.BackchannelLogout(context.Background(), raw); !errors.Is(err, ErrLogoutInvalid) || !alive(m, id2) {
		t.Fatalf("a token that worked once worked again: %v", err)
	}
}
