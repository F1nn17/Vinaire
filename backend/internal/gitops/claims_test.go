package gitops

// Roadmap Phase 172: a sync that would delete volume claims waits for a person who confirms that very commit.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"k8s.io/client-go/rest"
)

// claimsCluster serves one StatefulSet "db" with 3 replicas and a ConfigMap, and keeps what was really written.
type claimsCluster struct {
	mu       sync.Mutex
	whenLive string
	failGet  bool
	writes   []string // paths of every PATCH that was not a dry run
	cfg      *rest.Config
}

func stsObject(replicas int, when string) map[string]any {
	return map[string]any{"apiVersion": "apps/v1", "kind": "StatefulSet",
		"metadata": map[string]any{"name": "db", "namespace": "default"},
		"spec": map[string]any{"replicas": replicas,
			"persistentVolumeClaimRetentionPolicy": map[string]any{"whenScaled": when},
			"volumeClaimTemplates":                 []any{map[string]any{"metadata": map[string]any{"name": "data"}}}}}
}

func newClaimsCluster(t *testing.T) *claimsCluster {
	t.Helper()
	c := &claimsCluster{whenLive: "Delete"}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		defer c.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		reply := func(v any) { _ = json.NewEncoder(w).Encode(v) }
		switch {
		case r.URL.Path == "/api":
			reply(map[string]any{"kind": "APIVersions", "versions": []string{"v1"}})
		case r.URL.Path == "/apis":
			reply(map[string]any{"kind": "APIGroupList", "groups": []any{map[string]any{"name": "apps",
				"versions":         []any{map[string]any{"groupVersion": "apps/v1", "version": "v1"}},
				"preferredVersion": map[string]any{"groupVersion": "apps/v1", "version": "v1"}}}})
		case r.URL.Path == "/api/v1":
			reply(map[string]any{"kind": "APIResourceList", "groupVersion": "v1", "resources": []any{
				map[string]any{"name": "configmaps", "namespaced": true, "kind": "ConfigMap", "verbs": []string{"get", "patch"}}}})
		case r.URL.Path == "/apis/apps/v1":
			reply(map[string]any{"kind": "APIResourceList", "groupVersion": "apps/v1", "resources": []any{
				map[string]any{"name": "statefulsets", "namespaced": true, "kind": "StatefulSet", "verbs": []string{"get", "patch"}}}})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/statefulsets/db"):
			if c.failGet {
				w.WriteHeader(http.StatusForbidden)
				reply(map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "Forbidden", "code": 403, "message": "may not get"})
				return
			}
			reply(stsObject(3, c.whenLive))
		case r.Method == http.MethodGet:
			reply(configMap("live"))
		case r.Method == http.MethodPatch:
			if r.URL.Query().Get("dryRun") == "" {
				c.writes = append(c.writes, r.URL.Path)
			}
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			reply(body)
		}
	}))
	t.Cleanup(srv.Close)
	c.cfg = &rest.Config{Host: srv.URL}
	c.cfg.ContentType = "application/json"
	return c
}

func (c *claimsCluster) written() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return strings.Join(c.writes, " ")
}

const fewerYAML = `apiVersion: apps/v1
kind: StatefulSet
metadata: {name: db}
spec:
  replicas: 1
  persistentVolumeClaimRetentionPolicy: {whenScaled: Delete}
  volumeClaimTemplates: [{metadata: {name: data}}]
---
apiVersion: v1
kind: ConfigMap
metadata: {name: c}
data: {k: new}
`

func TestASyncThatDeletesVolumeClaimsWaitsForAPerson(t *testing.T) {
	for name, c := range map[string]struct {
		by       Caller
		auto     bool
		whenLive string
		failGet  bool
		sts, cm  bool // what is written
		phase    Phase
		record   string
	}{
		"a scheduled sync leaves the StatefulSet alone":      {auto: true, cm: true, phase: PhaseOutOfSync, record: "gitops-claims-held"},
		"and so it does when the commit switches the policy": {auto: true, whenLive: "Retain", cm: true, phase: PhaseOutOfSync, record: "gitops-claims-held"},
		"an unconfirmed Sync now writes nothing":             {by: Caller{Name: "ann"}, auto: true, phase: PhaseOutOfSync, record: "gitops-claims-held"},
		"a yes to another commit confirms nothing":           {by: Caller{Name: "ann", ConfirmedRevision: "old"}, phase: PhaseOutOfSync, record: "gitops-claims-held"},
		"a yes to this commit applies":                       {by: Caller{Name: "ann", ConfirmedRevision: "c0ffee1"}, sts: true, cm: true, phase: PhaseSynced, record: "gitops-apply"},
		"one that cannot be checked is not applied":          {auto: true, failGet: true, cm: true, phase: PhaseError},
	} {
		t.Run(name, func(t *testing.T) {
			cl := newClaimsCluster(t)
			if c.whenLive != "" {
				cl.whenLive = c.whenLive
			}
			cl.failGet = c.failGet
			var mu sync.Mutex
			records := map[string]map[string]any{}
			m := NewManager(newFakeStore(), newRegistry("dev"), &fakeGit{commit: "c0ffee1", files: map[string][]byte{"a.yaml": []byte(fewerYAML)}},
				func(action, _, _ string, detail map[string]any) {
					mu.Lock()
					defer mu.Unlock()
					records[action] = detail
				})
			m.newApplier = func(_ *rest.Config, src Source) (Applier, error) { return NewApplier(cl.cfg, src) }
			rt := &runtime{src: Source{ID: "s1", Name: "shop", Cluster: "dev", AutoSync: c.auto}}
			m.reconcile(context.Background(), rt, c.by)
			got := cl.written()
			if strings.Contains(got, "statefulsets") != c.sts || strings.Contains(got, "configmaps") != c.cm {
				t.Errorf("written: %q", got)
			}
			if st := rt.view().Status; st.Phase != c.phase {
				t.Errorf("phase %s (%s)", st.Phase, st.Message)
			}
			if c.record != "" && records[c.record] == nil {
				t.Errorf("no %s record: %v", c.record, records)
			}
		})
	}
}

// Apply looks again right before it writes, so an object that changed after Check is not slipped through.
func TestApplyItselfRefusesToDeleteVolumeClaims(t *testing.T) {
	cl := newClaimsCluster(t)
	a, err := NewApplier(cl.cfg, Source{ID: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	objs, err := ParseManifests(map[string][]byte{"a.yaml": []byte(fewerYAML)})
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range objs {
		if !isStatefulSet(o) {
			continue
		}
		if err := a.Apply(context.Background(), o, false); err != errDeletesClaims || cl.written() != "" {
			t.Fatalf("%v, written %q", err, cl.written())
		}
		cl.failGet = true
		if err := a.Apply(context.Background(), o, false); err == nil || cl.written() != "" {
			t.Fatalf("applied although it could not be checked: %v", err)
		}
		cl.failGet = false
		if err := a.Apply(context.Background(), o, true); err != nil || cl.written() == "" {
			t.Fatalf("a confirmed apply: %v", err)
		}
		return
	}
	t.Fatal("no StatefulSet parsed")
}
