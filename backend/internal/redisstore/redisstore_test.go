package redisstore

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"github.com/f1nn17/vinaire/backend/internal/authn"
	"github.com/f1nn17/vinaire/backend/internal/clusters"
)

func newBackend(t *testing.T, max int) (*Backend, *miniredis.Miniredis) {
	t.Helper()
	mr := miniredis.RunT(t)
	b := New(redis.NewClient(&redis.Options{Addr: mr.Addr()}), "t", max)
	t.Cleanup(func() { _ = b.Close() })
	return b, mr
}

func sealer(t *testing.T) *clusters.Cipher {
	t.Helper()
	c, err := clusters.NewCipher([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestPutGuardedDecidesOnTheHashAsItIsNow(t *testing.T) {
	b, _ := newBackend(t, 10)
	ctx := context.Background()
	full := errors.New("full")
	// ten goroutines race for three places: exactly three win, the others see the cap
	var wg sync.WaitGroup
	var mu sync.Mutex
	won := 0
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			err := b.PutGuarded(ctx, fmt.Sprintf("s-%d", i), func(cur map[string][]byte) ([]byte, error) {
				if len(cur) >= 3 {
					return nil, full
				}
				return []byte("v"), nil
			})
			if err == nil {
				mu.Lock()
				won++
				mu.Unlock()
			} else if !errors.Is(err, full) {
				t.Errorf("unexpected error: %v", err)
			}
		}(i)
	}
	wg.Wait()
	snap, _ := b.Snapshot(ctx)
	if won != 3 || len(snap) != 3 {
		t.Fatalf("wanted exactly 3 places taken, won=%d stored=%d", won, len(snap))
	}
}

func TestAnErrorFromTheCallerWritesNothingAndComesBackAsItIs(t *testing.T) {
	b, _ := newBackend(t, 10)
	want := errors.New("nope")
	if err := b.PutGuarded(context.Background(), "s-a", func(map[string][]byte) ([]byte, error) { return nil, want }); !errors.Is(err, want) {
		t.Fatalf("got %v", err)
	}
	if snap, _ := b.Snapshot(context.Background()); len(snap) != 0 {
		t.Fatal("a refused write left something behind")
	}
}

func TestReplaceNeverBringsBackARevokedSession(t *testing.T) {
	b, _ := newBackend(t, 10)
	ctx := context.Background()
	_ = b.Put(ctx, "s-a", []byte("1"))
	ok, err := b.PutIfPresent(ctx, "s-a", []byte("2"))
	if err != nil || !ok {
		t.Fatalf("present key not replaced: %v %v", ok, err)
	}
	_ = b.Remove(ctx, "s-a")
	ok, err = b.PutIfPresent(ctx, "s-a", []byte("3"))
	if err != nil || ok {
		t.Fatalf("a removed key was brought back: %v %v", ok, err)
	}
	if snap, _ := b.Snapshot(ctx); len(snap) != 0 {
		t.Fatal("the key is back")
	}
}

func TestALeaseHasOneHolderAndOnlyTheHolderReleasesIt(t *testing.T) {
	b, _ := newBackend(t, 10)
	ctx := context.Background()
	if ok, err := b.Claim(ctx, "l-x", "one", time.Minute); err != nil || !ok {
		t.Fatalf("first claim: %v %v", ok, err)
	}
	if ok, _ := b.Claim(ctx, "l-x", "two", time.Minute); ok {
		t.Fatal("two holders at once")
	}
	if ok, _ := b.Claim(ctx, "l-x", "one", time.Minute); !ok {
		t.Fatal("the holder couldn't renew its own lease")
	}
	_ = b.Release(ctx, "l-x", "two")
	if ok, _ := b.Claim(ctx, "l-x", "two", time.Minute); ok {
		t.Fatal("a stranger released the lease")
	}
	_ = b.Release(ctx, "l-x", "one")
	if ok, _ := b.Claim(ctx, "l-x", "two", time.Minute); !ok {
		t.Fatal("the lease was not given back")
	}
}

func TestAnExpiredLeaseCanBeTaken(t *testing.T) {
	b, _ := newBackend(t, 10)
	ctx := context.Background()
	_ = b.Put(ctx, "l-x", []byte(fmt.Sprintf("one|%d", time.Now().Add(-time.Minute).Unix())))
	if ok, _ := b.Claim(ctx, "l-x", "two", time.Minute); !ok {
		t.Fatal("an expired lease was not taken")
	}
}

// The reason for the whole package: the Secret holds about two hundred sessions, a Redis as many as the operator allows.
func TestMoreSessionsThanASecretHolds(t *testing.T) {
	b, mr := newBackend(t, 1000)
	store := authn.NewSharedStore(b, sealer(t))
	for i := 0; i < 450; i++ {
		s := &authn.Session{ID: authn.NewSessionID(), K8sToken: "tok", Username: "u", ExpiresAt: time.Now().Add(time.Hour)}
		if err := store.Create(s); err != nil {
			t.Fatalf("session %d refused: %v", i, err)
		}
	}
	keys, _ := mr.HKeys("t:sessions")
	if len(keys) != 450 {
		t.Fatalf("stored %d", len(keys))
	}
}

func TestTheConfiguredCapStillHolds(t *testing.T) {
	b, _ := newBackend(t, 5)
	store := authn.NewSharedStore(b, sealer(t))
	for i := 0; i < 5; i++ {
		if err := store.Create(&authn.Session{ID: authn.NewSessionID(), K8sToken: "t", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
			t.Fatal(err)
		}
	}
	err := store.Create(&authn.Session{ID: authn.NewSessionID(), K8sToken: "t", ExpiresAt: time.Now().Add(time.Hour)})
	if !errors.Is(err, authn.ErrTooManySessions) {
		t.Fatalf("the sixth session got %v", err)
	}
}

func TestTwoReplicasShareOneRevoke(t *testing.T) {
	mr := miniredis.RunT(t)
	mk := func() *authn.SharedStore {
		b := New(redis.NewClient(&redis.Options{Addr: mr.Addr()}), "t", 100)
		b.c.AddHook(replication{}) // a Redis without replicas
		t.Cleanup(func() { _ = b.Close() })
		return authn.NewSharedStore(b, sealer(t))
	}
	a, c := mk(), mk()
	id := authn.NewSessionID()
	if err := a.Create(&authn.Session{ID: id, K8sToken: "tok", Username: "u", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if _, ok := c.Get(id); !ok {
		t.Fatal("the other replica doesn't see the login")
	}
	if err := a.DeleteStrict(id); err != nil {
		t.Fatal(err)
	}
	// the other replica's view of the store is at most about 3 s old (the documented revoke bound)
	time.Sleep(3500 * time.Millisecond)
	if _, ok := c.Get(id); ok {
		t.Fatal("the other replica still honours a session that was ended")
	}
}

func TestTheStoredValueIsSealed(t *testing.T) {
	b, mr := newBackend(t, 10)
	store := authn.NewSharedStore(b, sealer(t))
	id := authn.NewSessionID()
	if err := store.Create(&authn.Session{ID: id, K8sToken: "SECRET-TOKEN-VALUE", Username: "alice", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	keys, _ := mr.HKeys("t:sessions")
	for _, k := range keys {
		v := mr.HGet("t:sessions", k)
		if strings.Contains(v, "SECRET-TOKEN-VALUE") || strings.Contains(v, "alice") || strings.Contains(k, id) {
			t.Fatal("Redis holds a readable token, a name or a session id")
		}
	}
}

func TestValidateRefusesWhatCouldReachAKeyOrTheDialer(t *testing.T) {
	for _, o := range []Options{
		{Addr: ""}, {Addr: "redis"}, {Addr: "redis:99999999"}, {Addr: "re dis:6379"}, {Addr: "redis://h:6379"},
		{Addr: "h:6379", KeyPrefix: "a b"}, {Addr: "h:6379", KeyPrefix: "a:b"}, {Addr: "h:6379", DB: 99},
		{Addr: "h:6379", MaxSessions: -1}, {Addr: "h:6379", MaxSessions: MaxMaxSessions + 1},
		{Addr: "h:6379", Username: "a\nb"}, {Addr: "h:6379", AllowInsecure: true, CAFile: "/x"},
	} {
		o := o
		if err := o.Validate(); err == nil {
			t.Errorf("accepted %+v", o)
		}
	}
	ok := Options{Addr: "redis-master.redis.svc:6379"}
	if err := ok.Validate(); err != nil || ok.KeyPrefix != "vinaire" || ok.MaxSessions != DefaultMaxSessions {
		t.Fatalf("a good configuration: %v %+v", err, ok)
	}
}

func TestThePasswordNeverPrints(t *testing.T) {
	o := Options{Addr: "h:6379", Password: "hunter2-very-secret"}
	for _, s := range []string{fmt.Sprint(o), fmt.Sprintf("%+v", o), fmt.Sprintf("%#v", o)} {
		if strings.Contains(s, "hunter2") {
			t.Fatalf("the password was printed: %s", s)
		}
	}
	if err := scrub(errors.New("AUTH failed for hunter2-very-secret"), o.Password); strings.Contains(err.Error(), "hunter2") {
		t.Fatal("scrub left the password")
	}
}

func TestTLSIsTheDefaultAndNeverSkipsVerification(t *testing.T) {
	tc, err := tlsConfig(Options{Addr: "h:6379"})
	if err != nil {
		t.Fatal(err)
	}
	if tc.InsecureSkipVerify || tc.MinVersion < 0x0303 {
		t.Fatalf("a weak TLS configuration: %+v", tc)
	}
	if _, err := tlsConfig(Options{Addr: "h:6379", CAFile: "no/such/file"}); err == nil {
		t.Fatal("a missing CA file was accepted")
	}
}

func FuzzParseLease(f *testing.F) {
	for _, s := range []string{"", "a|1", "|", "a|b", "a|99999999999999999999", "||", "a|-1", "|123", "|"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		h, until := parseLease([]byte(s))
		if h == "" && !until.IsZero() {
			t.Fatal("a lease without a holder has an expiry")
		}
	})
}

// Roadmap Phase 141: Sentinel settings are checked like the address is, and never mixed with it.
func TestSentinelOptions(t *testing.T) {
	good := Options{SentinelAddrs: []string{"sentinel-0.sentinel.redis.svc:26379", "sentinel-1.sentinel.redis.svc:26379"}, SentinelMaster: "mymaster"}
	if err := good.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, o := range []Options{
		{SentinelAddrs: []string{"s:26379"}},                                                       // no master name
		{SentinelAddrs: []string{"s:26379"}, SentinelMaster: "a b"},                                // a bad name
		{SentinelAddrs: []string{"redis://s:26379"}, SentinelMaster: "m"},                          // a URL
		{SentinelAddrs: []string{"s:26379"}, SentinelMaster: "m", Addr: "h:6379"},                  // both
		{Addr: "h:6379", SentinelMaster: "m"},                                                      // a name without Sentinels
		{Addr: "h:6379", SentinelPassword: "x"},                                                    // a password without Sentinels
		{SentinelAddrs: strings.Split(strings.Repeat("s:1,", 17)+"s:1", ","), SentinelMaster: "m"}, // too many
	} {
		o := o
		if err := o.Validate(); err == nil {
			t.Errorf("accepted %+v", o)
		}
	}
}

// Roadmap Phase 141: after a failed read the cached hash is dropped - another Redis may answer with the same version number
// and other content (a failover that lost writes, a restart without its data).
func TestAFailedReadDropsTheCachedSessions(t *testing.T) {
	mr := miniredis.RunT(t)
	b := New(redis.NewClient(&redis.Options{Addr: mr.Addr(), MaxRetries: -1}), "t", 10)
	ctx := context.Background()
	if err := b.Put(ctx, "s-old", []byte("v")); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Snapshot(ctx); err != nil {
		t.Fatal(err)
	}
	ver, _ := mr.Get("t:sessions:ver")
	mr.SetError("down")
	if _, err := b.Snapshot(ctx); err == nil {
		t.Fatal("a failing Redis answered")
	}
	mr.SetError("")
	mr.HDel("t:sessions", "s-old")
	_ = mr.Set("t:sessions:ver", ver) // the same number, another content
	got, err := b.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, stale := got["s-old"]; stale {
		t.Fatal("the cache outlived the failure")
	}
}

// Roadmap Phase 174: several fields go in one call, and the counters follow.
func TestSeveralFieldsAreRemovedAtOnceAndTheCountersFollow(t *testing.T) {
	b, mr := newBackend(t, 10)
	ctx := context.Background()
	for _, k := range []string{"s-a", "f-g-a", "f-c-a"} {
		if err := b.Put(ctx, k, []byte("vv")); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := b.Snapshot(ctx); err != nil {
		t.Fatal(err)
	}
	if err := b.RemoveAll(ctx, "f-g-a", "f-c-a", "never-there"); err != nil {
		t.Fatal(err)
	}
	snap, err := b.Snapshot(ctx)
	if err != nil || len(snap) != 1 {
		t.Fatalf("left: %v %v", snap, err)
	}
	if got, _ := mr.Get(b.hash + ":bytes"); got != "5" {
		t.Errorf("bytes counter %q", got)
	}
	if got, _ := mr.Get(b.hash + ":count"); got != "1" {
		t.Errorf("session counter %q", got)
	}
}
