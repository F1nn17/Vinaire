package gitops

// The operations on sources that a person asks for: add, remove, list, sync now.

import (
	"context"
	crand "crypto/rand"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net/url"
	"sort"
	"strings"

	"github.com/f1nn17/vinaire/backend/internal/scaledown"
)

// AddRequest is a new source as the user filled it in.
type AddRequest struct {
	Name, Cluster, RepoURL, Revision, Path, Namespace string
	Recurse, AutoSync, Force                          bool
	IntervalSeconds                                   int
	GitUsername, GitToken                             string
	ApplyToken                                        string
}

// AllowInsecureGit lets sources use plain http:// repositories on loopback —
// local development only. Set from GITOPS_ALLOW_INSECURE_GIT.
var AllowInsecureGit bool

func validate(r *AddRequest) error {
	r.Name = strings.TrimSpace(r.Name)
	r.RepoURL = strings.TrimSpace(r.RepoURL)
	r.Revision = strings.TrimSpace(r.Revision)
	r.Path = strings.Trim(strings.TrimSpace(r.Path), "/")
	if !nameRe.MatchString(r.Name) {
		return fmt.Errorf("%w: the name must be 1-40 letters, digits, spaces, dots, dashes or underscores", ErrInvalid)
	}
	u, err := url.Parse(r.RepoURL)
	switch {
	case err != nil || u.Host == "":
		return fmt.Errorf("%w: the repository URL isn't valid", ErrInvalid)
	case u.Scheme != "https" && !(AllowInsecureGit && u.Scheme == "http"):
		return fmt.Errorf("%w: the repository URL must be https://", ErrInvalid)
	case u.User != nil || u.RawQuery != "" || u.Fragment != "":
		return fmt.Errorf("%w: put the access token in its own field, not in the URL", ErrInvalid)
	}
	if r.Revision != "" && (!revisionRe.MatchString(r.Revision) || strings.Contains(r.Revision, "..") || strings.HasPrefix(r.Revision, "-")) {
		return fmt.Errorf("%w: invalid branch or tag name", ErrInvalid)
	}
	if !pathRe.MatchString(r.Path) || strings.Contains(r.Path, "..") {
		return fmt.Errorf("%w: invalid path", ErrInvalid)
	}
	if r.Namespace != "" && !nsRe.MatchString(r.Namespace) {
		return fmt.Errorf("%w: invalid default namespace", ErrInvalid)
	}
	if r.GitUsername != "" && !userRe.MatchString(r.GitUsername) {
		return fmt.Errorf("%w: invalid git username", ErrInvalid)
	}
	if r.IntervalSeconds == 0 {
		r.IntervalSeconds = defaultInterval
	}
	if r.IntervalSeconds < minInterval || r.IntervalSeconds > maxInterval {
		return fmt.Errorf("%w: the poll interval must be between %d and %d seconds", ErrInvalid, minInterval, maxInterval)
	}
	if strings.TrimSpace(r.ApplyToken) == "" {
		return fmt.Errorf("%w: a ServiceAccount token to apply the manifests as is required", ErrInvalid)
	}
	return nil
}

