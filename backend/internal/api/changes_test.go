package api

// Every handler of this package that changes a cluster, or reveals what it keeps, is held to the same three things: the
// cluster's refusal reaches the person and is not recorded as done; what fails validation changes nothing; what was done is
// on record with who did it. The simple workload and node actions are in destructive_failures_test.go; this file holds the
// same for the rest, and the audit record for both.

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/f1nn17/vinaire/backend/internal/audit"
	"github.com/f1nn17/vinaire/backend/internal/backup"
	"github.com/f1nn17/vinaire/backend/internal/helm"
)

type change struct {
	handler func(*Handler) http.HandlerFunc
	params  map[string]string
	body    string
	canned  map[string]any // what the cluster holds
	record  string         // the audit action of a success
	name    string         // the object the record names
	bad     []badRequest
}

// badRequest replaces the parameters and/or the body of a change with ones that must be answered 400 and change nothing.
type badRequest struct {
	why    string
	params map[string]string
	body   string
}

func object(name string, extra map[string]any) map[string]any {
	meta := map[string]any{"name": name, "namespace": "app", "resourceVersion": "1"}
	if l, ok := extra["labels"]; ok {
		meta["labels"] = l
		delete(extra, "labels")
	}
	out := map[string]any{"metadata": meta}
	for k, v := range extra {
		out[k] = v
	}
	return out
}

func kind(apiVersion, k string, o map[string]any) map[string]any {
	o["apiVersion"], o["kind"] = apiVersion, k
	return o
}

func ownedBy(extra ...string) map[string]any {
	l := map[string]any{backup.LabelManagedBy: "vinaire"}
	for i := 0; i < len(extra); i += 2 {
		l[extra[i]] = extra[i+1]
	}
	return l
}

func databases() map[string]any {
	sts := object("db", map[string]any{
		"labels": ownedBy("app.kubernetes.io/instance", "db", "app.kubernetes.io/name", "postgres"),
		"spec": map[string]any{"template": map[string]any{"spec": map[string]any{"containers": []any{map[string]any{
			"name": "app", "image": "postgres:16.1",
			"env": []any{map[string]any{"name": "POSTGRES_PASSWORD", "value": "x"}},
		}}}}},
	})
	return kind("apps/v1", "StatefulSetList", map[string]any{"items": []any{sts}})
}

// helmRelease is a release record as Helm keeps it in a Secret, with nothing installed by it.
func helmRelease(t *testing.T) map[string]any {
	t.Helper()
	rel, err := json.Marshal(map[string]any{"name": "web", "namespace": "app", "version": 1,
		"info": map[string]any{"status": "deployed"}, "config": map[string]any{"replicas": 2},
		"chart": map[string]any{"metadata": map[string]any{"name": "web", "version": "1.0.0", "apiVersion": "v2"}}})
	if err != nil {
		t.Fatal(err)
	}
	var zipped bytes.Buffer
	z := gzip.NewWriter(&zipped)
	_, _ = z.Write(rel)
	_ = z.Close()
	data := base64.StdEncoding.EncodeToString([]byte(base64.StdEncoding.EncodeToString(zipped.Bytes())))
	return kind("v1", "Secret", object("sh.helm.release.v1.web.v1", map[string]any{
		"labels": map[string]any{"owner": "helm", "name": "web", "version": "1", "status": "deployed"},
		"type":   "helm.sh/release.v1", "data": map[string]any{"release": data}}))
}

const configMapYAML = `{"yaml":"apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: cfg\n  namespace: app\ndata:\n  a: b\n"`

