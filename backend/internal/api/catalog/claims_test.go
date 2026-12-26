package catalog

// Roadmap Phase 172: a Helm upgrade or rollback that deletes volume claims is refused, with nothing written, until
// confirmed.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"helm.sh/helm/v3/pkg/chart"
	"helm.sh/helm/v3/pkg/chartutil"
	appsv1 "k8s.io/api/apps/v1"
	"k8s.io/apimachinery/pkg/util/strategicpatch"
	"k8s.io/client-go/rest"

	"github.com/f1nn17/vinaire/backend/internal/helm"
)

// statefulCluster adds the apps group and one StatefulSet to the fake cluster.
type statefulCluster struct {
	cluster
	smu     sync.Mutex
	sts     []byte // the live StatefulSet, nil before it is created
	writes  int    // StatefulSet creates and patches
	failGet bool
}

func (c *statefulCluster) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	reply := func(v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	switch {
	case r.URL.Path == "/apis":
		reply(map[string]any{"kind": "APIGroupList", "apiVersion": "v1", "groups": []any{map[string]any{"name": "apps",
			"versions":         []any{map[string]any{"groupVersion": "apps/v1", "version": "v1"}},
			"preferredVersion": map[string]any{"groupVersion": "apps/v1", "version": "v1"}}}})
	case r.URL.Path == "/apis/apps/v1":
		reply(map[string]any{"kind": "APIResourceList", "groupVersion": "apps/v1", "resources": []any{
			map[string]any{"name": "statefulsets", "namespaced": true, "kind": "StatefulSet", "verbs": []string{"get", "list", "create", "patch"}}}})
	case strings.HasPrefix(r.URL.Path, "/apis/apps/v1/namespaces/app/statefulsets"):
		c.smu.Lock()
		defer c.smu.Unlock()
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost:
			c.sts, c.writes = body, c.writes+1
		case r.Method == http.MethodDelete:
			c.sts, c.writes = nil, c.writes+1
			reply(map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Success"})
			return
		case c.failGet:
			w.WriteHeader(http.StatusInternalServerError)
			reply(map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "code": 500, "message": "boom"})
			return
		case c.sts == nil:
			w.WriteHeader(http.StatusNotFound)
			reply(map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "NotFound", "code": 404})
			return
		case r.Method == http.MethodPatch:
			merged, err := strategicpatch.StrategicMergePatch(c.sts, body, &appsv1.StatefulSet{})
			if err != nil {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			c.sts, c.writes = merged, c.writes+1
		}
		_, _ = w.Write(c.sts)
	default:
		c.cluster.ServeHTTP(w, r)
	}
}

func statefulArea(t *testing.T) (*Handler, *host, *statefulCluster) {
	t.Helper()
	c := &statefulCluster{cluster: cluster{objects: map[string][]byte{}}}
	srv := httptest.NewServer(c)
	t.Cleanup(srv.Close)
	cfg := &rest.Config{Host: srv.URL}
	cfg.ContentType = "application/json"
	p, err := chartutil.Save(&chart.Chart{
		Metadata: &chart.Metadata{APIVersion: "v2", Name: "demo", Version: "1.0.0", Type: "application"},
		Raw:      []*chart.File{{Name: "values.yaml", Data: []byte("replicas: 1\nwhenScaled: Delete\nwhenDeleted: Retain\nenabled: true\n")}},
		Templates: []*chart.File{{Name: "templates/sts.yaml", Data: []byte(`{{ if .Values.enabled }}
apiVersion: apps/v1
kind: StatefulSet
metadata:
  name: {{ .Release.Name }}
spec:
  replicas: {{ .Values.replicas }}
  persistentVolumeClaimRetentionPolicy:
    whenScaled: {{ .Values.whenScaled }}
    whenDeleted: {{ .Values.whenDeleted }}
  selector: {matchLabels: {app: x}}
  template: {metadata: {labels: {app: x}}, spec: {containers: [{name: a, image: b}]}}
  volumeClaimTemplates: [{metadata: {name: data}}]
{{ end }}
`)}},
	}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	index := fmt.Sprintf("apiVersion: v1\nentries:\n  demo:\n    - name: demo\n      version: 1.0.0\n      digest: %q\n      urls: [demo.tgz]\n", hex.EncodeToString(sum[:]))
	repoSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/index.yaml" {
			_, _ = io.WriteString(w, index)
			return
		}
		_, _ = w.Write(data)
	}))
	t.Cleanup(repoSrv.Close)
	cat := helm.NewCatalogWithClient(helm.Config{Repos: []helm.Repo{{Name: "fake", URL: repoSrv.URL}}}, repoSrv.Client())
	h := &host{cfg: cfg}
	return New(h, Config{Catalog: cat, Releases: &helm.Releases{Catalog: cat}}), h, c
}

