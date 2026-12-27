// Package redisstore keeps Vinaire's shared sessions in a Redis (Roadmap Phase 125) instead of the one Kubernetes Secret
// SESSION_STORE=secret uses, whose 1 MiB limit means about two hundred sessions.
//
// It implements authn.KV with the same meaning as the Secret backend: one hash, one field per key (a session "s-…", a
// renewal lease "l-…", a login block "b-…"), values already sealed by the caller with the registry's key — Redis never holds
// a readable token — and every guarded write is an optimistic transaction (WATCH on the hash, MULTI/EXEC), the counterpart
// of the Secret's resourceVersion check, so the session cap, the byte budget, a lease and a revoked session behave exactly
// as they do on the Secret (the authn tests run against both).
//
// What it never does: it takes its address, password and CA only from the operator's configuration (never from a request),
// it speaks TLS unless the operator says AllowInsecure (a development opt-out, logged), and it never logs or returns the
// password or a value.
package redisstore

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

// Options is the operator's configuration of the Redis (environment variables, see internal/config).
type Options struct {
	Addr string // host:port; empty when the address comes from Sentinel
	// SentinelAddrs and SentinelMaster (Roadmap Phase 141): the Sentinels to ask where the primary is, and the name they know it
	// by. Set instead of Addr. The Sentinels come from the operator like Addr does; the primary they name is spoken to with the
	// same TLS verification and password, and the client follows a failover by itself.
	SentinelAddrs    []string
	SentinelMaster   string
	SentinelPassword Secret
	Username         string
	Password         Secret
	DB               int
	// TLS: on unless AllowInsecure. CAFile is an extra PEM bundle to trust (a private CA); ServerName overrides the name the
	// certificate is checked against (when Addr is an IP or an in-cluster alias).
	AllowInsecure bool
	CAFile        string
	ServerName    string
	// KeyPrefix names the hash ("<prefix>:sessions"), so several Vinaire installs can share one Redis.
	KeyPrefix string
	// MaxSessions is how many live sessions the store takes (it is also bounded in bytes, see Limits).
	MaxSessions int
}

// Secret prints [REDACTED] through fmt, slog and JSON.
type Secret string

func (Secret) String() string               { return "[REDACTED]" }
func (Secret) GoString() string             { return "[REDACTED]" }
func (Secret) MarshalJSON() ([]byte, error) { return []byte(`"[REDACTED]"`), nil }

const (
	// DefaultMaxSessions: every replica reads the whole hash every few seconds, so the number is a cost as well as a
	// limit. A session is a few KiB.
	DefaultMaxSessions = 5000
	// MaxMaxSessions is the most the operator may ask for.
	MaxMaxSessions = 50000
	// bytesPerSession is the budget per session in the hash's total size.
	bytesPerSession = 16 << 10

	txAttempts = 10
	// maxSentinels bounds the list the operator may give.
	maxSentinels = 16
)