func newID() string {
	b := make([]byte, 6)
	if _, err := crand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

// AddSource validates a new source — including that its ServiceAccount token is
// accepted by the cluster and its repository is reachable — saves it and starts
// syncing. Nothing is stored if any check fails.
func (m *Manager) AddSource(ctx context.Context, req AddRequest, identity string) (SourceView, error) {
	if m.store == nil {
		return SourceView{}, ErrUnavailable
	}
	if err := validate(&req); err != nil {
		return SourceView{}, err
	}
	entry, ok := m.registry.Get(req.Cluster)
	if !ok {
		return SourceView{}, fmt.Errorf("cluster %q: %w", req.Cluster, ErrNotFound)
	}
	if m.Mode(req.Cluster) != ModeNative {
		return SourceView{}, fmt.Errorf("%w: switch this cluster's GitOps mode to native first", ErrConflict)
	}
	m.mu.Lock()
	n := 0
	for _, rt := range m.srcs {
		if rt.src.Cluster == req.Cluster {
			n++
			if rt.src.Name == req.Name {
				m.mu.Unlock()
				return SourceView{}, fmt.Errorf("%w: this cluster already has a source called %q", ErrConflict, req.Name)
			}
		}
	}
	if n >= maxSourcesCluster || len(m.srcs) >= maxSourcesTotal {
		m.mu.Unlock()
		return SourceView{}, fmt.Errorf("%w: too many sources", ErrConflict)
	}
	m.mu.Unlock()

	src := Source{
		ID: newID(), Name: req.Name, Cluster: req.Cluster, RepoURL: req.RepoURL, Revision: req.Revision,
		Path: req.Path, Recurse: req.Recurse, Namespace: req.Namespace, IntervalSeconds: req.IntervalSeconds,
		AutoSync: req.AutoSync, Force: req.Force, GitUsername: req.GitUsername,
		GitToken: NewSecret(req.GitToken), ApplyToken: NewSecret(strings.TrimSpace(req.ApplyToken)),
		CreatedBy: identity, CreatedAt: m.now().UTC(),
	}

	idCtx, cancel := context.WithTimeout(ctx, identifyTimeout)
	who, admin, err := m.identify(idCtx, entry, src.ApplyToken.Reveal())
	cancel()
	if err != nil {
		return SourceView{}, fmt.Errorf("%w: the cluster doesn't accept that ServiceAccount token: %v", ErrInvalid, err)
	}
	src.ApplyAs = who

	chkCtx, cancel := context.WithTimeout(ctx, checkTimeout)
	err = m.fetcher.Check(chkCtx, src)
	cancel()
	if err != nil {
		return SourceView{}, fmt.Errorf("%w: couldn't reach the repository: %v", ErrInvalid, err)
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	cfg, raw, err := m.mutateLocked(ctx, func(cfg *storedConfig) (bool, error) {
		if cfg.Modes[req.Cluster] != ModeNative {
			return false, fmt.Errorf("%w: switch this cluster's GitOps mode to native first", ErrConflict)
		}
		n := 0
		for _, s := range cfg.Sources {
			if s.Cluster == req.Cluster {
				n++
				if s.Name == req.Name {
					return false, fmt.Errorf("%w: this cluster already has a source called %q", ErrConflict, req.Name)
				}
			}
		}
		if n >= maxSourcesCluster || len(cfg.Sources) >= maxSourcesTotal {
			return false, fmt.Errorf("%w: too many sources", ErrConflict)
		}
		cfg.Sources = append(cfg.Sources, toStored(src))
		return true, nil
	})
	if err != nil {
		return SourceView{}, err
	}
	m.applyLocked(cfg, raw)
	rt := m.srcs[src.ID]
	if rt == nil { // gone again already (removed elsewhere between the write and now)
		rt = &runtime{src: src, status: Status{Phase: PhasePending, Objects: []ObjectStatus{}}}
	}
	if admin {
		rt.mu.Lock()
		rt.warnings = append(rt.warnings, "This source applies as a cluster-admin: whatever the repository says, it can create or change anything in the cluster. Prefer a ServiceAccount limited to what this repository should manage.")
		rt.mu.Unlock()
	}
	return rt.view(), nil
}

// RemoveSource stops and forgets a source. Objects it applied stay in the cluster.
func (m *Manager) RemoveSource(ctx context.Context, id string) (SourceView, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var removed storedSource
	cfg, raw, err := m.mutateLocked(ctx, func(cfg *storedConfig) (bool, error) {
		kept := cfg.Sources[:0:0]
		found := false
		for _, s := range cfg.Sources {
			if s.ID == id {
				removed, found = s, true
				continue
			}
			kept = append(kept, s)
		}
		if !found {
			return false, fmt.Errorf("source: %w", ErrNotFound)
		}
		cfg.Sources = kept
		return true, nil
	})
	if err != nil {
		return SourceView{}, err
	}
	var v SourceView
	if rt, ok := m.srcs[id]; ok {
		v = rt.view()
	} else {
		v = (&runtime{src: fromStored(removed), status: Status{Phase: PhasePending, Objects: []ObjectStatus{}}}).view()
	}
	m.applyLocked(cfg, raw)
	return v, nil
}

// ForgetCluster drops everything configured for a cluster that was removed.
func (m *Manager) ForgetCluster(ctx context.Context, cluster string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.store == nil {
		return
	}
	cfg, raw, err := m.mutateLocked(ctx, func(cfg *storedConfig) (bool, error) {
		kept := cfg.Sources[:0:0]
		for _, s := range cfg.Sources {
			if s.Cluster != cluster {
				kept = append(kept, s)
			}
		}
		_, hadMode := cfg.Modes[cluster]
		changed := len(kept) != len(cfg.Sources) || hadMode
		cfg.Sources = kept
		delete(cfg.Modes, cluster)
		return changed, nil
	})
	if err != nil {
		slog.Warn("gitops: couldn't save the configuration after a cluster was removed", "cluster", cluster, "error", err)
		return
	}
	m.applyLocked(cfg, raw)
}

// Sources lists a cluster's sources by name.
func (m *Manager) Sources(cluster string) []SourceView {
	m.mu.Lock()
	rts := make([]*runtime, 0)
	for _, rt := range m.srcs {
		if rt.src.Cluster == cluster {
			rts = append(rts, rt)
		}
	}
	m.mu.Unlock()
	out := make([]SourceView, 0, len(rts))
	for _, rt := range rts {
		out = append(out, rt.view())
	}
	m.present(rts, out)
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Source returns one source.
func (m *Manager) Source(id string) (SourceView, error) {
	m.mu.Lock()
	rt, ok := m.srcs[id]
	m.mu.Unlock()
	if !ok {
		return SourceView{}, fmt.Errorf("source: %w", ErrNotFound)
	}
	return m.shownView(rt), nil
}

// shownView is a source as this replica shows it.
func (m *Manager) shownView(rt *runtime) SourceView {
	out := []SourceView{rt.view()}
	m.present([]*runtime{rt}, out)
	return out[0]
}

// Caller is who asked for a manual sync: the display name (untrusted text) and what else the audit record of what it
// applies must carry — the audit hook's own keys, which this package doesn't need to know.
type Caller struct {
	Name   string
	Detail map[string]any
	// ConfirmedRevision is the commit whose volume claim deletions this person confirmed; "" confirms nothing. A newer
	// commit is not covered by it.
	ConfirmedRevision string
}

// SyncNow asks a source's worker to sync immediately, applying whatever is out
// of sync even when auto-sync is off. It returns at once; the status shows the
// outcome.
func (m *Manager) SyncNow(id string, by Caller) (SourceView, error) {
	m.mu.Lock()
	rt, ok := m.srcs[id]
	running := ok && rt.cancel != nil
	m.mu.Unlock()
	if !ok {
		return SourceView{}, fmt.Errorf("source: %w", ErrNotFound)
	}
	if !running {
		return SourceView{}, fmt.Errorf("%w: this cluster's GitOps mode isn't native, so nothing is syncing", ErrConflict)
	}
	select {
	case rt.trigger <- by:
	default: // one is already queued
	}
	return m.shownView(rt), nil
}

// PreviewClaims says what a "Sync now" of the source would delete volume claims of, at which commit, so the person can
// be asked before anything is written. It reads git and the cluster as the source's ServiceAccount, like a sync, and
// writes nothing. The worker applies the same rule by itself, so a failure here lets nothing through.
func (m *Manager) PreviewClaims(ctx context.Context, id string) (revision string, held []scaledown.StatefulSet, err error) {
	m.mu.Lock()
	rt, ok := m.srcs[id]
	running := ok && rt.cancel != nil
	m.mu.Unlock()
	if !running {
		return "", nil, nil // SyncNow says why
	}
	select {
	case m.sem <- struct{}{}:
		defer func() { <-m.sem }()
	case <-ctx.Done():
		return "", nil, ctx.Err()
	}
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	rt.mu.Lock()
	src := rt.src
	rt.mu.Unlock()
	entry, ok := m.registry.Get(src.Cluster)
	if !ok {
		return "", nil, fmt.Errorf("cluster: %w", ErrNotFound)
	}
	snap, err := m.fetcher.Fetch(ctx, src)
	if err != nil {
		return "", nil, err
	}
	objs, err := ParseManifests(snap.Files)
	if err != nil {
		return "", nil, err
	}
	ap, err := m.newApplier(entry.RESTConfigForToken(src.ApplyToken.Reveal()), src)
	if err != nil {
		return "", nil, err
	}
	for _, o := range objs {
		if !isStatefulSet(o) {
			continue
		}
		if st := ap.Check(ctx, o); st.DeletesClaimsAt != nil {
			held = append(held, scaledown.StatefulSet{Namespace: st.Namespace, Name: st.Name, Replicas: *st.DeletesClaimsAt})
		}
	}
	return snap.Commit, held, nil
}

// ---- workers ----------------------------------------------------------------
