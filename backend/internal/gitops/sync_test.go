package gitops

import (
	"context"
	"testing"
	"time"

	"k8s.io/client-go/rest"

	"github.com/f1nn17/vinaire/backend/internal/clusters"
)

// Roadmap Phase 116: two replicas (managers) over one stored document. The document is the single source of truth.

func newReplica(t *testing.T, store *fakeStore, git *fakeGit, leader bool) *Manager {
	t.Helper()
	m := NewManager(store, newRegistry("dev", "prod"), git, nil)
	cl := newFakeCluster()
	m.newApplier = func(*rest.Config, Source) (Applier, error) { return fakeApplier{cl}, nil }
	m.identify = func(context.Context, *clusters.Entry, string) (string, bool, error) {
		return "system:serviceaccount:apps:deployer", false, nil
	}
	m.SetLeader(func() bool { return leader })
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if err := m.Start(ctx); err != nil {
		t.Fatal(err)
	}
	return m
}

func (m *Manager) hasSource(id string) (*runtime, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rt, ok := m.srcs[id]
	return rt, ok
}

func (m *Manager) running(rt *runtime) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return rt.cancel != nil
}

func TestASourceAddedOnOneReplicaIsPickedUpByTheLeaderAndADeletedOneIsGone(t *testing.T) {
	ctx := context.Background()
	store := newFakeStore()
	git := &fakeGit{commit: "c0ffee1", files: map[string][]byte{"k8s/cm.yaml": []byte(cmYAML)}}
	a := newReplica(t, store, git, false)
	b := newReplica(t, store, git, true) // b is the leader: the only one that polls

	if err := a.SetMode(ctx, "dev", ModeNative); err != nil {
		t.Fatal(err)
	}
	v, err := a.AddSource(ctx, AddRequest{Name: "apps", Cluster: "dev", RepoURL: "https://git.example/org/repo.git", Path: "k8s", AutoSync: true, ApplyToken: "sa-token", IntervalSeconds: 30}, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := b.hasSource(v.ID); ok {
		t.Fatal("b knew the source before it re-read the saved configuration")
	}
	b.Sync(ctx)
	rt, ok := b.hasSource(v.ID)
	if !ok || !b.running(rt) {
		t.Fatal("the leader did not pick up a source added on another replica")
	}
	if b.Mode("dev") != ModeNative {
		t.Error("the mode set on another replica did not arrive")
	}
	// the leader really polls it
	deadline := time.Now().Add(8 * time.Second)
	for {
		git.mu.Lock()
		n := git.fetches
		git.mu.Unlock()
		if n > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the leader never polled the source it picked up")
		}
		time.Sleep(50 * time.Millisecond)
	}

	// removed on a: gone on b, its worker stopped, and a later write from b does not bring it back
	if _, err := a.RemoveSource(ctx, v.ID); err != nil {
		t.Fatal(err)
	}
	b.Sync(ctx)
	if _, ok := b.hasSource(v.ID); ok {
		t.Fatal("a source removed on another replica is still known here")
	}
	if b.running(rt) {
		t.Fatal("the worker of a removed source still runs, so it would keep being applied")
	}
	if err := b.SetMode(ctx, "prod", ModeNative); err != nil { // a write from b
		t.Fatal(err)
	}
	if _, err := b.AddSource(ctx, AddRequest{Name: "other", Cluster: "prod", RepoURL: "https://git.example/org/other.git", ApplyToken: "sa-token", IntervalSeconds: 30}, "bob"); err != nil {
		t.Fatal(err)
	}
	raw, _ := store.LoadDoc(ctx, docName)
	cfg, err := parseConfig(raw)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range cfg.Sources {
		if s.ID == v.ID {
			t.Fatal("a later write from the other replica resurrected the removed source")
		}
	}
	if len(cfg.Sources) != 1 || cfg.Modes["dev"] != ModeNative || cfg.Modes["prod"] != ModeNative {
		t.Errorf("the other writes were lost: %+v", cfg)
	}
	a.Sync(ctx)
	if got := a.Sources("prod"); len(got) != 1 || got[0].Name != "other" {
		t.Errorf("a does not see what b saved: %+v", got)
	}
}

func TestSyncKeepsWhatRunsWhenTheStoreCannotBeRead(t *testing.T) {
	ctx := context.Background()
	store := newFakeStore()
	git := &fakeGit{commit: "c0ffee1", files: map[string][]byte{}}
	a := newReplica(t, store, git, false)
	if err := a.SetMode(ctx, "dev", ModeNative); err != nil {
		t.Fatal(err)
	}
	v, err := a.AddSource(ctx, AddRequest{Name: "apps", Cluster: "dev", RepoURL: "https://git.example/org/repo.git", ApplyToken: "sa-token", IntervalSeconds: 30}, "alice")
	if err != nil {
		t.Fatal(err)
	}
	// a document that can't be parsed (or read) must not wipe the running state
	_ = store.SaveDoc(ctx, docName, []byte("{not json"))
	a.Sync(ctx)
	if _, ok := a.hasSource(v.ID); !ok || a.Mode("dev") != ModeNative {
		t.Fatal("an unreadable document wiped the running configuration")
	}
}
