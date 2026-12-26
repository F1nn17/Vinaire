package authn

// The boundaries and failure paths the mutation run of Roadmap Phase 137 showed no test would notice (Phase 143).

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/oauth2"
)

// logs collects what is logged while the test runs.
func logs(t *testing.T) func() string {
	t.Helper()
	var mu sync.Mutex
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(writerFunc(func(p []byte) (int, error) {
		mu.Lock()
		defer mu.Unlock()
		return buf.Write(p)
	}), nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	return func() string {
		mu.Lock()
		defer mu.Unlock()
		return buf.String()
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// ---- back-channel logout ----

func TestALogoutMatchWithoutAnIssuerNamesNobody(t *testing.T) {
	s := &Session{Subject: "u", Sid: "s1"}
	for what, m := range map[string]LogoutMatch{"no issuer": {Subject: "u"}, "nothing named": {Issuer: "i"}} {
		if m.matches(s) {
			t.Errorf("%s: matched", what)
		}
	}
	if (LogoutMatch{Subject: "u", Issuer: "i"}).matches(nil) {
		t.Error("no session matched")
	}
}

func TestTheLogoutReplayMemoryIsBoundedAndForgetsOnlyWhatIsOld(t *testing.T) {
	now := time.Now()
	fill := func(n, old int, age time.Duration) *logoutSeen {
		l := &logoutSeen{jtis: map[string]time.Time{}}
		for i := range n {
			at := now
			if i < old {
				at = now.Add(-age)
			}
			l.jtis[NewSessionID()] = at
		}
		return l
	}
	// full: the old ones are dropped, the fresh ones remembered
	l := fill(logoutSeenMax, 10, 2*logoutMaxAge)
	l.jtis["fresh"] = now
	delete(l.jtis, anyKeyBut(l.jtis, "fresh", now))
	if !l.first("new", now) || l.first("fresh", now) {
		t.Error("a full memory forgot a fresh token id")
	}
	if len(l.jtis) != logoutSeenMax-10+1 {
		t.Errorf("after purging, %d remembered", len(l.jtis))
	}
	// one below full: nothing is purged
	l = fill(logoutSeenMax-1, 10, 2*logoutMaxAge)
	l.first("new", now)
	if len(l.jtis) != logoutSeenMax {
		t.Errorf("below the limit %d are remembered", len(l.jtis))
	}
	// full of entries exactly at the age limit: none is old enough, so the memory is cleared to stay bounded
	// an entry exactly at the age limit is still usable: only the older ones are dropped
	l = fill(logoutSeenMax, logoutSeenMax, logoutMaxAge)
	n := 0
	for k := range l.jtis {
		if n++; n > 10 {
			break
		}
		l.jtis[k] = now.Add(-2 * logoutMaxAge)
	}
	l.first("new", now)
	if len(l.jtis) != logoutSeenMax-10+1 {
		t.Errorf("entries at the age limit were dropped: %d left", len(l.jtis))
	}
	l = fill(logoutSeenMax, logoutSeenMax, logoutMaxAge)
	l.first("new", now)
	if len(l.jtis) != 1 {
		t.Errorf("a memory full of usable entries holds %d after one more", len(l.jtis))
	}
}

// anyKeyBut picks a key with a fresh time, so that adding one did not leave the map over the limit.
func anyKeyBut(m map[string]time.Time, not string, at time.Time) string {
	for k, t := range m {
		if k != not && t.Equal(at) {
			return k
		}
	}
	return ""
}

func TestALogoutTokenIDMayBeUsedAgainOnlyAfterItsAge(t *testing.T) {
	now := time.Now()
	l := &logoutSeen{}
	if !l.first("a", now) {
		t.Fatal("a new id was refused")
	}
	if l.first("a", now.Add(logoutMaxAge)) {
		t.Error("an id was accepted again at exactly the age limit")
	}
	if !l.first("a", now.Add(logoutMaxAge+time.Nanosecond)) {
		t.Error("an id older than the limit is still refused")
	}
}

func TestProviderIdentifiersHaveALengthLimit(t *testing.T) {
	at, over := strings.Repeat("s", 256), strings.Repeat("s", 257)
	if got := sidFromClaims(map[string]any{"sid": at}); got != at {
		t.Error("a sid of 256 characters was dropped")
	}
	if got := sidFromClaims(map[string]any{"sid": over}); got != "" {
		t.Error("a sid of 257 characters was kept")
	}
	m, p := logoutManager(t)
	ctx := context.Background()
	with := func(jti string) string { return p.logoutToken("u", "", func(c map[string]any) { c["jti"] = jti }) }
	if _, _, err := m.BackchannelLogout(ctx, with(at)); err != nil {
		t.Errorf("a jti of 256 characters: %v", err)
	}
	if _, _, err := m.BackchannelLogout(ctx, with(over)); !errors.Is(err, ErrLogoutInvalid) {
		t.Errorf("a jti of 257 characters: %v", err)
	}
	for what, c := range map[string]struct {
		raw     string
		tooLong bool
	}{"empty": {"", true}, "at the limit": {strings.Repeat("a", 16<<10), false}, "over": {strings.Repeat("a", 16<<10+1), true}} {
		_, _, err := m.BackchannelLogout(ctx, c.raw)
		if !errors.Is(err, ErrLogoutInvalid) || strings.Contains(err.Error(), "missing or too long") != c.tooLong {
			t.Errorf("%s: %v", what, err)
		}
	}
}

// ---- groups and names ----

func TestScopeAndGroupLimitsAreInclusive(t *testing.T) {
	ten := "a b c d e f g h i j"
	if got, err := ParseExtraScopes(ten); err != nil || len(got) != 10 {
		t.Errorf("ten scopes: %v %v", got, err)
	}
	if _, err := ParseExtraScopes(ten + " k"); err == nil {
		t.Error("eleven scopes accepted")
	}
	longest := strings.Repeat("g", maxGroupName)
	got := GroupsFromClaims(map[string]any{"groups": []any{longest, longest + "g", "a b", "bad\x1f", "bad\x7f"}}, "")
	if strings.Join(got, "|") != "a b|"+longest {
		t.Errorf("groups: %q", got)
	}
}

func TestAUsernameClaimNameHasALengthAndACharacterSet(t *testing.T) {
	for _, ok := range []string{strings.Repeat("a", 64), "az", "AZ", "09", "https://x.example/n_a-m.e"} {
		if !ValidUsernameClaim(ok) {
			t.Errorf("%q refused", ok)
		}
	}
	for _, bad := range []string{strings.Repeat("a", 65), "a b", "a{", "a`", "a@", "a["} {
		if ValidUsernameClaim(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
}

// ---- transport, limits per identity, lookups ----

func TestALoopbackHostNameDoesNotMakeARemoteConnectionSecure(t *testing.T) {
	m := newTokenManager(t)
	r := httptest.NewRequest("GET", "http://localhost/", nil)
	r.RemoteAddr = "203.0.113.7:1"
	if m.SecureTransport(r) {
		t.Error("a remote peer claiming to be localhost counted as secure")
	}
	r.RemoteAddr = "127.0.0.1" // no port: cannot be split, so not trusted
	if m.SecureTransport(r) {
		t.Error("an unparsable peer counted as secure")
	}
}

func TestAnIdentityAtItsLimitLosesExactlyTheOldestSession(t *testing.T) {
	m := newTokenManager(t)
	m.MaxSessionsPerIdentity = 2
	var ids []string
	for i := range 3 {
		s := &Session{ID: NewSessionID(), K8sToken: "same", ExpiresAt: time.Now().Add(time.Duration(i+1) * time.Hour)}
		if err := m.create(s); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, s.ID)
	}
	if alive(m, ids[0]) || !alive(m, ids[1]) || !alive(m, ids[2]) {
		t.Errorf("alive: %v %v %v", alive(m, ids[0]), alive(m, ids[1]), alive(m, ids[2]))
	}
}

type refusingLister struct{ *MemoryStore }

func (refusingLister) Revoke(string) (bool, error) { return false, errors.New("api down") }

func TestAnOldSessionThatCannotBeEndedIsReported(t *testing.T) {
	m := newTokenManager(t)
	m.MaxSessionsPerIdentity = 1
	out := logs(t)
	m.Sessions = refusingLister{NewMemoryStore()}
	for range 2 {
		if err := m.create(&Session{ID: NewSessionID(), K8sToken: "same", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
			t.Fatal(err)
		}
	}
	if !strings.Contains(out(), "couldn't end an old session") || strings.Contains(out(), "ended the oldest session") {
		t.Errorf("log: %s", out())
	}
}

func deadlineIn(t *testing.T, ctx context.Context, want time.Duration) {
	t.Helper()
	d, ok := ctx.Deadline()
	if !ok || time.Until(d) > want || time.Until(d) < want-2*time.Second {
		t.Errorf("deadline in %v (set: %v), want about %v", time.Until(d), ok, want)
	}
}

func TestCallsToTheClusterAtSignInHaveADeadline(t *testing.T) {
	asked := 0
	m := newTestManager(t, func(ctx context.Context, _ string) error { asked++; deadlineIn(t, ctx, 15*time.Second); return nil })
	m.ResolveUsername = func(ctx context.Context, _ string) string { asked++; deadlineIn(t, ctx, 10*time.Second); return "u" }
	if w := login(m, "tkn", nil); w.Code != http.StatusOK || asked != 2 {
		t.Fatalf("login: %d, asked %d", w.Code, asked)
	}
}

// ---- manager settings ----

func TestStaleSettingsMatterOnlyWhereThereIsASignIn(t *testing.T) {
	m := newTokenManager(t)
	stale := false
	m.SettingsStale = func() bool { return stale }
	if m.SettingsStaleNow() {
		t.Error("fresh settings reported stale")
	}
	stale = true
	if !m.SettingsStaleNow() {
		t.Error("stale settings not reported")
	}
	m.Mode = ModeDisabled
	if m.SettingsStaleNow() {
		t.Error("sign-in is off: nothing is refused")
	}
}

func TestTheTokenSignInPolicy(t *testing.T) {
	m := newTokenManager(t)
	m.SetTokenLoginPolicy(true)
	if m.TokenLoginBlockedByPolicy() {
		t.Error("allowed by policy, reported blocked")
	}
	m.SetTokenLoginPolicy(false)
	if !m.TokenLoginBlockedByPolicy() {
		t.Error("turned off with no Keycloak here: nobody can sign in")
	}
	m.BreakGlassTokenLogin = true
	if m.TokenLoginBlockedByPolicy() {
		t.Error("break-glass keeps the token sign-in")
	}
	m.BreakGlassTokenLogin = false
	m.oidc = &oidcClient{}
	if m.TokenLoginBlockedByPolicy() {
		t.Error("Keycloak sign-in is running: that is the way in")
	}
	m.oidc, m.Mode = nil, ModeOIDC
	if m.TokenLoginBlockedByPolicy() {
		t.Error("outside token mode the saved policy does not apply")
	}
	m.tokenLoginOff = false
	m.SetTokenLoginPolicy(false)
	if m.tokenLoginOff {
		t.Error("the policy was recorded outside token mode")
	}
}

func TestABlankTokenIsRefusedBeforeItIsChecked(t *testing.T) {
	m := newTestManager(t, func(context.Context, string) error { t.Error("a blank token was sent to the cluster"); return nil })
	for _, tok := range []string{"", "   "} {
		if w := login(m, tok, nil); w.Code != http.StatusBadRequest {
			t.Errorf("%q: %d", tok, w.Code)
		}
	}
}

func TestRetryAfterSaysHowLongToWait(t *testing.T) {
	now := time.Now()
	m := newTestManager(t, func(context.Context, string) error { return ErrInvalidToken })
	m.limiter.now = func() time.Time { return now }
	for range tokenFailLimit {
		login(m, "wrong", nil)
	}
	if w := login(m, "wrong", nil); w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") != "61" {
		t.Errorf("blocked: %d Retry-After %q", w.Code, w.Header().Get("Retry-After"))
	}
	m = newTestManager(t, func(context.Context, string) error { return nil })
	m.limiter.now = func() time.Time { return now }
	var w *httptest.ResponseRecorder
	for range tokenLoginLimit + 1 {
		w = login(m, "good", nil)
	}
	if w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") != "601" {
		t.Errorf("too many logins: %d Retry-After %q", w.Code, w.Header().Get("Retry-After"))
	}
}

// ---- OIDC plumbing ----

func TestTheProvidersHTTPClientIsUsedWhenThereIsOne(t *testing.T) {
	hc := &http.Client{}
	ctx := context.Background()
	if (&oidcClient{}).ctx(ctx) != ctx {
		t.Error("no client: the context is unchanged")
	}
	if got := (&oidcClient{hc: hc}).ctx(ctx).Value(oauth2.HTTPClient); got != hc {
		t.Errorf("the guarded client is not carried: %v", got)
	}
	p := fakeProvider(t)
	n := 0
	counting := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) { n++; return http.DefaultTransport.RoundTrip(r) })}
	if _, err := newOIDCClient(ctx, counting, p.URL+"/realms/vinaire", "vinaire", "s", "https://v/cb"); err != nil || n == 0 {
		t.Errorf("discovery did not go through the guarded client: %v, %d requests", err, n)
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestTheOIDCRoutesAreClosedWhenSignInIsOff(t *testing.T) {
	m := newTokenManager(t)
	for name, h := range map[string]http.HandlerFunc{"login": m.HandleOIDCLogin, "callback": m.handleOIDCCallback} {
		for _, mode := range []Mode{ModeToken, ModeDisabled} {
			m.Mode, m.oidc = mode, nil
			if mode == ModeDisabled {
				m.oidc = &oidcClient{}
			}
			w := httptest.NewRecorder()
			h(w, httptest.NewRequest("GET", "/", nil))
			if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "not enabled") {
				t.Errorf("%s in mode %s: %d %s", name, mode, w.Code, w.Body)
			}
		}
	}
}

func TestTheLoginStateCookieIsRemoved(t *testing.T) {
	w := httptest.NewRecorder()
	clearOIDCPendingCookie(w, oidcPendingCookie, true)
	c := w.Result().Cookies()
	if len(c) != 1 || c[0].Name != oidcPendingCookie || c[0].MaxAge >= 0 || !c[0].Secure || !c[0].HttpOnly {
		t.Errorf("cookie: %+v", c)
	}
}

// ---- sessions ----

func TestAnOwnerKeyNeedsBothIssuerAndSubject(t *testing.T) {
	for _, s := range []*Session{{Issuer: "i", K8sToken: "t"}, {Subject: "s", K8sToken: "t"}} {
		if !strings.HasPrefix(s.OwnerKey(), "token:") {
			t.Errorf("%+v: %s", s, s.OwnerKey())
		}
	}
}

func TestRevokingNeedsAtLeastEightCharactersOfTheReference(t *testing.T) {
	fast(t)
	for name, st := range map[string]interface {
		Store
		Lister
	}{"memory": NewMemoryStore(), "shared": NewSharedStore(newFakeKV(), fakeSealer{})} {
		s := liveSession(1)
		if err := st.Create(s); err != nil {
			t.Fatal(err)
		}
		ref := Ref(s.ID)
		for _, bad := range []string{"", ref[:7], "0000000000000000000000"} {
			if ok, err := st.Revoke(bad); ok || err != nil {
				t.Errorf("%s: %q revoked something (%v)", name, bad, err)
			}
		}
		if ok, err := st.Revoke(ref[:8]); !ok || err != nil {
			t.Errorf("%s: eight characters: %v %v", name, ok, err)
		}
	}
}

// ---- login limiter ----

func TestTheLimiterDropsOnlyWhatIsIdleAndUnblocked(t *testing.T) {
	now := time.Now()
	l := newLoginLimiter()
	l.now = func() time.Time { return now }
	old := now.Add(-failWindow - time.Second)
	m := map[string]*attempts{
		"idle":     {lastSeen: old},
		"at-limit": {lastSeen: now.Add(-failWindow)},
		"blocked":  {lastSeen: old, blockedUntil: now.Add(time.Minute)},
		"recent":   {lastSeen: now},
	}
	l.pruneLocked(m)
	if len(m) != 3 || m["idle"] != nil {
		t.Errorf("kept: %v", m)
	}
}

func TestTheLimiterStaysBounded(t *testing.T) {
	now := time.Now()
	l := newLoginLimiter()
	l.now = func() time.Time { return now }
	fill := func(n int, seen time.Time) map[string]*attempts {
		m := map[string]*attempts{}
		for i := range n {
			m[tokenKey(strings.Repeat("k", 1)+string(rune(i))+"-"+time.Duration(i).String())] = &attempts{lastSeen: seen}
		}
		return m
	}
	idle := now.Add(-2 * failWindow)
	m := fill(maxTracked, idle)
	l.get(m, "new")
	if len(m) != 1 {
		t.Errorf("a full map of idle entries holds %d", len(m))
	}
	m = fill(maxTracked-1, idle)
	l.get(m, "new")
	if len(m) != maxTracked {
		t.Errorf("below the limit nothing is pruned: %d", len(m))
	}
	m = fill(maxTracked, now) // nothing can be pruned: the map is cleared
	l.get(m, "new")
	if len(m) != 1 {
		t.Errorf("a full map of recent entries holds %d", len(m))
	}
	m = fill(maxTracked, now)
	for k := range m {
		m[k].lastSeen = idle
		break
	}
	l.pruneLocked(m)
	if len(m) != maxTracked-1 {
		t.Errorf("pruning that made room cleared the rest: %d", len(m))
	}
}

func TestTheFailureWindowIncludesItsLastInstant(t *testing.T) {
	now := time.Now()
	l := newLoginLimiter()
	l.now = func() time.Time { return now }
	for range tokenFailLimit - 1 {
		l.fail("a", "t")
	}
	now = now.Add(failWindow)
	l.fail("a", "t")
	if ok, _ := l.allowed("b", "t"); ok {
		t.Error("the failure at the end of the window was counted in a new one")
	}
	// successful logins are counted in a window of the same shape
	now = time.Now()
	for range tokenLoginLimit {
		l.recordSuccess("c", "u")
	}
	now = now.Add(failWindow)
	// at the last instant there is nothing left to wait for, and it is still the same window
	if ok, _ := l.recordSuccess("c", "u"); !ok || l.okToken["u"].fails != tokenLoginLimit {
		t.Errorf("a new window started at its last instant: %v %d", ok, l.okToken["u"].fails)
	}
}

func TestABlockNeverGrowsPastItsCap(t *testing.T) {
	now := time.Now()
	for _, blocks := range []int{0, 4, 10, 40, 63, 80} {
		l := newLoginLimiter()
		l.now = func() time.Time { return now }
		l.byToken["t"] = &attempts{blocks: blocks, fails: tokenFailLimit - 1, windowStart: now}
		l.fail("a", "t")
		got := l.byToken["t"].blockedUntil.Sub(now)
		want := maxBlock
		if blocks == 0 {
			want = baseBlock
		}
		if got != want {
			t.Errorf("after %d blocks the next lasts %v, want %v", blocks, got, want)
		}
	}
}

// ---- renewal ----

func TestTheRenewalTimings(t *testing.T) {
	if got := renewSaveBackoff; len(got) != 4 || got[0] != 500*time.Millisecond || got[1] != time.Second || got[2] != 2*time.Second || got[3] != 4*time.Second {
		t.Errorf("save backoff: %v", got)
	}
	if renewSaveWorstCase() != renewSaveBudget+2*storeCallTimeout {
		t.Errorf("worst case: %v", renewSaveWorstCase())
	}
	if renewLeaseMargin != 10*time.Second || renewWait != 20*time.Second || renewWaitStep != 150*time.Millisecond {
		t.Errorf("lease margin %v, wait %v, step %v", renewLeaseMargin, renewWait, renewWaitStep)
	}
	if snapshotTTL != 3*time.Second || missRefreshGap != 500*time.Millisecond {
		t.Errorf("snapshot %v, miss gap %v", snapshotTTL, missRefreshGap)
	}
}

type unavailableStore struct {
	*MemoryStore
	calls int
}

func (u *unavailableStore) Update(*Session) error { u.calls++; return ErrStoreUnavailable }

func TestARenewalStopsRetryingTheSaveWhenItsBudgetIsSpent(t *testing.T) {
	backoff, budget := renewSaveBackoff, renewSaveBudget
	t.Cleanup(func() { renewSaveBackoff, renewSaveBudget = backoff, budget })
	renewSaveBackoff, renewSaveBudget = []time.Duration{100 * time.Millisecond, 100 * time.Millisecond, 100 * time.Millisecond}, 150*time.Millisecond
	m := newTokenManager(t)
	u := &unavailableStore{MemoryStore: NewMemoryStore()}
	m.Sessions = u
	if err := m.saveRenewed(&Session{}); !errors.Is(err, ErrStoreUnavailable) || u.calls != 2 {
		t.Errorf("%v after %d calls, want 2", err, u.calls)
	}
}

func TestASessionIsDueOnlyWithARefreshTokenAndACredentialAboutToEnd(t *testing.T) {
	now := time.Now()
	lead := time.Minute
	for what, c := range map[string]struct {
		s    Session
		want bool
	}{
		"due":              {Session{RefreshToken: "r", TokenExpiresAt: now.Add(time.Second)}, true},
		"exactly the lead": {Session{RefreshToken: "r", TokenExpiresAt: now.Add(lead)}, false},
		"plenty left":      {Session{RefreshToken: "r", TokenExpiresAt: now.Add(time.Hour)}, false},
		"no refresh token": {Session{TokenExpiresAt: now.Add(time.Second)}, false},
		"no token expiry":  {Session{RefreshToken: "r"}, false},
	} {
		if got := needsRenewal(&c.s, now, lead); got != c.want {
			t.Errorf("%s: %v", what, got)
		}
	}
}

func TestOnlyTheProvidersNoIsARefusal(t *testing.T) {
	answer := func(code string, status int, body string) error {
		e := &oauth2.RetrieveError{ErrorCode: code, Body: []byte(body)}
		if status != 0 {
			e.Response = &http.Response{StatusCode: status}
		}
		return e
	}
	for what, c := range map[string]struct {
		err  error
		want bool
	}{
		"invalid_grant":           {answer("invalid_grant", 0, ""), true},
		"unauthorized_client":     {answer("unauthorized_client", 0, ""), true},
		"invalid_client":          {answer("invalid_client", 0, ""), true},
		"another code, no answer": {answer("server_error", 0, ""), false},
		"399":                     {answer("", 399, ""), false},
		"400":                     {answer("", 400, ""), true},
		"499":                     {answer("", 499, ""), true},
		"500":                     {answer("", 500, ""), false},
		"4xx, temporary":          {answer("", 429, "temporarily_unavailable"), false},
		"not an answer at all":    {errors.New("dial"), false},
	} {
		if got := isRefusal(c.err); got != c.want {
			t.Errorf("%s: %v", what, got)
		}
	}
}

type updateErrStore struct {
	*MemoryStore
	err error
}

func (u updateErrStore) Update(*Session) error { return u.err }

func TestKeepingACredentialStillSavesTheRotatedRefreshToken(t *testing.T) {
	m := newTokenManager(t)
	old, next := &Session{ID: "a"}, &Session{ID: "a", RefreshToken: "new"}
	for what, c := range map[string]struct {
		err  error
		want *Session
	}{"saved": {nil, next}, "not saved": {errors.New("no"), old}, "ended meanwhile": {ErrNoSession, nil}} {
		m.Sessions = updateErrStore{NewMemoryStore(), c.err}
		if got := m.keep(old, next, true); got != c.want {
			t.Errorf("%s: got %+v", what, got)
		}
	}
}

// A renewal the shared store has no room for keeps the stored credential, and says so to the operator.
func TestARenewalThatDoesNotFitTheStoreIsReportedAsSuch(t *testing.T) {
	for _, full := range []error{ErrSessionTooLarge, ErrSessionStoreFull} {
		f := newRenewalFixture(t)
		f.dueIn(t, time.Minute)
		out := logs(t)
		sess, _ := f.m.Sessions.Get(f.id)
		f.m.Sessions = updateErrStore{f.m.Sessions.(*MemoryStore), full}
		if got := f.m.renew(context.Background(), sess); got != sess {
			t.Errorf("%v: the session changed", full)
		}
		if !strings.Contains(out(), "does not fit the shared store") {
			t.Errorf("%v: log %s", full, out())
		}
	}
}

func TestARefreshAnswerWithoutAnIDToken(t *testing.T) {
	// with a broker the credential comes from the cluster: the renewal goes on
	f := newRenewalFixture(t)
	f.ctl.set(func(c *providerControl) { c.noIDToken = true })
	f.dueIn(t, time.Minute)
	if s, ok := f.m.Authenticate(f.request()); !ok || s.K8sToken != "renewed-1" {
		t.Fatalf("with a broker: %v %+v", ok, s)
	}
	// without one the ID token was the credential: nothing to renew with, the session ends
	f = newRenewalFixture(t)
	f.ctl.set(func(c *providerControl) { c.noIDToken = true })
	f.m.SetIdentityBroker(nil)
	f.dueIn(t, time.Minute)
	if _, ok := f.m.Authenticate(f.request()); ok {
		t.Fatal("without a broker the session went on with no new credential")
	}
}

func TestEveryRenewalOutcomeIsCounted(t *testing.T) {
	var got []string
	f := newRenewalFixture(t)
	f.m.Hooks.Renewal = func(r string) { got = append(got, r) }
	s, _ := f.m.Sessions.Get(f.id)
	f.m.renew(context.Background(), s)
	f.m.DisableOIDC()
	f.m.renew(context.Background(), s)
	f = newRenewalFixture(t)
	f.m.Hooks.Renewal = func(r string) { got = append(got, r) }
	f.ctl.set(func(c *providerControl) { c.refresh = "invalid_grant" })
	s, _ = f.m.Sessions.Get(f.id)
	f.m.renew(context.Background(), s)
	if strings.Join(got, ",") != "renewed,unchanged,ended" {
		t.Errorf("outcomes: %v", got)
	}
}

// ---- sign-in outcomes ----

func TestASignInIsCountedByItsStatus(t *testing.T) {
	for status, want := range map[int]string{0: "ok", 199: "error", 200: "ok", 302: "ok", 399: "ok", 400: "error", 401: "denied", 403: "denied", 429: "throttled", 500: "error"} {
		if got := loginResult(status); got != want {
			t.Errorf("%d: %q, want %q", status, got, want)
		}
	}
	m := &Manager{}
	var got []string
	run := func(h http.HandlerFunc) {
		m.observeLogin("token", h, httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))
	}
	run(func(http.ResponseWriter, *http.Request) {}) // no hook: just served
	m.Hooks.Login = func(_, r string) { got = append(got, r) }
	run(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(401); w.WriteHeader(200) })
	run(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("x")); w.WriteHeader(500) })
	run(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(429); _, _ = w.Write([]byte("x")) })
	run(func(http.ResponseWriter, *http.Request) {})
	if strings.Join(got, ",") != "denied,ok,throttled,ok" {
		t.Errorf("results: %v", got)
	}
}

