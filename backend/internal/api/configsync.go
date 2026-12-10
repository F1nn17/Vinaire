package api

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"log/slog"
	"sync"
	"time"

	"github.com/f1nn17/vinaire/backend/internal/authn"
	"github.com/f1nn17/vinaire/backend/internal/clusters"
)

// Roadmap Phase 116: with several replicas the sealed Secret is the single source of truth for every setting
// changed through the UI (the cluster registry, the Keycloak sign-in, the GitOps configuration). A request is
// handled by one replica, which writes the Secret; every replica, including that one, re-reads it on a timer and
// makes its running state match. Reading is cheap when nothing changed (one GET and a hash), a failed read or a
// document that can't be applied keeps what is running (it never falls back to "no sign-in" and never wipes
// the registry), and local-only clusters (the ones the deployment configures, Removable=false) are never touched.

// DefaultConfigSyncInterval is how often a replica re-reads the saved settings.
const DefaultConfigSyncInterval = 5 * time.Second

// oidcRetryEvery limits how often a saved sign-in that can't be switched on (Keycloak unreachable) is retried.
const oidcRetryEvery = 30 * time.Second

type configSyncState struct {
	// clusterMu serialises every change of the cluster registry (the Secret write and the local registry that
	// follows it) with the reconcile loop, so the loop never sees a half-done add or remove.
	clusterMu sync.Mutex
	clusterFP map[string]string // fingerprints a rebuild already failed for: logged once, not every tick

	// oidcMu serialises the sign-in settings' apply+save in the handlers with the reconcile loop.
	oidcMu sync.Mutex
	oidc   oidcApplied

	warnMu sync.Mutex
	warned map[string]time.Time
}

// oidcApplied is what this replica last switched on: the document's hash, a hash of what needs a new discovery
// (issuer, client, secret, redirect, mode), and when a try last failed.
type oidcApplied struct {
	set      bool
	hash     [32]byte
	cfg      [32]byte
	failedAt time.Time
	failHash [32]byte
}

// warnEvery logs at most once a minute per key, so a store that is down doesn't fill the log every few seconds.
func (h *Handler) warnEvery(key, msg string, args ...any) {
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
	slog.Warn(msg, args...)
}

// StartConfigSync re-reads the saved settings every interval (0: DefaultConfigSyncInterval) until ctx ends.
func (h *Handler) StartConfigSync(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = DefaultConfigSyncInterval
	}
	go func() {
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				h.ReconcileConfig(ctx)
			}
		}
	}()
}

// ReconcileConfig is one pass over every kind of saved setting.
func (h *Handler) ReconcileConfig(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	h.ReconcileClusters(ctx)
	h.ReconcileOIDC(ctx)
	if h.GitOps != nil {
		h.GitOps.Sync(ctx)
	}
}

// ReconcileClusters makes the cluster registry match the stored one: a cluster added elsewhere appears, one
// removed elsewhere is dropped (informers stopped), one whose credentials were replaced is rebuilt. An entry
// whose connection details are unchanged is not disturbed.
func (h *Handler) ReconcileClusters(ctx context.Context) {
	if h.ClusterStore == nil || h.Clusters == nil {
		return
	}
	h.cfgsync.clusterMu.Lock()
	defer h.cfgsync.clusterMu.Unlock()
	stored, err := h.ClusterStore.Load(ctx)
	if err != nil {
		h.warnEvery("clusters-read", "cluster registry: couldn't re-read the saved clusters, keeping the ones running", "error", err)
		return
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
			continue // it failed to build before and nothing changed since
		}
		entry, err := clusters.EntryFromStored(sc)
		if err != nil {
			h.cfgsync.clusterFP[sc.Name] = fp
			slog.Warn("cluster registry: couldn't build a cluster saved elsewhere", "cluster", sc.Name, "error", err)
			continue
		}
		delete(h.cfgsync.clusterFP, sc.Name)
		if exists {
			h.Clusters.Remove(sc.Name) // the credentials were replaced: the old clients and informers go
			slog.Info("cluster registry: a cluster's credentials changed elsewhere, rebuilt here", "cluster", sc.Name)
		} else {
			slog.Info("cluster registry: a cluster added elsewhere is now live here", "cluster", sc.Name)
		}
		h.Clusters.AddDynamic(entry)
	}
}

func hashDoc(raw []byte) [32]byte { return sha256.Sum256(raw) }

