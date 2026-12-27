package authn

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/f1nn17/vinaire/backend/internal/safego"
)

// A session store shared by several replicas (Roadmap Phase 48). Each session is one
// key in a Secret of Vinaire's own namespace, written and removed with a merge patch of
// that key alone — so two replicas never overwrite each other's logins — and sealed with
// the registry's key: the Secret holds no readable token. The key is the SHA-256 of the
// session id, never the id, so a copy of the Secret doesn't give anyone a cookie.

// Sealer encrypts and decrypts the stored sessions (clusters.Cipher).
type Sealer interface {
	Seal(plain []byte) []byte
	Open(sealed []byte) ([]byte, error)
}

// KV is the shared place the sessions live: one Secret, one key per session.
type KV interface {
	// Snapshot returns every key (sealed values).
	Snapshot(ctx context.Context) (map[string][]byte, error)
	// Put and Remove touch exactly one key.
	Put(ctx context.Context, key string, sealed []byte) error
	// PutIfPresent is Put that never creates: it writes only if the key is in the store at that moment (a version check
	// on the Secret, so a key removed between the read and the write is not brought back) and says whether it was.
	// A session that was revoked while it was being renewed must stay revoked. (Roadmap Phase 100)
	PutIfPresent(ctx context.Context, key string, sealed []byte) (present bool, err error)
	// ReplaceGuarded is PutIfPresent decided on the store's content at the moment of the write: build gets the current data
	// and returns the new sealed value or an error (returned as it is, nothing written). It is what keeps a renewal inside
	// the byte budget Create keeps. (Roadmap Phase 116)
	ReplaceGuarded(ctx context.Context, key string, build func(current map[string][]byte) ([]byte, error)) (present bool, err error)
	Remove(ctx context.Context, key string) error
	// PutGuarded adds one session decided against the store's content at the moment of the write: build gets the
	// current data and returns the sealed value or an error (which is returned and writes nothing); the write fails and
	// build is run again if the data changed in between. This is what makes the session cap and the size cap atomic
	// with the write, between replicas. (Roadmap Phase 114)
	PutGuarded(ctx context.Context, key string, build func(current map[string][]byte) ([]byte, error)) error
	// Claim takes the lease named key for holder until ttl has passed, and says whether it is held now: false when someone
	// else's unexpired lease is there. It is atomic (a version check on the Secret), which Put is not. Release gives it
	// back, only if holder still holds it. (Roadmap Phase 95)
	Claim(ctx context.Context, key, holder string, ttl time.Duration) (bool, error)
	Release(ctx context.Context, key, holder string) error
}

// SizedKV is implemented by a KV whose room differs from a Kubernetes Secret's (a Redis, Roadmap Phase 125): it says how many
// sessions and how many bytes in all the store may hold. A KV without it gets the Secret's limits below.
type SizedKV interface {
	Limits() (sessions, bytes int)
}

// BudgetedKV is implemented by a KV that can keep the session count and the byte budget in counters of its own and decide a write
// against them without reading the whole store (the Redis one, Roadmap Phase 129): reading everything for every login and renewal
// costs more the more sessions there are. Both methods say ok=false when they cannot decide cheaply or the counters show no room;
// the caller then takes the exact path above (PutGuarded / ReplaceGuarded), which reads the store, counts only live sessions and
// puts the counters right. So a counter that drifted can only cost a slower write, never a session over the limit that matters.
type BudgetedKV interface {
	// TryInsert adds the session key if the counters show room for it (fewer than maxSessions, maxBytes not exceeded).
	TryInsert(ctx context.Context, key string, sealed []byte, maxSessions, maxBytes int) (ok bool, err error)
	// TryReplace replaces key only if it is there (present) and the budget allows; ok=false means "decide it the exact way".
	TryReplace(ctx context.Context, key string, sealed []byte, maxBytes int) (present, ok bool, err error)
}

// ErrStoreUnavailable is returned when the shared store can't be written to.
var ErrStoreUnavailable = errors.New("the shared session store is unavailable")