// ---- the shared store ----

type sizedKV struct {
	*fakeKV
	n, b int
}

func (s sizedKV) Limits() (int, int) { return s.n, s.b }

func TestAStoresOwnLimitsAreUsedOnlyWhenBothAreGiven(t *testing.T) {
	for _, c := range []struct{ n, b, wantN, wantB int }{
		{5, 6, 5, 6}, {0, 6, maxSharedSessions, maxSharedBytes}, {5, 0, maxSharedSessions, maxSharedBytes},
	} {
		s := NewSharedStore(sizedKV{newFakeKV(), c.n, c.b}, fakeSealer{})
		if s.maxSessions != c.wantN || s.maxBytes != c.wantB {
			t.Errorf("limits %d/%d gave %d/%d", c.n, c.b, s.maxSessions, s.maxBytes)
		}
	}
}

func TestAStoredSessionIsReadBackAsItWasWritten(t *testing.T) {
	s := NewSharedStore(newFakeKV(), fakeSealer{})
	exp := time.Now().Add(time.Hour)
	blob, err := encodeSession(&Session{K8sToken: "t", ExpiresAt: exp})
	if err != nil {
		t.Fatal(err)
	}
	got, ok := s.decode(fakeSealer{}.Seal(blob), time.Now())
	if !ok || !got.TokenExpiresAt.IsZero() || !got.ValidatedAt.IsZero() {
		t.Errorf("unset times must stay unset: %v %+v", ok, got)
	}
	for what, plain := range map[string]string{"no token": `{"e":99999999999}`, "not JSON": `{`, "expired": `{"t":"x","e":1}`} {
		if _, ok := s.decode(fakeSealer{}.Seal([]byte(plain)), time.Now()); ok {
			t.Errorf("%s: accepted", what)
		}
	}
}

