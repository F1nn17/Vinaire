package authn

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"time"

	"github.com/f1nn17/vinaire/backend/internal/safego"
)

// Failed logins counted by all replicas together (Roadmap Phase 139). Sharing only the blocks (sharedblocks.go) lets an
// attacker behind a load balancer try N times the limit before the first block, one count per replica. A Redis can count
// cheaply and forget by itself, so with SESSION_STORE=redis every failure is also counted there, under a hash of the address
// and of the token, with an expiry. The Secret store does not count: a write per failure would let a flood of bad logins
// become a flood of writes to the API server. A store that cannot be asked changes nothing: each replica goes on with its
// own counters, which are kept in any case.

// CounterKV is a KV that can count failures (the Redis one).
type CounterKV interface {
	// CountFailure counts one failure of name. After limit failures within window the name is blocked for base, then twice as
	// long for each further block up to max (blocks are remembered for window+max), and the answer is how much longer it is
	// blocked; while it is blocked nothing more is counted. 0: not blocked.
	CountFailure(ctx context.Context, name string, limit int, window, base, max time.Duration) (time.Duration, error)
	// ForgetFailures drops the counts of the names (not a block that is running).
	ForgetFailures(ctx context.Context, names ...string) error
}

// FailureShare is what the login limiter asks of the shared store. SharedStore implements it.
type FailureShare interface {
	CountFailure(limiterKey string, limit int) time.Duration
	ForgetFailures(limiterKeys ...string)
}

// failureCallWait is the most a login waits for the shared count. A variable so that a test can shorten it.
var failureCallWait = time.Second

// failureName is the name of a limiter key in the store: a hash, so it holds neither address nor token.
func failureName(limiterKey string) string {
	sum := sha256.Sum256([]byte(limiterKey))
	return hex.EncodeToString(sum[:12])
}

// counter returns the KV's counter, or nil: it cannot count, or it could not be read a moment ago.
func (s *SharedStore) counter() CounterKV {
	c, ok := s.kv.(CounterKV)
	if !ok {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failing {
		return nil
	}
	return c
}

// within runs a best-effort call and stops waiting for it after failureCallWait: a client of a store that hangs may keep
// trying much longer than a person signing in should wait.
func within(call func(ctx context.Context) (time.Duration, error)) time.Duration {
	ctx, cancel := context.WithTimeout(context.Background(), failureCallWait)
	type answer struct {
		d   time.Duration
		err error
	}
	done := make(chan answer, 1)
	go func() {
		defer cancel()
		defer func() {
			if v := recover(); v != nil {
				done <- answer{err: safego.Report(safego.SessionStore, v)}
			}
		}()
		d, err := call(ctx)
		done <- answer{d, err}
	}()
	select {
	case a := <-done:
		if a.err != nil {
			slog.Warn("shared session store: couldn't count failed logins together; this replica counts alone", "error", a.err)
			return 0
		}
		return a.d
	case <-time.After(failureCallWait):
		slog.Warn("shared session store: counting failed logins took too long; this replica counts alone")
		return 0
	}
}

// CountFailure counts one failed login of limiterKey with all replicas and says how long it is blocked for (0: not blocked,
// or not known).
func (s *SharedStore) CountFailure(limiterKey string, limit int) time.Duration {
	c := s.counter()
	if c == nil {
		return 0
	}
	return within(func(ctx context.Context) (time.Duration, error) {
		return c.CountFailure(ctx, failureName(limiterKey), limit, failWindow, baseBlock, maxBlock)
	})
}

// ForgetFailures drops the shared counts after a successful login, as the local ones are dropped.
func (s *SharedStore) ForgetFailures(limiterKeys ...string) {
	c := s.counter()
	if c == nil {
		return
	}
	names := make([]string, len(limiterKeys))
	for i, k := range limiterKeys {
		names[i] = failureName(k)
	}
	within(func(ctx context.Context) (time.Duration, error) { return 0, c.ForgetFailures(ctx, names...) })
}
