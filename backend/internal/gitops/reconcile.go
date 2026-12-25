package gitops

// The background worker of one source: poll the repository, compare and apply.

import (
	"context"
	"fmt"
	"maps"
	"math/rand/v2"
	"sort"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/f1nn17/vinaire/backend/internal/safego"
)

func (m *Manager) startLocked(rt *runtime) {
	if rt.cancel != nil || m.root == nil || m.modes[rt.src.Cluster] != ModeNative {
		return
	}
	ctx, cancel := context.WithCancel(m.root)
	rt.cancel = cancel
	safego.Go(safego.GitOps, func() { m.run(ctx, rt) })
}

func (m *Manager) stopLocked(rt *runtime) {
	if rt.cancel != nil {
		rt.cancel()
		rt.cancel = nil
	}
}

func (m *Manager) run(ctx context.Context, rt *runtime) {
	interval := time.Duration(rt.src.IntervalSeconds) * time.Second
	func() {
		defer safego.Recover(safego.GitOps)
		m.refreshIdentity(ctx, rt)
	}()
	// the first look is soon, but not for every source at the same instant
	timer := time.NewTimer(time.Duration(500+rand.IntN(2500)) * time.Millisecond) // #nosec G404 -- poll jitter, not a security value
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			if m.isLeader() {
				m.reconcile(ctx, rt, Caller{})
			}
		case by := <-rt.trigger:
			m.reconcile(ctx, rt, by)
		}
		timer.Reset(interval + time.Duration(rand.IntN(5000))*time.Millisecond) // #nosec G404 -- poll jitter, not a security value
	}
}

// reconcile is one poll: fetch, compare, and — if allowed — apply. by is who
// clicked "Sync now", or the zero Caller for a scheduled poll.
func (m *Manager) reconcile(ctx context.Context, rt *runtime, by Caller) {
	select {
	case m.sem <- struct{}{}:
		defer func() { <-m.sem }()
	case <-ctx.Done():
		return
	}
	ctx, cancel := context.WithTimeout(ctx, reconcileTimeout)
	defer cancel()
	src := rt.src
	manual := by.Name != ""
	rt.update(func(s *Status) { s.Phase = PhaseSyncing })

	var fail func(msg string)
	// what a repository holds is outside text: a panic on it fails this source's sync, not the process, and the
	// next poll still happens
	applying := false
	defer func() {
		v := recover()
		if v == nil {
			return
		}
		err := safego.Report(safego.GitOps, v)
		fail(err.Error())
		// some objects may have been applied before it: that stays on record
		if applying && m.audit != nil {
			who := "gitops:" + src.Name
			if manual {
				who = by.Name
			}
			detail := map[string]any{
				"source": src.ID, "cluster": src.Cluster, "repo": src.RepoURL, "manual": manual, "appliedAs": src.ApplyAs,
				"error": "interrupted by an internal error",
			}
			maps.Copy(detail, by.Detail) // the person's stable identity, as in the record of a sync that finished
			m.audit("gitops-apply", src.Name, who, detail)
		}
	}()

	fail = func(msg string) {
		rt.update(func(s *Status) {
			s.Phase, s.Message = PhaseError, msg
			t := m.now().UTC()
			s.CheckedAt = &t
		})
	}

	entry, ok := m.registry.Get(src.Cluster)
	if !ok {
		fail("the cluster is no longer registered")
		return
	}
	snap, err := m.fetcher.Fetch(ctx, src)
	if err != nil {
		fail("git: " + err.Error())
		return
	}
	objs, err := ParseManifests(snap.Files)
	if err != nil {
		fail("manifests: " + err.Error())
		return
	}
	ap, err := m.newApplier(entry.RESTConfigForToken(src.ApplyToken.Reveal()), src)
	if err != nil {
		fail(err.Error())
		return
	}

	statuses := make([]ObjectStatus, len(objs))
	var pending []int
	for i, o := range objs {
		statuses[i] = ap.Check(ctx, o)
		if st := statuses[i].State; st == StateMissing || st == StateOutOfSync {
			pending = append(pending, i)
		}
	}

	applied, failed := 0, 0
	if len(pending) > 0 && (src.AutoSync || manual) {
		applying = true
		applied, failed = applyPending(ctx, ap, objs, statuses, pending)
	}

	// what is still wrong decides the phase
	outOfSync, errored := 0, 0
	for _, st := range statuses {
		switch st.State {
		case StateMissing, StateOutOfSync:
			outOfSync++
		case StateError:
			errored++
		}
	}
	phase, msg := PhaseSynced, ""
	switch {
	case failed > 0:
		phase, msg = PhaseError, fmt.Sprintf("%d of %d objects failed to apply", failed, len(objs))
	case errored > 0:
		phase, msg = PhaseError, fmt.Sprintf("%d of %d objects couldn't be checked", errored, len(objs))
	case outOfSync > 0:
		phase = PhaseOutOfSync
		msg = fmt.Sprintf("%d of %d objects differ from git", outOfSync, len(objs))
		if !src.AutoSync {
			msg += " — auto-sync is off; use Sync now"
		}
	}

	now := m.now().UTC()
	current := make(map[string]ObjectRef, len(objs))
	for _, o := range objs {
		current[objectKey(o)] = refOf(o)
	}
	rt.update(func(s *Status) {
		s.Phase, s.Message, s.Revision = phase, msg, snap.Commit
		s.CheckedAt = &now
		s.Objects = statuses
		if applied > 0 {
			s.SyncedAt = &now
		}
		if phase == PhaseSynced {
			s.Applied = snap.Commit
			if s.SyncedAt == nil {
				s.SyncedAt = &now
			}
		}
		s.Orphans = nil
		if rt.lastKeys != nil {
			for k, ref := range rt.lastKeys {
				if _, still := current[k]; !still {
					s.Orphans = append(s.Orphans, ref)
				}
			}
			sort.Slice(s.Orphans, func(i, j int) bool { return s.Orphans[i].Name < s.Orphans[j].Name })
		}
		rt.lastKeys = current
	})

	if (applied > 0 || failed > 0) && m.audit != nil {
		who := "gitops:" + src.Name
		if manual {
			who = by.Name
		}
		detail := map[string]any{
			"source": src.ID, "cluster": src.Cluster, "repo": src.RepoURL, "revision": snap.Commit,
			"applied": applied, "failed": failed, "manual": manual, "appliedAs": src.ApplyAs,
		}
		var list []string
		for _, i := range pending {
			if len(list) >= maxAuditedObjects {
				break
			}
			st := statuses[i]
			list = append(list, fmt.Sprintf("%s %s/%s: %s", st.Kind, st.Namespace, st.Name, st.State))
		}
		detail["objects"] = list
		maps.Copy(detail, by.Detail)
		m.audit("gitops-apply", src.Name, who, detail)
	}
}

