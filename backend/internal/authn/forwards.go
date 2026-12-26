package authn

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"sort"
	"strings"
	"time"
)

// What a forwarded app's own host needs from the session store (Roadmap Phase 170, docs/adr/port-forward-hosts.md), so
// that it works on any replica:
//
//   - a code, issued to the main host and redeemed once, within a minute, on the app's host;
//   - a grant, which the app's host's cookie stands for;
//   - the key the hosts' labels are made with.
//
// Codes and grants are kept under the SHA-256 of the value the browser holds, never the value. In a shared store they
// are sealed like a session: they name the session, which the browser on the app's host never learns.
//
// They end with their session (Roadmap Phase 174): whatever ends it removes them too, after it, and what that misses is
// dropped before a new one is refused and by the janitor.

// Forward is a code or a grant.
type Forward struct {
	Session   string    `json:"s"`           // the session id: it stays on the server
	Owner     string    `json:"w,omitempty"` // Session.OwnerKey: whose it is, for the limit per person
	Label     string    `json:"l"`
	Cluster   string    `json:"c"`
	Namespace string    `json:"n"`
	Pod       string    `json:"p"`
	Scheme    string    `json:"h"`
	Port      int       `json:"o"`
	Origin    string    `json:"g,omitempty"` // of a code: the origin that asked for it
	Expires   time.Time `json:"e"`
	Issued    time.Time `json:"i"`
	Used      bool      `json:"u,omitempty"` // a redeemed code, kept until it expires
}

// ForwardStore is a session Store that also keeps them. Both stores do.
type ForwardStore interface {
	// ForwardKey is the key of the hosts' labels, the same on every replica.
	ForwardKey() ([]byte, error)
	PutCode(code string, f Forward) error
	// Code is the unredeemed code; TakeCode redeems it, once across all replicas.
	Code(code string) (Forward, bool)
	TakeCode(code string) (Forward, bool)
	// PutGrant keeps a grant, ending the same session's earlier grant for the same label.
	PutGrant(token string, f Forward) error
	Grant(token string) (Forward, bool)
	// Grants is how many grants the store holds; it says nothing about whose.
	Grants() int
}

// ErrTooManyForwards: the store holds as many codes and grants as it takes.
var ErrTooManyForwards = errors.New("too many forwarded apps are open")

const (
	forwardPrefix = "f-"
	forwardKeyKey = "k-forward"
	// forwardsPerSession codes, and as many grants, per session: the oldest goes to make room.
	forwardsPerSession = 16
	// forwardsPerPerson codes, and as many grants, for one person over all their sessions: the oldest goes.
	forwardsPerPerson = 32
	// maxMemoryForwards bounds the in-memory store.
	maxMemoryForwards = 4 * maxSessions

	// secretForwardBytes is the share of the sessions' Secret that codes and grants may take, on top of the sessions'
	// own budget (maxSharedBytes), so that they never take room from a sign-in; together they stay under 1 MiB.
	secretForwardBytes = 96 << 10
	// sizedForwardBytes is that share per session of a store with limits of its own (Redis).
	sizedForwardBytes = 2 << 10
	// forwardSlack is how far past its share the store may get while displaced entries are still to be removed.
	forwardSlack = 4 << 10
)

// forwardCleanupTimeout bounds removing an ended session's codes and grants: the session is already gone, and what is
// left is refused anyway. A variable so that a test can shorten it.
var forwardCleanupTimeout = 2 * time.Second

// BulkKV is implemented by a KV that removes several keys in one request.
type BulkKV interface {
	RemoveAll(ctx context.Context, keys ...string) error
}

func forwardID(kind, value string) string {
	sum := sha256.Sum256([]byte(value))
	return forwardPrefix + kind + "-" + hex.EncodeToString(sum[:])
}

func codeID(code string) string   { return forwardID("c", code) }
func grantID(token string) string { return forwardID("g", token) }

func newForwardKey() ([]byte, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return nil, err
	}
	return b, nil
}

