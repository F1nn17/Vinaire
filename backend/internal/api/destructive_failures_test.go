package api

// The failure paths of the actions that change a cluster (Roadmap Phase 143): the cluster's refusal reaches the person as a
// 403 and is never recorded as done, and a request that fails validation never reaches the cluster at all.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/f1nn17/vinaire/backend/internal/audit"
)

func (hs *harness) act(handler http.HandlerFunc, params map[string]string, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/x", strings.NewReader(body))
	rctx := chi.NewRouteContext()
	for k, v := range params {
		rctx.URLParams.Add(k, v)
	}
	r = r.WithContext(context.WithValue(r.Context(), chi.RouteCtxKey, rctx))
	r.AddCookie(&http.Cookie{Name: "vinaire_session", Value: "sess-viewer"})
	w := httptest.NewRecorder()
	hs.mgr.Middleware(handler).ServeHTTP(w, r)
	return w
}

func (hs *harness) requests() int {
	hs.api.mu.Lock()
	defer hs.api.mu.Unlock()
	return len(hs.api.seen)
}

type actionCase struct {
	handler func(*Handler) http.HandlerFunc
	params  map[string]string
	body    string
}

func deploymentParams() map[string]string {
	return map[string]string{"namespace": "app", "name": "web"}
}
func nodeParams() map[string]string { return map[string]string{"name": "node-1"} }

func destructiveActions() map[string]actionCase {
	return map[string]actionCase{
		"restart":           {func(h *Handler) http.HandlerFunc { return h.RestartDeployment }, deploymentParams(), ""},
		"delete deployment": {func(h *Handler) http.HandlerFunc { return h.DeleteDeployment }, deploymentParams(), ""},
		"rollback":          {func(h *Handler) http.HandlerFunc { return h.RollbackDeployment }, deploymentParams(), `{"revision":2}`},
		"scale deployment":  {func(h *Handler) http.HandlerFunc { return h.ScaleDeployment }, deploymentParams(), `{"replicas":0}`},
		"scale statefulset": {func(h *Handler) http.HandlerFunc { return h.ScaleStatefulSet }, deploymentParams(), `{"replicas":3}`},
		"pause":             {func(h *Handler) http.HandlerFunc { return h.PauseDeploymentRollout }, deploymentParams(), ""},
		"resume":            {func(h *Handler) http.HandlerFunc { return h.ResumeDeploymentRollout }, deploymentParams(), ""},
		"delete pod":        {func(h *Handler) http.HandlerFunc { return h.DeletePod }, deploymentParams(), ""},
		"delete namespace":  {func(h *Handler) http.HandlerFunc { return h.DeleteNamespace }, map[string]string{"name": "app"}, `{"confirmName":"app"}`},
		"cordon":            {func(h *Handler) http.HandlerFunc { return h.Nodes().CordonNode }, nodeParams(), ""},
		"uncordon":          {func(h *Handler) http.HandlerFunc { return h.Nodes().UncordonNode }, nodeParams(), ""},
		"drain":             {func(h *Handler) http.HandlerFunc { return h.Nodes().DrainNode }, nodeParams(), `{"confirmName":"node-1"}`},
		"node labels":       {func(h *Handler) http.HandlerFunc { return h.Nodes().SetNodeLabels }, nodeParams(), `{"set":{"disk":"ssd"}}`},
		"node taints":       {func(h *Handler) http.HandlerFunc { return h.Nodes().SetNodeTaints }, nodeParams(), `{"taints":[]}`},
		"delete node":       {func(h *Handler) http.HandlerFunc { return h.Nodes().DeleteNodeObject }, nodeParams(), `{"confirmName":"node-1"}`},
	}
}

func TestAClusterThatRefusesAnActionGivesA403AndNoRecordOfSuccess(t *testing.T) {
	for name, c := range destructiveActions() {
		t.Run(name, func(t *testing.T) {
			hs := newHarness(t, "token")
			lg := audit.NewLogger(filepath.Join(t.TempDir(), "audit.log"))
			t.Cleanup(lg.Close)
			hs.h.Audit = lg
			hs.api.refuse = true
			w := hs.act(c.handler(hs.h), c.params, c.body)
			if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "the cluster says no") {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
			if hs.requests() == 0 {
				t.Fatal("the cluster was never asked")
			}
			res, err := hs.h.Audit.Query(audit.Filter{}, 10)
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range res.Entries {
				if !strings.HasSuffix(e.Action, "-failed") {
					t.Errorf("a refused action was recorded as %q", e.Action)
				}
			}
			for _, auth := range hs.api.seen {
				if auth != "Bearer viewer" {
					t.Fatalf("called with %q, not the caller's token", auth)
				}
			}
		})
	}
}

func TestAnInvalidActionNeverReachesTheCluster(t *testing.T) {
	actions := destructiveActions()
	for name, c := range map[string]struct {
		action, body string
		params       map[string]string
	}{
		"rollback without a revision":    {"rollback", `{}`, nil},
		"rollback to a negative one":     {"rollback", `{"revision":-1}`, nil},
		"rollback, not JSON":             {"rollback", `{`, nil},
		"scale below zero":               {"scale deployment", `{"replicas":-1}`, nil},
		"scale, not a number":            {"scale statefulset", `{"replicas":"many"}`, nil},
		"namespace, wrong confirmation":  {"delete namespace", `{"confirmName":"other"}`, nil},
		"namespace, none":                {"delete namespace", `{}`, nil},
		"a system namespace":             {"delete namespace", `{"confirmName":"kube-system"}`, map[string]string{"name": "kube-system"}},
		"drain, wrong confirmation":      {"drain", `{"confirmName":"node-2"}`, nil},
		"delete node, none":              {"delete node", `{}`, nil},
		"a label Vinaire protects":       {"node labels", `{"set":{"kubernetes.io/hostname":"x"}}`, nil},
		"no label change":                {"node labels", `{}`, nil},
		"a taint with an unknown effect": {"node taints", `{"taints":[{"key":"k","effect":"Maybe"}]}`, nil},
		"a node name that is not one":    {"cordon", ``, map[string]string{"name": "Not_A_Node"}},
	} {
		t.Run(name, func(t *testing.T) {
			hs := newHarness(t, "token")
			a := actions[c.action]
			params := c.params
			if params == nil {
				params = a.params
			}
			w := hs.act(a.handler(hs.h), params, c.body)
			if w.Code != http.StatusBadRequest {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
			if n := hs.requests(); n != 0 {
				t.Errorf("%d calls reached the cluster", n)
			}
		})
	}
}

// A session's credential is for the cluster that accepted it: no action sends it anywhere else.
func TestNoActionSendsASessionToAnotherCluster(t *testing.T) {
	hs := newHarness(t, "token")
	sess, ok := hs.mgr.Sessions.Get("sess-viewer")
	if !ok {
		t.Fatal("no session")
	}
	sess.Cluster = "elsewhere"
	for name, c := range destructiveActions() {
		if w := hs.act(c.handler(hs.h), c.params, c.body); w.Code != http.StatusForbidden {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	if n := hs.requests(); n != 0 {
		t.Errorf("%d calls carried a session to a cluster that never accepted it", n)
	}
}
