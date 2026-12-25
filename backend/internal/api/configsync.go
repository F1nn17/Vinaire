package api

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/f1nn17/vinaire/backend/internal/clusters"
	"github.com/f1nn17/vinaire/backend/internal/safego"
)

// Roadmap Phase 116: with several replicas the sealed Secret is the single source of truth for every setting
// changed through the UI (the cluster registry, the Keycloak sign-in, the GitOps configuration). A request is
// handled by one replica, which writes the Secret; every replica, including that one, re-reads it on a timer and
// makes its running state match. Reading is cheap when nothing changed (one GET and a hash), a failed read or a
// document that can't be applied keeps what is running (it never falls back to "no sign-in" and never wipes
// the registry), and local-only clusters (the ones the deployment configures, Removable=false) are never touched.

// DefaultConfigSyncInterval is how often a replica re-reads the saved settings.
const DefaultConfigSyncInterval = 5 * time.Second

type configSyncState struct {
	// clusterMu serialises every change of the cluster registry (the Secret write and the local registry that
	// follows it) with the reconcile loop, so the loop never sees a half-done add or remove.
	clusterMu sync.Mutex
	clusterFP map[string]string // fingerprints a rebuild already failed for: logged once, not every tick
	// clusterGen is bumped, under clusterMu, by every local change of the registry (Roadmap VNR-13). The reconcile loop
	// reads the stored registry WITHOUT the lock (a slow API server must not block the add/remove handlers), remembers
	// the generation before the read and drops the read if it changed: a late, old read never rolls a newer write back.
	clusterGen atomic.Uint64

	warnMu sync.Mutex
	warned map[string]time.Time

	// When a cluster whose saved connection details changed elsewhere (a rotated or revoked credential) could not be rebuilt here, the old one
	// keeps running: this is since when (guarded by clusterMu). With CONFIG_MAX_STALENESS set it is kept at most that long (Roadmap Phase 118,
	// audit VAI-07), then the cluster is dropped on this replica until the saved details can be applied.
	clusterBadSince map[string]time.Time

	// Freshness of the APPLIED settings (Roadmap VAI-07, CONFIG_MAX_STALENESS): the end of the last pass in which every read
	// succeeded and no saved setting failed to apply. now is replaceable in tests.
	freshMu   sync.Mutex
	lastFresh time.Time
	now       func() time.Time
}

func (st *configSyncState) clock() time.Time {
	if st.now != nil {
		return st.now()
	}
	return time.Now()
}

// lockClusters takes clusterMu; the function it returns bumps the generation and releases it: `defer h.lockClusters()()`.
func (h *Handler) lockClusters() func() {
	h.cfgsync.clusterMu.Lock()
	return func() {
		h.cfgsync.clusterGen.Add(1)
		h.cfgsync.clusterMu.Unlock()
	}
}

// initFreshness counts the start as fresh (the first pass may take a moment; nothing was ever stale before it).
func (h *Handler) initFreshness() {
	st := &h.cfgsync
	st.freshMu.Lock()
	if st.lastFresh.IsZero() {
		st.lastFresh = st.clock()
	}
	st.freshMu.Unlock()
}

// ConfigFreshness says when this replica last had every saved setting read and applied, and whether that is older than
// ConfigMaxStaleness (never stale when the limit is 0, the default).
func (h *Handler) ConfigFreshness() (lastFresh time.Time, stale bool) {
	h.initFreshness()
	st := &h.cfgsync
	st.freshMu.Lock()
	defer st.freshMu.Unlock()
	lastFresh = st.lastFresh
	return lastFresh, h.ConfigMaxStaleness > 0 && st.clock().Sub(lastFresh) > h.ConfigMaxStaleness
}

// ConfigStale is ConfigFreshness's second value alone.
func (h *Handler) ConfigStale() bool { _, s := h.ConfigFreshness(); return s }

// warnEvery logs at most once a minute per key, so a store that is down doesn't fill the log every few seconds.
func (h *Handler) warnEvery(key, msg string, args ...any) {
	h.logEvery(slog.LevelWarn, key, msg, args...)
}

func (h *Handler) logEvery(level slog.Level, key, msg string, args ...any) {
	st := &h.cfgsync
	st.warnMu.Lock()
	if st.warned == nil {
		st.warned = map[string]time.Time{}
	}
	if time.Since(st.warned[key]) < time.Minute {
		st.warnMu.Unlock()
		return
	}
	st.warned[key] = time.Now()
	st.warnMu.Unlock()
	slog.Log(context.Background(), level, msg, args...)
}

// StartConfigSync re-reads the saved settings every interval (0: DefaultConfigSyncInterval) until ctx ends.
func (h *Handler) StartConfigSync(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = DefaultConfigSyncInterval
	}
	h.initFreshness()
	go func() {
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				h.reconcileTick(ctx)
			}
		}
	}()
}

// reconcileTick is one pass of the loop. A pass that panics reads as not fresh (lastFresh isn't moved) and the next
// one runs.
func (h *Handler) reconcileTick(ctx context.Context) {
	defer safego.Recover(safego.ConfigSync)
	h.ReconcileConfig(ctx)
}

