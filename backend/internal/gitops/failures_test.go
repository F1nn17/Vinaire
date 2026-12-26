package gitops

// The failure paths of the parts that talk to a cluster (Roadmap Phase 143): the applier's verdicts, Argo CD's "Sync now"
// and what a source's token is allowed to be.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/rest"
	k8stesting "k8s.io/client-go/testing"

	"github.com/f1nn17/vinaire/backend/internal/clusters"
)

// apiServer serves discovery for ConfigMaps and Namespaces and lets a test answer the rest.
type apiServer struct {
	mu      sync.Mutex
	answer  func(r *http.Request) (int, any)
	patches []string // "path?query" of every PATCH
	cfg     *rest.Config
}

func newAPIServer(t *testing.T) *apiServer {
	t.Helper()
	s := &apiServer{}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		var out any
		code := http.StatusOK
		switch r.URL.Path {
		case "/api":
			out = map[string]any{"kind": "APIVersions", "versions": []string{"v1"}}
		case "/apis":
			out = map[string]any{"kind": "APIGroupList", "groups": []any{}}
		case "/api/v1":
			out = map[string]any{"kind": "APIResourceList", "groupVersion": "v1", "resources": []any{
				map[string]any{"name": "configmaps", "namespaced": true, "kind": "ConfigMap", "verbs": []string{"get", "patch"}},
				map[string]any{"name": "namespaces", "namespaced": false, "kind": "Namespace", "verbs": []string{"get", "patch"}},
			}}
		default:
			if r.Method == http.MethodPatch {
				s.patches = append(s.patches, r.URL.Path+"?"+r.URL.RawQuery)
			}
			code, out = s.answer(r)
		}
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(srv.Close)
	s.cfg = &rest.Config{Host: srv.URL, BearerToken: "t", TLSClientConfig: rest.TLSClientConfig{Insecure: true}}
	s.cfg.ContentType = "application/json"
	return s
}

func status(code int, reason, message string) (int, any) {
	return code, map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": reason, "code": code, "message": message}
}

func configMap(value string) map[string]any {
	return map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]any{"name": "c", "namespace": "default", "resourceVersion": "7"},
		"data": map[string]any{"k": value}}
}

func manifest(value string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "ConfigMap",
		"metadata": map[string]any{"name": "c", "uid": "old", "resourceVersion": "1"}, "data": map[string]any{"k": value},
		"status": map[string]any{"x": "y"}}}
}

func TestTheApplierSaysWhatItCouldNotDo(t *testing.T) {
	for name, c := range map[string]struct {
		get, patch func() (int, any)
		state      string
		message    string
	}{
		"missing": {get: func() (int, any) { return status(404, "NotFound", "no such thing") }, state: StateMissing},
		"may not read it": {get: func() (int, any) { return status(403, "Forbidden", "you may not get configmaps") },
			state: StateError, message: "you may not get configmaps"},
		"a field owned by another tool": {
			get:   func() (int, any) { return 200, configMap("live") },
			patch: func() (int, any) { return status(409, "Conflict", "conflict with kubectl") },
			state: StateOutOfSync, message: "take over"},
		"may not patch it": {
			get:   func() (int, any) { return 200, configMap("live") },
			patch: func() (int, any) { return status(403, "Forbidden", "you may not patch configmaps") },
			state: StateError, message: "you may not patch configmaps"},
		"different": {get: func() (int, any) { return 200, configMap("live") },
			patch: func() (int, any) { return 200, configMap("new") }, state: StateOutOfSync},
		"the same": {get: func() (int, any) { return 200, configMap("live") },
			patch: func() (int, any) { return 200, configMap("live") }, state: StateSynced},
	} {
		s := newAPIServer(t)
		s.answer = func(r *http.Request) (int, any) {
			if r.Method == http.MethodPatch {
				return c.patch()
			}
			return c.get()
		}
		a, err := NewApplier(s.cfg, Source{ID: "src-1"})
		if err != nil {
			t.Fatal(err)
		}
		got := a.Check(context.Background(), manifest("new"))
		if got.State != c.state || !strings.Contains(got.Message, c.message) {
			t.Errorf("%s: %q %q", name, got.State, got.Message)
		}
		// a check never writes: every PATCH it sends is a dry run
		for _, p := range s.patches {
			if !strings.Contains(p, "dryRun=All") || !strings.Contains(p, "force=false") {
				t.Errorf("%s: a check sent %s", name, p)
			}
		}
	}
}

func TestApplyReportsAConflictAndDoesNotForceUnlessAsked(t *testing.T) {
	s := newAPIServer(t)
	s.answer = func(*http.Request) (int, any) { return status(409, "Conflict", "conflict with helm") }
	a, err := NewApplier(s.cfg, Source{ID: "src-1", Namespace: "apps"})
	if err != nil {
		t.Fatal(err)
	}
	err = a.Apply(context.Background(), manifest("new"), false)
	if err == nil || !strings.Contains(err.Error(), "conflict with helm") || !strings.Contains(err.Error(), "take over") {
		t.Errorf("%v", err)
	}
	if len(s.patches) != 1 || !strings.Contains(s.patches[0], "/namespaces/apps/configmaps/c") || strings.Contains(s.patches[0], "dryRun") ||
		!strings.Contains(s.patches[0], "force=false") || !strings.Contains(s.patches[0], "fieldManager="+fieldManager) {
		t.Errorf("sent %v", s.patches)
	}
	forced, _ := NewApplier(s.cfg, Source{ID: "src-1", Force: true})
	if err := forced.Apply(context.Background(), manifest("new"), false); err == nil || strings.Contains(err.Error(), "take over") {
		t.Errorf("with take over on: %v", err)
	}
}