// sealedSize finds the token length that seals to exactly n bytes.
func sessionSealingTo(t *testing.T, n int) *Session {
	t.Helper()
	s := &Session{ID: NewSessionID(), K8sToken: "x", ExpiresAt: time.Now().Add(time.Hour)}
	blob, err := encodeSession(s)
	if err != nil {
		t.Fatal(err)
	}
	s.K8sToken = strings.Repeat("x", 1+n-len(fakeSealer{}.Seal(blob)))
	return s
}

func TestASessionOfExactlyTheMaximumSizeIsKept(t *testing.T) {
	fast(t)
	s := NewSharedStore(newFakeKV(), fakeSealer{})
	sess := sessionSealingTo(t, maxSessionBytes)
	if err := s.Create(sess); err != nil {
		t.Fatalf("login: %v", err)
	}
	if err := s.Update(sess); err != nil {
		t.Fatalf("renewal: %v", err)
	}
	if err := s.Create(sessionSealingTo(t, maxSessionBytes+1)); !errors.Is(err, ErrSessionTooLarge) {
		t.Fatalf("one byte over: %v", err)
	}
}

func used(kv *fakeKV, except string) int {
	n := 0
	for k, v := range kv.data {
		if k != except {
			n += len(k) + len(v)
		}
	}
	return n
}

