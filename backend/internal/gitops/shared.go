package gitops

// What a sync found, shared between replicas (Roadmap Phase 176). Only the leader polls, so without this every other
// replica would show a source as "Pending" while the leader shows what it found. The result of each sync is written to
// one document next to the configuration (Vinaire's own Secret, sealed, version-checked), and every replica shows it.
// It is for display only: nothing is decided from it — "Sync now" looks at git and the cluster itself.
//
// The document never holds a credential or anything read out of a manifest beyond the objects' names: an error's own
// text stays on the replica that got it, and the shared form says which kind of error it was.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"time"
	"unicode/utf8"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/f1nn17/vinaire/backend/internal/clusters"
	"github.com/f1nn17/vinaire/backend/internal/safego"
)

const (
	statusDocName    = "gitops-status"
	maxSharedBytes   = 256 << 10 // the document lives in the same Secret as the cluster registry
	maxSharedObjects = 100       // per source
	maxSharedOrphans = 20
	maxSharedName    = 253
	// an unchanged result is written again only after this long (or the source's interval, whichever is longer)
	minStatusRefresh = 2 * time.Minute
	sharedCacheFor   = 2 * time.Second
	sharedTimeout    = 10 * time.Second
	forgetStatus     = 24 * time.Hour

	unreadableMessage = "the status shared between replicas can't be read, so what the last sync found is unknown here"
)

type sharedEntry struct {
	Status  Status `json:"status"`
	Omitted int    `json:"omitted,omitempty"` // objects left out to keep the document small
}

type sharedDoc map[string]sharedEntry // by source id

// sharing says whether results are shared: only when there are several replicas (main.go sets a leader then).
func (m *Manager) sharing() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.leader != nil && m.store != nil
}

// staleAfter is how old a shared result may get before it is no longer shown. A leader that polls writes at least every
// refresh period, plus one interval until the poll that does it and the time a sync may take.
func staleAfter(interval time.Duration) time.Duration {
	return max(interval, minStatusRefresh) + 2*interval + reconcileTimeout
}

// errorKind is the part of an API error that is safe to share: one of the fixed reasons, never its message.
func errorKind(err error) metav1.StatusReason {
	switch r := apierrors.ReasonForError(err); r {
	case metav1.StatusReasonForbidden, metav1.StatusReasonUnauthorized, metav1.StatusReasonInvalid, metav1.StatusReasonConflict,
		metav1.StatusReasonNotFound, metav1.StatusReasonAlreadyExists, metav1.StatusReasonTimeout, metav1.StatusReasonBadRequest:
		return r
	}
	return ""
}

