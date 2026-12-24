package gitops

// The saved GitOps configuration: reading it, applying it to the running sources, and changing it (version-checked).

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"log/slog"
	"sort"
	"time"

	"github.com/f1nn17/vinaire/backend/internal/clusters"
)

func parseConfig(raw []byte) (storedConfig, error) {
	cfg := storedConfig{}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &cfg); err != nil {
			return storedConfig{}, err
		}
	}
	if cfg.Modes == nil {
		cfg.Modes = map[string]Mode{}
	}
	if cfg.Sources == nil {
		cfg.Sources = []storedSource{}
	}
	return cfg, nil
}

// Sync makes this replica's view of the configuration the stored one (Roadmap Phase 116). The sealed document is
// the single source of truth: with several replicas a source added, removed or switched on another one must
// reach this one too, above all the leader, which is the only one that polls. It is cheap when nothing
// changed (one read, a hash), and a read or parse failure keeps what is running (and returns false). The workers of sources that
// are unchanged are not disturbed; a source that disappeared is stopped and never applied again.
func (m *Manager) Sync(ctx context.Context) bool {
	if m.store == nil {
		return true
	}
	// The read is done WITHOUT m.mu (Roadmap VNR-13): a slow Kubernetes API must not hold up the handlers that add or remove
	// a source. gen counts the local changes; a read that began before one is dropped, so a late, old read never rolls a
	// newer write back (the next pass reads again).
	m.mu.Lock()
	started := m.root != nil
	m.mu.Unlock()
	if !started {
		return true // not started
	}
	gen := m.gen.Load()
	raw, err := m.store.LoadDoc(ctx, docName)
	if err != nil {
		slog.Warn("gitops: couldn't re-read the saved configuration, keeping what is running", "error", err)
		return false
	}
	cfg, perr := parseConfig(raw)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.gen.Load() != gen {
		return true // a local change happened meanwhile; this read may be older than it
	}
	if m.haveHash && sha256.Sum256(raw) == m.lastHash {
		return true
	}
	if perr != nil {
		slog.Warn("gitops: the saved configuration can't be read, keeping what is running", "error", perr)
		return false
	}
	m.applyLocked(cfg, raw)
	return true
}

// applyLocked makes the running state match cfg (the document whose bytes are raw): sources that are gone are
// stopped and forgotten, new or changed ones get a worker, modes are replaced, and each worker runs only while
// its cluster is native.
func (m *Manager) applyLocked(cfg storedConfig, raw []byte) {
	m.gen.Add(1)
	m.lastHash, m.haveHash = sha256.Sum256(raw), true
	m.modes = map[string]Mode{}
	for c, mode := range cfg.Modes {
		if _, ok := ParseMode(string(mode)); ok {
			m.modes[c] = mode
		}
	}
	want := make(map[string]storedSource, len(cfg.Sources))
	for _, s := range cfg.Sources {
		want[s.ID] = s
	}
	for id, rt := range m.srcs {
		if s, ok := want[id]; !ok || !sameStored(toStored(rt.src), s) {
			m.stopLocked(rt)
			delete(m.srcs, id)
		}
	}
	for _, s := range cfg.Sources {
		if _, ok := m.srcs[s.ID]; !ok {
			m.srcs[s.ID] = &runtime{src: fromStored(s), trigger: make(chan string, 1), status: Status{Phase: PhasePending, Objects: []ObjectStatus{}}}
		}
	}
	for _, rt := range m.srcs {
		if m.modes[rt.src.Cluster] == ModeNative {
			m.startLocked(rt)
		} else {
			m.stopLocked(rt)
		}
	}
}

// sameStored compares two stored sources, ignoring what the manager refreshes by itself (the identity it applies as).
func sameStored(a, b storedSource) bool {
	ca, cb := a.CreatedAt, b.CreatedAt
	a.ApplyAs, b.ApplyAs = "", ""
	a.CreatedAt, b.CreatedAt = time.Time{}, time.Time{}
	return a == b && ca.Equal(cb)
}

// mutateLocked changes the stored configuration atomically (Roadmap Phase 116): fn gets the document as it is
// stored right now, including what other replicas wrote, and edits only what the caller means to change; a
// concurrent writer makes it run again on fresh data, so nothing is lost and a removed source is never written
// back. It returns the document as stored afterwards. m.mu must be held.
func (m *Manager) mutateLocked(ctx context.Context, fn func(cfg *storedConfig) (changed bool, err error)) (storedConfig, []byte, error) {
	if m.store == nil {
		return storedConfig{}, nil, ErrUnavailable
	}
	var final []byte
	err := clusters.UpdateDocument(ctx, m.store, docName, func(plain []byte) ([]byte, bool, error) {
		cfg, err := parseConfig(plain)
		if err != nil {
			return nil, false, err
		}
		changed, err := fn(&cfg)
		if err != nil {
			return nil, false, err
		}
		if !changed {
			final = plain
			return nil, false, nil
		}
		sort.Slice(cfg.Sources, func(i, j int) bool { return cfg.Sources[i].ID < cfg.Sources[j].ID })
		hasSecret := false
		for _, s := range cfg.Sources {
			hasSecret = hasSecret || s.ApplyToken != "" || s.GitToken != ""
		}
		if hasSecret && !m.store.Encrypted() {
			return nil, false, ErrUnencrypted
		}
		data, err := json.Marshal(cfg)
		if err != nil {
			return nil, false, err
		}
		final = data
		return data, true, nil
	})
	if err != nil {
		return storedConfig{}, nil, err
	}
	cfg, err := parseConfig(final)
	if err != nil {
		return storedConfig{}, nil, err
	}
	return cfg, final, nil
}

// ---- modes ------------------------------------------------------------------
