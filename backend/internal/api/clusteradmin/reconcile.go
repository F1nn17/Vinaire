package clusteradmin

// The registry half of the loop that keeps every replica in step with the saved settings (internal/api/configsync.go).

import (
	"context"
	"log/slog"
	"time"

	"github.com/f1nn17/vinaire/backend/internal/clusters"
)

// ReconcileClusters makes the cluster registry match the stored one: a cluster added elsewhere appears, one
// removed elsewhere is dropped (informers stopped), one whose credentials were replaced is rebuilt. An entry
// whose connection details are unchanged is not disturbed. It reports whether the registry could be read (false: it
// kept what was running). The Secret is read before the lock is taken; see clusterGen.
func (h *Handler) ReconcileClusters(ctx context.Context) bool {
	if h.cfg.Store == nil || h.cfg.Registry == nil {
		return true
	}
	gen := h.cfg.State.gen.Load()
	stored, err := h.cfg.Store.Load(ctx)
	if err != nil {
		h.host.Warn("clusters-read", "cluster registry: couldn't re-read the saved clusters, keeping the ones running", "error", err)
		return false
	}
	h.cfg.State.mu.Lock()
	defer h.cfg.State.mu.Unlock()
	if h.cfg.State.gen.Load() != gen {
		return true // a local write happened while this was being read: the read may be older than it; the next pass reads again
	}
	want := make(map[string]clusters.StoredCluster, len(stored))
	for _, sc := range stored {
		want[sc.Name] = sc
	}
	for _, name := range h.cfg.Registry.Names() {
		e, ok := h.cfg.Registry.Get(name)
		if !ok || !e.Removable {
			continue // configured by the deployment: not ours to remove
		}
		if _, keep := want[name]; !keep {
			h.cfg.Registry.Remove(name)
			statusMu.Lock()
			delete(statusCache, name)
			statusMu.Unlock()
			slog.Info("cluster registry: a cluster removed elsewhere was dropped here", "cluster", name)
		}
	}
	for name := range h.cfg.State.badSince {
		if _, keep := want[name]; !keep {
			delete(h.cfg.State.badSince, name)
		}
	}
	if h.cfg.State.failed == nil {
		h.cfg.State.failed = map[string]string{}
	}
	for _, sc := range stored {
		fp := clusters.StoredFingerprint(sc)
		e, exists := h.cfg.Registry.Get(sc.Name)
		if exists && !e.Removable {
			continue // a deployment-configured cluster of the same name wins
		}
		if exists && e.Fingerprint == fp {
			if sc.Type != "" && clusters.ValidType(sc.Type) && e.Type() != sc.Type {
				e.SetType(sc.Type)
			}
			continue
		}
		if h.cfg.State.failed[sc.Name] == fp {
			// it failed to build before and nothing changed since; the old one may still be running on credentials replaced elsewhere
			h.enforceRevokeBound(sc.Name, exists)
			continue
		}
		entry, err := clusters.EntryFromStored(sc)
		if err != nil {
			h.cfg.State.failed[sc.Name] = fp
			slog.Warn("cluster registry: couldn't build a cluster saved elsewhere", "cluster", sc.Name, "error", err)
			h.enforceRevokeBound(sc.Name, exists)
			continue
		}
		delete(h.cfg.State.failed, sc.Name)
		delete(h.cfg.State.badSince, sc.Name)
		if exists {
			h.cfg.Registry.Remove(sc.Name) // the credentials were replaced: the old clients and informers go
			slog.Info("cluster registry: a cluster's credentials changed elsewhere, rebuilt here", "cluster", sc.Name)
		} else {
			slog.Info("cluster registry: a cluster added elsewhere is now live here", "cluster", sc.Name)
		}
		h.cfg.Registry.AddDynamic(entry)
	}
	return true
}

// enforceRevokeBound is for a cluster whose saved connection details differ from the ones this replica runs and could not be built. exists says
// whether the old entry is still running. Without CONFIG_MAX_STALENESS it keeps running (availability first: a cluster that is merely
// misconfigured is not cut off). With it, the old credentials are used for at most that long after the first failed attempt; then the cluster is
// dropped on this replica — only that cluster; the healthy ones and the sign-in are untouched — and comes back by itself when the saved details
// can be applied. The caller holds clusterMu.
func (h *Handler) enforceRevokeBound(name string, exists bool) {
	st := h.cfg.State
	if !exists {
		delete(st.badSince, name)
		return
	}
	if st.badSince == nil {
		st.badSince = map[string]time.Time{}
	}
	since, ok := st.badSince[name]
	if !ok {
		since = h.cfg.Now()
		st.badSince[name] = since
	}
	if h.cfg.MaxStaleness <= 0 || h.cfg.Now().Sub(since) <= h.cfg.MaxStaleness {
		return
	}
	h.cfg.Registry.Remove(name)
	delete(st.badSince, name)
	statusMu.Lock()
	delete(statusCache, name)
	statusMu.Unlock()
	slog.Error("cluster registry: the saved connection details of a cluster changed elsewhere and could not be applied here within CONFIG_MAX_STALENESS; it is unavailable on this replica until they can (the old credentials are no longer used)",
		"cluster", name, "limit", h.cfg.MaxStaleness)
}