func TestTheByteBudgetIsExact(t *testing.T) {
	fast(t)
	kv := newFakeKV()
	kv.data["l-other"] = []byte("holder|1")
	s := NewSharedStore(kv, fakeSealer{})
	sess := sessionSealingTo(t, 500)
	key := storeKey(sess.ID)
	need := used(kv, "") + len(key) + 500
	s.maxBytes = need - 1
	if err := s.Create(sess); !errors.Is(err, ErrSessionStoreFull) {
		t.Fatalf("login with one byte too little: %v", err)
	}
	s.maxBytes = need
	if err := s.Create(sess); err != nil {
		t.Fatalf("login that fits exactly: %v", err)
	}
	if err := s.Update(sess); err != nil {
		t.Fatalf("renewal that fits exactly: %v", err)
	}
	s.maxBytes = need - 1
	if err := s.Update(sess); !errors.Is(err, ErrSessionStoreFull) {
		t.Fatalf("renewal with one byte too little: %v", err)
	}

	// login blocks are held to the same budget
	out := logs(t)
	blocked := blockKey("ip:1")
	need = used(kv, "") + len(blocked) + len(fakeSealer{}.Seal(make([]byte, 8)))
	s.maxBytes = need - 1
	s.ShareBlock("ip:1", time.Now().Add(time.Minute))
	if _, ok := kv.data[blocked]; ok || strings.Contains(out(), "couldn't share a login block") {
		t.Fatalf("a full store took a block, or called it a failure: %s", out())
	}
	s.maxBytes = need
	s.ShareBlock("ip:1", time.Now().Add(time.Minute))
	if _, ok := kv.data[blocked]; !ok {
		t.Fatal("a block that fits exactly was not stored")
	}
}