// ErrNotReplicated is returned when a session was removed from the store but no replica of it confirmed the removal: the
// session is ended now, and could come back if a replica that never got the removal is promoted. (Owner decision of
// 2026-12-25.)
var ErrNotReplicated = errors.New("the session was ended, but no replica of the session store confirmed it")

// ReplicatedKV is implemented by a KV that may have replicas of its own (Redis). RemoveReplicated is Remove that also waits
// for the replicas to confirm: an error means the key was not removed; confirmed is false when it was removed and the
// replicas did not confirm it, true when they did or there are none. ConfirmRemovals is the waiting alone, once for a group
// of keys that Remove has already taken (audit VNR-27): waiting key by key would leave the last one usable for as long as
// the replicas make all the others wait.
type ReplicatedKV interface {
	RemoveReplicated(ctx context.Context, key string) (confirmed bool, err error)
	ConfirmRemovals(ctx context.Context, keys ...string) (confirmed bool)
}

// maxSharedSessions keeps the Secret well under Kubernetes' 1 MiB limit (an OIDC
// ID token with its sealing overhead is a few KiB).
const maxSharedSessions = 200

// ErrSessionStoreFull is returned when the shared Secret has no room for one more session in bytes (Kubernetes caps a
// Secret at 1 MiB), even though the session count is below its limit — a few very large tokens can do it.
var ErrSessionStoreFull = errors.New("the shared session store is out of space")

// ErrSessionTooLarge is returned for one session that alone would be unreasonably large (an enormous token).
var ErrSessionTooLarge = errors.New("the session's credentials are too large to store")

const (
	// maxSessionBytes bounds one sealed session.
	maxSessionBytes = 128 << 10
	// maxSharedBytes is the most the sessions Secret may hold (keys and values), kept well under the 1 MiB limit
	// so the lease keys and the API's own overhead still fit.
	maxSharedBytes = 900 << 10
)

// vars so tests can shorten them
var (
	snapshotTTL    = 3 * time.Second        // how stale a replica's view of the others' logins may be
	missRefreshGap = 500 * time.Millisecond // a cookie we don't know forces one look, at most this often
)

type storedSession struct {
	Token    string `json:"t"`
	Username string `json:"u,omitempty"`
	K8sUser  string `json:"k,omitempty"`
	Expires  int64  `json:"e"`
	// when the person signed in, in nanoseconds (several sign-ins can share a second); absent in sessions stored before
	SignedIn int64 `json:"si,omitempty"`
	// renewal (Phase 84); the whole blob is sealed
	RefreshToken string `json:"r,omitempty"`
	Subject      string `json:"s,omitempty"`
	Issuer       string `json:"i,omitempty"`
	TokenExpires int64  `json:"te,omitempty"`
	Validated    int64  `json:"va,omitempty"`
	Cluster      string `json:"c,omitempty"`
	Sid          string `json:"sd,omitempty"`
}

// SharedStore implements Store on top of KV.
type SharedStore struct {
	kv     KV
	sealer Sealer
	holder string // this process, for the renewal leases

	maxSessions int // how many live sessions the store takes (maxSharedSessions unless the KV says otherwise)
	maxBytes    int // how many bytes in all (maxSharedBytes unless the KV says otherwise)

	mu       sync.Mutex
	snap     map[string]*Session  // by key
	blocks   map[string]time.Time // login blocks other replicas wrote (sharedblocks.go), by key
	forwards map[string]Forward   // codes and grants of the port-forward hosts (forwards.go), by key
	// forwardKey names the apps' hosts
	forwardKey []byte
	// forwardsUsed: the store holds the hosts' key, so a code or a grant may have been made somewhere
	forwardsUsed bool
	snapAt       time.Time
	lastOK       time.Time // the last time the Secret was read successfully
	failing      bool      // the last read failed: further reads happen in the background, never in a request
	reading      bool      // such a background read is under way
	forcedAt     time.Time
	forced       *forcedRead // the read for unknown cookies that is waiting its turn or under way
	forcedN      uint64      // how many of those reads have started
	// Reads may finish out of order: one that started before the last applied read, or before a session ended here,
	// must not put that session back.
	loadN   uint64               // reads started
	applied uint64               // the newest read the view comes from
	removed map[string]time.Time // sessions ended here lately, by key
	// staleLimit: how long the last good view may keep admitting sessions while the Secret can't be read. Zero: no
	// limit (availability first). (Roadmap Phase 111)
	staleLimit time.Duration
	warnedAt   time.Time
}

