package authn

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"github.com/f1nn17/vinaire/backend/internal/redisstore"
)

// replicas builds two Managers that share one Redis, as two pods behind a load balancer do.
func failureReplicas(t *testing.T) (a, b *Manager, mr *miniredis.Miniredis) {
	t.Helper()
	mr = miniredis.RunT(t)
	one := func() *Manager {
		kv := redisstore.New(redis.NewClient(&redis.Options{Addr: mr.Addr(), MaxRetries: -1, DialTimeout: 100 * time.Millisecond}), "t", 0)
		t.Cleanup(func() { _ = kv.Close() })
		m, err := NewManager(context.Background(), ManagerConfig{AuthMode: "token"})
		if err != nil {
			t.Fatal(err)
		}
		m.ValidateToken = func(context.Context, string) error { return ErrInvalidToken }
		m.UseStore(NewSharedStore(kv, fakeSealer{}))
		return m
	}
	return one(), one(), mr
}

func badLogin(m *Manager, addr, token string) int {
	r := httptest.NewRequest(http.MethodPost, "https://vinaire.example/api/v1/auth/login", strings.NewReader(`{"token":"`+token+`"}`))
	r.RemoteAddr = addr + ":40000"
	r.TLS = nonNilTLS()
	w := httptest.NewRecorder()
	m.HandleTokenLogin(w, r)
	return w.Code
}

func TestFailedLoginsAreCountedByTheReplicasTogether(t *testing.T) {
	a, b, mr := failureReplicas(t)
	// the token limit is reached by turns: each replica alone has seen fewer failures than it
	for i := 0; i < tokenFailLimit; i++ {
		m := a
		if i%2 == 1 {
			m = b
		}
		if code := badLogin(m, "10.0.0.1", "guess"); code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: got %d", i+1, code)
		}
	}
	// the replica that counted the last one refuses at once
	if code := badLogin(a, "10.0.0.2", "guess"); code != http.StatusTooManyRequests {
		t.Fatalf("after %d failures over two replicas the next got %d, want 429", tokenFailLimit, code)
	}
	// the other one refuses as soon as it sees the block
	waitFor(t, "the block reaches the other replica", func() bool {
		b.Sessions.(*SharedStore).refresh(0)
		ok, _ := b.limiter.allowed("10.0.0.3", tokenKey("guess"))
		return !ok
	})
	for _, k := range mr.Keys() {
		if strings.Contains(k, "10.0.0.1") || strings.Contains(k, tokenKey("guess")) {
			t.Errorf("key %q names an address or a token", k)
		}
		if strings.Contains(k, ":fail:") || strings.Contains(k, ":block") {
			if mr.TTL(k) <= 0 {
				t.Errorf("key %q never expires", k)
			}
		}
	}
}

func TestASharedBlockLengthensAndTheCountExpires(t *testing.T) {
	a, b, mr := failureReplicas(t)
	sa, sb := a.Sessions.(*SharedStore), b.Sessions.(*SharedStore)
	round := func() (d time.Duration) {
		for i := 0; i < tokenFailLimit; i++ {
			s := sa
			if i%2 == 1 {
				s = sb
			}
			d = s.CountFailure("tok:x", tokenFailLimit)
		}
		return d
	}
	if d := round(); d != baseBlock {
		t.Fatalf("first block %v, want %v", d, baseBlock)
	}
	mr.FastForward(baseBlock + time.Second)
	if d := round(); d != 2*baseBlock {
		t.Fatalf("second block %v, want %v", d, 2*baseBlock)
	}
	// failures older than the window no longer count
	for i := 0; i < tokenFailLimit-1; i++ {
		sa.CountFailure("tok:y", tokenFailLimit)
	}
	mr.FastForward(failWindow + time.Second)
	if d := sb.CountFailure("tok:y", tokenFailLimit); d != 0 {
		t.Fatalf("expired failures still counted: blocked for %v", d)
	}
}

func TestASuccessfulLoginForgetsTheSharedCount(t *testing.T) {
	a, b, _ := failureReplicas(t)
	for i := 0; i < tokenFailLimit-1; i++ {
		badLogin(a, "10.0.0.1", "typo")
	}
	b.limiter.success("10.0.0.1", tokenKey("typo"))
	if d := b.Sessions.(*SharedStore).CountFailure("tok:"+tokenKey("typo"), tokenFailLimit); d != 0 {
		t.Fatalf("blocked for %v after a success", d)
	}
}

// An unreachable store changes nothing: each replica counts and blocks by itself, and does not make people wait.
func TestAnUnreachableRedisLeavesEachReplicaCountingAlone(t *testing.T) {
	old := failureCallWait
	failureCallWait = 200 * time.Millisecond
	t.Cleanup(func() { failureCallWait = old })
	a, b, mr := failureReplicas(t)
	mr.Close()
	for i := 0; i < tokenFailLimit; i++ {
		if code := badLogin(a, "10.0.0.1", "guess"); code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: got %d, want the answer a store-less replica gives", i+1, code)
		}
	}
	if code := badLogin(a, "10.0.0.1", "guess"); code != http.StatusTooManyRequests {
		t.Fatalf("the replica's own count no longer blocks: %d", code)
	}
	if code := badLogin(b, "10.0.0.1", "guess"); code != http.StatusUnauthorized {
		t.Fatalf("the other replica: got %d", code)
	}
}