type countingKV struct {
	*fakeKV
	snapshots int
}

func (c *countingKV) Snapshot(ctx context.Context) (map[string][]byte, error) {
	c.snapshots++
	return c.fakeKV.Snapshot(ctx)
}

func TestAnUnknownCookieForcesOneLookAndNoMoreForAWhile(t *testing.T) {
	ttl, gap := snapshotTTL, missRefreshGap
	t.Cleanup(func() { snapshotTTL, missRefreshGap = ttl, gap })
	snapshotTTL, missRefreshGap = time.Hour, time.Hour
	kv := &countingKV{fakeKV: newFakeKV()}
	a := NewSharedStore(kv, fakeSealer{})
	a.refresh(snapshotTTL)
	other := liveSession(1)
	if err := NewSharedStore(kv.fakeKV, fakeSealer{}).Create(other); err != nil {
		t.Fatal(err)
	}
	if _, ok := a.Get(other.ID); !ok {
		t.Fatal("a login on another replica was not looked for")
	}
	before := kv.snapshots
	a.Get("junk")
	a.Get("junk")
	if kv.snapshots != before {
		t.Errorf("junk cookies cost %d reads", kv.snapshots-before)
	}
}

func TestAStoreThatCannotBeReadIsReportedOnce(t *testing.T) {
	out := logs(t)
	kv := newFakeKV()
	kv.setFail(true)
	s := NewSharedStore(kv, fakeSealer{})
	s.load()
	s.load()
	if n := strings.Count(out(), "couldn't read it"); n != 1 {
		t.Errorf("warned %d times", n)
	}
}

