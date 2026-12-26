package stream

import (
	"context"
	"log/slog"
	"os"
	"sync"
	"sync/atomic"
	"time"

	authzv1 "k8s.io/api/authorization/v1"

	"github.com/f1nn17/vinaire/backend/internal/authn"
	"github.com/f1nn17/vinaire/backend/internal/clusters"
	"github.com/f1nn17/vinaire/backend/internal/safego"
)

// A WebSocket outlives the HTTP request that opened it, so signing out, an administrator's revoke or the session's
// expiry would not end an open terminal, log follow or live-update stream by themselves: the Kubernetes credential
// the stream was built from keeps working until the stream is closed. guard closes that gap: it watches the session
// and, for a terminal, also bounds the idle time and the total lifetime. A stream into a cluster also asks, again and
// again, whether the caller still has the right it was opened with (rights.go).

// sessionCheckInterval is how often an open stream re-checks that its session still exists (a variable so tests can
// shorten it). The shared store answers from a view that is at most a few seconds old.
var sessionCheckIntervalNs atomic.Int64

func init() { sessionCheckIntervalNs.Store(int64(10 * time.Second)) }

func sessionCheckInterval() time.Duration { return time.Duration(sessionCheckIntervalNs.Load()) }

// SetSessionCheckIntervalForTest is setSessionCheckInterval for a test of another package that uses Guard.
func SetSessionCheckIntervalForTest(d time.Duration) func() { return setSessionCheckInterval(d) }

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
	ReasonClusterGone  = "cluster-removed"
	ReasonClusterSwap  = "cluster-credentials-replaced"
	ReasonMaxLifetime  = "max-lifetime"
	// the cluster says the caller may no longer do what the stream does, or could not be asked (rights.go)
	ReasonRightsRevoked      = "rights-revoked"
	ReasonRightsUnverifiable = "rights-unverifiable"
)

// GuardReasons are every word a guard can end a stream with (the values of a metric label).
var GuardReasons = []string{ReasonSessionEnded, ReasonIdle, ReasonClusterGone, ReasonClusterSwap, ReasonMaxLifetime,
	ReasonRightsRevoked, ReasonRightsUnverifiable}

type guard struct {
	ctx      context.Context
	cancel   context.CancelFunc
	lastSeen atomic.Int64 // unix nanoseconds of the last input
	mu       sync.Mutex
	reason   string
}

// newGuard returns a context that ends when parent does, when alive() reports false (checked every
// sessionCheckInterval), when idle passes without Touch (0 = never) or when max has passed (0 = never).
func newGuard(parent context.Context, alive func() bool, idle, max time.Duration) (context.Context, *guard) {
	var check func() string
	if alive != nil {
		check = func() string {
			if alive() {
				return ""
			}
			return ReasonSessionEnded
		}
	}
	return newGuardReason(parent, check, idle, max)
}

// newGuardReason is newGuard with a check that says why the stream must end ("" = keep going).
func newGuardReason(parent context.Context, check func() string, idle, max time.Duration) (context.Context, *guard) {
	ctx, cancel := context.WithCancel(parent)
	g := &guard{ctx: ctx, cancel: cancel}
	started := time.Now()
	g.lastSeen.Store(started.UnixNano())
	go func() {
		// a stream whose guard is gone would outlive its session, so a panic here ends the stream
		defer func() {
			if v := recover(); v != nil {
				_ = safego.Report(safego.SessionGuard, v)
				g.stop(ReasonSessionEnded) // whether the session still holds is no longer known
			}
		}()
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
				case check != nil && g.checkFailed(check):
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

func (g *guard) checkFailed(check func() string) bool {
	if reason := check(); reason != "" {
		g.stop(reason)
		return true
	}
	return false
}

func (g *guard) stop(reason string) {
	g.mu.Lock()
	// the first reason stands; a stream that is already over was not closed by the guard
	if g.reason == "" && g.ctx.Err() == nil {
		g.reason = reason
	}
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

// streamCheck is what a stream asks of its session and its cluster, every check interval. opened is the registry
// entry the stream was actually opened on (Roadmap Phase 121, audits VNR-16 / VAI-07): the stream ends when the
// session does, when that cluster is no longer registered, and when the name now belongs to a different entry —
// its credentials were replaced (also a remove and re-add between two checks) or, for the default cluster, another
// cluster became the default. The pointer is the identity: a rebuilt entry is a new object. A stream's own
// clientset keeps the old credentials, so only ending it makes a replacement take effect for it.
func streamCheck(auth *authn.Manager, sess *authn.Session, registry *clusters.Registry, cluster string, opened *clusters.Entry) func() string {
	session := sessionAlive(auth, sess)
	return func() string {
		if !session() {
			return ReasonSessionEnded
		}
		if registry == nil || opened == nil {
			return ""
		}
		cur, ok := registry.Resolve(cluster)
		switch {
		case !ok || cur == nil:
			return ReasonClusterGone
		case cur != opened:
			return ReasonClusterSwap
		}
		return ""
	}
}

// Guard is the guard of a long-lived request served outside this package (the port-forward proxy, Roadmap Phase 165):
// the context ends when parent does, when the session does, when the registry entry the request was opened on is
// removed or replaced, and when the caller loses need, the right the API server asked for (rights.go). reason is why
// the guard ended it ("" if it did not). It sets no idle or lifetime limit.
func Guard(parent context.Context, auth *authn.Manager, sess *authn.Session, registry *clusters.Registry, cluster string, opened *clusters.Entry,
	need authzv1.ResourceAttributes) (ctx context.Context, reason func() string, stop context.CancelFunc) {
	ctx, g := newStreamGuard(parent, auth, sess, registry, cluster, opened, 0, 0, need)
	return ctx, g.Reason, g.cancel
}
