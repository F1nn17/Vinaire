package backups

// The area alone, over a cluster that only answers HTTP: what it reads, what it refuses before it asks, and what it puts
// on record. That the routes are behind a session, that the clients are the caller's and that a record names them is
// internal/api's test (changes_test.go).

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"
	apiextensionsclientset "k8s.io/apiextensions-apiserver/pkg/client/clientset/clientset"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/f1nn17/vinaire/backend/internal/backup"
)

type cluster struct {
	mu      sync.Mutex
	objects map[string]any // path -> what a GET answers
	refuse  bool
	writes  []string // "METHOD path"
}

func (c *cluster) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if c.refuse {
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"Forbidden","code":403,"message":"the cluster says no"}`)
		return
	}
	if r.Method != http.MethodGet {
		c.writes = append(c.writes, r.Method+" "+r.URL.Path)
		if body, _ := io.ReadAll(r.Body); r.Method == http.MethodPost && json.Valid(body) {
			_, _ = w.Write(body)
			return
		}
	}
	if v, ok := c.objects[r.URL.Path]; ok {
		_ = json.NewEncoder(w).Encode(v)
		return
	}
	_, _ = io.WriteString(w, `{"kind":"List","apiVersion":"v1","items":[]}`)
}

type record struct{ action, namespace, name string }

type host struct {
	t       *testing.T
	cfg     *rest.Config
	records []record
}

func (h *host) Clientset(http.ResponseWriter, *http.Request) (*kubernetes.Clientset, bool) {
	cs, err := kubernetes.NewForConfig(h.cfg)
	if err != nil {
		h.t.Fatal(err)
	}
	return cs, true
}

func (h *host) Dynamic(http.ResponseWriter, *http.Request) (dynamic.Interface, *apiextensionsclientset.Clientset, bool) {
	dyn, err := dynamic.NewForConfig(h.cfg)
	if err != nil {
		h.t.Fatal(err)
	}
	apiext, err := apiextensionsclientset.NewForConfig(h.cfg)
	if err != nil {
		h.t.Fatal(err)
	}
	return dyn, apiext, true
}

func (h *host) ValidName(name string) bool        { return name != "" && !strings.ContainsAny(name, "/_ ") }
func (h *host) ReservedNamespace(ns string) bool  { return ns == "kube-system" }
func (h *host) JSON(w http.ResponseWriter, v any) { _ = json.NewEncoder(w).Encode(v) }
func (h *host) Error(w http.ResponseWriter, status int, message string) {
	w.WriteHeader(status)
	_, _ = io.WriteString(w, message)
}
func (h *host) K8sError(w http.ResponseWriter, err error) {
	h.Error(w, http.StatusBadGateway, err.Error())
}
func (h *host) Audit(_ *http.Request, action, namespace, name string, _ ...any) {
	h.records = append(h.records, record{action, namespace, name})
}

func meta(name string, labels map[string]string) map[string]any {
	return map[string]any{"name": name, "namespace": "app", "labels": labels, "creationTimestamp": "2026-01-01T00:00:00Z"}
}

func ours(k, v string) map[string]string {
	return map[string]string{backup.LabelManagedBy: "vinaire", k: v}
}

func objects() map[string]any {
	sts := map[string]any{"metadata": meta("db", map[string]string{backup.LabelManagedBy: "vinaire", "app.kubernetes.io/name": "postgres"}),
		"spec": map[string]any{"template": map[string]any{"spec": map[string]any{"containers": []any{map[string]any{
			"name": "app", "image": "postgres:16.1", "env": []any{map[string]any{"name": "POSTGRES_PASSWORD", "value": "x"}}}}}}}}
	snapshot := map[string]any{"apiVersion": "snapshot.storage.k8s.io/v1", "kind": "VolumeSnapshot", "metadata": meta("snap", ours(backup.LabelBackupOf, "db")),
		"spec": map[string]any{"source": map[string]any{"persistentVolumeClaimName": "data-db-0"}}, "status": map[string]any{"readyToUse": true, "restoreSize": "2Gi"}}
	return map[string]any{
		"/apis/apps/v1/namespaces/app/statefulsets": map[string]any{"apiVersion": "apps/v1", "kind": "StatefulSetList", "items": []any{sts}},
		"/apis/batch/v1/namespaces/app/jobs": map[string]any{"apiVersion": "batch/v1", "kind": "JobList", "items": []any{
			map[string]any{"metadata": meta("db-1", ours(backup.LabelBackupOf, "db")), "status": map[string]any{"succeeded": 1}},
			map[string]any{"metadata": meta("db-2", ours(backup.LabelBackupOf, "db")), "status": map[string]any{"failed": 1}},
		}},
		"/apis/batch/v1/namespaces/app/cronjobs": map[string]any{"apiVersion": "batch/v1", "kind": "CronJobList", "items": []any{
			map[string]any{"metadata": meta("db-nightly", ours(backup.LabelBackupOf, "db")), "spec": map[string]any{"schedule": "0 1 * * *", "suspend": true}},
		}},
		"/apis/snapshot.storage.k8s.io/v1/namespaces/app/volumesnapshots": map[string]any{"apiVersion": "snapshot.storage.k8s.io/v1",
			"kind": "VolumeSnapshotList", "items": []any{snapshot}},
		"/apis/snapshot.storage.k8s.io/v1/namespaces/app/volumesnapshots/snap": snapshot,
		"/api/v1/namespaces/app/persistentvolumeclaims": map[string]any{"apiVersion": "v1", "kind": "PersistentVolumeClaimList", "items": []any{
			map[string]any{"metadata": meta("data-db-0", nil)}, map[string]any{"metadata": meta("db-backups", ours(backup.LabelBackupOf, "db"))},
		}},
		"/api/v1/namespaces/app/persistentvolumeclaims/" + backup.PVCName("old"): map[string]any{"apiVersion": "v1",
			"kind": "PersistentVolumeClaim", "metadata": meta(backup.PVCName("old"), ours(backup.LabelBackupOf, "old"))},
		"/apis/batch/v1/namespaces/app/jobs/someones": map[string]any{"apiVersion": "batch/v1", "kind": "Job", "metadata": meta("someones", nil)},
	}
}

func setup(t *testing.T) (*Handler, *host, *cluster) {
	t.Helper()
	c := &cluster{objects: objects()}
	srv := httptest.NewServer(c)
	t.Cleanup(srv.Close)
	h := &host{t: t, cfg: &rest.Config{Host: srv.URL, ContentConfig: rest.ContentConfig{ContentType: "application/json"}}}
	cfg := &backup.Config{Targets: []backup.S3Target{{Name: "offsite", Endpoint: "https://s3.example.com", Bucket: "dumps"}}}
	return New(h, cfg), h, c
}

func call(handler http.HandlerFunc, params map[string]string, body string) *httptest.ResponseRecorder {
	rctx := chi.NewRouteContext()
	for k, v := range params {
		rctx.URLParams.Add(k, v)
	}
	r := httptest.NewRequest("POST", "/x", strings.NewReader(body))
	r = r.WithContext(context.WithValue(r.Context(), chi.RouteCtxKey, rctx))
	w := httptest.NewRecorder()
	handler(w, r)
	return w
}

var db = map[string]string{"namespace": "app", "name": "db"}

func TestTheListHoldsEveryKindWithItsState(t *testing.T) {
	h, _, _ := setup(t)
	w := call(h.List, db, "")
	if w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	for _, want := range []string{`"name":"db-1"`, `"state":"succeeded"`, `"state":"failed"`, `"schedule":"0 1 * * *"`, `"suspended":true`,
		`"kind":"snapshot"`, `"state":"ready"`, `"claim":"data-db-0"`} {
		if !strings.Contains(w.Body.String(), want) {
			t.Errorf("no %s in %s", want, w.Body)
		}
	}
}

func TestTheConfigurationNamesTheTargets(t *testing.T) {
	h, _, _ := setup(t)
	if w := call(h.Config, nil, ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"name":"offsite"`) {
		t.Errorf("%d %s", w.Code, w.Body)
	}
}