// ReconcileConfig is one pass over every kind of saved setting.
func (h *Handler) ReconcileConfig(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	h.initFreshness()
	// every part runs, whatever the others did
	ok := h.ReconcileClusters(ctx)
	if !h.SignIn().ReconcileOIDC(ctx) {
		ok = false
	}
	if h.GitOps != nil && !h.GitOps.Sync(ctx) {
		ok = false
	}
	st := &h.cfgsync
	if ok {
		st.freshMu.Lock()
		st.lastFresh = st.clock()
		st.freshMu.Unlock()
		return
	}
	if last, stale := h.ConfigFreshness(); stale {
		h.logEvery(slog.LevelError, "config-stale", "the saved security settings could not be read and applied within the limit: this replica refuses new sign-ins and reports not ready until it can (CONFIG_MAX_STALENESS)",
			"lastFresh", last, "limit", h.ConfigMaxStaleness)
	}
}

// ReconcileClusters makes the cluster registry match the stored one: a cluster added elsewhere appears, one
// removed elsewhere is dropped (informers stopped), one whose credentials were replaced is rebuilt. An entry
// whose connection details are unchanged is not disturbed. It reports whether the registry could be read (false: it
// kept what was running). The Secret is read before the lock is taken; see clusterGen.
func (h *Handler) ReconcileClusters(ctx context.Context) bool {
	if h.ClusterStore == nil || h.Clusters == nil {
		return true
	}
	gen := h.cfgsync.clusterGen.Load()
	stored, err := h.ClusterStore.Load(ctx)
	if err != nil {
		h.warnEvery("clusters-read", "cluster registry: couldn't re-read the saved clusters, keeping the ones running", "error", err)
		return false
	}
	h.cfgsync.clusterMu.Lock()
	defer h.cfgsync.clusterMu.Unlock()
	if h.cfgsync.clusterGen.Load() != gen {
		return true // a local write happened while this was being read: the read may be older than it; the next pass reads again
	}
	want := make(map[string]clusters.StoredCluster, len(stored))
	for _, sc := range stored {
		want[sc.Name] = sc
	}
	for _, name := range h.Clusters.Names() {
		e, ok := h.Clusters.Get(name)
		if !ok || !e.Removable {
			continue // configured by the deployment: not ours to remove
		}
		if _, keep := want[name]; !keep {
			h.Clusters.Remove(name)
			statusMu.Lock()
			delete(statusCache, name)
			statusMu.Unlock()
			slog.Info("cluster registry: a cluster removed elsewhere was dropped here", "cluster", name)
		}
	}
	for name := range h.cfgsync.clusterBadSince {
		if _, keep := want[name]; !keep {
			delete(h.cfgsync.clusterBadSince, name)
		}
	}
	if h.cfgsync.clusterFP == nil {
		h.cfgsync.clusterFP = map[string]string{}
	}
	for _, sc := range stored {
		fp := clusters.StoredFingerprint(sc)
		e, exists := h.Clusters.Get(sc.Name)
		if exists && !e.Removable {
			continue // a deployment-configured cluster of the same name wins
		}
		if exists && e.Fingerprint == fp {
			if sc.Type != "" && clusters.ValidType(sc.Type) && e.Type() != sc.Type {
				e.SetType(sc.Type)
			}
			continue
		}
		if h.cfgsync.clusterFP[sc.Name] == fp {
			// it failed to build before and nothing changed since; the old one may still be running on credentials replaced elsewhere
			h.enforceRevokeBound(sc.Name, exists)
			continue
		}
		entry, err := clusters.EntryFromStored(sc)
		if err != nil {
			h.cfgsync.clusterFP[sc.Name] = fp
			slog.Warn("cluster registry: couldn't build a cluster saved elsewhere", "cluster", sc.Name, "error", err)
			h.enforceRevokeBound(sc.Name, exists)
			continue
		}
		delete(h.cfgsync.clusterFP, sc.Name)
		delete(h.cfgsync.clusterBadSince, sc.Name)
		if exists {
			h.Clusters.Remove(sc.Name) // the credentials were replaced: the old clients and informers go
			slog.Info("cluster registry: a cluster's credentials changed elsewhere, rebuilt here", "cluster", sc.Name)
		} else {
			slog.Info("cluster registry: a cluster added elsewhere is now live here", "cluster", sc.Name)
		}
		h.Clusters.AddDynamic(entry)
	}
	return true
}

// enforceRevokeBound is for a cluster whose saved connection details differ from the ones this replica runs and could not be built. exists says
// whether the old entry is still running. Without CONFIG_MAX_STALENESS it keeps running (availability first: a cluster that is merely
// misconfigured is not cut off). With it, the old credentials are used for at most that long after the first failed attempt; then the cluster is
// dropped on this replica — only that cluster; the healthy ones and the sign-in are untouched — and comes back by itself when the saved details
// can be applied. The caller holds clusterMu.
func (h *Handler) enforceRevokeBound(name string, exists bool) {
	st := &h.cfgsync
	if !exists {
		delete(st.clusterBadSince, name)
		return
	}
	if st.clusterBadSince == nil {
		st.clusterBadSince = map[string]time.Time{}
	}
	since, ok := st.clusterBadSince[name]
	if !ok {
		since = st.clock()
		st.clusterBadSince[name] = since
	}
	if h.ConfigMaxStaleness <= 0 || st.clock().Sub(since) <= h.ConfigMaxStaleness {
		return
	}
	h.Clusters.Remove(name)
	delete(st.clusterBadSince, name)
	statusMu.Lock()
	delete(statusCache, name)
	statusMu.Unlock()
	slog.Error("cluster registry: the saved connection details of a cluster changed elsewhere and could not be applied here within CONFIG_MAX_STALENESS; it is unavailable on this replica until they can (the old credentials are no longer used)",
		"cluster", name, "limit", h.ConfigMaxStaleness)
}
