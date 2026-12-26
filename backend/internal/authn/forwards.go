package authn

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"sort"
	"strings"
	"sync"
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

// Forward is a code or a grant.
type Forward struct {
	Session   string    `json:"s"` // the session id: it stays on the server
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
}

// ErrTooManyForwards: the store holds as many codes and grants as it takes.
var ErrTooManyForwards = errors.New("too many forwarded apps are open")

const (
	forwardPrefix = "f-"
	forwardKeyKey = "k-forward"
	// forwardsPerSession codes, and as many grants, per session: the oldest goes to make room.
	forwardsPerSession = 16
	// maxMemoryForwards bounds the in-memory store.
	maxMemoryForwards = 4 * maxSessions
)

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

// displaced names the entries of the same kind that make way for f: the same session's grant for the same label, and
// that session's oldest beyond the cap.
func displaced(all map[string]Forward, id string, f Forward) []string {
	kind := id[:len(forwardPrefix)+2]
	var out, mine []string
	for k, v := range all {
		if k == id || !strings.HasPrefix(k, kind) || v.Session != f.Session {
			continue
		}
		if kind == forwardPrefix+"g-" && v.Label == f.Label {
			out = append(out, k)
			continue
		}
		mine = append(mine, k)
	}
	if extra := len(mine) + 1 - forwardsPerSession; extra > 0 {
		sort.Slice(mine, func(i, j int) bool { return all[mine[i]].Issued.Before(all[mine[j]].Issued) })
		out = append(out, mine[:extra]...)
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
		return ErrTooManyForwards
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

func (s *SharedStore) putForward(id string, f Forward) error {
	sealed, err := s.sealForward(f)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), storeCallTimeout)
	defer cancel()
	var out []string
	err = s.kv.PutGuarded(ctx, id, func(cur map[string][]byte) ([]byte, error) {
		now := time.Now()
		all := map[string]Forward{}
		size := len(id) + len(sealed)
		for k, v := range cur {
			if k == id {
				continue
			}
			size += len(k) + len(v)
			if strings.HasPrefix(k, forwardPrefix) {
				if other, ok := s.decodeForward(v, now); ok {
					all[k] = other
				}
			}
		}
		out = displaced(all, id, f)
		if len(all)-len(out) >= 2*s.maxSessions || size > s.maxBytes {
			return nil, ErrTooManyForwards
		}
		return sealed, nil
	})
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
	for _, k := range out {
		delete(s.forwards, k)
	}
	s.mu.Unlock()
	for _, k := range out { // best effort: what is left is removed at expiry
		if err := s.kv.Remove(ctx, k); err != nil {
			slog.Warn("shared session store: couldn't remove a displaced port-forward grant", "error", err)
			break
		}
	}
	return nil
}

// getForward answers from the shared view. One made a moment ago on another replica is not in it: the caller then waits
// for a read of the store that starts after it asked. One already under way may be older than what it looks for, and
// "not found" from it would be wrong. Such reads are shared by all who wait and start at most once a missRefreshGap,
// however many unknown cookies arrive. Past the stale limit the view admits nothing, as for sessions.
func (s *SharedStore) getForward(id string) (Forward, bool) {
	s.refresh(snapshotTTL)
	now := time.Now()
	s.mu.Lock()
	f, ok := s.forwards[id]
	ok = ok && !(s.staleLimit > 0 && now.Sub(s.lastOK) > s.staleLimit)
	failing := s.failing
	s.mu.Unlock()
	if !ok {
		// a store that can't be read is read in the background (refresh): no request waits for it
		if failing {
			return Forward{}, false
		}
		f, ok = s.lookAgain()[id]
	}
	if !ok || f.Used || !f.Expires.After(time.Now()) {
		return Forward{}, false
	}
	return f, true
}

// forwardLooks holds each store's *forwardGate (a store is one per process).
var forwardLooks sync.Map

type forwardGate struct {
	mu   sync.Mutex
	next *forwardLook // the read not started yet, which a caller may still join
	run  sync.Mutex   // held by the read under way
}

type forwardLook struct {
	done chan struct{}
	got  map[string]Forward // what the read found; set before done is closed
}

// lookAgain returns the codes and grants as a read of the store that started after this call found them.
func (s *SharedStore) lookAgain() map[string]Forward {
	v, _ := forwardLooks.LoadOrStore(s, &forwardGate{})
	g := v.(*forwardGate)
	g.mu.Lock()
	look := g.next
	first := look == nil
	if first {
		look = &forwardLook{done: make(chan struct{})}
		g.next = look
	}
	g.mu.Unlock()
	if !first {
		<-look.done
		return look.got
	}
	defer close(look.done) // also if the read panics: nobody is left waiting
	g.run.Lock()
	defer g.run.Unlock()
	s.mu.Lock()
	wait := missRefreshGap - time.Since(s.forwardForced)
	s.mu.Unlock()
	time.Sleep(wait) // nothing when the last one is long enough ago
	g.mu.Lock()
	g.next = nil // from here on a caller needs a later read
	g.mu.Unlock()
	look.got = s.readForwards()
	return look.got
}

// readForwards reads the codes and grants itself rather than through load: a read of the whole view that started
// earlier may finish later and put its older answer back, and the callers waiting here must not get that one.
func (s *SharedStore) readForwards() map[string]Forward {
	now := time.Now()
	s.mu.Lock()
	s.forwardForced = now
	s.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), storeCallTimeout)
	defer cancel()
	raw, err := s.kv.Snapshot(ctx)
	if err != nil {
		slog.Warn("shared session store: couldn't read the port-forward grants", "error", err)
		return nil
	}
	found := map[string]Forward{}
	for k, v := range raw {
		if strings.HasPrefix(k, forwardPrefix) {
			if f, ok := s.decodeForward(v, now); ok {
				found[k] = f
			}
		}
	}
	s.mu.Lock()
	s.forwards = maps.Clone(found) // the view is written to; what the waiters read is not
	s.mu.Unlock()
	return found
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
		f.Used, f.Session = true, ""
		return s.sealForward(f)
	})
	if err != nil {
		if !errors.Is(err, ErrNoSession) {
			slog.Warn("shared session store: couldn't redeem a port-forward code", "error", err)
		}
		return Forward{}, false
	}
	s.mu.Lock()
	delete(s.forwards, id)
	s.mu.Unlock()
	return taken, true
}
