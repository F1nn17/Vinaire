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
	"net"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
)

// Options is the operator's configuration of the Redis (environment variables, see internal/config).
type Options struct {
	Addr     string // host:port
	Username string
	Password Secret
	DB       int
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
)

var (
	addrPattern   = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]{0,251}[A-Za-z0-9])?:[0-9]{1,5}$`)
	prefixPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
	namePattern   = regexp.MustCompile(`^[A-Za-z0-9._-]{0,128}$`)
)

// Validate checks every field that reaches the connection or a key, and fills the defaults.
func (o *Options) Validate() error {
	if !addrPattern.MatchString(o.Addr) {
		return errors.New("REDIS_ADDR must be host:port")
	}
	_, port, _ := net.SplitHostPort(o.Addr)
	if p, err := strconv.Atoi(port); err != nil || p < 1 || p > 65535 {
		return errors.New("REDIS_ADDR has an invalid port")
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

// Backend implements authn.KV (and authn.SizedKV) over one Redis hash.
type Backend struct {
	c           redis.UniversalClient
	hash        string
	maxSessions int
}

// Connect validates the options, connects and pings: a Redis that can't be reached or authenticated against is an error
// at start-up, never a silent fall back to another store.
func Connect(ctx context.Context, o Options) (*Backend, error) {
	if err := o.Validate(); err != nil {
		return nil, err
	}
	ro := &redis.Options{
		Addr: o.Addr, Username: o.Username, Password: string(o.Password), DB: o.DB,
		DialTimeout: 5 * time.Second, ReadTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second,
		MaxRetries: 2,
	}
	if !o.AllowInsecure {
		tc, err := tlsConfig(o)
		if err != nil {
			return nil, err
		}
		ro.TLSConfig = tc
	}
	b := New(redis.NewClient(ro), o.KeyPrefix, o.MaxSessions)
	pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := b.c.Ping(pctx).Err(); err != nil {
		_ = b.Close()
		return nil, fmt.Errorf("redis: %w", scrub(err, o.Password))
	}
	return b, nil
}

// New wraps a client (tests use it with a fake server).
func New(c redis.UniversalClient, prefix string, maxSessions int) *Backend {
	if maxSessions <= 0 {
		maxSessions = DefaultMaxSessions
	}
	return &Backend{c: c, hash: prefix + ":sessions", maxSessions: maxSessions}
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

// Snapshot returns every field of the hash.
func (b *Backend) Snapshot(ctx context.Context) (map[string][]byte, error) {
	m, err := b.c.HGetAll(ctx, b.hash).Result()
	if err != nil {
		return nil, fmt.Errorf("redis: read sessions: %w", err)
	}
	return toMap(m), nil
}

// Put sets one field.
func (b *Backend) Put(ctx context.Context, key string, sealed []byte) error {
	if err := b.c.HSet(ctx, b.hash, key, sealed).Err(); err != nil {
		return fmt.Errorf("redis: write session: %w", err)
	}
	return nil
}

// Remove deletes one field; one that isn't there is not an error.
func (b *Backend) Remove(ctx context.Context, key string) error {
	if err := b.c.HDel(ctx, b.hash, key).Err(); err != nil {
		return fmt.Errorf("redis: remove session: %w", err)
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
			_, err = tx.TxPipelined(ctx, func(p redis.Pipeliner) error {
				p.HSet(ctx, b.hash, key, val)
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
	taken := false
	_, err := b.guarded(ctx, key, func(cur map[string][]byte) ([]byte, bool, error) {
		if h, until := parseLease(cur[key]); h != "" && h != holder && until.After(time.Now()) {
			taken = false
			return nil, false, nil
		}
		taken = true
		return []byte(fmt.Sprintf("%s|%d", holder, time.Now().Add(ttl).Unix())), true, nil
	})
	if err != nil {
		return false, err
	}
	return taken, nil
}

// Release gives a lease back, only if holder still holds it.
func (b *Backend) Release(ctx context.Context, key, holder string) error {
	for i := 0; i < txAttempts; i++ {
		err := b.c.Watch(ctx, func(tx *redis.Tx) error {
			v, err := tx.HGet(ctx, b.hash, key).Result()
			if errors.Is(err, redis.Nil) {
				return nil
			}
			if err != nil {
				return err
			}
			if h, _ := parseLease([]byte(v)); h != holder {
				return nil
			}
			_, err = tx.TxPipelined(ctx, func(p redis.Pipeliner) error {
				p.HDel(ctx, b.hash, key)
				return nil
			})
			return err
		}, b.hash)
		switch {
		case err == nil:
			return nil
		case errors.Is(err, redis.TxFailedErr):
			continue
		default:
			return fmt.Errorf("redis: %w", err)
		}
	}
	return nil // it lapses by itself
}
