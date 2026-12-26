package gitops

// Roadmap Phase 172: a sync that would delete volume claims waits for a person who confirms that very commit.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	kruntime "k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	kubefake "k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	k8stesting "k8s.io/client-go/testing"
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

// The confirmation names the commit this preview read, so the preview must find what the worker would hold back.
func TestPreviewClaimsNamesTheCommitAndWritesNothing(t *testing.T) {
	cl := newClaimsCluster(t)
	git := &fakeGit{commit: "c0ffee1", files: map[string][]byte{"a.yaml": []byte(fewerYAML)}}
	m := NewManager(newFakeStore(), newRegistry("dev"), git, nil)
	m.newApplier = func(_ *rest.Config, src Source) (Applier, error) { return NewApplier(cl.cfg, src) }
	m.srcs["s1"] = &runtime{src: Source{ID: "s1", Name: "shop", Cluster: "dev"}, cancel: func() {}}

	rev, held, err := m.PreviewClaims(context.Background(), "s1")
	if err != nil || rev != "c0ffee1" || len(held) != 1 || held[0].Name != "db" || held[0].Replicas != 1 {
		t.Fatalf("revision %q, held %v, %v", rev, held, err)
	}
	if cl.written() != "" {
		t.Fatalf("a preview wrote %q", cl.written())
	}
	// A source that is not running is SyncNow's to explain.
	if _, held, err := m.PreviewClaims(context.Background(), "gone"); err != nil || held != nil {
		t.Fatalf("%v %v", held, err)
	}
	m.srcs["s1"].src.Cluster = "nowhere"
	if _, _, err := m.PreviewClaims(context.Background(), "s1"); err == nil {
		t.Fatal("an unknown cluster must be an error")
	}
}

func TestApplicationClaimRiskSaysWhatItCannotSee(t *testing.T) {
	outOfSync := func(ns, name string) any {
		return map[string]any{"group": "apps", "kind": "StatefulSet", "namespace": ns, "name": name, "status": "OutOfSync"}
	}
	many := make([]any, 0, maxRiskReads+1)
	for i := range maxRiskReads + 1 {
		many = append(many, outOfSync("default", fmt.Sprintf("s%d", i)))
	}
	const here = "https://kubernetes.default.svc"
	for name, c := range map[string]struct {
		sync, server string
		resources    []any
		failGet      bool
		unchecked    string
		found        int
	}{
		"a StatefulSet with claims":     {sync: "OutOfSync", server: here, resources: []any{outOfSync("default", "db")}, found: 1},
		"one that is in sync":           {sync: "Synced", server: here, resources: []any{map[string]any{"group": "apps", "kind": "StatefulSet", "namespace": "default", "name": "db", "status": "Synced"}}},
		"one that does not exist yet":   {sync: "OutOfSync", server: here, resources: []any{outOfSync("default", "new")}},
		"never compared":                {server: here, unchecked: riskNotCompared},
		"another cluster":               {sync: "OutOfSync", server: "https://other.example", resources: []any{outOfSync("default", "db")}, unchecked: riskOtherCluster},
		"a name that is not a name":     {sync: "OutOfSync", server: here, resources: []any{outOfSync("default", "a/b")}, unchecked: riskUnreadable},
		"the caller may not read it":    {sync: "OutOfSync", server: here, resources: []any{outOfSync("default", "db")}, failGet: true, unchecked: riskUnreadable},
		"more than it is willing to do": {sync: "OutOfSync", server: here, resources: many, unchecked: riskTooMany},
	} {
		t.Run(name, func(t *testing.T) {
			app := &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": "argoproj.io/v1alpha1", "kind": "Application",
				"metadata": map[string]any{"name": "shop", "namespace": "argocd"},
				"spec":     map[string]any{"destination": map[string]any{"server": c.server}},
				"status":   map[string]any{"sync": map[string]any{"status": c.sync}, "resources": c.resources},
			}}
			dyn := dynamicfake.NewSimpleDynamicClient(kruntime.NewScheme(), app)
			replicas := int32(3)
			kube := kubefake.NewClientset(&appsv1.StatefulSet{
				ObjectMeta: metav1.ObjectMeta{Name: "db", Namespace: "default"},
				Spec:       appsv1.StatefulSetSpec{Replicas: &replicas, VolumeClaimTemplates: []corev1.PersistentVolumeClaim{{}}},
			})
			if c.failGet {
				kube.PrependReactor("get", "statefulsets", func(k8stesting.Action) (bool, kruntime.Object, error) {
					return true, nil, fmt.Errorf("forbidden")
				})
			}
			risk, err := ApplicationClaimRisk(context.Background(), dyn, kube, "argocd", "shop")
			if err != nil || risk.Unchecked != c.unchecked || len(risk.StatefulSets) != c.found {
				t.Fatalf("%+v, %v", risk, err)
			}
		})
	}
}

// A set scaled to zero still takes its claims with it when it is recreated (whenDeleted: Delete).
func TestArgoRiskCountsAnEmptySetThatDeletesClaimsWithIt(t *testing.T) {
	app := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "argoproj.io/v1alpha1", "kind": "Application",
		"metadata": map[string]any{"name": "shop", "namespace": "argocd"},
		"spec":     map[string]any{"destination": map[string]any{"server": "https://kubernetes.default.svc"}},
		"status": map[string]any{"sync": map[string]any{"status": "OutOfSync"}, "resources": []any{
			map[string]any{"group": "apps", "kind": "StatefulSet", "namespace": "default", "name": "db", "status": "OutOfSync"}}},
	}}
	zero := int32(0)
	kube := kubefake.NewClientset(&appsv1.StatefulSet{
		ObjectMeta: metav1.ObjectMeta{Name: "db", Namespace: "default"},
		Spec: appsv1.StatefulSetSpec{Replicas: &zero, VolumeClaimTemplates: []corev1.PersistentVolumeClaim{{}},
			PersistentVolumeClaimRetentionPolicy: &appsv1.StatefulSetPersistentVolumeClaimRetentionPolicy{WhenDeleted: appsv1.DeletePersistentVolumeClaimRetentionPolicyType}},
	})
	risk, err := ApplicationClaimRisk(context.Background(), dynamicfake.NewSimpleDynamicClient(kruntime.NewScheme(), app), kube, "argocd", "shop")
	if err != nil || len(risk.StatefulSets) != 1 {
		t.Fatalf("%+v, %v", risk, err)
	}
}