func TestStoreFailuresAtSignOutAndReleaseAreLogged(t *testing.T) {
	fast(t)
	out := logs(t)
	kv := newFakeKV()
	s := NewSharedStore(kv, fakeSealer{})
	sess := liveSession(1)
	if err := s.Create(sess); err != nil {
		t.Fatal(err)
	}
	release, ok, err := s.AcquireRenewal(sess.ID, time.Minute)
	if !ok || err != nil {
		t.Skipf("the fake store gave no lease: %v", err)
	}
	release()
	s.Delete(sess.ID)
	if strings.Contains(out(), "couldn't") {
		t.Fatalf("working calls were logged as failures: %s", out())
	}
	release, _, _ = s.AcquireRenewal(sess.ID, time.Minute)
	kv.failRemove = true
	s.kv = failingRelease{kv}
	release, _, _ = s.AcquireRenewal(sess.ID, time.Minute)
	release()
	s.Delete(sess.ID)
	for _, want := range []string{"couldn't release a renewal lease", "couldn't remove a session"} {
		if !strings.Contains(out(), want) {
			t.Errorf("not logged: %s", want)
		}
	}
}

type failingRelease struct{ *fakeKV }

func (failingRelease) Claim(context.Context, string, string, time.Duration) (bool, error) {
	return true, nil
}
func (failingRelease) Release(context.Context, string, string) error { return errors.New("api down") }