func clusterChanges(t *testing.T) map[string]change {
	t.Helper()
	discovery := kind("v1", "APIResourceList", map[string]any{"groupVersion": "v1", "resources": []any{
		map[string]any{"name": "configmaps", "kind": "ConfigMap", "namespaced": true, "verbs": []any{"create", "update"}}}})
	cfgMap := kind("v1", "ConfigMap", object("cfg", map[string]any{"data": map[string]any{"a": "old"}}))
	db := map[string]string{"namespace": "app", "name": "db"}
	web := map[string]string{"namespace": "app", "name": "web"}
	system := map[string]string{"namespace": "kube-system", "name": "db"}
	helmStore := map[string]any{
		"/api/v1/namespaces/app/secrets":                           kind("v1", "SecretList", map[string]any{"items": []any{helmRelease(t)}}),
		"/api/v1/namespaces/app/secrets/sh.helm.release.v1.web.v1": helmRelease(t),
		"/version": map[string]any{"major": "1", "minor": "35", "gitVersion": "v1.35.0"},
	}
	binding := `{"scope":"namespace","namespace":"app","name":"b","roleKind":"Role","roleName":"reader","subjects":[{"kind":"User","name":"ann"}]}`
	return map[string]change{
		"create from YAML": {
			handler: func(h *Handler) http.HandlerFunc { return h.CreateResource }, body: configMapYAML + `}`,
			canned: map[string]any{"/api/v1": discovery}, record: "apply-create", name: "cfg",
			bad: []badRequest{{why: "not JSON", body: `{`}, {why: "two documents", body: `{"yaml":"a: 1\n---\nb: 2\n"}`},
				{why: "a redacted Secret", body: `{"yaml":"apiVersion: v1\nkind: Secret\nmetadata:\n  name: s\ndata:\n  k: <redacted>\n"}`}},
		},
		"update from YAML": {
			handler: func(h *Handler) http.HandlerFunc { return h.UpdateResource }, body: configMapYAML + `,"resourceVersion":"1"}`,
			canned: map[string]any{"/api/v1": discovery, "/api/v1/namespaces/app/configmaps/cfg": cfgMap}, record: "apply-update", name: "cfg",
			bad: []badRequest{{why: "no resourceVersion", body: configMapYAML + `}`}},
		},
		"reveal a Secret value": {
			handler: func(h *Handler) http.HandlerFunc { return h.RevealSecretKey }, params: db, body: `{"key":"password"}`,
			canned: map[string]any{"/api/v1/namespaces/app/secrets/db": kind("v1", "Secret", object("db", map[string]any{"data": map[string]any{"password": "VE9QU0VDUkVU"}}))},
			record: "reveal_secret", name: "db",
			bad: []badRequest{{why: "no key", body: `{}`}, {why: "not JSON", body: `password`}},
		},
		"delete a Secret": {
			handler: func(h *Handler) http.HandlerFunc { return h.DeleteSecret }, params: db, body: `{"confirmName":"db"}`,
			canned: map[string]any{"/api/v1/namespaces/app/secrets/db": kind("v1", "Secret", object("db", map[string]any{"type": "Opaque"}))},
			record: "delete-secret", name: "db",
			bad: []badRequest{{why: "wrong confirmation", body: `{"confirmName":"other"}`}, {why: "system namespace", params: system, body: `{"confirmName":"db"}`}},
		},
		"create a role binding": {
			handler: func(h *Handler) http.HandlerFunc { return h.CreateBinding }, body: binding, record: "rbac-bind", name: "b",
			bad: []badRequest{{why: "no subjects", body: `{"scope":"namespace","namespace":"app","roleKind":"Role","roleName":"reader"}`},
				{why: "cluster-wide without the role's name typed", body: `{"scope":"cluster","roleKind":"ClusterRole","roleName":"view","subjects":[{"kind":"User","name":"ann"}]}`}},
		},
		"delete a role binding": {
			handler: func(h *Handler) http.HandlerFunc { return h.DeleteRoleBinding }, params: map[string]string{"namespace": "app", "name": "b"},
			body: `{"confirmName":"b"}`, record: "rbac-unbind", name: "b",
			bad: []badRequest{{why: "wrong confirmation", body: `{"confirmName":"c"}`},
				{why: "the cluster's own binding", params: map[string]string{"namespace": "app", "name": "system:node"}, body: `{"confirmName":"system:node"}`}},
		},
		"delete a cluster role binding": {
			handler: func(h *Handler) http.HandlerFunc { return h.DeleteClusterRoleBinding }, params: map[string]string{"name": "b"},
			body: `{"confirmName":"b"}`, record: "rbac-unbind", name: "b",
			bad: []badRequest{{why: "cluster-admin", params: map[string]string{"name": "cluster-admin"}, body: `{"confirmName":"cluster-admin"}`}},
		},
		"delete a backup": {
			handler: func(h *Handler) http.HandlerFunc { return h.Backups().Delete }, params: map[string]string{"namespace": "app", "kind": "job", "name": "db-1"},
			body: `{"confirmName":"db-1"}`, record: "backup-delete", name: "db-1",
			canned: map[string]any{"/apis/batch/v1/namespaces/app/jobs/db-1": kind("batch/v1", "Job", object("db-1", map[string]any{"labels": ownedBy(backup.LabelBackupOf, "db")}))},
			bad: []badRequest{{why: "no confirmation", body: `{}`}, {why: "unknown kind", params: map[string]string{"namespace": "app", "kind": "pod", "name": "db-1"}, body: `{"confirmName":"db-1"}`},
				{why: "system namespace", params: map[string]string{"namespace": "kube-system", "kind": "job", "name": "db-1"}, body: `{"confirmName":"db-1"}`}},
		},
		"make a backup": {
			handler: func(h *Handler) http.HandlerFunc { return h.Backups().Create }, params: db, body: `{"kind":"dump","target":"pvc"}`,
			canned: map[string]any{"/apis/apps/v1/namespaces/app/statefulsets": databases()}, record: "backup-create", name: "db",
			bad: []badRequest{{why: "system namespace", params: system, body: `{"kind":"dump"}`}, {why: "not JSON", body: `{`}},
		},
		"restore a dump": {
			handler: func(h *Handler) http.HandlerFunc { return h.Backups().Restore }, params: db, body: `{"source":"old","confirmName":"db"}`,
			canned: map[string]any{"/apis/apps/v1/namespaces/app/statefulsets": databases(),
				"/api/v1/namespaces/app/persistentvolumeclaims/" + backup.PVCName("old"): kind("v1", "PersistentVolumeClaim",
					object(backup.PVCName("old"), map[string]any{"labels": ownedBy(backup.LabelBackupOf, "old")}))},
			record: "backup-restore", name: "db",
			bad: []badRequest{{why: "wrong confirmation", body: `{"source":"old","confirmName":"x"}`},
				{why: "system namespace", params: system, body: `{"source":"old","confirmName":"db"}`}},
		},
		"restore a snapshot": {
			handler: func(h *Handler) http.HandlerFunc { return h.Backups().RestoreSnapshot }, params: db, body: `{"snapshot":"snap","claim":"data-new","size":"1Gi"}`,
			canned: map[string]any{"/apis/snapshot.storage.k8s.io/v1/namespaces/app/volumesnapshots/snap": kind("snapshot.storage.k8s.io/v1", "VolumeSnapshot",
				object("snap", map[string]any{"labels": ownedBy(backup.LabelBackupOf, "db")}))},
			record: "backup-restore-snapshot", name: "db",
			bad: []badRequest{{why: "system namespace", params: system, body: `{}`}, {why: "not JSON", body: `{`}},
		},
		"upgrade an instance": {
			handler: func(h *Handler) http.HandlerFunc { return h.Marketplace().UpgradeInstance }, params: db, body: `{"tag":"16.2","confirmName":"db"}`,
			canned: map[string]any{"/apis/apps/v1/namespaces/app/statefulsets": databases(),
				"PATCH /apis/apps/v1/namespaces/app/statefulsets/db": kind("apps/v1", "StatefulSet", object("db", map[string]any{}))},
			record: "instance-upgrade", name: "db",
			bad: []badRequest{{why: "wrong confirmation", body: `{"tag":"16.2","confirmName":"x"}`},
				{why: "system namespace", params: system, body: `{"tag":"16.2","confirmName":"db"}`}},
		},
		"uninstall a release": {
			handler: func(h *Handler) http.HandlerFunc { return h.Marketplace().CatalogUninstall }, params: web, body: `{"confirmName":"web"}`,
			canned: helmStore, record: "helm-uninstall", name: "web",
			bad: []badRequest{{why: "wrong confirmation", body: `{"confirmName":"other"}`}},
		},
		"roll a release back": {
			handler: func(h *Handler) http.HandlerFunc { return h.Marketplace().CatalogRollback }, params: web, body: `{"revision":1}`,
			canned: helmStore, record: "helm-rollback", name: "web",
			bad: []badRequest{{why: "no revision", body: `{}`}, {why: "unknown field", body: `{"revision":1,"force":true}`}},
		},
		"sync an Argo CD application": {
			handler: func(h *Handler) http.HandlerFunc { return h.GitOpsArgoSync }, params: map[string]string{"namespace": "argocd", "name": "shop"},
			canned: map[string]any{"/apis/argoproj.io/v1alpha1/namespaces/argocd/applications/shop": kind("argoproj.io/v1alpha1", "Application", object("shop", map[string]any{"status": map[string]any{"sync": map[string]any{"status": "Synced"}}})),
				"PATCH /apis/argoproj.io/v1alpha1/namespaces/argocd/applications/shop": kind("argoproj.io/v1alpha1", "Application", object("shop", map[string]any{}))},
			record: "gitops-argocd-sync", name: "shop",
		},
	}
}