func TestWhatIsMadeIsOnRecord(t *testing.T) {
	for why, c := range map[string]struct {
		run    func(*Handler) *httptest.ResponseRecorder
		action string
		write  string
	}{
		"a dump": {func(h *Handler) *httptest.ResponseRecorder {
			return call(h.Create, db, `{"kind":"dump","target":"pvc"}`)
		},
			"backup-create", "POST /apis/batch/v1/namespaces/app/jobs"},
		"a schedule": {func(h *Handler) *httptest.ResponseRecorder {
			return call(h.Create, db, `{"kind":"dump","target":"offsite","credentialsSecret":"s3","schedule":"0 1 * * *"}`)
		}, "backup-create", "POST /apis/batch/v1/namespaces/app/cronjobs"},
		"a snapshot": {func(h *Handler) *httptest.ResponseRecorder { return call(h.Create, db, `{"kind":"snapshot"}`) },
			"backup-create", "POST /apis/snapshot.storage.k8s.io/v1/namespaces/app/volumesnapshots"},
		"a deletion": {func(h *Handler) *httptest.ResponseRecorder {
			return call(h.Delete, map[string]string{"namespace": "app", "kind": "snapshot", "name": "snap"}, `{"confirmName":"snap"}`)
		}, "backup-delete", "DELETE /apis/snapshot.storage.k8s.io/v1/namespaces/app/volumesnapshots/snap"},
		"a restore": {func(h *Handler) *httptest.ResponseRecorder {
			return call(h.Restore, db, `{"source":"old","confirmName":"db"}`)
		},
			"backup-restore", "POST /apis/batch/v1/namespaces/app/jobs"},
		"a restore of a snapshot": {func(h *Handler) *httptest.ResponseRecorder {
			return call(h.RestoreSnapshot, db, `{"snapshot":"snap","claim":"data-new"}`)
		}, "backup-restore-snapshot", "POST /api/v1/namespaces/app/persistentvolumeclaims"},
	} {
		h, host, cl := setup(t)
		if w := c.run(h); w.Code != http.StatusOK {
			t.Errorf("%s: %d %s", why, w.Code, w.Body)
			continue
		}
		if !slices.Contains(cl.writes, c.write) {
			t.Errorf("%s: wrote %v, not %q", why, cl.writes, c.write)
		}
		if len(host.records) != 1 || host.records[0].action != c.action || host.records[0].namespace != "app" {
			t.Errorf("%s: records %+v", why, host.records)
		}
	}
}

