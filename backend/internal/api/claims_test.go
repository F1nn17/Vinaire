package api

// Roadmap Phase 172: the two "Sync now" routes refuse, before anything is written, a sync that may delete volume claims
// and was not confirmed.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/f1nn17/vinaire/backend/internal/gitops"
)

type statefulFetcher struct{}

func (statefulFetcher) Check(context.Context, gitops.Source) error { return nil }
func (statefulFetcher) Fetch(context.Context, gitops.Source) (*gitops.Snapshot, error) {
	return &gitops.Snapshot{Commit: "0123456789abcdef", Files: map[string][]byte{"db.yaml": []byte(
		"apiVersion: apps/v1\nkind: StatefulSet\nmetadata:\n  name: db\n  namespace: app\nspec:\n  replicas: 1\n" +
			"  persistentVolumeClaimRetentionPolicy:\n    whenScaled: Delete\n  volumeClaimTemplates:\n  - metadata:\n      name: data\n")}}, nil
}

// statefulCluster serves the StatefulSet app/db with 3 replicas and an Argo CD Application that has it out of sync.
func statefulCluster(written *[]string, mu *sync.Mutex, destination string) func(http.ResponseWriter, *http.Request) bool {
	return func(w http.ResponseWriter, r *http.Request) bool {
		reply := func(v any) bool {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(v)
			return true
		}
		sts := map[string]any{"apiVersion": "apps/v1", "kind": "StatefulSet", "metadata": map[string]any{"name": "db", "namespace": "app"},
			"spec": map[string]any{"replicas": 3, "volumeClaimTemplates": []any{map[string]any{"metadata": map[string]any{"name": "data"}}}}}
		switch {
		case r.URL.Path == "/api":
			return reply(map[string]any{"kind": "APIVersions", "versions": []string{"v1"}})
		case r.URL.Path == "/apis":
			return reply(map[string]any{"kind": "APIGroupList", "groups": []any{map[string]any{"name": "apps",
				"versions":         []any{map[string]any{"groupVersion": "apps/v1", "version": "v1"}},
				"preferredVersion": map[string]any{"groupVersion": "apps/v1", "version": "v1"}}}})
		case r.URL.Path == "/api/v1":
			return reply(map[string]any{"kind": "APIResourceList", "groupVersion": "v1", "resources": []any{}})
		case r.URL.Path == "/apis/apps/v1":
			return reply(map[string]any{"kind": "APIResourceList", "groupVersion": "apps/v1", "resources": []any{
				map[string]any{"name": "statefulsets", "namespaced": true, "kind": "StatefulSet", "verbs": []string{"get", "patch"}}}})
		case strings.HasSuffix(r.URL.Path, "/statefulsets/db") && r.Method == http.MethodGet:
			return reply(sts)
		case r.Method == http.MethodPatch:
			if r.URL.Query().Get("dryRun") == "" {
				mu.Lock()
				*written = append(*written, r.URL.Path)
				mu.Unlock()
			}
			if strings.HasSuffix(r.URL.Path, "/applications/web") {
				return reply(map[string]any{"apiVersion": "argoproj.io/v1alpha1", "kind": "Application", "metadata": map[string]any{"name": "web", "namespace": "argocd"}})
			}
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			return reply(body)
		case strings.HasSuffix(r.URL.Path, "/applications/web"):
			return reply(map[string]any{"apiVersion": "argoproj.io/v1alpha1", "kind": "Application",
				"metadata": map[string]any{"name": "web", "namespace": "argocd"},
				"spec":     map[string]any{"destination": map[string]any{"server": destination}},
				"status": map[string]any{"sync": map[string]any{"status": "OutOfSync"}, "resources": []any{
					map[string]any{"group": "apps", "kind": "StatefulSet", "namespace": "app", "name": "db", "status": "OutOfSync"}}}})
		}
		return false
	}
}

type claimAnswer struct {
	ClaimDeletion struct {
		StatefulSets []struct {
			Namespace, Name string
			Replicas        int32
		}
		Revision, Unchecked string
	}
}

func claimsOf(t *testing.T, body []byte) claimAnswer {
	t.Helper()
	var a claimAnswer
	if err := json.Unmarshal(body, &a); err != nil {
		t.Fatalf("%s: %v", body, err)
	}
	return a
}

