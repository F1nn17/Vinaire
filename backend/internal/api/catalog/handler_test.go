package catalog

// The area alone, over a cluster that only answers HTTP and a chart repository of one chart: what each route answers,
// what it refuses before it asks, and what it puts on record. That the routes are behind a session, that the clients are
// the caller's and that a record names them is internal/api's test (audit_actions_test.go, changes_test.go).

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"helm.sh/helm/v3/pkg/chart"
	"helm.sh/helm/v3/pkg/chartutil"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/f1nn17/vinaire/backend/internal/helm"
)

// cluster is enough of an API server for Helm and for an instance's upgrade: ConfigMaps and Secrets are kept.
type cluster struct {
	mu      sync.Mutex
	objects map[string][]byte
	sts     []any
	patched []string
	refuse  bool
}

func (c *cluster) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	reply := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	switch {
	case strings.HasSuffix(r.URL.Path, "selfsubjectaccessreviews"):
		reply(map[string]any{"kind": "SelfSubjectAccessReview", "apiVersion": "authorization.k8s.io/v1", "status": map[string]any{"allowed": !c.refuse}})
		return
	case c.refuse:
		w.WriteHeader(http.StatusForbidden)
		reply(map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "Forbidden", "code": 403, "message": "the cluster says no"})
		return
	}
	switch r.URL.Path {
	case "/openapi/v2":
		w.Header().Set("Content-Type", "application/octet-stream")
		return
	case "/version":
		reply(map[string]any{"major": "1", "minor": "35", "gitVersion": "v1.35.0"})
		return
	case "/api":
		reply(map[string]any{"kind": "APIVersions", "versions": []string{"v1"}})
		return
	case "/apis":
		reply(map[string]any{"kind": "APIGroupList", "groups": []any{}})
		return
	case "/api/v1":
		verbs := []string{"get", "list", "create", "update", "patch", "delete"}
		reply(map[string]any{"kind": "APIResourceList", "groupVersion": "v1", "resources": []any{
			map[string]any{"name": "configmaps", "kind": "ConfigMap", "namespaced": true, "verbs": verbs},
			map[string]any{"name": "secrets", "kind": "Secret", "namespaced": true, "verbs": verbs}}})
		return
	}
	if strings.HasSuffix(r.URL.Path, "/statefulsets") {
		reply(map[string]any{"kind": "StatefulSetList", "apiVersion": "apps/v1", "items": c.sts})
		return
	}
	if strings.Contains(r.URL.Path, "/statefulsets/") && r.Method == http.MethodPatch {
		c.patched = append(c.patched, r.URL.Path)
		reply(map[string]any{"kind": "StatefulSet", "apiVersion": "apps/v1"})
		return
	}
	if len(parts) < 5 || parts[2] != "namespaces" || (parts[4] != "configmaps" && parts[4] != "secrets") {
		reply(map[string]any{"kind": "List", "apiVersion": "v1", "items": []any{}})
		return
	}
	body, _ := io.ReadAll(r.Body)
	switch {
	case r.Method == http.MethodPost:
		var o struct {
			Metadata struct{ Name string } `json:"metadata"`
		}
		_ = json.Unmarshal(body, &o)
		c.objects[r.URL.Path+"/"+o.Metadata.Name] = body
		_, _ = w.Write(body)
	case r.Method == http.MethodPut || r.Method == http.MethodPatch:
		if r.Method == http.MethodPut || c.objects[r.URL.Path] == nil {
			c.objects[r.URL.Path] = body
		}
		_, _ = w.Write(c.objects[r.URL.Path])
	case r.Method == http.MethodDelete:
		delete(c.objects, r.URL.Path)
		reply(map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Success"})
	case len(parts) == 6 && c.objects[r.URL.Path] != nil:
		_, _ = w.Write(c.objects[r.URL.Path])
	case len(parts) == 6:
		w.WriteHeader(http.StatusNotFound)
		reply(map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "NotFound", "code": 404})
	default:
		items := []json.RawMessage{}
		for path, o := range c.objects {
			if strings.HasPrefix(path, r.URL.Path+"/") {
				items = append(items, o)
			}
		}
		kind := "ConfigMapList"
		if parts[4] == "secrets" {
			kind = "SecretList"
		}
		reply(map[string]any{"kind": kind, "apiVersion": "v1", "items": items})
	}
}