// contextKV answers as a real store does: nothing once the caller's deadline has passed.
type contextKV struct{ *fakeKV }

func (k contextKV) Snapshot(ctx context.Context) (map[string][]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return k.fakeKV.Snapshot(ctx)
}

func (k contextKV) Remove(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return k.fakeKV.Remove(ctx, key)
}

func TestTheJanitorGivesItsPassTimeToRun(t *testing.T) {
	fast(t)
	kv := newFakeKV()
	s := NewSharedStore(contextKV{kv}, fakeSealer{})
	kv.data["s-unreadable"] = []byte("another key's")
	s.sweep(context.Background())
	if _, ok := kv.data["s-unreadable"]; ok {
		t.Fatal("the pass removed nothing: its deadline must not have passed before it started")
	}
}

func TestTheJanitorRemovesOnlyWhatCanNeverBeUsedAgain(t *testing.T) {
	fast(t)
	kv := newFakeKV()
	s := NewSharedStore(kv, fakeSealer{})
	live := liveSession(1)
	if err := s.Create(live); err != nil {
		t.Fatal(err)
	}
	gone, _ := encodeSession(&Session{K8sToken: "t", ExpiresAt: time.Now().Add(-time.Hour)})
	kv.data["s-expired"] = fakeSealer{}.Seal(gone)
	kv.data["s-unreadable"] = []byte("another key's")
	s.ShareBlock("ip:live", time.Now().Add(time.Hour))
	s.ShareBlock("ip:old", time.Now().Add(-time.Hour))
	kv.data["l-lease"] = []byte("x")
	kv.data["other"] = []byte("x")
	s.sweep(context.Background())
	for k, want := range map[string]bool{storeKey(live.ID): true, "s-expired": false, "s-unreadable": false,
		blockKey("ip:live"): true, blockKey("ip:old"): false, "l-lease": true, "other": true} {
		if _, ok := kv.data[k]; ok != want {
			t.Errorf("%s: present %v, want %v", k, ok, want)
		}
	}
	kv.setFail(true)
	s.sweep(context.Background()) // a store that cannot be read is left for the next pass
}

