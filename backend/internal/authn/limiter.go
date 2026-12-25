package authn

import (
	"crypto/sha256"
	"encoding/hex"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/f1nn17/vinaire/backend/internal/safego"
	"github.com/f1nn17/vinaire/backend/internal/trustedproxy"
)

// Login throttling (Roadmap Phase 36). A failed login is counted against the
// client's address and, separately, against the token that was tried, so
// neither guessing many tokens from one address nor hammering one token from
// many addresses gets far. Once a counter reaches its limit that key is
// refused for a while, and each further block lasts twice as long as the last
// (capped), which is the backoff. A success clears the counters.
const (
	ipFailLimit    = 20 // failures per window from one address
	tokenFailLimit = 5  // failures per window for one token
	failWindow     = 10 * time.Minute
	baseBlock      = time.Minute
	maxBlock       = 15 * time.Minute
	maxTracked     = 10000 // keys kept; older ones are dropped first

	// Successful logins are limited too: a valid token logging in over and over would fill the session store (and
	// the shared Secret) for everybody, and each login is a call to the cluster.
	ipLoginLimit    = 60 // successful logins per window from one address
	tokenLoginLimit = 30 // successful logins per window for one token
)

type attempts struct {
	fails        int
	windowStart  time.Time
	blockedUntil time.Time
	blocks       int
	lastSeen     time.Time
}

type loginLimiter struct {
	mu      sync.Mutex
	byIP    map[string]*attempts
	byToken map[string]*attempts
	okIP    map[string]*attempts // successful logins in the current window (fails is the count)
	okToken map[string]*attempts
	now     func() time.Time
	// shared, when the sessions are shared between replicas, carries the blocks of every replica (sharedblocks.go).
	shared BlockShare
	// counts, when the shared store can count (Redis), counts the failures of all replicas together (failures.go).
	counts FailureShare
}

func newLoginLimiter() *loginLimiter {
	return &loginLimiter{byIP: map[string]*attempts{}, byToken: map[string]*attempts{}, okIP: map[string]*attempts{}, okToken: map[string]*attempts{}, now: time.Now}
}

// tokenKey identifies a token for counting without keeping the token itself.
func tokenKey(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:8])
}

