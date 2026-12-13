package stream

import (
	"context"
	"log/slog"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/f1nn17/vinaire/backend/internal/authn"
	"github.com/f1nn17/vinaire/backend/internal/clusters"
)

// A WebSocket outlives the HTTP request that opened it, so signing out, an administrator's revoke or the session's
// expiry would not end an open terminal, log follow or live-update stream by themselves: the Kubernetes credential
// the stream was built from keeps working until the stream is closed. guard closes that gap: it watches the session
// and, for a terminal, also bounds the idle time and the total lifetime.

// sessionCheckInterval is how often an open stream re-checks that its session still exists (a variable so tests can
// shorten it). The shared store answers from a view that is at most a few seconds old.
var sessionCheckIntervalNs atomic.Int64

func init() { sessionCheckIntervalNs.Store(int64(10 * time.Second)) }

func sessionCheckInterval() time.Duration { return time.Duration(sessionCheckIntervalNs.Load()) }

// setSessionCheckInterval is for tests; it returns the function that restores the old value.
func setSessionCheckInterval(d time.Duration) func() {
	old := sessionCheckIntervalNs.Swap(int64(d))
	return func() { sessionCheckIntervalNs.Store(old) }
}

const (
	defaultExecIdleTimeout = 15 * time.Minute
	defaultExecMaxLifetime = 4 * time.Hour
)

// execLimits reads EXEC_IDLE_TIMEOUT and EXEC_MAX_LIFETIME (Go durations such as "10m", "2h"). Unset or invalid:
// the defaults (15 minutes without input, 4 hours in all); "0" turns that limit off.
func execLimits() (idle, max time.Duration) {
	return durationEnv("EXEC_IDLE_TIMEOUT", defaultExecIdleTimeout), durationEnv("EXEC_MAX_LIFETIME", defaultExecMaxLifetime)
}

func durationEnv(name string, def time.Duration) time.Duration {
	v := os.Getenv(name)
	if v == "" {
		return def
	}
	d, err := time.ParseDuration(v)
	if err != nil || d < 0 {
		slog.Warn("ignoring an invalid duration", "variable", name, "using", def.String())
		return def
	}
	return d
}

// Why a guarded stream was closed.
const (
	ReasonSessionEnded = "session-ended"
	ReasonIdle         = "idle-timeout"
	ReasonMaxLifetime  = "max-lifetime"
)

type guard struct {
	cancel   context.CancelFunc
	lastSeen atomic.Int64 // unix nanoseconds of the last input
	mu       sync.Mutex
	reason   string
}

// newGuard returns a context that ends when parent does, when alive() reports false (checked every
// sessionCheckInterval), when idle passes without Touch (0 = never) or when max has passed (0 = never).
func newGuard(parent context.Context, alive func() bool, idle, max time.Duration) (context.Context, *guard) {
	ctx, cancel := context.WithCancel(parent)
	g := &guard{cancel: cancel}
	started := time.Now()
	g.lastSeen.Store(started.UnixNano())
	go func() {
		interval := sessionCheckInterval()
		for _, d := range []time.Duration{idle, max} {
			if d > 0 && d/4 < interval && d/4 > 0 {
				interval = d / 4
			}
		}
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-t.C:
				switch {
				case alive != nil && !alive():
					g.stop(ReasonSessionEnded)
					return
				case max > 0 && now.Sub(started) >= max:
					g.stop(ReasonMaxLifetime)
					return
				case idle > 0 && now.Sub(time.Unix(0, g.lastSeen.Load())) >= idle:
					g.stop(ReasonIdle)
					return
				}
			}
		}
	}()
	return ctx, g
}

func (g *guard) stop(reason string) {
	g.mu.Lock()
	g.reason = reason
	g.mu.Unlock()
	g.cancel()
}

// Touch records activity (a key typed, a resize).
func (g *guard) Touch() { g.lastSeen.Store(time.Now().UnixNano()) }

// Reason is why the guard closed the stream ("" if it did not: the client left or the command ended).
func (g *guard) Reason() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.reason
}

// sessionAlive is the check a stream makes of its session.
func sessionAlive(auth *authn.Manager, sess *authn.Session) func() bool {
	return func() bool { return auth.SessionActive(sess) }
}

// sessionAndClusterAlive adds the cluster to that check: a stream into a cluster that has been removed from
// the registry - by an operator, or by the strict revoke bound when saved credentials could not be applied
// (Roadmap Phase 120, audit VAI-07) - ends within one check interval instead of running on. An empty name
// is the default cluster, which is never removed.
func sessionAndClusterAlive(auth *authn.Manager, sess *authn.Session, registry *clusters.Registry, cluster string) func() bool {
	session := sessionAlive(auth, sess)
	return func() bool {
		if !session() {
			return false
		}
		if cluster == "" || registry == nil {
			return true
		}
		_, ok := registry.Get(cluster)
		return ok
	}
}