type host struct {
	cfg *rest.Config

	mu      sync.Mutex
	audited []string
}

func (h *host) RESTConfig(http.ResponseWriter, *http.Request) (*rest.Config, bool) {
	return h.cfg, true
}
func (h *host) Clientset(http.ResponseWriter, *http.Request) (*kubernetes.Clientset, bool) {
	return kubernetes.NewForConfigOrDie(h.cfg), true
}
func (h *host) ValidName(name string) bool       { return name != "" && !strings.ContainsAny(name, " /") }
func (h *host) ReservedNamespace(ns string) bool { return ns == "kube-system" }
func (h *host) Owner(*http.Request) string       { return "owner" }
func (h *host) Audit(_ *http.Request, action, _, _ string, _ ...any) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.audited = append(h.audited, action)
}
func (h *host) recorded(action string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Contains(h.audited, action)
}

// repo is a chart repository with the chart "demo" in two versions.
func repo(t *testing.T) *helm.Catalog {
	t.Helper()
	charts := map[string][]byte{}
	index := "apiVersion: v1\nentries:\n  demo:\n"
	for _, v := range []string{"1.1.0", "1.0.0"} {
		p, err := chartutil.Save(&chart.Chart{
			Metadata: &chart.Metadata{APIVersion: "v2", Name: "demo", Version: v, Type: "application"},
			Templates: []*chart.File{{Name: "templates/cm.yaml",
				Data: []byte("apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: {{ .Release.Name }}\ndata:\n  v: " + v + "\n")}},
		}, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(data)
		charts["/demo-"+v+".tgz"] = data
		index += fmt.Sprintf("    - name: demo\n      version: %s\n      digest: %q\n      urls: [demo-%s.tgz]\n", v, hex.EncodeToString(sum[:]), v)
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/index.yaml" {
			_, _ = io.WriteString(w, index)
			return
		}
		_, _ = w.Write(charts[r.URL.Path])
	}))
	t.Cleanup(srv.Close)
	return helm.NewCatalogWithClient(helm.Config{Repos: []helm.Repo{{Name: "fake", URL: srv.URL}}}, srv.Client())
}

func area(t *testing.T) (*Handler, *host, *cluster) {
	t.Helper()
	c := &cluster{objects: map[string][]byte{}}
	srv := httptest.NewServer(c)
	t.Cleanup(srv.Close)
	cfg := &rest.Config{Host: srv.URL}
	cfg.ContentType = "application/json"
	h := &host{cfg: cfg}
	cat := repo(t)
	return New(h, Config{Catalog: cat, Releases: &helm.Releases{Catalog: cat}, Jobs: helm.NewJobs()}), h, c
}

func call(fn http.HandlerFunc, method, target, body string, params ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, target, strings.NewReader(body))
	rctx := chi.NewRouteContext()
	for i := 0; i+1 < len(params); i += 2 {
		rctx.URLParams.Add(params[i], params[i+1])
	}
	r = r.WithContext(context.WithValue(r.Context(), chi.RouteCtxKey, rctx))
	w := httptest.NewRecorder()
	fn(w, r)
	return w
}

func want(t *testing.T, w *httptest.ResponseRecorder, code int, what string) {
	t.Helper()
	if w.Code != code {
		t.Fatalf("%s: %d %s, want %d", what, w.Code, w.Body, code)
	}
}

const install = `{"repo":"fake","chart":"demo","version":"1.0.0","namespace":"app","release":"web"}`

func TestTheCatalogIsBrowsed(t *testing.T) {
	h, _, _ := area(t)
	want(t, call(h.CatalogRepos, "GET", "/", ""), 200, "repos")
	want(t, call(h.CatalogSearch, "GET", "/?search=demo", ""), 200, "search")
	want(t, call(h.CatalogSearch, "GET", "/?search="+strings.Repeat("a", 101), ""), 400, "oversize search")
	want(t, call(h.CatalogChart, "GET", "/", "", "repo", "fake", "chart", "demo"), 200, "chart")
	want(t, call(h.CatalogChart, "GET", "/", "", "repo", "fake", "chart", "nothing"), 404, "no such chart")
	want(t, call(h.CatalogIcon, "GET", "/", "", "repo", "fake", "chart", "demo"), 404, "a chart without an icon")
	want(t, call(h.ImageTags, "GET", "/?image=example.invalid/x", ""), 200, "a registry that isn't read")
}