type budgetKV struct {
	*fakeKV
	done, present bool
	err           error
}

func (b budgetKV) TryInsert(context.Context, string, []byte, int, int) (bool, error) {
	return b.done, b.err
}
func (b budgetKV) TryReplace(context.Context, string, []byte, int) (bool, bool, error) {
	return b.present, b.done, b.err
}

func TestTheCountersDecideAWriteOrLeaveItToTheExactPath(t *testing.T) {
	build := func(map[string][]byte) ([]byte, error) { return []byte("exact"), nil }
	ctx := context.Background()
	down := errors.New("down")
	for what, c := range map[string]struct {
		done  bool
		err   error
		exact bool
	}{"counters took it": {true, nil, false}, "counters failed": {false, down, false}, "counters say full": {false, nil, true}} {
		kv := newFakeKV()
		kv.data["k"] = []byte("old")
		s := NewSharedStore(budgetKV{fakeKV: kv, done: c.done, present: true, err: c.err}, fakeSealer{})
		if err := s.insertInStore(ctx, "n", nil, build); !errors.Is(err, c.err) {
			t.Errorf("%s, insert: %v", what, err)
		}
		if _, err := s.replaceInStore(ctx, "k", nil, build); !errors.Is(err, c.err) {
			t.Errorf("%s, replace: %v", what, err)
		}
		if got := string(kv.data["n"]) == "exact" && string(kv.data["k"]) == "exact"; got != c.exact {
			t.Errorf("%s: exact path used %v", what, got)
		}
	}
}

// ---- shared login blocks ----

func TestAStoredBlockIsReadOnlyIfWellFormed(t *testing.T) {
	s := NewSharedStore(newFakeKV(), fakeSealer{})
	now := time.Now()
	num := func(v uint64) []byte {
		var b [8]byte
		binary.BigEndian.PutUint64(b[:], v)
		return fakeSealer{}.Seal(b[:])
	}
	for what, c := range map[string]struct {
		v  []byte
		ok bool
	}{
		"future": {num(uint64(now.Add(time.Hour).Unix())), true}, "past": {num(1), false}, "too big": {num(math.MaxInt64 + 1), false},
		"short": {fakeSealer{}.Seal([]byte("1234")), false}, "unsealed": {[]byte("12345678"), false},
	} {
		if _, ok := s.decodeBlock(c.v, now); ok != c.ok {
			t.Errorf("%s: %v", what, ok)
		}
	}
}

func TestABlockIsKnownHereAtOnceAndOnlyUntilItEnds(t *testing.T) {
	ttl := snapshotTTL
	t.Cleanup(func() { snapshotTTL = ttl })
	snapshotTTL = time.Hour
	s := NewSharedStore(newFakeKV(), fakeSealer{})
	s.refresh(snapshotTTL)
	until := time.Now().Add(time.Minute)
	s.ShareBlock("ip:1", until)
	if got := s.BlockedUntil("ip:1"); !got.Equal(until) {
		t.Errorf("own block: %v", got)
	}
	s.blocks[blockKey("ip:2")] = time.Now().Add(-time.Second)
	if got := s.BlockedUntil("ip:2"); !got.IsZero() {
		t.Errorf("an ended block is still reported: %v", got)
	}
	s.kv.(*fakeKV).setFail(true)
	s.ShareBlock("ip:3", until)
	if got := s.BlockedUntil("ip:3"); !got.IsZero() {
		t.Errorf("a block that was not stored is reported as shared: %v", got)
	}
}
