package gitops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/rest"

	"github.com/f1nn17/vinaire/backend/internal/clusters"
)

// Roadmap Phase 176: with several replicas every one of them shows the same result of a scheduled sync.

const stsYAML = `apiVersion: apps/v1
kind: StatefulSet
metadata:
  name: db
  namespace: web
spec:
  replicas: 1
`

// pair is a leader and a follower over one store, without workers: the test drives the leader's poll itself.
func pair(t *testing.T, yaml string) (leader, follower *Manager, id string) {
	t.Helper()
	ctx := context.Background()
	store := newFakeStore()
	git := &fakeGit{commit: "c0ffee1", files: map[string][]byte{"k8s/a.yaml": []byte(yaml)}}
	cl := newFakeCluster()
	build := func(isLeader bool) *Manager {
		m := NewManager(store, newRegistry("dev"), git, nil)
		m.newApplier = func(*rest.Config, Source) (Applier, error) { return fakeApplier{cl}, nil }
		m.identify = func(context.Context, *clusters.Entry, string) (string, bool, error) { return "sa", false, nil }
		m.SetLeader(func() bool { return isLeader })
		return m
	}
	leader, follower = build(true), build(false)
	if err := leader.SetMode(ctx, "dev", ModeNative); err != nil {
		t.Fatal(err)
	}
	v, err := leader.AddSource(ctx, AddRequest{Name: "apps", Cluster: "dev", RepoURL: "https://git.example/org/repo.git", Path: "k8s", ApplyToken: "sa-token-SECRET", GitToken: "git-token-SECRET"}, "alice")
	if err != nil {
		t.Fatal(err)
	}
	load(t, follower)
	return leader, follower, v.ID
}

// load applies the stored configuration without starting workers.
func load(t *testing.T, m *Manager) {
	t.Helper()
	raw, err := m.store.LoadDoc(context.Background(), docName)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := parseConfig(raw)
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.applyLocked(cfg, raw)
}

func poll(t *testing.T, m *Manager, id string) {
	t.Helper()
	rt, ok := m.hasSource(id)
	if !ok {
		t.Fatal("no such source")
	}
	m.reconcile(context.Background(), rt, Caller{})
}

func statusOn(t *testing.T, m *Manager, id string) Status {
	t.Helper()
	v, err := m.Source(id)
	if err != nil {
		t.Fatal(err)
	}
	return v.Status
}

func asJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestAFollowerShowsWhatTheLeadersScheduledSyncFound(t *testing.T) {
	leader, follower, id := pair(t, cmYAML)
	poll(t, leader, id)
	l, f := statusOn(t, leader, id), statusOn(t, follower, id)
	if l.Phase != PhaseOutOfSync {
		t.Fatalf("the leader's poll should find a difference, got %s %q", l.Phase, l.Message)
	}
	if asJSON(t, l) != asJSON(t, f) {
		t.Fatalf("the replicas disagree:\nleader   %s\nfollower %s", asJSON(t, l), asJSON(t, f))
	}
}

// scripted answers every object with what the test says.
type scripted struct {
	state, message string
	reason         metav1.StatusReason
	claimsAt       *int32
	applies        int
}

func (s *scripted) Check(_ context.Context, o *unstructured.Unstructured) ObjectStatus {
	return ObjectStatus{ObjectRef: refOf(o), State: s.state, Message: s.message, reason: s.reason, DeletesClaimsAt: s.claimsAt}
}
func (s *scripted) Apply(context.Context, *unstructured.Unstructured, bool) error {
	s.applies++
	return nil
}
func (s *scripted) Refresh() {}

func answerWith(s *scripted, ms ...*Manager) {
	for _, m := range ms {
		m.newApplier = func(*rest.Config, Source) (Applier, error) { return s, nil }
	}
}

func TestEveryReplicaShowsASyncHeldForVolumeClaims(t *testing.T) {
	leader, follower, id := pair(t, cmYAML)
	one := int32(1)
	answerWith(&scripted{state: StateOutOfSync, message: claimsHeldMessage, claimsAt: &one}, leader, follower)
	poll(t, leader, id)
	for name, m := range map[string]*Manager{"leader": leader, "follower": follower} {
		st := statusOn(t, m, id)
		if st.Phase != PhaseOutOfSync || !strings.Contains(st.Message, "wait for a person") || len(st.Objects) != 1 || st.Objects[0].DeletesClaimsAt == nil {
			t.Errorf("%s does not show the held sync: %s", name, asJSON(t, st))
		}
	}
}

func TestAnUnreadableSharedStatusIsNeverShownAsSynced(t *testing.T) {
	leader, follower, id := pair(t, cmYAML)
	answerWith(&scripted{state: StateSynced}, leader, follower)
	// the follower synced by hand once, then the leader found something else and the document became unreadable
	rt, _ := follower.hasSource(id)
	follower.reconcile(context.Background(), rt, Caller{Name: "bob"})
	if st := statusOn(t, follower, id); st.Phase != PhaseSynced {
		t.Fatalf("setup: %s", asJSON(t, st))
	}
	if err := follower.store.SaveDoc(context.Background(), statusDocName, []byte("{not json")); err != nil {
		t.Fatal(err)
	}
	follower.forgetSharedCache()
	if st := statusOn(t, follower, id); st.Phase != PhasePending || st.Message != unreadableMessage {
		t.Errorf("a follower that can't read the shared status shows %s", asJSON(t, st))
	}
	// the leader's own poll still counts, and it replaces the damaged document
	poll(t, leader, id)
	follower.forgetSharedCache()
	if st := statusOn(t, follower, id); st.Phase != PhaseSynced {
		t.Errorf("a damaged document is not replaced: %s", asJSON(t, st))
	}
}