// oidcCfgKey hashes what needs a new OIDC discovery when it changes; AllowToken alone does not.
func oidcCfgKey(s *storedOIDC) [32]byte {
	b, _ := json.Marshal([]string{s.Issuer, s.ClientID, s.ClientSecret, s.RedirectURL, s.mode(), s.LegacyAdoptIssuer, s.KeyedBy}) // #nosec G117 -- hashed at once, never kept or sent
	return sha256.Sum256(b)
}

// markOIDCApplied records that this replica now runs exactly the sign-in settings of doc (s: nil when it
// holds none). The caller holds oidcMu.
func (h *Handler) markOIDCApplied(doc []byte, s *storedOIDC) {
	a := oidcApplied{set: true, hash: hashDoc(doc)}
	if s != nil {
		a.cfg = oidcCfgKey(s)
	}
	h.cfgsync.oidc = a
}

// ReconcileOIDC makes the sign-in match the saved settings (Roadmap Phase 116): Keycloak switched on, changed
// or off elsewhere, and "allow pasting a token" turned off or on elsewhere, take effect here within one
// interval. A saved sign-in that can't be switched on (Keycloak unreachable, a bad secret) leaves the previous
// state running and is retried; it is never turned into "no sign-in".
func (h *Handler) ReconcileOIDC(ctx context.Context) {
	if h.Auth == nil || h.Auth.Mode != authn.ModeToken || h.AuthDocs == nil {
		return
	}
	st := &h.cfgsync
	st.oidcMu.Lock()
	defer st.oidcMu.Unlock()
	raw, err := h.AuthDocs.LoadDoc(ctx, authDocName)
	if err != nil {
		h.warnEvery("oidc-read", "keycloak sign-in: couldn't re-read the saved settings, keeping the current ones", "error", err)
		return
	}
	hash := hashDoc(raw)
	if on, _ := h.Auth.SignInMethods(); st.oidc.set && st.oidc.hash == hash && on == (st.oidc.cfg != [32]byte{}) {
		return // nothing changed and this process still runs what it applied
	}
	var s *storedOIDC
	if len(raw) > 0 {
		var v storedOIDC
		if err := json.Unmarshal(raw, &v); err != nil {
			h.warnEvery("oidc-parse", "keycloak sign-in: the saved settings can't be read, keeping the current ones", "error", err)
			return
		}
		if v.Issuer != "" {
			s = &v
		}
	}
	if s == nil { // removed: pasting a token is open again
		h.Auth.DisableOIDC()
		h.keycloak.mu.Lock()
		h.keycloak.pendingErr = ""
		h.keycloak.mu.Unlock()
		h.markOIDCApplied(raw, nil)
		return
	}
	if st.oidc.set && st.oidc.cfg == oidcCfgKey(s) {
		if on, _ := h.Auth.SignInMethods(); on { // only the "allow a pasted token" switch moved
			if err := h.Auth.SetTokenLogin(s.AllowToken); err != nil {
				h.warnEvery("oidc-token", "keycloak sign-in: couldn't apply the token-login setting", "error", err)
				return
			}
			st.oidc.hash = hash
			return
		}
	}
	if time.Since(st.oidc.failedAt) < oidcRetryEvery && st.oidc.failHash == hash {
		return
	}
	adopt := s.LegacyAdoptIssuer
	if adopt == "" && s.KeyedBy == "" {
		adopt = s.Issuer
	}
	previousBroker := h.Auth.IdentityBroker()
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	h.Auth.SetIdentityBroker(h.brokerFor(s.mode(), adopt))
	if err := h.Auth.ConfigureOIDC(cctx, h.oidcHTTPClient(), s.Issuer, s.ClientID, s.ClientSecret, s.RedirectURL, s.AllowToken); err != nil {
		h.Auth.SetIdentityBroker(previousBroker)
		st.oidc.failedAt, st.oidc.failHash = time.Now(), hash
		h.keycloak.mu.Lock()
		h.keycloak.pendingErr = err.Error()
		h.keycloak.mu.Unlock()
		slog.Warn("keycloak sign-in is saved but couldn't be switched on here, keeping the previous state and retrying", "issuer", s.Issuer, "error", err)
		return
	}
	h.keycloak.mu.Lock()
	h.keycloak.pendingErr = ""
	h.keycloak.mu.Unlock()
	h.markOIDCApplied(raw, s)
	slog.Info("keycloak sign-in applied from the saved settings", "issuer", s.Issuer)
}