func TestANativeSyncIsRefusedUntilItsClaimDeletionIsConfirmed(t *testing.T) {
	hs := changeHarness(t, nil)
	subject := hs.signIn(t)
	var mu sync.Mutex
	var written []string
	hs.api.handle = statefulCluster(&written, &mu, "")
	hs.api.grant("viewer", allVinaireRights...)
	hs.h.ProvisionAllowInsecure = true
	m := gitops.NewManager(newFakeDocs(true), hs.h.Clusters, statefulFetcher{}, hs.h.AuditBackground)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if err := m.Start(ctx); err != nil {
		t.Fatal(err)
	}
	hs.h.GitOps = m
	if w := hs.act(hs.h.GitOpsSetMode, nil, `{"mode":"native"}`); w.Code != http.StatusOK {
		t.Fatalf("mode: %d %s", w.Code, w.Body)
	}
	w := hs.act(hs.h.GitOpsAddSource, nil, `{"name":"shop","repoURL":"https://git.example.com/shop.git","applyToken":"t"}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("add: %d %s", w.Code, w.Body)
	}
	var v gitops.SourceView
	_ = json.Unmarshal(w.Body.Bytes(), &v)
	params := map[string]string{"id": v.ID}

	w = hs.act(hs.h.GitOpsSyncSource, params, "")
	if w.Code != http.StatusConflict {
		t.Fatalf("sync without a yes: %d %s", w.Code, w.Body)
	}
	got := claimsOf(t, w.Body.Bytes()).ClaimDeletion
	if got.Revision != "0123456789abcdef" || len(got.StatefulSets) != 1 || got.StatefulSets[0].Name != "db" || got.StatefulSets[0].Replicas != 1 {
		t.Fatalf("%+v", got)
	}
	hs.recorded(t, subject, "gitops-sync-refused", "", "shop")
	if w := hs.act(hs.h.GitOpsSyncSource, params, `{"confirmClaimDeletion":true}`); w.Code != http.StatusBadRequest {
		t.Errorf("a yes to no revision: %d", w.Code)
	}
	if w := hs.act(hs.h.GitOpsSyncSource, params, `{"confirmClaimDeletion":true,"revision":"old"}`); w.Code != http.StatusConflict {
		t.Errorf("a yes to an older commit: %d", w.Code)
	}
	mu.Lock()
	n := len(written)
	mu.Unlock()
	if n != 0 {
		t.Fatalf("written before a yes: %v", written)
	}
	if w := hs.act(hs.h.GitOpsSyncSource, params, `{"confirmClaimDeletion":true,"revision":"0123456789abcdef"}`); w.Code != http.StatusAccepted {
		t.Fatalf("confirmed: %d %s", w.Code, w.Body)
	}
	e := hs.recorded(t, subject, "gitops-apply", "", "shop")
	if e.Detail["confirmedClaimDeletion"] != true {
		t.Errorf("detail: %+v", e.Detail)
	}
}

func TestAnArgoSyncIsRefusedUntilConfirmed(t *testing.T) {
	for destination, unchecked := range map[string]string{"https://kubernetes.default.svc": "", "https://elsewhere.example": "other-cluster"} {
		hs := changeHarness(t, nil)
		var mu sync.Mutex
		var written []string
		hs.api.handle = statefulCluster(&written, &mu, destination)
		params := map[string]string{"namespace": "argocd", "name": "web"}
		w := hs.act(hs.h.GitOpsArgoSync, params, "")
		if w.Code != http.StatusConflict {
			t.Fatalf("%s: %d %s", destination, w.Code, w.Body)
		}
		got := claimsOf(t, w.Body.Bytes()).ClaimDeletion
		if got.Unchecked != unchecked || (unchecked == "" && len(got.StatefulSets) != 1) || len(written) != 0 {
			t.Fatalf("%s: %+v, written %v", destination, got, written)
		}
		hs.assertRecorded(t, "gitops-argocd-sync-refused", "web")
		if w := hs.act(hs.h.GitOpsArgoSync, params, `{"confirmClaimDeletion":true}`); w.Code != http.StatusAccepted || len(written) != 1 {
			t.Fatalf("%s confirmed: %d %s, written %v", destination, w.Code, w.Body, written)
		}
	}
}

// The workload routes themselves: Delete, Scale and the YAML update ask the server, whatever the UI did.
func TestStatefulSetRoutesRefuseUntilClaimDeletionIsConfirmed(t *testing.T) {
	var mu sync.Mutex
	var written []string
	var failGet bool
	when := "Delete"
	sts := func() map[string]any {
		return map[string]any{"apiVersion": "apps/v1", "kind": "StatefulSet",
			"metadata": map[string]any{"name": "db", "namespace": "app", "resourceVersion": "7"},
			"spec": map[string]any{"replicas": 3, "volumeClaimTemplates": []any{map[string]any{"metadata": map[string]any{"name": "data"}}},
				"persistentVolumeClaimRetentionPolicy": map[string]any{"whenScaled": when, "whenDeleted": when}}}
	}
	cluster := func(w http.ResponseWriter, r *http.Request) bool {
		reply := func(v any) bool {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(v)
			return true
		}
		switch {
		case r.URL.Path == "/api":
			return reply(map[string]any{"kind": "APIVersions", "versions": []string{"v1"}})
		case r.URL.Path == "/apis":
			return reply(map[string]any{"kind": "APIGroupList", "groups": []any{map[string]any{"name": "apps",
				"versions":         []any{map[string]any{"groupVersion": "apps/v1", "version": "v1"}},
				"preferredVersion": map[string]any{"groupVersion": "apps/v1", "version": "v1"}}}})
		case r.URL.Path == "/apis/apps/v1":
			return reply(map[string]any{"kind": "APIResourceList", "groupVersion": "apps/v1", "resources": []any{
				map[string]any{"name": "statefulsets", "namespaced": true, "kind": "StatefulSet", "verbs": []string{"get", "update", "delete"}}}})
		}
		mu.Lock()
		defer mu.Unlock()
		write := func() {
			if r.URL.Query().Get("dryRun") == "" {
				written = append(written, r.Method+" "+r.URL.Path)
			}
		}
		switch {
		case strings.HasSuffix(r.URL.Path, "/statefulsets/db/scale"):
			if r.Method != http.MethodGet {
				write()
			}
			return reply(map[string]any{"apiVersion": "autoscaling/v1", "kind": "Scale",
				"metadata": map[string]any{"name": "db", "namespace": "app"}, "spec": map[string]any{"replicas": 3}})
		case strings.HasSuffix(r.URL.Path, "/statefulsets/db") && r.Method == http.MethodGet:
			if failGet {
				w.WriteHeader(http.StatusForbidden)
				return reply(map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "Forbidden", "code": 403, "message": "may not get"})
			}
			return reply(sts())
		case strings.HasSuffix(r.URL.Path, "/statefulsets/db") && r.Method == http.MethodDelete:
			write()
			return reply(map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Success"})
		case strings.HasSuffix(r.URL.Path, "/statefulsets/db") && r.Method == http.MethodPut:
			write()
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			return reply(body)
		}
		return false
	}
	params := map[string]string{"namespace": "app", "name": "db"}
	update := func(spec, extra string) string {
		y := "apiVersion: apps/v1\nkind: StatefulSet\nmetadata: {name: db, namespace: app}\nspec:\n  " + spec +
			"\n  volumeClaimTemplates: [{metadata: {name: data}}]\n  persistentVolumeClaimRetentionPolicy: {whenScaled: Delete}\n"
		b, _ := json.Marshal(y)
		return `{"yaml":` + string(b) + `,"resourceVersion":"7"` + extra + `}`
	}
	const yes = `,"confirmClaimDeletion":true`
	hs := changeHarness(t, nil)
	hs.api.handle = cluster
	refused := func(w *httptest.ResponseRecorder, what, record string) {
		t.Helper()
		if w.Code != http.StatusConflict || len(claimsOf(t, w.Body.Bytes()).ClaimDeletion.StatefulSets) != 1 || len(written) != 0 {
			t.Fatalf("%s: %d %s, written %v", what, w.Code, w.Body, written)
		}
		hs.assertRecorded(t, record, "db")
	}
	refused(hs.act(hs.h.DeleteStatefulSet, params, ""), "delete", "delete-statefulset-refused")
	refused(hs.act(hs.h.ScaleStatefulSet, params, `{"replicas":1}`), "scale", "scale-refused")
	refused(hs.act(hs.h.UpdateResource, nil, update("replicas: 1", "")), "fewer replicas in YAML", "apply-update-refused")
	refused(hs.act(hs.h.UpdateResource, nil, update("replicas: 3\n  ordinals: {start: 1}", "")), "moved ordinals", "apply-update-refused")

	failGet = true
	for what, w := range map[string]*httptest.ResponseRecorder{
		"delete": hs.act(hs.h.DeleteStatefulSet, params, ""),
		"scale":  hs.act(hs.h.ScaleStatefulSet, params, `{"replicas":1}`),
		"yaml":   hs.act(hs.h.UpdateResource, nil, update("replicas: 1", "")),
	} {
		if w.Code != http.StatusForbidden || len(written) != 0 {
			t.Fatalf("%s without a check: %d %s, written %v", what, w.Code, w.Body, written)
		}
	}
	failGet = false

	for what, w := range map[string]*httptest.ResponseRecorder{
		"delete": hs.act(hs.h.DeleteStatefulSet, params, `{"confirmClaimDeletion":true}`),
		"scale":  hs.act(hs.h.ScaleStatefulSet, params, `{"replicas":1`+yes+`}`),
		"yaml":   hs.act(hs.h.UpdateResource, nil, update("replicas: 1", yes)),
	} {
		if w.Code != http.StatusOK {
			t.Fatalf("%s confirmed: %d %s", what, w.Code, w.Body)
		}
	}
	if len(written) != 3 {
		t.Fatalf("written %v", written)
	}

	// Claims that are kept need no yes.
	written, when = nil, "Retain"
	if w := hs.act(hs.h.DeleteStatefulSet, params, ""); w.Code != http.StatusOK {
		t.Fatalf("delete, claims kept: %d %s", w.Code, w.Body)
	}
}
