package api

import (
	"context"
	"log/slog"
	"sync"
	"time"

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
	warnMu sync.Mutex
	warned map[string]time.Time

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
	ok := h.ClusterAdmin().ReconcileClusters(ctx)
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