// displaced names the entries of the same kind that make way for f: the same session's grant for the same label, that
// session's oldest beyond its cap, and then the same person's oldest beyond theirs.
func displaced(all map[string]Forward, id string, f Forward) []string {
	kind := id[:len(forwardPrefix)+2]
	var out, mine, theirs []string
	for k, v := range all {
		if k == id || !strings.HasPrefix(k, kind) {
			continue
		}
		switch {
		case v.Session == f.Session && kind == forwardPrefix+"g-" && v.Label == f.Label:
			out = append(out, k)
		case v.Session == f.Session:
			mine = append(mine, k)
		case f.Owner != "" && v.Owner == f.Owner:
			theirs = append(theirs, k)
		}
	}
	oldestFirst := func(keys []string) {
		sort.Slice(keys, func(i, j int) bool { return all[keys[i]].Issued.Before(all[keys[j]].Issued) })
	}
	if extra := len(mine) + 1 - forwardsPerSession; extra > 0 {
		oldestFirst(mine)
		out = append(out, mine[:extra]...)
		mine = mine[extra:]
	}
	if f.Owner == "" {
		return out
	}
	theirs = append(theirs, mine...)
	if extra := len(theirs) + 1 - forwardsPerPerson; extra > 0 {
		oldestFirst(theirs)
		out = append(out, theirs[:extra]...)
	}
	return out
}

// ---- in memory ----

func (s *MemoryStore) ForwardKey() ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.forwardKey == nil {
		k, err := newForwardKey()
		if err != nil {
			return nil, err
		}
		s.forwardKey = k
	}
	return s.forwardKey, nil
}

func (s *MemoryStore) putForward(id string, f Forward) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.forwards == nil {
		s.forwards = map[string]Forward{}
	}
	s.purgeForwardsLocked(time.Now())
	for _, k := range displaced(s.forwards, id, f) {
		delete(s.forwards, k)
	}
	if len(s.forwards) >= maxMemoryForwards {
		s.dropDeadForwardsLocked(time.Now())
		if len(s.forwards) >= maxMemoryForwards {
			return ErrTooManyForwards
		}
	}
	s.forwards[id] = f
	return nil
}

func (s *MemoryStore) purgeForwardsLocked(now time.Time) {
	for k, f := range s.forwards {
		if !f.Expires.After(now) {
			delete(s.forwards, k)
		}
	}
}

// dropDeadForwardsLocked removes the entries of sessions that are not there any more (or have expired).
func (s *MemoryStore) dropDeadForwardsLocked(now time.Time) {
	for k, f := range s.forwards {
		if sess, ok := s.sessions[f.Session]; !ok || now.After(sess.ExpiresAt) {
			delete(s.forwards, k)
		}
	}
}

// dropForwardsOfLocked removes the codes and grants of sessions that have just ended.
func (s *MemoryStore) dropForwardsOfLocked(ended ...string) {
	for k, f := range s.forwards {
		if slices.Contains(ended, f.Session) {
			delete(s.forwards, k)
		}
	}
}

// Grants counts the grants that have not expired.
func (s *MemoryStore) Grants() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return countGrants(s.forwards)
}

func countGrants(all map[string]Forward) int {
	n, now := 0, time.Now()
	for k, f := range all {
		if strings.HasPrefix(k, forwardPrefix+"g-") && f.Expires.After(now) {
			n++
		}
	}
	return n
}

func (s *MemoryStore) getForward(id string) (Forward, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, ok := s.forwards[id]
	if !ok || f.Used || !f.Expires.After(time.Now()) {
		return Forward{}, false
	}
	return f, true
}

func (s *MemoryStore) PutCode(code string, f Forward) error   { return s.putForward(codeID(code), f) }
func (s *MemoryStore) Code(code string) (Forward, bool)       { return s.getForward(codeID(code)) }
func (s *MemoryStore) PutGrant(token string, f Forward) error { return s.putForward(grantID(token), f) }
func (s *MemoryStore) Grant(token string) (Forward, bool)     { return s.getForward(grantID(token)) }

func (s *MemoryStore) TakeCode(code string) (Forward, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := codeID(code)
	f, ok := s.forwards[id]
	if !ok || f.Used || !f.Expires.After(time.Now()) {
		return Forward{}, false
	}
	delete(s.forwards, id)
	return f, true
}

// ---- shared ----

// decodeForward opens a stored code or grant that has not expired (a redeemed code too: it is kept until then).
func (s *SharedStore) decodeForward(sealed []byte, now time.Time) (Forward, bool) {
	plain, err := s.sealer.Open(sealed)
	if err != nil {
		return Forward{}, false
	}
	var f Forward
	if json.Unmarshal(plain, &f) != nil || !f.Expires.After(now) {
		return Forward{}, false
	}
	return f, true
}

func (s *SharedStore) sealForward(f Forward) ([]byte, error) {
	blob, err := json.Marshal(f) // #nosec G117 -- sealed on the next line, never returned or logged
	if err != nil {
		return nil, err
	}
	return s.sealer.Seal(blob), nil
}