func TestWhatIsRefusedChangesNothingAndIsNotOnRecord(t *testing.T) {
	for why, c := range map[string]struct {
		run  func(*Handler) *httptest.ResponseRecorder
		code int
	}{
		"an unknown kind": {func(h *Handler) *httptest.ResponseRecorder { return call(h.Create, db, `{"kind":"tar"}`) }, 400},
		"an unknown target": {func(h *Handler) *httptest.ResponseRecorder {
			return call(h.Create, db, `{"kind":"dump","target":"elsewhere"}`)
		}, 400},
		"a bad schedule": {func(h *Handler) *httptest.ResponseRecorder {
			return call(h.Create, db, `{"kind":"dump","target":"pvc","schedule":"; rm"}`)
		}, 400},
		"a bad name": {func(h *Handler) *httptest.ResponseRecorder {
			return call(h.Create, map[string]string{"namespace": "app", "name": "a/b"}, `{}`)
		}, 400},
		"an object Vinaire did not make": {func(h *Handler) *httptest.ResponseRecorder {
			return call(h.Delete, map[string]string{"namespace": "app", "kind": "job", "name": "someones"}, `{"confirmName":"someones"}`)
		}, 409},
		"a dump over its own source": {func(h *Handler) *httptest.ResponseRecorder {
			return call(h.Restore, db, `{"source":"db","confirmName":"db"}`)
		}, 400},
		"another instance's snapshot": {func(h *Handler) *httptest.ResponseRecorder {
			return call(h.RestoreSnapshot, map[string]string{"namespace": "app", "name": "other"}, `{"snapshot":"snap","claim":"c"}`)
		}, 409},
	} {
		h, host, cl := setup(t)
		w := c.run(h)
		if w.Code != c.code {
			t.Errorf("%s: %d %s", why, w.Code, w.Body)
		}
		if len(host.records) != 0 {
			t.Errorf("%s: on record %+v", why, host.records)
		}
		for _, write := range cl.writes {
			// a dump's claim may be made before the schedule is judged; no Job, snapshot or deletion may be
			if !strings.HasSuffix(write, "/persistentvolumeclaims") {
				t.Errorf("%s: wrote %s", why, write)
			}
		}
	}
}

func TestTheClustersRefusalReachesThePerson(t *testing.T) {
	for why, run := range map[string]func(*Handler) *httptest.ResponseRecorder{
		"list":   func(h *Handler) *httptest.ResponseRecorder { return call(h.List, db, "") },
		"create": func(h *Handler) *httptest.ResponseRecorder { return call(h.Create, db, `{"kind":"snapshot"}`) },
		"delete": func(h *Handler) *httptest.ResponseRecorder {
			return call(h.Delete, map[string]string{"namespace": "app", "kind": "job", "name": "db-1"}, `{"confirmName":"db-1"}`)
		},
		"restore": func(h *Handler) *httptest.ResponseRecorder {
			return call(h.Restore, db, `{"source":"old","confirmName":"db"}`)
		},
		"restore a snapshot": func(h *Handler) *httptest.ResponseRecorder {
			return call(h.RestoreSnapshot, db, `{"snapshot":"snap","claim":"c"}`)
		},
	} {
		h, host, cl := setup(t)
		cl.refuse = true
		if w := run(h); w.Code != http.StatusBadGateway || !strings.Contains(w.Body.String(), "the cluster says no") {
			t.Errorf("%s: %d %s", why, w.Code, w.Body)
		}
		if len(host.records) != 0 {
			t.Errorf("%s: on record %+v", why, host.records)
		}
	}
}