// changeHarness is a harness with everything the changes need: the catalog and an audit file.
func changeHarness(t *testing.T, canned map[string]any) *harness {
	t.Helper()
	hs := newHarness(t, "token")
	hs.api.canned = canned
	lg := audit.NewLogger(filepath.Join(t.TempDir(), "audit.log"))
	t.Cleanup(lg.Close)
	hs.h.Audit = lg
	cat := helm.NewCatalog(helm.DefaultConfig())
	hs.h.Catalog, hs.h.Releases = cat, &helm.Releases{Catalog: cat}
	return hs
}

func (hs *harness) records(t *testing.T) []audit.Entry {
	t.Helper()
	var last []audit.Entry
	// the audit file is written in the background: wait until it stops growing
	for end := time.Now().Add(2 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		res, err := hs.h.Audit.Query(audit.Filter{}, 10)
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Entries) > 0 && len(res.Entries) == len(last) || time.Now().After(end) {
			return res.Entries
		}
		last = res.Entries
	}
}

// assertRecorded fails unless there is a record of action on name that says who did it.
func (hs *harness) assertRecorded(t *testing.T, action, name string) audit.Entry {
	t.Helper()
	records := hs.records(t)
	for _, e := range records {
		if e.Action == action && (name == "" || e.Name == name) {
			if e.Identity == "" || e.Subject == "" {
				t.Errorf("the record does not say who: %+v", e)
			}
			return e
		}
	}
	t.Fatalf("no %q record of %q in %+v", action, name, records)
	return audit.Entry{}
}