// SetStaleLimit makes the store fail closed: once the Secret has not been read for longer than d, no session from the
// shared view is admitted until a read succeeds again (the sessions are not deleted — they work again afterwards). It is
// the answer to "a replica cut off from the API keeps honouring a session another replica has revoked": with a limit the
// revoke bound holds even through an outage, at the price of everyone being signed out of that replica while it lasts.
// Zero (the default) keeps the last view for as long as the outage lasts. Call it before the store is used.
func (s *SharedStore) SetStaleLimit(d time.Duration) {
	s.mu.Lock()
	s.staleLimit = d
	s.mu.Unlock()
}

// NewSharedStore builds the store; call StartJanitor to let it tidy up.
func NewSharedStore(kv KV, sealer Sealer) *SharedStore {
	s := &SharedStore{kv: kv, sealer: sealer, snap: map[string]*Session{}, blocks: map[string]time.Time{}, removed: map[string]time.Time{}, holder: NewSessionID()[:16],
		maxSessions: maxSharedSessions, maxBytes: maxSharedBytes}
	if sz, ok := kv.(SizedKV); ok {
		if n, b := sz.Limits(); n > 0 && b > 0 {
			s.maxSessions, s.maxBytes = n, b
		}
	}
	return s
}

func storeKey(id string) string {
	sum := sha256.Sum256([]byte(id))
	return "s-" + hex.EncodeToString(sum[:])
}

// Ref is what the sessions list shows and what revoking takes: a short fingerprint
// of the session, from which the id (the cookie) can't be recovered.
func Ref(id string) string { return storeKey(id)[2:18] }

func (s *SharedStore) decode(sealed []byte, now time.Time) (*Session, bool) {
	plain, err := s.sealer.Open(sealed)
	if err != nil {
		return nil, false
	}
	var st storedSession
	if json.Unmarshal(plain, &st) != nil || st.Token == "" {
		return nil, false
	}
	exp := time.Unix(st.Expires, 0)
	if !exp.After(now) {
		return nil, false
	}
	out := &Session{K8sToken: st.Token, Username: st.Username, KubernetesUser: st.K8sUser, ExpiresAt: exp,
		RefreshToken: st.RefreshToken, Subject: st.Subject, Issuer: st.Issuer, Cluster: st.Cluster, Sid: st.Sid}
	if st.SignedIn > 0 {
		out.SignedInAt = time.Unix(0, st.SignedIn)
	}
	if st.TokenExpires > 0 {
		out.TokenExpiresAt = time.Unix(st.TokenExpires, 0)
	}
	if st.Validated > 0 {
		out.ValidatedAt = time.Unix(st.Validated, 0)
	}
	return out, true
}

// refresh reloads the shared view if it is older than max (a failed reload keeps the
// old view and tries again soon, so the store being down can't turn every request into
// an API call). Once a read has failed, the next ones run in the background and a request
// goes on with the view it has: a request must not wait out the API's timeout while the API
// is unreachable (measured with two real pods: every request hung 10 s or more) — the first
// failing read is the only one a request pays for. (Roadmap Phase 111)
func (s *SharedStore) refresh(max time.Duration) {
	s.mu.Lock()
	if time.Since(s.snapAt) < max {
		s.mu.Unlock()
		return
	}
	if s.failing {
		if s.reading {
			s.mu.Unlock()
			return
		}
		s.reading = true
		s.snapAt = time.Now()
		s.mu.Unlock()
		go func() {
			defer func() {
				s.mu.Lock()
				s.reading = false
				s.mu.Unlock()
			}()
			defer safego.Recover(safego.SessionStore)
			s.load()
		}()
		return
	}
	s.snapAt = time.Now()
	s.mu.Unlock()
	s.load()
}