func TestAKindTheClusterDoesNotServeIsAnErrorNotAWrite(t *testing.T) {
	s := newAPIServer(t)
	s.answer = func(*http.Request) (int, any) { return 200, configMap("x") }
	a, err := NewApplier(s.cfg, Source{ID: "src-1"})
	if err != nil {
		t.Fatal(err)
	}
	unknown := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "example.com/v1", "kind": "Widget", "metadata": map[string]any{"name": "w"}}}
	if st := a.Check(context.Background(), unknown); st.State != StateError || !strings.Contains(st.Message, "doesn't serve") {
		t.Errorf("check: %+v", st)
	}
	if err := a.Apply(context.Background(), unknown, false); err == nil {
		t.Error("applied a kind that does not exist")
	}
	if len(s.patches) != 0 {
		t.Errorf("wrote: %v", s.patches)
	}
	a.Refresh()
}

func TestAClusterScopedObjectLosesItsNamespace(t *testing.T) {
	s := newAPIServer(t)
	s.answer = func(*http.Request) (int, any) {
		return 200, map[string]any{"apiVersion": "v1", "kind": "Namespace", "metadata": map[string]any{"name": "n"}}
	}
	a, _ := NewApplier(s.cfg, Source{ID: "src-1", Namespace: "apps"})
	ns := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "Namespace", "metadata": map[string]any{"name": "n", "namespace": "apps"}}}
	if err := a.Apply(context.Background(), ns, false); err != nil {
		t.Fatal(err)
	}
	if len(s.patches) != 1 || !strings.HasPrefix(s.patches[0], "/api/v1/namespaces/n?") {
		t.Errorf("sent %v", s.patches)
	}
}

func TestSyncNowRefusesAnApplicationThatIsBusyOrGone(t *testing.T) {
	app := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "argoproj.io/v1alpha1", "kind": "Application",
		"metadata": map[string]any{"name": "busy", "namespace": "argocd"}, "operation": map[string]any{"sync": map[string]any{}}}}
	idle := app.DeepCopy()
	idle.SetName("idle")
	delete(idle.Object, "operation")
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(k8sruntime.NewScheme(),
		map[schema.GroupVersionResource]string{applicationGVR: "ApplicationList"}, app, idle)
	ctx := context.Background()
	patched := func() int {
		n := 0
		for _, a := range dyn.Actions() {
			if a.GetVerb() == "patch" {
				n++
			}
		}
		return n
	}
	if err := SyncApplication(ctx, dyn, "argocd", "busy"); !errors.Is(err, ErrConflict) {
		t.Errorf("a pending sync: %v", err)
	}
	if err := SyncApplication(ctx, dyn, "argocd", "nobody"); !apierrors.IsNotFound(err) {
		t.Errorf("a missing application: %v", err)
	}
	if patched() != 0 {
		t.Fatal("something was patched")
	}
	if err := SyncApplication(ctx, dyn, "argocd", "idle"); err != nil || patched() != 1 {
		t.Errorf("an idle one: %v, %d patches", err, patched())
	}
	// gone between the read and the write
	dyn.PrependReactor("patch", "applications", func(k8stesting.Action) (bool, k8sruntime.Object, error) {
		return true, nil, apierrors.NewNotFound(applicationGVR.GroupResource(), "idle")
	})
	dyn.PrependReactor("get", "applications", func(k8stesting.Action) (bool, k8sruntime.Object, error) {
		u := idle.DeepCopy()
		delete(u.Object, "operation")
		return true, u, nil
	})
	if err := SyncApplication(ctx, dyn, "argocd", "idle"); !errors.Is(err, ErrNotFound) {
		t.Errorf("deleted meanwhile: %v", err)
	}
}

func TestASourcesTokenIsNamedAndRefusedByTheCluster(t *testing.T) {
	for name, c := range map[string]struct {
		review, access func() (int, any)
		identity       string
		admin, fails   bool
	}{
		"not accepted":     {review: func() (int, any) { return status(401, "Unauthorized", "no") }, fails: true},
		"the review fails": {review: func() (int, any) { return status(500, "InternalError", "boom") }, fails: true},
		"rejected at the access check": {
			review: func() (int, any) { return status(404, "NotFound", "old cluster") },
			access: func() (int, any) { return status(401, "Unauthorized", "no") }, fails: true},
		"access can't be told": {
			review:   func() (int, any) { return status(404, "NotFound", "old cluster") },
			access:   func() (int, any) { return status(500, "InternalError", "boom") },
			identity: "unknown"},
		"a cluster-admin": {
			review: func() (int, any) {
				return 201, map[string]any{"kind": "SelfSubjectReview", "apiVersion": "authentication.k8s.io/v1",
					"status": map[string]any{"userInfo": map[string]any{"username": "system:serviceaccount:a:b"}}}
			},
			access: func() (int, any) {
				return 201, map[string]any{"kind": "SelfSubjectAccessReview", "apiVersion": "authorization.k8s.io/v1", "status": map[string]any{"allowed": true}}
			},
			identity: "system:serviceaccount:a:b", admin: true},
	} {
		s := newAPIServer(t)
		s.answer = func(r *http.Request) (int, any) {
			if strings.HasSuffix(r.URL.Path, "selfsubjectreviews") {
				return c.review()
			}
			return c.access()
		}
		entry, err := clusters.EntryFromRESTConfig("c", s.cfg, "")
		if err != nil {
			t.Fatal(err)
		}
		identity, admin, err := whoAmI(context.Background(), entry, "tok")
		if (err != nil) != c.fails || identity != c.identity || admin != c.admin {
			t.Errorf("%s: %q %v %v", name, identity, admin, err)
		}
	}
}