// gitErrorText is what other replicas are told about a failed fetch: our own fixed sentences, never a server's text.
func gitErrorText(err error) string {
	for _, known := range []error{ErrCloneTooLarge, errNeedsToken, errRepoNotFound, errNoSuchRef} {
		if errors.Is(err, known) {
			return known.Error()
		}
	}
	return "the repository couldn't be read"
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

func clipRef(r ObjectRef) ObjectRef {
	return ObjectRef{APIVersion: clip(r.APIVersion, maxSharedName), Kind: clip(r.Kind, maxSharedName),
		Namespace: clip(r.Namespace, maxSharedName), Name: clip(r.Name, maxSharedName)}
}

func sharedObjectMessage(o ObjectStatus) string {
	if o.Message == "" || o.Message == "applied" || o.Message == claimsHeldMessage {
		return o.Message
	}
	kind := ""
	if o.reason != "" {
		kind = " (" + string(o.reason) + ")"
	}
	if o.State == StateOutOfSync {
		return "the cluster didn't accept the change" + kind + " — if other tools set these fields, enable \"take over\" on the source"
	}
	return "couldn't be checked or applied" + kind + "; the details aren't shared between replicas"
}

// urgency orders objects so that what needs a person is the last thing to be left out.
func urgency(o ObjectStatus) int {
	switch {
	case o.DeletesClaimsAt != nil || o.Message == claimsHeldMessage:
		return 0
	case o.State == StateError:
		return 1
	case o.State != StateSynced:
		return 2
	}
	return 3
}

// shareForm is a status as it may leave this replica.
func shareForm(st Status) sharedEntry {
	out := st
	if st.sharedMessage != "" {
		out.Message = st.sharedMessage
	}
	objs := make([]ObjectStatus, len(st.Objects))
	for i, o := range st.Objects {
		objs[i] = ObjectStatus{ObjectRef: clipRef(o.ObjectRef), State: o.State, Message: sharedObjectMessage(o), DeletesClaimsAt: o.DeletesClaimsAt}
	}
	e := sharedEntry{}
	if len(objs) > maxSharedObjects {
		slices.SortStableFunc(objs, func(a, b ObjectStatus) int { return urgency(a) - urgency(b) })
		e.Omitted, objs = len(objs)-maxSharedObjects, objs[:maxSharedObjects]
	}
	out.Objects = objs
	out.Orphans = nil
	for _, r := range st.Orphans[:min(len(st.Orphans), maxSharedOrphans)] {
		out.Orphans = append(out.Orphans, clipRef(r))
	}
	out.sharedMessage, out.orphansUnknown = "", false
	e.Status = out
	return e
}

// sameResult says whether two entries tell the same, apart from when they were looked at.
func sameResult(a, b sharedEntry) bool {
	a.Status.CheckedAt, b.Status.CheckedAt = nil, nil
	x, err1 := json.Marshal(a)
	y, err2 := json.Marshal(b)
	return err1 == nil && err2 == nil && string(x) == string(y)
}

// marshalBounded keeps the document under maxSharedBytes: the longest lists are halved, and only then whole entries go,
// the oldest first.
func marshalBounded(doc sharedDoc) ([]byte, error) {
	for {
		data, err := json.Marshal(doc)
		if err != nil || len(data) <= maxSharedBytes || len(doc) == 0 {
			return data, err
		}
		longest, oldest := "", ""
		for id, e := range doc {
			if n := len(e.Status.Objects) + len(e.Status.Orphans); n > 0 && (longest == "" || n > len(doc[longest].Status.Objects)+len(doc[longest].Status.Orphans)) {
				longest = id
			}
			if oldest == "" || checkedAt(e.Status).Before(checkedAt(doc[oldest].Status)) {
				oldest = id
			}
		}
		if longest == "" {
			delete(doc, oldest)
			continue
		}
		e := doc[longest]
		slices.SortStableFunc(e.Status.Objects, func(a, b ObjectStatus) int { return urgency(a) - urgency(b) })
		keep := len(e.Status.Objects) / 2
		e.Omitted += len(e.Status.Objects) - keep
		e.Status.Objects, e.Status.Orphans = e.Status.Objects[:keep], e.Status.Orphans[:len(e.Status.Orphans)/2]
		doc[longest] = e
	}
}

func checkedAt(s Status) time.Time {
	if s.CheckedAt == nil {
		return time.Time{}
	}
	return *s.CheckedAt
}

func parseShared(raw []byte) (sharedDoc, error) {
	doc := sharedDoc{}
	if len(raw) == 0 {
		return doc, nil
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	if doc == nil {
		doc = sharedDoc{}
	}
	return doc, nil
}

// publish writes what this replica's last sync of rt found, if there is something new to say. A failure only means the
// other replicas keep showing the previous result until it gets too old; it is logged, never returned.
func (m *Manager) publish(rt *runtime) {
	defer safego.Recover(safego.GitOps)
	if !m.sharing() {
		return
	}
	m.mu.Lock()
	current, root := m.srcs[rt.src.ID] == rt, m.root
	m.mu.Unlock()
	rt.mu.Lock()
	st := rt.status
	src := rt.src
	rt.mu.Unlock()
	if !current || st.CheckedAt == nil || st.Phase == PhaseSyncing {
		return
	}
	if root == nil {
		root = context.Background()
	}
	ctx, cancel := context.WithTimeout(root, sharedTimeout)
	defer cancel()
	now := m.now().UTC()
	refresh := max(time.Duration(src.IntervalSeconds)*time.Second, minStatusRefresh)
	wrote := false
	err := clusters.UpdateDocument(ctx, m.store, statusDocName, func(plain []byte) ([]byte, bool, error) {
		wrote = false
		doc, err := parseShared(plain)
		if err != nil {
			doc = sharedDoc{} // a damaged document is replaced: it only repeats what the next polls find
		}
		entry := shareForm(st)
		if prev, ok := doc[src.ID]; ok {
			at := checkedAt(prev.Status)
			if at.After(*st.CheckedAt) && at.Before(now.Add(time.Minute)) {
				return nil, false, nil // someone looked later than this replica did
			}
			if st.orphansUnknown { // this replica hasn't seen an earlier sync, so it can't tell what left git
				for _, r := range prev.Status.Orphans {
					if !slices.ContainsFunc(entry.Status.Objects, func(o ObjectStatus) bool { return o.ObjectRef == r }) {
						entry.Status.Orphans = append(entry.Status.Orphans, r)
					}
				}
			}
			if sameResult(prev, entry) && now.Sub(at) < refresh {
				return nil, false, nil
			}
		}
		for id, e := range doc {
			if now.Sub(checkedAt(e.Status)) > forgetStatus {
				delete(doc, id)
			}
		}
		doc[src.ID] = entry
		data, err := marshalBounded(doc)
		if err != nil {
			return nil, false, err
		}
		wrote = true
		return data, true, nil
	})
	if err != nil {
		slog.Warn("gitops: couldn't share a sync's status with the other replicas", "source", src.Name, "cluster", src.Cluster, "error", err)
		return
	}
	rt.mu.Lock()
	rt.sharedUpTo = *st.CheckedAt
	rt.mu.Unlock()
	if wrote {
		m.forgetSharedCache()
		slog.Info("gitops: shared a sync's status with the other replicas", "source", src.Name, "cluster", src.Cluster, "phase", st.Phase)
	}
}

func (m *Manager) forgetSharedCache() {
	m.sharedMu.Lock()
	m.sharedAt = time.Time{}
	m.sharedMu.Unlock()
}

// readShared is the shared document, read at most every sharedCacheFor. The result is read only.
func (m *Manager) readShared() (sharedDoc, error) {
	m.sharedMu.Lock()
	defer m.sharedMu.Unlock()
	if !m.sharedAt.IsZero() && time.Since(m.sharedAt) < sharedCacheFor {
		return m.shared, m.sharedErr
	}
	ctx, cancel := context.WithTimeout(context.Background(), sharedTimeout)
	defer cancel()
	raw, err := m.store.LoadDoc(ctx, statusDocName)
	var doc sharedDoc
	if err == nil {
		doc, err = parseShared(raw)
	}
	if err != nil {
		slog.Warn("gitops: couldn't read the status shared between replicas", "error", err)
	}
	m.shared, m.sharedErr, m.sharedAt = doc, err, time.Now()
	return doc, err
}

// present replaces each view's status with the one every replica shows.
func (m *Manager) present(rts []*runtime, views []SourceView) {
	if len(rts) == 0 || !m.sharing() {
		return
	}
	doc, err := m.readShared()
	leading := m.isLeader()
	for i, rt := range rts {
		rt.mu.Lock()
		local, upTo, manual := rt.status, rt.sharedUpTo, rt.manual
		interval := time.Duration(rt.src.IntervalSeconds) * time.Second
		rt.mu.Unlock()
		if local.Phase == PhaseSyncing && manual {
			continue // the "Sync now" this replica is running right now
		}
		var e sharedEntry
		entry, found := doc[views[i].ID]
		switch {
		case err != nil && leading && local.CheckedAt != nil:
			e = shareForm(local) // the leader's own poll is first hand
		case err != nil:
			e = sharedEntry{Status: Status{Phase: PhasePending, Message: unreadableMessage}}
		case local.CheckedAt != nil && (!found || local.CheckedAt.After(upTo) && local.CheckedAt.After(checkedAt(entry.Status))):
			e = shareForm(local) // newer than what could be shared
		case found:
			e = entry
		default:
			e = shareForm(local) // nothing has looked yet
		}
		st := e.Status
		if e.Omitted > 0 {
			st.Message = fmt.Sprintf("%s (%d more objects aren't listed)", st.Message, e.Omitted)
		}
		if st.CheckedAt != nil && m.now().Sub(*st.CheckedAt) > staleAfter(interval) {
			st = Status{Phase: PhasePending, CheckedAt: st.CheckedAt, SyncedAt: st.SyncedAt, Applied: st.Applied,
				Message: "no replica has reported a check of this source for too long, so what the last one found is no longer shown"}
		}
		st.Objects = append([]ObjectStatus{}, st.Objects...)
		st.Orphans = append([]ObjectRef(nil), st.Orphans...)
		sort.Slice(st.Orphans, func(a, b int) bool { return st.Orphans[a].Name < st.Orphans[b].Name })
		views[i].Status = st
	}
}

// seed gives a replica that hasn't synced yet (a new leader) what was last applied, so that doesn't start over.
func (m *Manager) seed(rt *runtime) {
	if !m.sharing() {
		return
	}
	rt.mu.Lock()
	fresh, id := rt.status.CheckedAt == nil, rt.src.ID
	rt.mu.Unlock()
	if !fresh {
		return
	}
	doc, err := m.readShared()
	if e, ok := doc[id]; err == nil && ok {
		rt.update(func(s *Status) { s.Applied, s.SyncedAt = e.Status.Applied, e.Status.SyncedAt })
	}
}