// applyPending applies the objects that differ, in order. Objects that fail are
// tried once more after the cluster's API discovery is refreshed, which is what
// lets a custom resource follow its own CRD in the same sync.
func applyPending(ctx context.Context, ap Applier, objs []*unstructured.Unstructured, statuses []ObjectStatus, pending []int) (applied, failed int) {
	var retry []int
	apply := func(i int) bool {
		if err := ap.Apply(ctx, objs[i]); err != nil {
			statuses[i].State, statuses[i].Message = StateError, err.Error()
			return false
		}
		statuses[i].State, statuses[i].Message = StateSynced, "applied"
		return true
	}
	for _, i := range pending {
		if apply(i) {
			applied++
		} else {
			retry = append(retry, i)
		}
	}
	if len(retry) == 0 {
		return applied, 0
	}
	ap.Refresh()
	for _, i := range retry {
		if apply(i) {
			applied++
		} else {
			failed++
		}
	}
	return applied, failed
}

// ---- runtime helpers ----------------------------------------------------------

func (rt *runtime) update(f func(*Status)) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	f(&rt.status)
}

func (rt *runtime) view() SourceView {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	st := rt.status
	st.Objects = append([]ObjectStatus(nil), st.Objects...)
	if st.Objects == nil {
		st.Objects = []ObjectStatus{}
	}
	s := rt.src
	return SourceView{
		ID: s.ID, Name: s.Name, Cluster: s.Cluster, RepoURL: s.RepoURL, Revision: s.Revision, Path: s.Path,
		Recurse: s.Recurse, Namespace: s.Namespace, IntervalSeconds: s.IntervalSeconds, AutoSync: s.AutoSync,
		Force: s.Force, HasGitToken: s.GitToken.IsSet(), ApplyAs: s.ApplyAs, CreatedBy: s.CreatedBy,
		CreatedAt: s.CreatedAt, Status: st, Warnings: append([]string(nil), rt.warnings...),
	}
}

// refreshIdentity re-asks the cluster who the source's token is — warnings aren't
// persisted, and a token that has since been revoked should show as an error
// rather than as a source that never syncs.
func (m *Manager) refreshIdentity(ctx context.Context, rt *runtime) {
	entry, ok := m.registry.Get(rt.src.Cluster)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, identifyTimeout)
	defer cancel()
	who, admin, err := m.identify(ctx, entry, rt.src.ApplyToken.Reveal())
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.warnings = nil
	if err != nil {
		rt.warnings = append(rt.warnings, "The cluster doesn't accept this source's ServiceAccount token ("+err.Error()+"); syncing will fail until it is replaced.")
		return
	}
	rt.src.ApplyAs = who
	if admin {
		rt.warnings = append(rt.warnings, "This source applies as a cluster-admin: whatever the repository says, it can create or change anything in the cluster. Prefer a ServiceAccount limited to what this repository should manage.")
	}
}
