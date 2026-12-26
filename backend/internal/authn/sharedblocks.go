package authn

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"log/slog"
	"math"
	"strings"
	"time"
)

// A login block shared between replicas (Roadmap Phase 124). The login limiter counts failures in memory, so with N replicas
// behind a load balancer an attacker gets N times the attempts before any of them says no. When the sessions are shared
// (SESSION_STORE=secret) a replica that blocks an address or a token now also writes that block into the same sealed Secret
// as a key "b-<hash>", and every replica refuses the key until it expires.
//
// Into the Secret only the *block* goes, not every failed attempt (a Redis does count them, failures.go): a write per failure would let a flood of bad logins turn into a flood
// of writes to one Secret. The price is that up to N times the per-replica count of failures is needed before the first
// block (then all replicas stop); docs/security.md says so. The key is a hash — the address or token is never stored — and the
// number of blocks kept is capped, so the Secret cannot be filled this way. A store that can't be reached changes nothing:
// each replica goes on with its own counters.

// BlockShare is where a limiter publishes its blocks and reads the others'. SharedStore implements it.
type BlockShare interface {
	// ShareBlock records that key (an opaque, already-hashed name) is blocked until the given time. Best effort.
	ShareBlock(key string, until time.Time)
	// BlockedUntil says until when key is blocked by any replica (the zero time: not blocked).
	BlockedUntil(key string) time.Time
}

const (
	blockPrefix     = "b-"
	maxSharedBlocks = 300 // keys of this kind kept in the Secret; a block beyond it stays local to the replica
)

// blockKey is the Secret key of a limiter key ("ip:…" or "tok:…"): a hash, so the Secret holds neither address nor token.
func blockKey(limiterKey string) string {
	sum := sha256.Sum256([]byte(limiterKey))
	return blockPrefix + hex.EncodeToString(sum[:12])
}

func (s *SharedStore) decodeBlock(v []byte, now time.Time) (time.Time, bool) {
	plain, err := s.sealer.Open(v)
	if err != nil || len(plain) != 8 {
		return time.Time{}, false
	}
	raw := binary.BigEndian.Uint64(plain)
	if raw > math.MaxInt64 {
		return time.Time{}, false
	}
	until := time.Unix(int64(raw), 0) // #nosec G115 -- checked against MaxInt64 above
	return until, until.After(now)
}

// ShareBlock writes the block; failures are logged and otherwise ignored (the local counters still hold).
func (s *SharedStore) ShareBlock(limiterKey string, until time.Time) {
	key := blockKey(limiterKey)
	var buf [8]byte
	binary.BigEndian.PutUint64(buf[:], uint64(until.Unix())) // #nosec G115 -- a Unix time after 1970
	sealed := s.sealer.Seal(buf[:])
	ctx, cancel := context.WithTimeout(context.Background(), storeCallTimeout)
	defer cancel()
	errFull := errors.New("block list full")
	err := s.kv.PutGuarded(ctx, key, func(cur map[string][]byte) ([]byte, error) {
		now := time.Now()
		live, size := 0, 0
		for k, v := range cur {
			if k == key || strings.HasPrefix(k, forwardPrefix) {
				continue
			}
			size += len(k) + len(v)
			if strings.HasPrefix(k, blockPrefix) {
				if _, ok := s.decodeBlock(v, now); ok {
					live++
				}
			}
		}
		if live >= maxSharedBlocks || size+len(key)+len(sealed) > s.maxBytes {
			return nil, errFull
		}
		return sealed, nil
	})
	if err != nil {
		if !errors.Is(err, errFull) {
			slog.Warn("shared session store: couldn't share a login block", "error", err)
		}
		return
	}
	s.mu.Lock()
	s.blocks[key] = until
	s.mu.Unlock()
}

// BlockedUntil reads the (cached) view of the Secret: a block another replica wrote is seen within snapshotTTL.
func (s *SharedStore) BlockedUntil(limiterKey string) time.Time {
	s.refresh(snapshotTTL)
	key := blockKey(limiterKey)
	s.mu.Lock()
	defer s.mu.Unlock()
	if until, ok := s.blocks[key]; ok && until.After(time.Now()) {
		return until
	}
	return time.Time{}
}
