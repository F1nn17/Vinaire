package authn

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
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