// clientIP is the address a login is counted against: the connection's peer, or — only when the deployment says a proxy
// sets it (TRUST_FORWARDED_FOR) AND names that proxy (TRUSTED_PROXIES) — the client address read from X-Forwarded-For
// by trustedproxy.Set.ClientIP. With the switch on and no proxy named the header is ignored (fail-safe, Roadmap Phase
// 102): trusting it from anyone lets a client pick its own "address" and walk around the per-address counter.
func clientIP(r *http.Request, trustForwarded bool, proxies trustedproxy.Set) string {
	if trustForwarded && !proxies.Empty() {
		return proxies.ClientIP(r)
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func (l *loginLimiter) get(m map[string]*attempts, key string) *attempts {
	a := m[key]
	if a == nil {
		if len(m) >= maxTracked {
			l.pruneLocked(m)
		}
		a = &attempts{}
		m[key] = a
	}
	return a
}

// pruneLocked drops entries that are idle and no longer blocked; if that isn't
// enough, the whole map (bounded memory beats perfect accounting).
func (l *loginLimiter) pruneLocked(m map[string]*attempts) {
	now := l.now()
	for k, a := range m {
		if now.After(a.blockedUntil) && now.Sub(a.lastSeen) > failWindow {
			delete(m, k)
		}
	}
	if len(m) >= maxTracked {
		clear(m)
	}
}

// allowed reports whether a login attempt may proceed now, and if not, for how
// long to wait.
func (l *loginLimiter) allowed(ip, tkey string) (bool, time.Duration) {
	l.mu.Lock()
	now := l.now()
	var wait time.Duration
	for _, a := range []*attempts{l.byIP[ip], l.byToken[tkey]} {
		if a != nil && now.Before(a.blockedUntil) {
			if d := a.blockedUntil.Sub(now); d > wait {
				wait = d
			}
		}
	}
	shared := l.shared
	l.mu.Unlock()
	// the other replicas' blocks are read outside the lock: that read may be a call to the Secret
	if shared != nil {
		for _, k := range []string{"ip:" + ip, "tok:" + tkey} {
			if until := shared.BlockedUntil(k); now.Before(until) {
				if d := until.Sub(now); d > wait {
					wait = d
				}
			}
		}
	}
	return wait == 0, wait
}

func (l *loginLimiter) fail(ip, tkey string) {
	ipKey, tokKey := "ip:"+ip, "tok:"+tkey
	l.mu.Lock()
	now := l.now()
	count := func(a *attempts, limit int, shareKey string) {
		a.lastSeen = now
		if now.Sub(a.windowStart) > failWindow {
			a.fails, a.windowStart = 0, now
		}
		a.fails++
		if a.fails >= limit {
			d := baseBlock << a.blocks
			if d > maxBlock || d <= 0 {
				d = maxBlock
			}
			a.blocks++
			l.blockLocked(a, now.Add(d), shareKey)
		}
	}
	count(l.get(l.byIP, ip), ipFailLimit, ipKey)
	count(l.get(l.byToken, tkey), tokenFailLimit, tokKey)
	counts := l.counts
	l.mu.Unlock()
	if counts == nil {
		return
	}
	// the count of all replicas together, asked outside the lock; 0 also when the store cannot be asked
	l.blockShared(l.byIP, ip, ipKey, counts.CountFailure(ipKey, ipFailLimit))
	l.blockShared(l.byToken, tkey, tokKey, counts.CountFailure(tokKey, tokenFailLimit))
}

// blockLocked blocks a until the given time and tells the other replicas. A block is never shortened.
func (l *loginLimiter) blockLocked(a *attempts, until time.Time, shareKey string) {
	a.fails = 0
	if !until.After(a.blockedUntil) {
		return
	}
	a.blockedUntil = until
	if l.shared != nil {
		// off the request's path and outside the lock: a slow Secret must not slow a login down
		shared := l.shared
		safego.Go(safego.SessionStore, func() { shared.ShareBlock(shareKey, until) })
	}
}

// blockShared applies what the count of all replicas says: blocked for another d.
func (l *loginLimiter) blockShared(m map[string]*attempts, key, shareKey string, d time.Duration) {
	if d <= 0 {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	a := l.get(m, key)
	a.lastSeen = l.now()
	l.blockLocked(a, a.lastSeen.Add(d), shareKey)
}

func (l *loginLimiter) success(ip, tkey string) {
	l.mu.Lock()
	delete(l.byIP, ip)
	delete(l.byToken, tkey)
	counts := l.counts
	l.mu.Unlock()
	if counts != nil {
		counts.ForgetFailures("ip:"+ip, "tok:"+tkey)
	}
}

// recordSuccess counts a successful login against the address and the token and says whether it may go on. Over the
// limit the login is refused until the window has passed. (A refused login is not a failed one: it clears nothing.)
func (l *loginLimiter) recordSuccess(ip, tkey string) (bool, time.Duration) {
	l.mu.Lock()
	now := l.now()
	var wait time.Duration
	check := func(m map[string]*attempts, key string, limit int) {
		a := l.get(m, key)
		a.lastSeen = now
		if now.Sub(a.windowStart) > failWindow {
			a.fails, a.windowStart = 0, now
		}
		if a.fails >= limit {
			if d := a.windowStart.Add(failWindow).Sub(now); d > wait {
				wait = d
			}
			return
		}
		a.fails++
	}
	check(l.okIP, ip, ipLoginLimit)
	check(l.okToken, tkey, tokenLoginLimit)
	l.mu.Unlock()
	if wait > 0 {
		return false, wait
	}
	l.success(ip, tkey)
	return true, 0
}