func TestAnOldSharedStatusExpires(t *testing.T) {
	leader, follower, id := pair(t, cmYAML)
	answerWith(&scripted{state: StateSynced}, leader, follower)
	poll(t, leader, id)
	later := time.Now().Add(staleAfter(defaultInterval*time.Second) + time.Minute)
	for name, m := range map[string]*Manager{"leader": leader, "follower": follower} {
		m.now = func() time.Time { return later }
		st := statusOn(t, m, id)
		if st.Phase != PhasePending || st.CheckedAt == nil || len(st.Objects) != 0 || !strings.Contains(st.Message, "too long") {
			t.Errorf("%s shows an expired result as current: %s", name, asJSON(t, st))
		}
	}
}

func TestAnUnchangedResultIsNotWrittenOnEveryPollButIsKeptFresh(t *testing.T) {
	leader, _, id := pair(t, cmYAML)
	answerWith(&scripted{state: StateSynced}, leader)
	start := time.Now()
	read := func(at time.Duration) string {
		leader.now = func() time.Time { return start.Add(at) }
		poll(t, leader, id)
		raw, _ := leader.store.LoadDoc(context.Background(), statusDocName)
		return string(raw)
	}
	first := read(0)
	if again := read(time.Minute); again != first {
		t.Error("an unchanged result was written again at once")
	}
	if refreshed := read(defaultInterval*time.Second + time.Second); refreshed == first {
		t.Error("an unchanged result was never refreshed, so it would expire")
	}
}

func TestTheSharedStatusHoldsNoCredentialAndNoErrorText(t *testing.T) {
	leader, follower, id := pair(t, cmYAML)
	answerWith(&scripted{state: StateError, message: `Invalid value: "hunter2-from-manifest"`, reason: metav1.StatusReasonInvalid}, leader)
	poll(t, leader, id)
	stored := func() string {
		raw, _ := leader.store.LoadDoc(context.Background(), statusDocName)
		for _, secret := range []string{"hunter2", "sa-token-SECRET", "git-token-SECRET"} {
			if strings.Contains(string(raw), secret) {
				t.Errorf("the shared status holds %q: %s", secret, raw)
			}
		}
		return string(raw)
	}
	stored()
	st := statusOn(t, follower, id)
	if st.Phase != PhaseError || len(st.Objects) != 1 || !strings.Contains(st.Objects[0].Message, "(Invalid)") {
		t.Errorf("the follower doesn't say what kind of error it was: %s", asJSON(t, st))
	}
	if asJSON(t, st) != asJSON(t, statusOn(t, leader, id)) {
		t.Errorf("the replicas disagree: %s", asJSON(t, statusOn(t, leader, id)))
	}
	leader.fetcher.(*fakeGit).fetchErr = errors.New("remote said: hunter2-in-a-server-answer")
	poll(t, leader, id)
	stored()
	follower.forgetSharedCache()
	if st := statusOn(t, follower, id); st.Message != "git: the repository couldn't be read" {
		t.Errorf("git error on the follower: %q", st.Message)
	}
}

func TestTheSharedStatusIsBounded(t *testing.T) {
	doc := sharedDoc{}
	now := time.Now()
	for i := range maxSourcesTotal {
		st := Status{Phase: PhaseOutOfSync, CheckedAt: &now}
		for j := range 400 {
			long := fmt.Sprintf("%d-%s", j, strings.Repeat("n", 400))
			st.Objects = append(st.Objects, ObjectStatus{ObjectRef: ObjectRef{Kind: "ConfigMap", Name: long}, State: StateSynced})
			st.Orphans = append(st.Orphans, ObjectRef{Name: long})
		}
		one := int32(1)
		st.Objects[399].DeletesClaimsAt = &one
		e := shareForm(st)
		if len(e.Status.Objects) != maxSharedObjects || e.Omitted != 300 || e.Status.Objects[0].DeletesClaimsAt == nil {
			t.Fatalf("per source: %d objects, %d omitted", len(e.Status.Objects), e.Omitted)
		}
		doc[fmt.Sprint(i)] = e
	}
	data, err := marshalBounded(doc)
	if err != nil || len(data) > maxSharedBytes {
		t.Fatalf("%d bytes, %v", len(data), err)
	}
	if len(doc) != maxSourcesTotal {
		t.Errorf("a source was dropped where trimming its list was enough: %d left", len(doc))
	}
}

func TestSyncNowDecidesFromItsOwnCheckNotTheSharedStatus(t *testing.T) {
	leader, follower, id := pair(t, stsYAML)
	one := int32(1)
	answerWith(&scripted{state: StateSynced}, leader)
	answerWith(&scripted{state: StateOutOfSync, claimsAt: &one}, follower)
	poll(t, leader, id)
	rt, _ := follower.hasSource(id)
	rt.cancel = func() {}
	if _, held, err := follower.PreviewClaims(context.Background(), id); err != nil || len(held) != 1 {
		t.Fatalf("the preview took the shared status's word: %v %v", held, err)
	}
	s := &scripted{state: StateOutOfSync, claimsAt: &one}
	answerWith(s, follower)
	follower.reconcile(context.Background(), rt, Caller{Name: "bob"})
	if s.applies != 0 {
		t.Fatal("an unconfirmed sync applied a change that deletes claims")
	}
	// what the person's sync found reaches the other replica
	leader.forgetSharedCache()
	if st := statusOn(t, leader, id); st.Phase != PhaseOutOfSync {
		t.Errorf("the leader doesn't show the newer result of a manual sync: %s", asJSON(t, st))
	}
}