// ForwardKey: the first replica to need it makes it; it is sealed in the store like the rest.
func (s *SharedStore) ForwardKey() ([]byte, error) {
	s.mu.Lock()
	known := s.forwardKey
	s.mu.Unlock()
	if known != nil {
		return known, nil
	}
	fresh, err := newForwardKey()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), storeCallTimeout)
	defer cancel()
	var key []byte
	err = s.kv.PutGuarded(ctx, forwardKeyKey, func(cur map[string][]byte) ([]byte, error) {
		if v, ok := cur[forwardKeyKey]; ok {
			if plain, oerr := s.sealer.Open(v); oerr == nil && len(plain) == len(fresh) {
				key = plain
				return v, nil
			}
		}
		key = fresh
		return s.sealer.Seal(fresh), nil
	})
	if err != nil {
		slog.Warn("shared session store: couldn't keep the key of the port-forward hosts", "error", err)
		return nil, ErrStoreUnavailable
	}
	s.mu.Lock()
	s.forwardKey = key
	s.mu.Unlock()
	return key, nil
}

// errDeadForwards stops a write that would be refused while the store still holds entries nobody can use.
var errDeadForwards = errors.New("entries of ended sessions are in the way")

// forwardBytes is the share of the store that codes and grants may take; the sessions' budget does not count them.
func (s *SharedStore) forwardBytes() int {
	if _, sized := s.kv.(SizedKV); sized {
		return s.maxSessions * sizedForwardBytes
	}
	return secretForwardBytes
}

// deadForwards names the entries in cur that have expired, can't be opened or belong to a session cur does not hold.
func (s *SharedStore) deadForwards(cur map[string][]byte, now time.Time) []string {
	live := map[string]bool{}
	var out []string
	for k, v := range cur {
		if !strings.HasPrefix(k, forwardPrefix) {
			continue
		}
		f, ok := s.decodeForward(v, now)
		if ok {
			key := storeKey(f.Session)
			alive, known := live[key]
			if !known {
				_, alive = s.decode(cur[key], now)
				live[key] = alive
			}
			ok = alive
		}
		if !ok {
			out = append(out, k)
		}
	}
	return out
}

func (s *SharedStore) putForward(id string, f Forward) error {
	sealed, err := s.sealForward(f)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), storeCallTimeout)
	defer cancel()
	var out, dead []string
	write := func() error {
		return s.kv.PutGuarded(ctx, id, func(cur map[string][]byte) ([]byte, error) {
			now := time.Now()
			all := map[string]Forward{}
			total := len(id) + len(sealed)
			share := total // what codes and grants take, the new one included
			for k, v := range cur {
				if k == id {
					continue
				}
				total += len(k) + len(v)
				if strings.HasPrefix(k, forwardPrefix) {
					share += len(k) + len(v)
					if other, ok := s.decodeForward(v, now); ok {
						all[k] = other
					}
				}
			}
			out = displaced(all, id, f)
			freed := 0
			for _, k := range out {
				freed += len(k) + len(cur[k])
			}
			if len(all)-len(out) >= 2*s.maxSessions || share-freed > s.forwardBytes() || share > s.forwardBytes()+forwardSlack ||
				total-freed > s.maxBytes+s.forwardBytes() {
				if dead = s.deadForwards(cur, now); len(dead) > 0 {
					return nil, errDeadForwards
				}
				return nil, ErrTooManyForwards
			}
			return sealed, nil
		})
	}
	err = write()
	if errors.Is(err, errDeadForwards) {
		if rerr := s.removeForwards(ctx, dead); rerr != nil {
			slog.Warn("shared session store: couldn't remove the port-forward grants of ended sessions", "error", rerr)
		}
		if err = write(); errors.Is(err, errDeadForwards) {
			err = ErrTooManyForwards
		}
	}
	if errors.Is(err, ErrTooManyForwards) {
		return err
	}
	if err != nil {
		slog.Warn("shared session store: couldn't save a port-forward grant", "error", err)
		return ErrStoreUnavailable
	}
	s.mu.Lock()
	if s.forwards == nil {
		s.forwards = map[string]Forward{}
	}
	s.forwards[id] = f
	s.mu.Unlock()
	if len(out) > 0 { // best effort: what is left is removed at expiry
		if err := s.removeForwards(ctx, out); err != nil {
			slog.Warn("shared session store: couldn't remove a displaced port-forward grant", "error", err)
		}
	}
	return nil
}