// storeCallTimeout bounds each call a replica makes to the shared Secret. A variable so that a test can shorten it; the renewal
// lease (renew.go) is computed from it, because a renewal that saves its result is made of such calls.
var storeCallTimeout = 8 * time.Second

// load reads the Secret and replaces the view; on an error it keeps the old one.
func (s *SharedStore) load() {
	ctx, cancel := context.WithTimeout(context.Background(), storeCallTimeout)
	defer cancel()
	s.mu.Lock()
	s.loadN++
	n := s.loadN
	s.mu.Unlock()
	raw, err := s.kv.Snapshot(ctx)
	if err != nil {
		s.mu.Lock()
		s.failing = true
		if time.Since(s.warnedAt) > time.Minute {
			s.warnedAt = time.Now()
			slog.Warn("shared session store: couldn't read it — using the last view", "error", err)
		}
		s.mu.Unlock()
		return
	}
	now := time.Now()
	next := make(map[string]*Session, len(raw))
	nextBlocks := map[string]time.Time{}
	nextForwards := map[string]Forward{}
	for k, v := range raw {
		if strings.HasPrefix(k, forwardPrefix) {
			if f, ok := s.decodeForward(v, now); ok {
				nextForwards[k] = f
			}
			continue
		}
		if strings.HasPrefix(k, blockPrefix) {
			if until, ok := s.decodeBlock(v, now); ok {
				nextBlocks[k] = until
			}
			continue
		}
		if !strings.HasPrefix(k, "s-") {
			continue
		}
		if sess, ok := s.decode(v, now); ok {
			next[k] = sess
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if n < s.applied {
		return // a newer read is already in place
	}
	s.applied = n
	for k, at := range s.removed {
		if time.Since(at) > 2*storeCallTimeout { // no read that started before the removal can still be under way
			delete(s.removed, k)
			continue
		}
		delete(next, k)
	}
	s.snap = next
	s.blocks = nextBlocks
	s.forwards = nextForwards
	_, s.forwardsUsed = raw[forwardKeyKey]
	s.lastOK = now
	s.failing = false
}

// forgetLocked drops a session that the store no longer holds. Its id is never used again, so a read that was taken
// before the removal is not allowed to bring it back. s.mu is held.
func (s *SharedStore) forgetLocked(key string) {
	delete(s.snap, key)
	s.removed[key] = time.Now()
}

// Get looks in the view first. A cookie the view does not know may be a login made on another replica a moment ago, so
// it is answered by a read that started after it arrived. Those reads are shared by everyone waiting and start at most
// once per missRefreshGap, so a flood of unknown cookies costs the same as one. No lock is held while reading or waiting.
func (s *SharedStore) Get(id string) (*Session, bool) {
	key := storeKey(id)
	s.mu.Lock()
	arrived := s.forcedN
	s.mu.Unlock()
	s.refresh(snapshotTTL)
	for {
		if sess, ok := s.lookup(key, id); ok {
			return sess, true
		}
		r, lead, wait := s.joinForcedRead()
		if r == nil {
			return s.lookup(key, id)
		}
		if lead {
			s.runForcedRead(r, wait)
		} else {
			<-r.done
		}
		if r.n > arrived { // it started after this request came: its answer is final
			return s.lookup(key, id)
		}
	}
}

// forcedRead is one read of the store made for cookies the view does not know.
type forcedRead struct {
	n    uint64 // which one it is, set when it starts; read only after done
	done chan struct{}
}

// maxForcedWait is the longest a request waits for the turn of the next read; past it the cookie is refused.
const maxForcedWait = time.Second

// joinForcedRead returns the read to wait for: the pending one, or a new one that the caller must run (lead) after
// wait. nil: don't wait. While the store can't be read nothing waits for it (Roadmap Phase 111): a read is started in
// the background and the cookie is judged by the view there is.
func (s *SharedStore) joinForcedRead() (r *forcedRead, lead bool, wait time.Duration) {
	s.mu.Lock()
	wait = missRefreshGap - time.Since(s.forcedAt)
	if s.failing {
		again := wait < 0
		if again {
			s.forcedAt = time.Now()
		}
		s.mu.Unlock()
		if again {
			s.refresh(0)
		}
		return nil, false, 0
	}
	defer s.mu.Unlock()
	if s.forced != nil {
		return s.forced, false, 0
	}
	if wait > maxForcedWait {
		return nil, false, 0
	}
	s.forced = &forcedRead{done: make(chan struct{})}
	return s.forced, true, wait
}

func (s *SharedStore) runForcedRead(r *forcedRead, wait time.Duration) {
	defer func() {
		s.mu.Lock()
		s.forced = nil
		s.mu.Unlock()
		close(r.done)
	}()
	if wait > 0 {
		time.Sleep(wait)
	}
	s.mu.Lock()
	s.forcedN++
	r.n = s.forcedN
	s.forcedAt = time.Now()
	s.mu.Unlock()
	s.refresh(0)
}

func (s *SharedStore) lookup(key, id string) (*Session, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.snap[key]
	if !ok || time.Now().After(sess.ExpiresAt) {
		return nil, false
	}
	if s.staleLimit > 0 && time.Since(s.lastOK) > s.staleLimit {
		return nil, false
	}
	out := *sess
	out.ID = id
	return &out, true
}

func encodeSession(sess *Session) ([]byte, error) {
	st := storedSession{Token: sess.K8sToken, Username: sess.Username, K8sUser: sess.KubernetesUser, Expires: sess.ExpiresAt.Unix(),
		RefreshToken: sess.RefreshToken, Subject: sess.Subject, Issuer: sess.Issuer, Cluster: sess.Cluster, Sid: sess.Sid}
	if !sess.SignedInAt.IsZero() {
		st.SignedIn = sess.SignedInAt.UnixNano()
	}
	if !sess.TokenExpiresAt.IsZero() {
		st.TokenExpires = sess.TokenExpiresAt.Unix()
	}
	if !sess.ValidatedAt.IsZero() {
		st.Validated = sess.ValidatedAt.Unix()
	}
	return json.Marshal(st) // #nosec G117 -- the blob is sealed by the caller (Sealer) before it reaches the Secret; it is never returned or logged
}

// Update writes a renewed session over the old one — the same key, so every replica finds it on its next
// look at the store.
func (s *SharedStore) Update(sess *Session) error {
	key := storeKey(sess.ID)
	blob, err := encodeSession(sess)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), storeCallTimeout)
	defer cancel()
	sealed := s.sealer.Seal(blob)
	if len(sealed) > maxSessionBytes {
		return ErrSessionTooLarge
	}
	// The store decides, not this replica's snapshot: another replica may have revoked the session a moment ago. The byte
	// budget is checked on the Secret as the write sees it, with this key's old value replaced (not added); lease keys count.
	present, err := s.replaceInStore(ctx, key, sealed, func(cur map[string][]byte) ([]byte, error) {
		size := 0
		for k, v := range cur {
			if k != key && !strings.HasPrefix(k, forwardPrefix) { // codes and grants have their own share (forwards.go)
				size += len(k) + len(v)
			}
		}
		if size+len(key)+len(sealed) > s.maxBytes {
			return nil, ErrSessionStoreFull
		}
		return sealed, nil
	})
	if errors.Is(err, ErrSessionStoreFull) {
		return err
	}
	if err != nil {
		slog.Warn("shared session store: couldn't save a renewed session", "error", err)
		return ErrStoreUnavailable
	}
	if !present {
		s.mu.Lock()
		s.forgetLocked(key)
		s.mu.Unlock()
		return ErrNoSession
	}
	stored := *sess
	stored.ID = ""
	s.mu.Lock()
	if _, ended := s.removed[key]; !ended {
		s.snap[key] = &stored
	}
	s.mu.Unlock()
	return nil
}