func TestAnUpgradeOrRollbackThatDeletesVolumeClaimsNeedsAYes(t *testing.T) {
	h, host, c := statefulArea(t)
	release := []string{"namespace", "app", "name", "web"}
	upgrade := func(values, extra string) *httptest.ResponseRecorder {
		body := fmt.Sprintf(`{"repo":"fake","chart":"demo","values":%q%s}`, values, extra)
		return call(h.CatalogUpgrade, "POST", "/", body, release...)
	}
	const yes = `,"confirmClaimDeletion":true`
	refused := func(w *httptest.ResponseRecorder, what string, writes, replicas int) {
		t.Helper()
		want(t, w, 409, what)
		var a struct {
			ClaimDeletion struct {
				StatefulSets []struct {
					Name     string
					Replicas int
				}
			}
		}
		_ = json.Unmarshal(w.Body.Bytes(), &a)
		if len(a.ClaimDeletion.StatefulSets) != 1 || a.ClaimDeletion.StatefulSets[0].Name != "web" || a.ClaimDeletion.StatefulSets[0].Replicas != replicas {
			t.Fatalf("%s: %s", what, w.Body)
		}
		if c.writes != writes {
			t.Fatalf("%s: written although refused (%d writes)", what, c.writes)
		}
	}

	want(t, call(h.CatalogInstall, "POST", "/", `{"repo":"fake","chart":"demo","namespace":"app","release":"web"}`), 201, "install")
	want(t, upgrade("replicas: 3", ""), 200, "more replicas needs no yes")
	writes, revisions := c.writes, len(c.objects)

	refused(upgrade("replicas: 1", ""), "fewer", writes, 1)
	refused(upgrade("replicas: 1", `,"confirmClaimDeletion":false`), "fewer, not confirmed", writes, 1)
	refused(call(h.CatalogRollback, "POST", "/", `{"revision":1}`, release...), "rollback to fewer", writes, 1)
	if len(c.objects) != revisions {
		t.Fatal("a refused change left a release revision behind")
	}
	if !host.recorded("helm-upgrade-refused") || !host.recorded("helm-rollback-refused") {
		t.Errorf("record: %v", host.audited)
	}

	c.failGet = true
	if w := upgrade("replicas: 1", ""); w.Code < 400 || c.writes != writes {
		t.Fatalf("applied although it could not be checked: %d %s", w.Code, w.Body)
	}
	c.failGet = false

	want(t, call(h.CatalogRollback, "POST", "/", `{"revision":1,"confirmClaimDeletion":true}`, release...), 200, "confirmed rollback")
	if c.writes == writes {
		t.Fatal("a confirmed rollback wrote nothing")
	}
	want(t, upgrade("replicas: 3\nwhenScaled: Retain", ""), 200, "up again")
	want(t, upgrade("replicas: 2\nwhenScaled: Retain", ""), 200, "kept claims need no yes")
	refused(upgrade("replicas: 1", ""), "the same upgrade switches to Delete", c.writes, 1)
	want(t, upgrade("replicas: 1", yes), 200, "confirmed upgrade")
}

func TestRemovingAStatefulSetWithItsClaimsNeedsAYes(t *testing.T) {
	h, host, c := statefulArea(t)
	release := []string{"namespace", "app", "name", "web"}
	upgrade := func(values, extra string) *httptest.ResponseRecorder {
		return call(h.CatalogUpgrade, "POST", "/", fmt.Sprintf(`{"repo":"fake","chart":"demo","values":%q%s}`, values, extra), release...)
	}
	uninstall := func(extra string) *httptest.ResponseRecorder {
		return call(h.CatalogUninstall, "DELETE", "/", `{"confirmName":"web"`+extra+`}`, release...)
	}
	refused := func(w *httptest.ResponseRecorder, what string) {
		t.Helper()
		want(t, w, 409, what)
		if !strings.Contains(w.Body.String(), `"name":"web"`) || !strings.Contains(w.Body.String(), `"removed":true`) || c.sts == nil {
			t.Fatalf("%s: %s", what, w.Body)
		}
	}
	const gone = "whenDeleted: Delete\nenabled: false"

	want(t, call(h.CatalogInstall, "POST", "/", `{"repo":"fake","chart":"demo","namespace":"app","release":"web","values":"whenDeleted: Delete"}`), 201, "install")
	writes, revisions := c.writes, len(c.objects)
	refused(upgrade(gone, ""), "an upgrade that drops it")
	refused(uninstall(""), "uninstall")
	refused(uninstall(`,"confirmClaimDeletion":false`), "uninstall, not confirmed")
	if c.writes != writes || len(c.objects) != revisions {
		t.Fatal("a refused change wrote something")
	}
	if !host.recorded("helm-uninstall-refused") {
		t.Errorf("record: %v", host.audited)
	}

	c.failGet = true
	if w := uninstall(""); w.Code < 400 || c.writes != writes {
		t.Fatalf("removed although it could not be checked: %d %s", w.Code, w.Body)
	}
	c.failGet = false

	want(t, upgrade(gone, `,"confirmClaimDeletion":true`), 200, "confirmed upgrade")
	if c.sts != nil {
		t.Fatal("the confirmed upgrade left it in place")
	}
	refused2 := call(h.CatalogRollback, "POST", "/", `{"revision":1}`, release...)
	want(t, refused2, 200, "bringing it back removes nothing")
	want(t, uninstall(`,"confirmClaimDeletion":true`), 200, "confirmed uninstall")
	if c.sts != nil {
		t.Fatal("still there")
	}
}