func (hs *harness) changed() []string {
	hs.api.mu.Lock()
	defer hs.api.mu.Unlock()
	out := append([]string{}, hs.api.deleted...)
	return append(out, hs.api.written...)
}

func TestARefusedChangeIsA403AndNoRecordOfSuccess(t *testing.T) {
	for name, c := range clusterChanges(t) {
		t.Run(name, func(t *testing.T) {
			hs := changeHarness(t, c.canned)
			hs.api.refuse = true
			w := hs.act(c.handler(hs.h), c.params, c.body)
			// Secrets are read before they are revealed, and Vinaire answers that read's failure as "not found"
			want := http.StatusForbidden
			if name == "reveal a Secret value" {
				want = http.StatusNotFound
			}
			if w.Code != want || strings.Contains(w.Body.String(), "TOPSECRET") {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
			res, err := hs.h.Audit.Query(audit.Filter{}, 10)
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range res.Entries {
				if e.Action == c.record {
					t.Errorf("a refused change was recorded as done: %+v", e)
				}
			}
		})
	}
}

func TestAnInvalidChangeChangesNothing(t *testing.T) {
	for name, c := range clusterChanges(t) {
		for _, bad := range c.bad {
			t.Run(name+"/"+bad.why, func(t *testing.T) {
				hs := changeHarness(t, c.canned)
				params := bad.params
				if params == nil {
					params = c.params
				}
				w := hs.act(c.handler(hs.h), params, bad.body)
				if w.Code != http.StatusBadRequest {
					t.Fatalf("%d %s", w.Code, w.Body)
				}
				if got := hs.changed(); len(got) != 0 {
					t.Errorf("the cluster was changed: %v", got)
				}
			})
		}
	}
}

func TestEveryChangeThatWasMadeIsOnRecord(t *testing.T) {
	for name, c := range clusterChanges(t) {
		t.Run(name, func(t *testing.T) {
			hs := changeHarness(t, c.canned)
			w := hs.act(c.handler(hs.h), c.params, c.body)
			if w.Code >= 300 {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
			e := hs.assertRecorded(t, c.record, c.name)
			if raw, _ := json.Marshal(e); strings.Contains(string(raw), "TOPSECRET") || strings.Contains(string(raw), "VE9QU0VDUkVU") {
				t.Errorf("the record carries the value: %s", raw)
			}
		})
	}
	// the workload and node actions of destructive_failures_test.go
	for name, c := range destructiveActions() {
		t.Run(name, func(t *testing.T) {
			hs := changeHarness(t, map[string]any{
				"/apis/apps/v1/namespaces/app/deployments/web": kind("apps/v1", "Deployment", object("web", map[string]any{
					"spec": map[string]any{"selector": map[string]any{"matchLabels": map[string]any{"a": "b"}}, "template": map[string]any{}}})),
				"/apis/apps/v1/namespaces/app/replicasets": kind("apps/v1", "ReplicaSetList", map[string]any{"items": []any{}}),
				"/api/v1/nodes/node-1":                     kind("v1", "Node", object("node-1", map[string]any{})),
			})
			w := hs.act(c.handler(hs.h), c.params, c.body)
			if name == "rollback" {
				return // needs a ReplicaSet history; covered by the integration tests
			}
			if w.Code >= 300 {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
			records := hs.records(t)
			if len(records) == 0 || records[0].Subject == "" || records[0].Identity == "" {
				t.Fatalf("not on record: %+v", records)
			}
		})
	}
}

// Measuring a claim runs a command in a pod: it is on record before it runs, whatever becomes of it.
func TestMeasuringAClaimIsRecordedRefusedAndValidated(t *testing.T) {
	params := map[string]string{"namespace": "app", "name": "data"}
	canned := map[string]any{
		"/api/v1/namespaces/app/persistentvolumeclaims/data": kind("v1", "PersistentVolumeClaim", object("data", map[string]any{})),
		"/api/v1/namespaces/app/pods": kind("v1", "PodList", map[string]any{"items": []any{object("p", map[string]any{
			"spec": map[string]any{"volumes": []any{map[string]any{"name": "v", "persistentVolumeClaim": map[string]any{"claimName": "data"}}},
				"containers": []any{map[string]any{"name": "c", "volumeMounts": []any{map[string]any{"name": "v", "mountPath": "/data"}}}}},
			"status": map[string]any{"phase": "Running", "containerStatuses": []any{map[string]any{"name": "c", "ready": true, "state": map[string]any{"running": map[string]any{}}}}},
		})}}),
	}
	hs := changeHarness(t, canned)
	if w := hs.act(hs.h.MeasurePVC, map[string]string{"namespace": "kube-system", "name": "data"}, ""); w.Code != http.StatusBadRequest || len(hs.changed()) != 0 {
		t.Fatalf("a system namespace: %d %s", w.Code, w.Body)
	}
	// the fake cluster cannot run `du`: the attempt is what matters
	if w := hs.act(hs.h.MeasurePVC, params, ""); w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	hs.assertRecorded(t, "measure-pvc", "data")

	hs = changeHarness(t, canned)
	hs.api.refuse = true
	if w := hs.act(hs.h.MeasurePVC, params, ""); w.Code != http.StatusForbidden {
		t.Fatalf("refused: %d %s", w.Code, w.Body)
	}
	if r := hs.h.Audit; r != nil {
		res, err := r.Query(audit.Filter{}, 10)
		if err != nil || len(res.Entries) != 0 {
			t.Errorf("a refused measurement is on record as made: %+v %v", res.Entries, err)
		}
	}
}

// The port-forward proxy opens a tunnel into a pod: a target that is not one is refused before the cluster is asked, the
// cluster's refusal reaches the person, and no tunnel that was not opened is on record.
func TestThePortForwardProxyRefuses(t *testing.T) {
	params := func(pod, target string) map[string]string {
		return map[string]string{"cluster": "home", "namespace": "app", "pod": pod, "target": target, "*": ""}
	}
	hs := changeHarness(t, nil)
	for why, p := range map[string]map[string]string{
		"port 0": params("web", "0"), "another scheme": params("web", "ftp:21"), "a pod that is a path": params("../x", "80"),
	} {
		if w := hs.act(hs.h.PortForwardProxy, p, ""); w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", why, w.Code, w.Body)
		}
	}
	if n := hs.requests(); n != 0 {
		t.Errorf("%d calls reached the cluster", n)
	}
	hs.api.refuse = true
	if w := hs.act(hs.h.PortForwardProxy, params("web", "8080"), ""); w.Code < 400 || !strings.Contains(w.Body.String(), "the cluster says no") {
		t.Errorf("refused: %d %s", w.Code, w.Body)
	}
	if r := hs.records(t); len(r) != 0 {
		t.Errorf("on record: %+v", r)
	}
}