func (s *SharedStore) Create(sess *Session) error {
	blob, err := encodeSession(sess)
	if err != nil {
		return err
	}
	sealed := s.sealer.Seal(blob)
	if len(sealed) > maxSessionBytes {
		return ErrSessionTooLarge
	}
	ctx, cancel := context.WithTimeout(context.Background(), storeCallTimeout)
	defer cancel()
	key := storeKey(sess.ID)
	// The count and the size are checked against the Secret as the write sees it (a version-checked patch), not
	// against this replica's snapshot: two logins racing at the limit can't both get the last place.
	err = s.insertInStore(ctx, key, sealed, func(cur map[string][]byte) ([]byte, error) {
		now := time.Now()
		live, size := 0, 0
		for k, v := range cur {
			if k == key || strings.HasPrefix(k, forwardPrefix) { // codes and grants have their own share (forwards.go)
				continue
			}
			size += len(k) + len(v)
			if !strings.HasPrefix(k, "s-") {
				continue
			}
			if other, ok := s.decode(v, now); ok && other.ExpiresAt.After(now) {
				live++
			}
		}
		if live >= s.maxSessions {
			return nil, ErrTooManySessions
		}
		if size+len(key)+len(sealed) > s.maxBytes {
			return nil, ErrSessionStoreFull
		}
		return sealed, nil
	})
	if err != nil {
		if errors.Is(err, ErrTooManySessions) || errors.Is(err, ErrSessionStoreFull) {
			return err
		}
		slog.Warn("shared session store: couldn't save a login", "error", err)
		return ErrStoreUnavailable
	}
	stored := *sess
	stored.ID = ""
	s.mu.Lock()
	s.snap[key] = &stored
	s.mu.Unlock()
	return nil
}