func TestAReleaseIsInstalledReadChangedAndRemoved(t *testing.T) {
	h, host, _ := area(t)
	release := []string{"namespace", "app", "name", "web"}
	want(t, call(h.CatalogInstallPreflight, "POST", "/", install), 200, "preflight")
	want(t, call(h.CatalogInstallManifest, "POST", "/", install), 200, "manifest")
	want(t, call(h.CatalogInstall, "POST", "/", install), 201, "install")
	want(t, call(h.CatalogReleases, "GET", "/?namespace=app", ""), 200, "releases")
	want(t, call(h.CatalogReleaseHistory, "GET", "/", "", release...), 200, "history")
	want(t, call(h.CatalogReleaseValues, "GET", "/", "", release...), 200, "values")
	want(t, call(h.CatalogUpgrade, "POST", "/", `{"repo":"fake","chart":"demo","version":"1.1.0"}`, release...), 200, "upgrade")
	want(t, call(h.CatalogRollback, "POST", "/", `{"revision":1}`, release...), 200, "rollback")
	want(t, call(h.CatalogUninstall, "DELETE", "/", `{"confirmName":"other"}`, release...), 400, "uninstall without the name")
	want(t, call(h.CatalogUninstall, "DELETE", "/", `{"confirmName":"web"}`, release...), 200, "uninstall")
	for _, a := range []string{"helm-install", "helm-reveal-values", "helm-upgrade", "helm-rollback", "helm-uninstall"} {
		if !host.recorded(a) {
			t.Errorf("no %q record in %v", a, host.audited)
		}
	}
}

func TestAnInvalidWriteIsRefused(t *testing.T) {
	h, host, _ := area(t)
	release := []string{"namespace", "app", "name", "web"}
	for name, fn := range map[string]http.HandlerFunc{
		"install": h.CatalogInstall, "preflight": h.CatalogInstallPreflight, "manifest": h.CatalogInstallManifest,
		"job": h.CatalogStartInstallJob, "upgrade": h.CatalogUpgrade, "rollback": h.CatalogRollback,
	} {
		want(t, call(fn, "POST", "/", `{"unknown":1}`, release...), 400, name)
	}
	if len(host.audited) != 0 {
		t.Errorf("a refused request is on record: %v", host.audited)
	}
}

func TestAnInstallInTheBackgroundIsFollowedByItsOwnerOnly(t *testing.T) {
	h, host, _ := area(t)
	w := call(h.CatalogStartInstallJob, "POST", "/", install)
	want(t, w, 202, "start")
	var started struct{ ID string }
	if err := json.Unmarshal(w.Body.Bytes(), &started); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(10 * time.Second); !host.recorded("helm-install"); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("no record: %v", host.audited)
		}
	}
	want(t, call(h.CatalogInstallJob, "GET", "/", "", "id", started.ID), 200, "job")
	want(t, call(h.CatalogInstallJob, "GET", "/", "", "id", "nothing"), 404, "no such job")
	want(t, call(h.CatalogCancelInstallJob, "DELETE", "/", "", "id", "nothing"), 404, "cancel of no job")
	want(t, call(h.CatalogCancelInstallJob, "DELETE", "/", "", "id", started.ID), 409, "cancel of a finished job")
}