// removeForwards deletes codes and grants, in one request where the store can.
func (s *SharedStore) removeForwards(ctx context.Context, keys []string) error {
	s.mu.Lock()
	for _, k := range keys {
		delete(s.forwards, k)
	}
	s.mu.Unlock()
	if b, ok := s.kv.(BulkKV); ok {
		return b.RemoveAll(ctx, keys...)
	}
	for _, k := range keys {
		if err := s.kv.Remove(ctx, k); err != nil {
			return err
		}
	}
	return nil
}

// dropForwardsOf removes the codes and grants of sessions that have just ended, named by their store keys. The store is
// read, because another replica may have made one a moment ago. It is best effort: the sessions are gone already, so a
// failure changes no answer, and what is left admits nobody and is dropped later (putForward, sweep). Where no code was
// ever made (the hosts' key is made before the first one) there is nothing to read for.
func (s *SharedStore) dropForwardsOf(ended ...string) {
	s.mu.Lock()
	used := s.forwardsUsed || s.forwardKey != nil || len(s.forwards) > 0
	s.mu.Unlock()
	if !used || len(ended) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), forwardCleanupTimeout)
	defer cancel()
	raw, err := s.kv.Snapshot(ctx)
	if err == nil {
		now := time.Now()
		var keys []string
		for k, v := range raw {
			if !strings.HasPrefix(k, forwardPrefix) {
				continue
			}
			if f, ok := s.decodeForward(v, now); ok && slices.Contains(ended, storeKey(f.Session)) {
				keys = append(keys, k)
			}
		}
		if len(keys) > 0 {
			err = s.removeForwards(ctx, keys)
		}
	}
	if err != nil {
		slog.Warn("shared session store: couldn't remove the port-forward grants of an ended session", "error", err)
	}
}

// Grants counts the grants in the shared view: the same number on every replica.
func (s *SharedStore) Grants() int {
	s.refresh(snapshotTTL)
	s.mu.Lock()
	defer s.mu.Unlock()
	return countGrants(s.forwards)
}

// getForward answers from the shared view. One made a moment ago on another replica is not in it: like Get, it then
// waits for a read of the store that started after it asked. Those reads are the ones Get shares with everyone waiting
// for an unknown cookie (joinForcedRead). Past the stale limit the view admits nothing, as for sessions.
func (s *SharedStore) getForward(id string) (Forward, bool) {
	look := func() (Forward, bool) {
		s.mu.Lock()
		defer s.mu.Unlock()
		f, ok := s.forwards[id]
		if !ok || f.Used || !f.Expires.After(time.Now()) || (s.staleLimit > 0 && time.Since(s.lastOK) > s.staleLimit) {
			return Forward{}, false
		}
		return f, true
	}
	s.mu.Lock()
	arrived := s.forcedN
	s.mu.Unlock()
	s.refresh(snapshotTTL)
	for {
		if f, ok := look(); ok {
			return f, true
		}
		r, lead, wait := s.joinForcedRead()
		if r == nil {
			return look()
		}
		if lead {
			s.runForcedRead(r, wait)
		} else {
			<-r.done
		}
		if r.n > arrived { // it started after this request came: its answer is final
			return look()
		}
	}
}

func (s *SharedStore) PutCode(code string, f Forward) error   { return s.putForward(codeID(code), f) }
func (s *SharedStore) Code(code string) (Forward, bool)       { return s.getForward(codeID(code)) }
func (s *SharedStore) PutGrant(token string, f Forward) error { return s.putForward(grantID(token), f) }
func (s *SharedStore) Grant(token string) (Forward, bool)     { return s.getForward(grantID(token)) }

// TakeCode marks the code used in a version-checked write, so two replicas can't both redeem it.
func (s *SharedStore) TakeCode(code string) (Forward, bool) {
	id := codeID(code)
	ctx, cancel := context.WithTimeout(context.Background(), storeCallTimeout)
	defer cancel()
	var taken Forward
	err := s.kv.PutGuarded(ctx, id, func(cur map[string][]byte) ([]byte, error) {
		f, ok := s.decodeForward(cur[id], time.Now())
		if !ok || f.Used {
			return nil, ErrNoSession
		}
		taken = f
		f.Used = true // the marker keeps its session, so that it ends with it
		return s.sealForward(f)
	})
	if err != nil {
		if !errors.Is(err, ErrNoSession) {
			slog.Warn("shared session store: couldn't redeem a port-forward code", "error", err)
		}
		return Forward{}, false
	}
	used := taken
	used.Used = true
	s.mu.Lock()
	if s.forwards != nil {
		s.forwards[id] = used
	}
	s.mu.Unlock()
	return taken, true
}