// insertInStore adds a session: through the store's own counters when it has them (no read of the whole store), otherwise — or when
// the counters say it is full — the exact way, deciding on the store's content in build.
func (s *SharedStore) insertInStore(ctx context.Context, key string, sealed []byte, build func(map[string][]byte) ([]byte, error)) error {
	if b, ok := s.kv.(BudgetedKV); ok {
		if done, err := b.TryInsert(ctx, key, sealed, s.maxSessions, s.maxBytes); err != nil || done {
			return err
		}
	}
	return s.kv.PutGuarded(ctx, key, build)
}

// replaceInStore is insertInStore for a renewal of a session that must still be there.
func (s *SharedStore) replaceInStore(ctx context.Context, key string, sealed []byte, build func(map[string][]byte) ([]byte, error)) (bool, error) {
	if b, ok := s.kv.(BudgetedKV); ok {
		if present, done, err := b.TryReplace(ctx, key, sealed, s.maxBytes); err != nil || done {
			return present, err
		}
	}
	return s.kv.ReplaceGuarded(ctx, key, build)
}

// Delete is a person signing out: this replica forgets the session at once and the Secret is cleaned best-effort (the
// janitor removes what is left at expiry). An administrator's revoke is stricter — see Revoke.
func (s *SharedStore) Delete(id string) {
	key := storeKey(id)
	s.mu.Lock()
	delete(s.snap, key)
	s.mu.Unlock()
	if err := s.remove(key); err != nil {
		slog.Warn("shared session store: couldn't remove a session", "error", err)
		return
	}
	s.mu.Lock()
	s.forgetLocked(key)
	s.mu.Unlock()
	s.dropForwardsOf(key)
}

// DeleteStrict ends a session for every replica and returns ErrStoreUnavailable if the Secret did not take the change;
// the session then stays valid (and known here), so signing out can be tried again. ErrNotReplicated: the session is ended,
// but the store's replicas did not confirm it.
func (s *SharedStore) DeleteStrict(id string) error {
	err := s.end(storeKey(id))
	if err != nil && !errors.Is(err, ErrNotReplicated) {
		slog.Warn("shared session store: couldn't end a session at sign-out", "error", err)
		return ErrStoreUnavailable
	}
	return err
}