func TestWhatIsNotConfiguredSaysSo(t *testing.T) {
	h := New(&host{}, Config{})
	for name, fn := range map[string]http.HandlerFunc{
		"repos": h.CatalogRepos, "search": h.CatalogSearch, "chart": h.CatalogChart, "icon": h.CatalogIcon,
		"releases": h.CatalogReleases, "history": h.CatalogReleaseHistory, "values": h.CatalogReleaseValues,
		"install": h.CatalogInstall, "preflight": h.CatalogInstallPreflight, "manifest": h.CatalogInstallManifest,
		"upgrade": h.CatalogUpgrade, "rollback": h.CatalogRollback, "uninstall": h.CatalogUninstall,
		"job": h.CatalogInstallJob, "cancel": h.CatalogCancelInstallJob, "start": h.CatalogStartInstallJob,
	} {
		want(t, call(fn, "GET", "/", ""), 503, name)
	}
	cat := helm.NewCatalog(helm.DefaultConfig())
	want(t, call(New(&host{}, Config{Catalog: cat, Releases: &helm.Releases{Catalog: cat}}).CatalogStartInstallJob, "POST", "/", install), 503, "no background installs")
}

func TestHelmErrorStatuses(t *testing.T) {
	forbidden := apierrors.NewForbidden(schema.GroupResource{Resource: "secrets"}, "sh.helm.release.v1.x.v1", fmt.Errorf("no"))
	cases := []struct {
		err  error
		want int
	}{
		{fmt.Errorf("%w: bad name", helm.ErrInvalid), http.StatusBadRequest},
		{fmt.Errorf("chart x: %w", helm.ErrNotFound), http.StatusNotFound},
		{fmt.Errorf("%w: exists", helm.ErrConflict), http.StatusConflict},
		{fmt.Errorf("%w: nope", helm.ErrForbidden), http.StatusForbidden},
		{fmt.Errorf("installing: %w", forbidden), http.StatusForbidden},
		{fmt.Errorf("slow: %w", context.DeadlineExceeded), http.StatusGatewayTimeout},
		{fmt.Errorf("repository unreachable"), http.StatusBadGateway},
	}
	for _, c := range cases {
		w := httptest.NewRecorder()
		respondHelmError(w, c.err)
		if w.Code != c.want {
			t.Errorf("%v → %d, want %d", c.err, w.Code, c.want)
		}
	}
}

func TestAnInstanceIsListedAndUpgraded(t *testing.T) {
	h, host, c := area(t)
	c.sts = []any{map[string]any{"apiVersion": "apps/v1", "kind": "StatefulSet",
		"metadata": map[string]any{"name": "db", "namespace": "app", "labels": map[string]any{"app.kubernetes.io/instance": "db", "app.kubernetes.io/managed-by": "vinaire"}},
		"spec":     map[string]any{"template": map[string]any{"spec": map[string]any{"containers": []any{map[string]any{"name": "app", "image": "postgres:16.1"}}}}}}}
	want(t, call(h.Instances, "GET", "/", ""), 200, "instances")
	want(t, call(h.InstallEnvironment, "GET", "/", ""), 200, "environment")
	db := []string{"namespace", "app", "name", "db"}
	want(t, call(h.UpgradeInstance, "POST", "/", `{"tag":"16.2","confirmName":"db"}`, "namespace", "a b", "name", "db"), 400, "bad name")
	want(t, call(h.UpgradeInstance, "POST", "/", `{"tag":"16.2","confirmName":"db"}`, "namespace", "kube-system", "name", "db"), 400, "system namespace")
	want(t, call(h.UpgradeInstance, "POST", "/", `{"tag":"16.2"}`, db...), 400, "no confirmation")
	want(t, call(h.UpgradeInstance, "POST", "/", `{"tag":"17.0","confirmName":"db"}`, db...), 400, "a major version without saying so")
	want(t, call(h.UpgradeInstance, "POST", "/", `{"revert":true,"confirmName":"db"}`, db...), 400, "nothing to revert")
	want(t, call(h.UpgradeInstance, "POST", "/", `{"tag":"16.2","confirmName":"db"}`, db...), 200, "upgrade")
	if len(c.patched) != 1 || !host.recorded("instance-upgrade") {
		t.Errorf("patched %v, record %v", c.patched, host.audited)
	}
	c.sts = nil
	want(t, call(h.UpgradeInstance, "POST", "/", `{"tag":"16.2","confirmName":"db"}`, db...), 404, "no such instance")
	c.refuse = true
	want(t, call(h.Instances, "GET", "/", ""), 403, "nothing readable")
	want(t, call(h.UpgradeInstance, "POST", "/", `{"tag":"16.2","confirmName":"db"}`, db...), 403, "upgrade refused")
}