var (
	addrPattern   = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]{0,251}[A-Za-z0-9])?:[0-9]{1,5}$`)
	prefixPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
	namePattern   = regexp.MustCompile(`^[A-Za-z0-9._-]{0,128}$`)
)

// Validate checks every field that reaches the connection or a key, and fills the defaults.
func (o *Options) Validate() error {
	if len(o.SentinelAddrs) > 0 {
		if o.Addr != "" {
			return errors.New("set REDIS_ADDR or REDIS_SENTINEL_ADDRS, not both")
		}
		if len(o.SentinelAddrs) > maxSentinels {
			return fmt.Errorf("REDIS_SENTINEL_ADDRS takes at most %d addresses", maxSentinels)
		}
		for _, a := range o.SentinelAddrs {
			if err := validAddr("REDIS_SENTINEL_ADDRS", a); err != nil {
				return err
			}
		}
		if o.SentinelMaster == "" || !prefixPattern.MatchString(o.SentinelMaster) {
			return errors.New("REDIS_SENTINEL_MASTER must be the name the Sentinels know the primary by")
		}
	} else {
		if o.SentinelMaster != "" || o.SentinelPassword != "" {
			return errors.New("REDIS_SENTINEL_MASTER / REDIS_SENTINEL_PASSWORD need REDIS_SENTINEL_ADDRS")
		}
		if err := validAddr("REDIS_ADDR", o.Addr); err != nil {
			return err
		}
	}
	if !namePattern.MatchString(o.Username) {
		return errors.New("REDIS_USERNAME has characters that are not allowed")
	}
	if o.DB < 0 || o.DB > 63 {
		return errors.New("REDIS_DB must be between 0 and 63")
	}
	if o.KeyPrefix == "" {
		o.KeyPrefix = "vinaire"
	}
	if !prefixPattern.MatchString(o.KeyPrefix) {
		return errors.New("REDIS_KEY_PREFIX has characters that are not allowed")
	}
	if o.ServerName != "" && !addrPattern.MatchString(o.ServerName+":1") {
		return errors.New("REDIS_TLS_SERVER_NAME is not a host name")
	}
	if o.MaxSessions == 0 {
		o.MaxSessions = DefaultMaxSessions
	}
	if o.MaxSessions < 1 || o.MaxSessions > MaxMaxSessions {
		return fmt.Errorf("REDIS_MAX_SESSIONS must be between 1 and %d", MaxMaxSessions)
	}
	if o.AllowInsecure && (o.CAFile != "" || o.ServerName != "") {
		return errors.New("REDIS_TLS_CA_FILE / REDIS_TLS_SERVER_NAME make no sense with REDIS_ALLOW_INSECURE=true")
	}
	return nil
}

func validAddr(name, addr string) error {
	if !addrPattern.MatchString(addr) {
		return errors.New(name + " must be host:port")
	}
	_, port, _ := net.SplitHostPort(addr)
	if p, err := strconv.Atoi(port); err != nil || p < 1 || p > 65535 {
		return errors.New(name + " has an invalid port")
	}
	return nil
}

// Backend implements authn.KV (and authn.SizedKV, authn.BudgetedKV) over one Redis hash.
//
// Next to the hash it keeps three small keys (Roadmap Phase 129, audit VNR-18): <hash>:bytes (the size of all fields: key + value),
// <hash>:count (how many session fields, "s-…") and <hash>:ver (bumped by every write). They let a login or a renewal be decided in
// one Lua script without reading the whole hash, and let Snapshot skip the read when nothing changed. They are a cache of what the
// hash holds, never the truth: every exact (slow) write rewrites them from what it read, a missing <hash>:ver makes the next call
// rebuild them, and a script that finds no room hands the decision to the exact path.
type Backend struct {
	c           redis.UniversalClient
	hash        string
	maxSessions int

	mu       sync.Mutex
	cacheVer string
	cache    map[string][]byte
	// replicated: this process has seen the Redis with a replica (RemoveReplicated)
	replicated bool
}

func (b *Backend) bytesKey() string { return b.hash + ":bytes" }
func (b *Backend) countKey() string { return b.hash + ":count" }
func (b *Backend) verKey() string   { return b.hash + ":ver" }
func (b *Backend) keys() []string   { return []string{b.hash, b.bytesKey(), b.countKey(), b.verKey()} }

// Result codes of the scripts.
const (
	codeOK       = 0
	codeNoRoom   = 1 // the session count is reached
	codeNoBytes  = 2 // the byte budget is reached
	codeAbsent   = 3 // the field is not there
	codeNotTaken = 1 // Claim: someone else holds an unexpired lease
	codeNoState  = 9 // the counters do not exist yet: rebuild them
)

// write puts ARGV[1]=field, ARGV[2]=value. mode: "insert" (count and bytes checked), "replace" (only if present; bytes checked),
// "put" (no limits). All three keep bytes/count/ver in step with the hash.
var writeScript = redis.NewScript(`
if redis.call('EXISTS', KEYS[4]) == 0 then return 9 end
local f, v, mode = ARGV[1], ARGV[2], ARGV[3]
local isS = string.sub(f, 1, 2) == 's-'
local old = redis.call('HGET', KEYS[1], f)
if mode == 'replace' and not old then return 3 end
local delta = #f + #v
if old then delta = delta - (#f + #old) end
if mode ~= 'put' then
  local b = tonumber(redis.call('GET', KEYS[2]) or '0')
  local n = tonumber(redis.call('GET', KEYS[3]) or '0')
  if mode == 'insert' and isS and not old and n >= tonumber(ARGV[4]) then return 1 end
  if delta > 0 and b + delta > tonumber(ARGV[5]) then return 2 end
end
redis.call('HSET', KEYS[1], f, v)
redis.call('INCRBY', KEYS[2], delta)
if isS and not old then redis.call('INCR', KEYS[3]) end
redis.call('INCR', KEYS[4])
return 0
`)

var removeScript = redis.NewScript(`
if redis.call('EXISTS', KEYS[4]) == 0 then return 9 end
local f = ARGV[1]
local old = redis.call('HGET', KEYS[1], f)
if not old then return 0 end
redis.call('HDEL', KEYS[1], f)
redis.call('INCRBY', KEYS[2], -(#f + #old))
if string.sub(f, 1, 2) == 's-' then redis.call('INCRBY', KEYS[3], -1) end
redis.call('INCR', KEYS[4])
return 0
`)

// removeAll: ARGV = fields. removeScript over several, in one call.
var removeAllScript = redis.NewScript(`
if redis.call('EXISTS', KEYS[4]) == 0 then return 9 end
local changed = false
for _, f in ipairs(ARGV) do
  local old = redis.call('HGET', KEYS[1], f)
  if old then
    redis.call('HDEL', KEYS[1], f)
    redis.call('INCRBY', KEYS[2], -(#f + #old))
    if string.sub(f, 1, 2) == 's-' then redis.call('INCRBY', KEYS[3], -1) end
    changed = true
  end
end
if changed then redis.call('INCR', KEYS[4]) end
return 0
`)

// claim: ARGV = field, holder, now (unix seconds), until (unix seconds). Same rule as parseLease: "holder|until".
var claimScript = redis.NewScript(`
if redis.call('EXISTS', KEYS[4]) == 0 then return 9 end
local f, holder = ARGV[1], ARGV[2]
local old = redis.call('HGET', KEYS[1], f)
if old then
  local h, e = string.match(old, '^([^|]+)%|(%-?%d+)$')
  if h and h ~= holder and tonumber(e) > tonumber(ARGV[3]) then return 1 end
end
local v = holder .. '|' .. ARGV[4]
local delta = #f + #v
if old then delta = delta - (#f + #old) end
redis.call('HSET', KEYS[1], f, v)
redis.call('INCRBY', KEYS[2], delta)
redis.call('INCR', KEYS[4])
return 0
`)

// release: ARGV = field, holder.
var releaseScript = redis.NewScript(`
if redis.call('EXISTS', KEYS[4]) == 0 then return 9 end
local f = ARGV[1]
local old = redis.call('HGET', KEYS[1], f)
if not old then return 0 end
local h = string.match(old, '^([^|]+)%|(%-?%d+)$')
if h ~= ARGV[2] then return 0 end
redis.call('HDEL', KEYS[1], f)
redis.call('INCRBY', KEYS[2], -(#f + #old))
redis.call('INCR', KEYS[4])
return 0
`)

// rebuild recomputes bytes and count from the hash, atomically (it runs once, when the counters are missing).
var rebuildScript = redis.NewScript(`
local all = redis.call('HGETALL', KEYS[1])
local b, n = 0, 0
for i = 1, #all, 2 do
  b = b + #all[i] + #all[i + 1]
  if string.sub(all[i], 1, 2) == 's-' then n = n + 1 end
end
redis.call('SET', KEYS[2], b)
redis.call('SET', KEYS[3], n)
redis.call('INCR', KEYS[4])
return 0
`)

// run evaluates a script; if the counters do not exist yet it rebuilds them once and tries again.
func (b *Backend) run(ctx context.Context, s *redis.Script, args ...any) (int64, error) {
	for i := 0; i < 2; i++ {
		n, err := s.Run(ctx, b.c, b.keys(), args...).Int64()
		if err != nil {
			return 0, fmt.Errorf("redis: %w", err)
		}
		if n != codeNoState {
			return n, nil
		}
		if err := rebuildScript.Run(ctx, b.c, b.keys()).Err(); err != nil {
			return 0, fmt.Errorf("redis: %w", err)
		}
	}
	return 0, errors.New("redis: could not set up the session counters")
}

// TryInsert is authn.BudgetedKV: the session is added if the counters show room. ok=false: decide it the exact way.
func (b *Backend) TryInsert(ctx context.Context, key string, sealed []byte, maxSessions, maxBytes int) (bool, error) {
	n, err := b.run(ctx, writeScript, key, sealed, "insert", maxSessions, maxBytes)
	if err != nil {
		return false, err
	}
	return n == codeOK, nil
}

// TryReplace is authn.BudgetedKV: a renewal. present=false with ok=true means the session is gone (revoked or expired away).
func (b *Backend) TryReplace(ctx context.Context, key string, sealed []byte, maxBytes int) (present, ok bool, err error) {
	n, err := b.run(ctx, writeScript, key, sealed, "replace", 0, maxBytes)
	if err != nil {
		return false, false, err
	}
	switch n {
	case codeOK:
		return true, true, nil
	case codeAbsent:
		return false, true, nil
	}
	return false, false, nil
}

// countFailureScript: KEYS = count, block, blocks; ARGV = limit, window ms, base ms, max ms. It returns for how many more
// milliseconds the name is blocked (0: not blocked). Every key expires by itself.
var countFailureScript = redis.NewScript(`
local left = redis.call('PTTL', KEYS[2])
if left > 0 then return left end
local n = redis.call('INCR', KEYS[1])
if n == 1 then redis.call('PEXPIRE', KEYS[1], ARGV[2]) end
if n < tonumber(ARGV[1]) then return 0 end
local b = redis.call('INCR', KEYS[3])
redis.call('PEXPIRE', KEYS[3], tonumber(ARGV[2]) + tonumber(ARGV[4]))
local d = tonumber(ARGV[3]) * 2 ^ math.min(b - 1, 20)
if d > tonumber(ARGV[4]) then d = tonumber(ARGV[4]) end
redis.call('SET', KEYS[2], 1, 'PX', d)
redis.call('DEL', KEYS[1])
return d
`)

// The keys of the failed-login counts are beside the sessions' hash, not in it: they expire one by one, and a replica never
// reads them with the sessions.
func (b *Backend) failKey(name string) string   { return b.hash + ":fail:" + name }
func (b *Backend) blockKey(name string) string  { return b.hash + ":block:" + name }
func (b *Backend) blocksKey(name string) string { return b.hash + ":blocks:" + name }

// CountFailure is authn.CounterKV.
func (b *Backend) CountFailure(ctx context.Context, name string, limit int, window, base, max time.Duration) (time.Duration, error) {
	ms, err := countFailureScript.Run(ctx, b.c, []string{b.failKey(name), b.blockKey(name), b.blocksKey(name)},
		limit, window.Milliseconds(), base.Milliseconds(), max.Milliseconds()).Int64()
	if err != nil {
		return 0, fmt.Errorf("redis: count failed login: %w", err)
	}
	return time.Duration(ms) * time.Millisecond, nil
}

// ForgetFailures is authn.CounterKV.
func (b *Backend) ForgetFailures(ctx context.Context, names ...string) error {
	keys := make([]string, 0, 2*len(names))
	for _, n := range names {
		keys = append(keys, b.failKey(n), b.blocksKey(n))
	}
	if len(keys) == 0 {
		return nil
	}
	if err := b.c.Del(ctx, keys...).Err(); err != nil {
		return fmt.Errorf("redis: forget failed logins: %w", err)
	}
	return nil
}

// Connect validates the options, connects and pings: a Redis that can't be reached or authenticated against is an error
// at start-up, never a silent fall back to another store.
func Connect(ctx context.Context, o Options) (*Backend, error) {
	if err := o.Validate(); err != nil {
		return nil, err
	}
	var tc *tls.Config
	if !o.AllowInsecure {
		var err error
		if tc, err = tlsConfig(o); err != nil {
			return nil, err
		}
	}
	b := New(newClient(o, tc), o.KeyPrefix, o.MaxSessions)
	pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := b.c.Ping(pctx).Err(); err != nil {
		_ = b.Close()
		return nil, fmt.Errorf("redis: %w", scrub(scrub(err, o.Password), o.SentinelPassword))
	}
	if err := b.ensureCounters(pctx); err != nil {
		_ = b.Close()
		return nil, fmt.Errorf("redis: %w", scrub(err, o.Password))
	}
	// remembered from the start, so that a replica lost before the first revocation is noticed
	if _, err := b.replicas(pctx); err != nil {
		slog.Warn("redis: couldn't ask about replicas (INFO replication); revocations will be reported as unconfirmed", "error", scrub(err, o.Password))
	}
	return b, nil
}

// newClient is one Redis, or the primary the Sentinels name (followed on every failover). tc is nil only with AllowInsecure.
func newClient(o Options, tc *tls.Config) *redis.Client {
	const timeout = 5 * time.Second
	if len(o.SentinelAddrs) > 0 {
		return redis.NewFailoverClient(&redis.FailoverOptions{
			MasterName: o.SentinelMaster, SentinelAddrs: o.SentinelAddrs, SentinelPassword: string(o.SentinelPassword),
			Username: o.Username, Password: string(o.Password), DB: o.DB, TLSConfig: tc,
			DialTimeout: timeout, ReadTimeout: timeout, WriteTimeout: timeout, MaxRetries: 2,
		})
	}
	return redis.NewClient(&redis.Options{
		Addr: o.Addr, Username: o.Username, Password: string(o.Password), DB: o.DB, TLSConfig: tc,
		DialTimeout: timeout, ReadTimeout: timeout, WriteTimeout: timeout, MaxRetries: 2,
	})
}

// New wraps a client (tests use it with a fake server).
func New(c redis.UniversalClient, prefix string, maxSessions int) *Backend {
	if maxSessions <= 0 {
		maxSessions = DefaultMaxSessions
	}
	return &Backend{c: c, hash: prefix + ":sessions", maxSessions: maxSessions}
}

// ensureCounters builds the counters if they are missing (a first start, or a Redis written by an earlier Vinaire).
func (b *Backend) ensureCounters(ctx context.Context) error {
	n, err := b.c.Exists(ctx, b.verKey()).Result()
	if err != nil {
		return err
	}
	if n == 0 {
		return rebuildScript.Run(ctx, b.c, b.keys()).Err()
	}
	return nil
}

// Close releases the connections.
func (b *Backend) Close() error { return b.c.Close() }

// scrub makes sure a driver error never carries the password.
func scrub(err error, pw Secret) error {
	if err == nil || pw == "" {
		return err
	}
	if strings.Contains(err.Error(), string(pw)) {
		return errors.New(strings.ReplaceAll(err.Error(), string(pw), "[REDACTED]"))
	}
	return err
}

func tlsConfig(o Options) (*tls.Config, error) {
	tc := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: o.ServerName}
	if o.CAFile != "" {
		pem, err := os.ReadFile(o.CAFile) // #nosec G304 -- a path the operator configured, never one from a request
		if err != nil {
			return nil, fmt.Errorf("REDIS_TLS_CA_FILE: %w", err)
		}
		pool, err := x509.SystemCertPool()
		if err != nil || pool == nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(pem) {
			return nil, errors.New("REDIS_TLS_CA_FILE holds no certificate")
		}
		tc.RootCAs = pool
	}
	return tc, nil
}

// Limits is what authn.SizedKV asks for: the session count the operator chose, and a byte budget in proportion.
func (b *Backend) Limits() (sessions, bytes int) {
	return b.maxSessions, b.maxSessions * bytesPerSession
}

func toMap(m map[string]string) map[string][]byte {
	out := make(map[string][]byte, len(m))
	for k, v := range m {
		out[k] = []byte(v)
	}
	return out
}

// Snapshot returns every field of the hash. Every write bumps <hash>:ver, so when it is what it was at the last read the
// hash is not read again (every replica asks every few seconds; most of the time nothing changed). The version and the hash
// are read in one transaction, so a cached version never belongs to older data than the one it is kept with.
func (b *Backend) Snapshot(ctx context.Context) (map[string][]byte, error) {
	ver, err := b.c.Get(ctx, b.verKey()).Result()
	if errors.Is(err, redis.Nil) {
		if err := b.ensureCounters(ctx); err != nil {
			return nil, fmt.Errorf("redis: read sessions: %w", err)
		}
		ver, err = b.c.Get(ctx, b.verKey()).Result()
	}
	if err != nil {
		b.forget()
		return nil, fmt.Errorf("redis: read sessions: %w", err)
	}
	b.mu.Lock()
	if b.cache != nil && b.cacheVer == ver {
		out := copyMap(b.cache)
		b.mu.Unlock()
		return out, nil
	}
	b.mu.Unlock()
	var verCmd *redis.StringCmd
	var allCmd *redis.MapStringStringCmd
	if _, err := b.c.TxPipelined(ctx, func(p redis.Pipeliner) error {
		verCmd = p.Get(ctx, b.verKey())
		allCmd = p.HGetAll(ctx, b.hash)
		return nil
	}); err != nil {
		b.forget()
		return nil, fmt.Errorf("redis: read sessions: %w", err)
	}
	all := toMap(allCmd.Val())
	b.mu.Lock()
	b.cacheVer, b.cache = verCmd.Val(), all
	b.mu.Unlock()
	return copyMap(all), nil
}

// forget drops the cached hash after a failed read (Roadmap Phase 141): the Redis that answers next may be another one (a
// failover, a restart without its data) whose version counter has reached the same number with other content.
func (b *Backend) forget() {
	b.mu.Lock()
	b.cache, b.cacheVer = nil, ""
	b.mu.Unlock()
}

func copyMap(m map[string][]byte) map[string][]byte {
	out := make(map[string][]byte, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// Put sets one field (no limit is checked here; the counters follow).
func (b *Backend) Put(ctx context.Context, key string, sealed []byte) error {
	if _, err := b.run(ctx, writeScript, key, sealed, "put", 0, 0); err != nil {
		return fmt.Errorf("write session: %w", err)
	}
	return nil
}

// Remove deletes one field; one that isn't there is not an error.
func (b *Backend) Remove(ctx context.Context, key string) error {
	if _, err := b.run(ctx, removeScript, key); err != nil {
		return fmt.Errorf("remove session: %w", err)
	}
	return nil
}

// RemoveAll is Remove of several fields in one call (authn.BulkKV).
func (b *Backend) RemoveAll(ctx context.Context, keys ...string) error {
	if len(keys) == 0 {
		return nil
	}
	args := make([]any, len(keys))
	for i, k := range keys {
		args[i] = k
	}
	if _, err := b.run(ctx, removeAllScript, args...); err != nil {
		return fmt.Errorf("remove: %w", err)
	}
	return nil
}

// replicaWait is how long a removal waits for the replicas. It is kept under the client's read timeout.
const replicaWait = 2 * time.Second

// replicas asks how many replicas the Redis has connected now, and remembers that it had one.
func (b *Backend) replicas(ctx context.Context) (int, error) {
	info, err := b.c.Info(ctx, "replication").Result()
	if err != nil {
		return 0, err
	}
	for _, line := range strings.Split(info, "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "connected_slaves:"); ok {
			n, err := strconv.Atoi(v)
			if err != nil {
				return 0, errors.New("INFO replication: connected_slaves is not a number")
			}
			if n > 0 {
				b.mu.Lock()
				b.replicated = true
				b.mu.Unlock()
			}
			return n, nil
		}
	}
	return 0, errors.New("INFO replication has no connected_slaves")
}

// RemoveReplicated is authn.ReplicatedKV: Remove, then WAIT until every connected replica has the removal. An error means
// the key was not removed; confirmed=false, that it was and no replica vouches for it (why is logged). Without a replica it
// is Remove, confirmed. A Redis that had a replica and has none now is not confirmed — a replica cut off for longer than
// repl-timeout is no longer counted, and it may be the one Sentinel promotes — and so is one that will not say (an ACL
// without INFO or WAIT).
func (b *Backend) RemoveReplicated(ctx context.Context, key string) (confirmed bool, err error) {
	if err := b.Remove(ctx, key); err != nil {
		return false, err
	}
	return b.ConfirmRemovals(ctx, key), nil
}

// ConfirmRemovals is authn.ReplicatedKV: one WAIT for every key in keys, which Remove has already taken. false: no replica
// vouches for them (why is logged); the same rules as RemoveReplicated.
func (b *Backend) ConfirmRemovals(ctx context.Context, keys ...string) bool {
	if err := b.confirmRemovals(ctx, keys); err != nil {
		slog.Warn("redis: a removal was not confirmed by a replica", "keys", len(keys), "error", err)
		return false
	}
	return true
}

func (b *Backend) confirmRemovals(ctx context.Context, keys []string) error {
	n, err := b.replicas(ctx)
	if err != nil {
		return err
	}
	if n == 0 {
		b.mu.Lock()
		had := b.replicated
		b.mu.Unlock()
		if had {
			return errors.New("no replica is connected now")
		}
		return nil
	}
	// WAIT counts for the writes of its own connection, so it goes with a write in one pipeline. The removals are made again
	// (they are idempotent): after a failover in between, the one answering now may not have them.
	var got *redis.Cmd
	if _, err := b.c.Pipelined(ctx, func(p redis.Pipeliner) error {
		for _, key := range keys {
			removeScript.Eval(ctx, p, b.keys(), key)
		}
		p.Incr(ctx, b.verKey())
		got = p.Do(ctx, "WAIT", n, replicaWait.Milliseconds())
		return nil
	}); err != nil {
		return err
	}
	acked, err := got.Int()
	if err != nil {
		return err
	}
	if acked < n {
		return fmt.Errorf("%d of %d replicas answered", acked, n)
	}
	return nil
}

// guarded runs fn on the hash as it is NOW and writes what fn returns, but only if the hash did not change in between
// (WATCH, MULTI, EXEC): a change makes the transaction fail, the hash is read again and fn decides again.
// fn returns (value, write, err): write=false is "nothing to write, not an error".
func (b *Backend) guarded(ctx context.Context, key string, fn func(cur map[string][]byte) (value []byte, write bool, err error)) (bool, error) {
	for i := 0; i < txAttempts; i++ {
		wrote := false
		err := b.c.Watch(ctx, func(tx *redis.Tx) error {
			m, err := tx.HGetAll(ctx, b.hash).Result()
			if err != nil {
				return err
			}
			val, write, ferr := fn(toMap(m))
			if ferr != nil {
				return &passthrough{ferr}
			}
			if !write {
				return nil
			}
			// The exact path read everything, so it also puts the counters right (they are set, not adjusted).
			size, count := 0, 0
			for k, v := range m {
				if k == key {
					continue
				}
				size += len(k) + len(v)
				if strings.HasPrefix(k, "s-") {
					count++
				}
			}
			size += len(key) + len(val)
			if strings.HasPrefix(key, "s-") {
				count++
			}
			_, err = tx.TxPipelined(ctx, func(p redis.Pipeliner) error {
				p.HSet(ctx, b.hash, key, val)
				p.Set(ctx, b.bytesKey(), size, 0)
				p.Set(ctx, b.countKey(), count, 0)
				p.Incr(ctx, b.verKey())
				return nil
			})
			if err == nil {
				wrote = true
			}
			return err
		}, b.hash)
		var pt *passthrough
		switch {
		case err == nil:
			return wrote, nil
		case errors.As(err, &pt):
			return false, pt.err
		case errors.Is(err, redis.TxFailedErr):
			continue
		default:
			return false, fmt.Errorf("redis: %w", err)
		}
	}
	return false, errors.New("redis: the sessions kept changing; couldn't save")
}

// passthrough carries the caller's own error (ErrTooManySessions …) out of the transaction untouched.
type passthrough struct{ err error }

func (p *passthrough) Error() string { return p.err.Error() }

// PutGuarded adds a field decided on the hash as it is now.
func (b *Backend) PutGuarded(ctx context.Context, key string, build func(current map[string][]byte) ([]byte, error)) error {
	_, err := b.guarded(ctx, key, func(cur map[string][]byte) ([]byte, bool, error) {
		v, err := build(cur)
		return v, err == nil, err
	})
	return err
}

// ReplaceGuarded replaces a field only if it is still there.
func (b *Backend) ReplaceGuarded(ctx context.Context, key string, build func(current map[string][]byte) ([]byte, error)) (bool, error) {
	return b.guarded(ctx, key, func(cur map[string][]byte) ([]byte, bool, error) {
		if _, ok := cur[key]; !ok {
			return nil, false, nil
		}
		v, err := build(cur)
		return v, err == nil, err
	})
}

// PutIfPresent is ReplaceGuarded with a value decided beforehand.
func (b *Backend) PutIfPresent(ctx context.Context, key string, sealed []byte) (bool, error) {
	return b.ReplaceGuarded(ctx, key, func(map[string][]byte) ([]byte, error) { return sealed, nil })
}

func parseLease(v []byte) (holder string, until time.Time) {
	h, e, ok := strings.Cut(string(v), "|")
	if !ok || h == "" {
		return "", time.Time{}
	}
	n, err := strconv.ParseInt(e, 10, 64)
	if err != nil {
		return "", time.Time{}
	}
	return h, time.Unix(n, 0)
}

// Claim takes the lease key for holder until ttl has passed; false when someone else's unexpired lease is there.
func (b *Backend) Claim(ctx context.Context, key, holder string, ttl time.Duration) (bool, error) {
	now := time.Now()
	n, err := b.run(ctx, claimScript, key, holder, now.Unix(), now.Add(ttl).Unix())
	if err != nil {
		return false, err
	}
	return n == codeOK, nil
}

// Release gives a lease back, only if holder still holds it.
func (b *Backend) Release(ctx context.Context, key, holder string) error {
	_, err := b.run(ctx, releaseScript, key, holder)
	return err
}