// end removes a session somebody asked to end, waiting for the store's replicas where it has any, and forgets it here
// unless it was not removed at all. ErrNotReplicated: removed, not confirmed.
func (s *SharedStore) end(key string) error {
	ctx, cancel := context.WithTimeout(context.Background(), storeCallTimeout)
	defer cancel()
	confirmed := true
	var err error
	if r, ok := s.kv.(ReplicatedKV); ok {
		confirmed, err = r.RemoveReplicated(ctx, key)
	} else {
		err = s.kv.Remove(ctx, key)
	}
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.forgetLocked(key)
	s.mu.Unlock()
	s.dropForwardsOf(key)
	if !confirmed {
		return ErrNotReplicated
	}
	return nil
}

// remove deletes the key from the shared Secret and returns the error if that did not happen.
func (s *SharedStore) remove(key string) error {
	ctx, cancel := context.WithTimeout(context.Background(), storeCallTimeout)
	defer cancel()
	return s.kv.Remove(ctx, key)
}

// SessionInfo describes one session for the administrator's list. It never carries the
// id or the token.
type SessionInfo struct {
	Ref       string    `json:"ref"`
	Owner     string    `json:"owner"`
	Username  string    `json:"username,omitempty"`
	ExpiresAt time.Time `json:"expiresAt"`
	// SignedInAt orders the sessions for the limit per identity; it is not part of the list an administrator sees.
	SignedInAt time.Time `json:"-"`
}

func (s *SharedStore) List() []SessionInfo {
	s.refresh(snapshotTTL)
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	out := make([]SessionInfo, 0, len(s.snap))
	for k, v := range s.snap {
		if v.ExpiresAt.After(now) {
			out = append(out, SessionInfo{Ref: k[2:18], Owner: v.OwnerKey(), Username: v.Username, ExpiresAt: v.ExpiresAt, SignedInAt: v.SignedInAt})
		}
	}
	return out
}

// Revoke ends the session for every replica. It reports success only once the deletion is saved in the shared Secret:
// when the API refuses, the session stays (here too) and ErrStoreUnavailable is returned, so nobody is told a session
// is gone while another replica can still honour it. (true, ErrNotReplicated): ended, not confirmed by a replica.
func (s *SharedStore) Revoke(ref string) (bool, error) {
	s.refresh(0)
	s.mu.Lock()
	var key string
	for k := range s.snap {
		if len(ref) >= 8 && strings.HasPrefix(k[2:], ref) {
			key = k
			break
		}
	}
	s.mu.Unlock()
	if key == "" {
		return false, nil
	}
	if err := s.end(key); err != nil {
		if errors.Is(err, ErrNotReplicated) {
			return true, err
		}
		slog.Warn("shared session store: couldn't revoke a session", "error", err)
		return false, ErrStoreUnavailable
	}
	return true, nil
}

// Evict ends a session to make room for a new sign-in of the same person (makeRoomFor). Nobody asked for it to be ended
// and somebody is waiting to sign in, so it is a plain removal that does not wait for the store's replicas.
func (s *SharedStore) Evict(ref string) error {
	s.mu.Lock()
	var key string
	for k := range s.snap {
		if len(ref) >= 8 && strings.HasPrefix(k[2:], ref) {
			key = k
			break
		}
	}
	s.mu.Unlock()
	if key == "" {
		return nil
	}
	if err := s.remove(key); err != nil {
		return ErrStoreUnavailable
	}
	s.mu.Lock()
	s.forgetLocked(key)
	s.mu.Unlock()
	s.dropForwardsOf(key)
	return nil
}

// StartJanitor removes expired sessions from the shared Secret every minute (any
// replica may; removing a key twice is harmless), and any value that no longer opens
// with the current key — it can never be used again.
func (s *SharedStore) StartJanitor(ctx context.Context) {
	go func() {
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
			func() {
				defer safego.Recover(safego.SessionStore)
				s.sweep(ctx)
			}()
		}
	}()
}

// sweep is one pass of the janitor.
func (s *SharedStore) sweep(ctx context.Context) {
	c, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	raw, err := s.kv.Snapshot(c)
	if err != nil {
		return
	}
	now := time.Now()
	for k, v := range raw {
		if strings.HasPrefix(k, blockPrefix) {
			if _, ok := s.decodeBlock(v, now); !ok {
				_ = s.kv.Remove(c, k) // an expired block
			}
			continue
		}
		if !strings.HasPrefix(k, "s-") {
			continue
		}
		if _, ok := s.decode(v, now); !ok {
			_ = s.kv.Remove(c, k)
		}
	}
	// codes and grants that expired or whose session is gone; the snapshot holds both, as of one moment
	if dead := s.deadForwards(raw, now); len(dead) > 0 {
		_ = s.removeForwards(c, dead)
	}
}

// A renewal of one session must not run on two replicas at once (Roadmap Phase 95): the identity provider rotates the
// refresh token on every use and treats a second use of the spent one as theft — it can end the person's session at the
// provider itself. Inside one process a singleflight prevents it; between replicas this lease does. It is a key of the
// same Secret, "l-<hash of the session id>", written with a version check, so the one that gets it is the only one that
// may present the refresh token.

func leaseKey(id string) string { return "l-" + storeKey(id)[2:] }

// AcquireRenewal tries to become the only replica renewing this session. release must be called when done.
func (s *SharedStore) AcquireRenewal(id string, ttl time.Duration) (release func(), acquired bool, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), storeCallTimeout)
	defer cancel()
	ok, err := s.kv.Claim(ctx, leaseKey(id), s.holder, ttl)
	if err != nil || !ok {
		return func() {}, false, err
	}
	return func() {
		ctx, cancel := context.WithTimeout(context.Background(), storeCallTimeout)
		defer cancel()
		if err := s.kv.Release(ctx, leaseKey(id), s.holder); err != nil {
			slog.Warn("shared session store: couldn't release a renewal lease (it expires by itself)", "error", err)
		}
	}, true, nil
}

// Fresh is the session as the store holds it now, not as this replica last saw it.
func (s *SharedStore) Fresh(id string) (*Session, bool) {
	s.refresh(0)
	return s.lookup(storeKey(id), id)
}

// RevokeMatching ends, for every replica, the sessions a back-channel logout names. All of them are removed first and the
// store's replicas are waited for once, for the whole group (audit VNR-27). Like Revoke it reports success only for
// deletions the shared store took: if some were refused, ErrStoreUnavailable is returned with the count of those removed,
// and the provider is told to retry.
func (s *SharedStore) RevokeMatching(m LogoutMatch) (int, error) {
	s.refresh(0)
	s.mu.Lock()
	var keys []string
	for k, v := range s.snap {
		if m.matches(v) {
			keys = append(keys, k)
		}
	}
	s.mu.Unlock()

	// One time limit for all the removals: a store that is down costs one timeout, not one per session.
	ctx, cancel := context.WithTimeout(context.Background(), storeCallTimeout)
	defer cancel()
	var removed []string
	var failed error
	for _, k := range keys {
		if err := s.kv.Remove(ctx, k); err != nil {
			failed = err
			continue
		}
		removed = append(removed, k)
		s.mu.Lock()
		s.forgetLocked(k)
		s.mu.Unlock()
	}

	// The removed ones are confirmed even after a partial failure: the retry no longer finds them.
	confirmed := true
	if r, ok := s.kv.(ReplicatedKV); ok && len(removed) > 0 {
		wctx, wcancel := context.WithTimeout(context.Background(), storeCallTimeout)
		defer wcancel()
		confirmed = r.ConfirmRemovals(wctx, removed...)
	}
	s.dropForwardsOf(removed...)
	if failed != nil {
		slog.Warn("shared session store: couldn't end every session at back-channel logout", "ended", len(removed), "of", len(keys), "error", failed)
		return len(removed), ErrStoreUnavailable
	}
	if !confirmed {
		return len(removed), ErrNotReplicated
	}
	return len(removed), nil
}
