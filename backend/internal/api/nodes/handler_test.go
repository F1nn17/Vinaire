package nodes

// The area alone, over a cluster that only answers HTTP: what it reads and changes, what it refuses before it asks, and
// what it puts on record. That the routes are behind a session, that the clients are the caller's and that a record names
// them is internal/api's test (destructive_failures_test.go, provision_changes_test.go, audit_actions_test.go).

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	authorizationv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	metricsv1beta1 "k8s.io/metrics/pkg/apis/metrics/v1beta1"
	metricsclientset "k8s.io/metrics/pkg/client/clientset/versioned"

	"github.com/f1nn17/vinaire/backend/internal/api/machine"
	"github.com/f1nn17/vinaire/backend/internal/provision"
)

type cluster struct {
	mu     sync.Mutex
	mayNot bool // the caller may not create nodes
	refuse bool // every call is forbidden
	writes []string
}

var node = corev1.Node{
	TypeMeta:   metav1.TypeMeta{Kind: "Node", APIVersion: "v1"},
	ObjectMeta: metav1.ObjectMeta{Name: "node-1", ResourceVersion: "7"},
	Status: corev1.NodeStatus{
		Addresses:   []corev1.NodeAddress{{Type: corev1.NodeInternalIP, Address: "10.0.0.5"}},
		Capacity:    corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("2"), corev1.ResourceMemory: resource.MustParse("4Gi")},
		Allocatable: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("2"), corev1.ResourceMemory: resource.MustParse("4Gi")},
		Conditions:  []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}},
		NodeInfo:    corev1.NodeSystemInfo{KubeletVersion: "v1.35.0+k3s1", SystemUUID: "ABC"},
	},
	Spec: corev1.NodeSpec{Taints: []corev1.Taint{{Key: "k", Effect: corev1.TaintEffectNoSchedule}}},
}

var usage = metricsv1beta1.NodeMetrics{
	ObjectMeta: metav1.ObjectMeta{Name: "node-1"},
	Usage:      corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("500m"), corev1.ResourceMemory: resource.MustParse("1Gi")},
}

func (c *cluster) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	switch {
	case strings.HasSuffix(r.URL.Path, "selfsubjectaccessreviews"):
		_ = json.NewEncoder(w).Encode(authorizationv1.SelfSubjectAccessReview{
			TypeMeta: metav1.TypeMeta{Kind: "SelfSubjectAccessReview", APIVersion: "authorization.k8s.io/v1"},
			Status:   authorizationv1.SubjectAccessReviewStatus{Allowed: !c.mayNot},
		})
		return
	case c.refuse:
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"Forbidden","code":403,"message":"the cluster says no"}`)
		return
	}
	if r.Method != http.MethodGet {
		c.writes = append(c.writes, r.Method+" "+r.URL.Path)
	}
	switch r.URL.Path {
	case "/api/v1/nodes":
		_ = json.NewEncoder(w).Encode(corev1.NodeList{TypeMeta: metav1.TypeMeta{Kind: "NodeList", APIVersion: "v1"}, Items: []corev1.Node{node}})
	case "/api/v1/nodes/node-1":
		_ = json.NewEncoder(w).Encode(node)
	case "/apis/metrics.k8s.io/v1beta1/nodes":
		_ = json.NewEncoder(w).Encode(metricsv1beta1.NodeMetricsList{
			TypeMeta: metav1.TypeMeta{Kind: "NodeMetricsList", APIVersion: "metrics.k8s.io/v1beta1"}, Items: []metricsv1beta1.NodeMetrics{usage}})
	case "/apis/metrics.k8s.io/v1beta1/nodes/node-1":
		m := usage
		m.TypeMeta = metav1.TypeMeta{Kind: "NodeMetrics", APIVersion: "metrics.k8s.io/v1beta1"}
		_ = json.NewEncoder(w).Encode(m)
	case "/api/v1/pods":
		_ = json.NewEncoder(w).Encode(corev1.PodList{TypeMeta: metav1.TypeMeta{Kind: "PodList", APIVersion: "v1"},
			Items: []corev1.Pod{{ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "app", OwnerReferences: []metav1.OwnerReference{{Kind: "DaemonSet", Name: "d"}}}}}})
	default:
		_, _ = io.WriteString(w, `{"kind":"Status","apiVersion":"v1","status":"Success"}`)
	}
}

type record struct{ action, namespace, name string }

// host is the API around the area, and the request's cluster.
type host struct {
	t                          *testing.T
	cfg                        *rest.Config
	plain, noProbe, noTerminal bool
	mu                         sync.Mutex
	records                    []record
}

func (h *host) Clientset() *kubernetes.Clientset {
	cs, err := kubernetes.NewForConfig(h.cfg)
	if err != nil {
		h.t.Fatal(err)
	}
	return cs
}

func (h *host) Metrics(*http.Request) *metricsclientset.Clientset {
	mc, err := metricsclientset.NewForConfig(h.cfg)
	if err != nil {
		h.t.Fatal(err)
	}
	return mc
}

func (h *host) Kubeadm() bool  { return false }
func (h *host) Server() string { return "https://cluster.example:6443" }

func (h *host) Cluster(http.ResponseWriter, *http.Request) (Cluster, bool) { return h, true }
func (h *host) SocketClientset(*http.Request) (*kubernetes.Clientset, error) {
	return h.Clientset(), nil
}

func (h *host) SecureTransport(w http.ResponseWriter, _ *http.Request) bool {
	if h.plain {
		w.WriteHeader(http.StatusBadRequest)
	}
	return !h.plain
}
func (h *host) AllowHostKeyProbe(*http.Request) bool { return !h.noProbe }
func (h *host) AllowTerminal(*http.Request) bool     { return !h.noTerminal }
func (h *host) Owner(*http.Request) string           { return "ann" }
func (h *host) ReadTimeout() time.Duration           { return time.Minute }
func (h *host) Audit(_ *http.Request, action, namespace, name string, _ ...any) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.records = append(h.records, record{action, namespace, name})
}

func (h *host) recorded() []record {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.records)
}

func setup(t *testing.T, cfg Config) (*Handler, *host, *cluster) {
	t.Helper()
	c := &cluster{}
	srv := httptest.NewServer(c)
	t.Cleanup(srv.Close)
	restCfg := &rest.Config{Host: srv.URL}
	restCfg.ContentType = "application/json" // client-go speaks protobuf by default; this cluster reads JSON
	h := &host{t: t, cfg: restCfg}
	return New(h, cfg), h, c
}

func call(handler http.HandlerFunc, params map[string]string, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/x", strings.NewReader(body))
	rctx := chi.NewRouteContext()
	for k, v := range params {
		rctx.URLParams.Add(k, v)
	}
	w := httptest.NewRecorder()
	handler(w, r.WithContext(context.WithValue(r.Context(), chi.RouteCtxKey, rctx)))
	return w
}

var node1 = map[string]string{"name": "node-1"}

func TestTheNodePagesShowTheNodeAndItsUsage(t *testing.T) {
	h, _, c := setup(t, Config{})
	for name, w := range map[string]*httptest.ResponseRecorder{"list": call(h.List, nil, ""), "detail": call(h.Detail, node1, "")} {
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"used":"500m"`) || !strings.Contains(w.Body.String(), "node-1") {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	if w := call(h.DrainPlan, node1, ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"web"`) {
		t.Errorf("drain plan: %d %s", w.Code, w.Body)
	}
	c.refuse = true
	for name, handler := range map[string]http.HandlerFunc{"list": h.List, "detail": h.Detail, "drain plan": h.DrainPlan} {
		if w := call(handler, node1, ""); w.Code != http.StatusForbidden {
			t.Errorf("%s refused: %d %s", name, w.Code, w.Body)
		}
	}
}

func TestEveryNodeActionIsOnRecordUnlessRefused(t *testing.T) {
	actions := []struct {
		record string
		call   func(*Handler) http.HandlerFunc
		body   string
	}{
		{"cordon-node", func(h *Handler) http.HandlerFunc { return h.CordonNode }, ""},
		{"uncordon-node", func(h *Handler) http.HandlerFunc { return h.UncordonNode }, ""},
		{"drain-node", func(h *Handler) http.HandlerFunc { return h.DrainNode }, `{"confirmName":"node-1","evictUnmanaged":true}`},
		{"label-node", func(h *Handler) http.HandlerFunc { return h.SetNodeLabels }, `{"set":{"disk":"ssd"}}`},
		{"taint-node", func(h *Handler) http.HandlerFunc { return h.SetNodeTaints }, `{"taints":[{"key":"k","effect":"NoExecute"}]}`},
		{"delete-node", func(h *Handler) http.HandlerFunc { return h.DeleteNodeObject }, `{"confirmName":"node-1"}`},
	}
	for _, a := range actions {
		h, hst, c := setup(t, Config{})
		if w := call(a.call(h), node1, a.body); w.Code != http.StatusOK {
			t.Errorf("%s: %d %s", a.record, w.Code, w.Body)
		}
		if got := hst.recorded(); len(got) != 1 || got[0] != (record{a.record, "", "node-1"}) {
			t.Errorf("%s: recorded %+v", a.record, got)
		}

		h, hst, c = setup(t, Config{})
		c.refuse = true
		if w := call(a.call(h), node1, a.body); w.Code != http.StatusForbidden {
			t.Errorf("%s refused: %d %s", a.record, w.Code, w.Body)
		}
		for _, r := range hst.recorded() {
			if !strings.HasSuffix(r.action, "-failed") {
				t.Errorf("%s refused, recorded as done: %+v", a.record, r)
			}
		}

		h, _, c = setup(t, Config{})
		if w := call(a.call(h), map[string]string{"name": "Not_A_Node"}, a.body); w.Code != http.StatusBadRequest || len(c.writes) != 0 {
			t.Errorf("%s, a bad name: %d %v", a.record, w.Code, c.writes)
		}
	}
}

func TestANodeActionWithABadBodyChangesNothing(t *testing.T) {
	h, hst, c := setup(t, Config{})
	for name, w := range map[string]*httptest.ResponseRecorder{
		"drain, not confirmed": call(h.DrainNode, node1, `{}`), "drain, not JSON": call(h.DrainNode, node1, `{`),
		"labels, unknown field": call(h.SetNodeLabels, node1, `{"add":{}}`), "labels, protected": call(h.SetNodeLabels, node1, `{"remove":["kubernetes.io/hostname"]}`),
		"taints, bad effect": call(h.SetNodeTaints, node1, `{"taints":[{"key":"k","effect":"x"}]}`), "taints, not JSON": call(h.SetNodeTaints, node1, `{`),
		"delete, not confirmed": call(h.DeleteNodeObject, node1, `{"confirmName":"node-2"}`), "delete, not JSON": call(h.DeleteNodeObject, node1, `{`),
	} {
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	if len(c.writes) != 0 || len(hst.recorded()) != 0 {
		t.Errorf("changed: %v %v", c.writes, hst.recorded())
	}
	if got := truncateAudit(strings.Repeat("x", 400)); len(got) > 310 {
		t.Errorf("an error in a record is bounded: %d", len(got))
	}
}

const fingerprint = "SHA256:47DEQpj8HBSa+/TImW+5JCeuQeRkm5NMpJWZG3hSuFU"

func sshMachine(host string) string {
	return `{"host":"` + host + `","username":"root","auth":{"type":"password","password":"p"},"hostKeyFingerprint":"` + fingerprint + `"}`
}

func sshRoutes(h *Handler) map[string]http.HandlerFunc {
	return map[string]http.HandlerFunc{
		"host key": h.ProvisionHostKey, "add a node": h.ProvisionStart, "reset": h.ProvisionReset, "terminal host key": h.NodeTerminalHostKey,
	}
}

func TestEverySSHRouteRefusesBeforeItDials(t *testing.T) {
	cfg := Config{Provisions: provision.NewRegistry(), TerminalEnabled: true}
	h, hst, c := setup(t, cfg)
	hst.plain = true
	for name, handler := range sshRoutes(h) {
		if w := call(handler, nil, `{}`); w.Code != http.StatusBadRequest {
			t.Errorf("%s over plain http: %d %s", name, w.Code, w.Body)
		}
	}
	hst.plain, c.mayNot = false, true
	for name, handler := range sshRoutes(h) {
		if w := call(handler, nil, `{}`); w.Code != http.StatusForbidden {
			t.Errorf("%s without the right: %d %s", name, w.Code, w.Body)
		}
	}
	c.mayNot, hst.noProbe, hst.noTerminal = false, true, true
	for name, handler := range map[string]http.HandlerFunc{"host key": h.ProvisionHostKey, "terminal host key": h.NodeTerminalHostKey} {
		if w := call(handler, nil, `{}`); w.Code != http.StatusTooManyRequests {
			t.Errorf("%s over the limit: %d %s", name, w.Code, w.Body)
		}
	}
	hst.noProbe, hst.noTerminal = false, false
	for name, w := range map[string]*httptest.ResponseRecorder{
		"host key, not JSON": call(h.ProvisionHostKey, nil, `{`), "host key, another port": call(h.ProvisionHostKey, nil, `{"host":"10.0.0.1","port":6379}`),
		"add, not JSON": call(h.ProvisionStart, nil, `{`), "add, no token": call(h.ProvisionStart, nil, `{"node":`+sshMachine("10.0.0.9")+`}`),
		"add, loopback":            call(h.ProvisionStart, nil, `{"node":`+sshMachine("127.0.0.1")+`}`),
		"add, unknown provider":    call(h.ProvisionStart, nil, `{"provider":"rke"}`),
		"add, bad control plane":   call(h.ProvisionStart, nil, `{"node":`+sshMachine("10.0.0.9")+`,"controlPlane":{}}`),
		"add, bad token":           call(h.ProvisionStart, nil, `{"node":`+sshMachine("10.0.0.9")+`,"token":"a b"}`),
		"reset, unknown provider":  call(h.ProvisionReset, nil, `{"provider":"rke"}`),
		"reset, not confirmed":     call(h.ProvisionReset, nil, `{"provider":"k3s","node":`+sshMachine("10.0.0.9")+`}`),
		"terminal key, not JSON":   call(h.NodeTerminalHostKey, nil, `{`),
		"terminal key, not a node": call(h.NodeTerminalHostKey, nil, `{"host":"10.9.9.9"}`),
	} {
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	// an address that isn't allowed gets the one answer every failed probe gets
	if w := call(h.ProvisionHostKey, nil, `{"host":"127.0.0.1"}`); w.Code != http.StatusBadGateway || !strings.Contains(w.Body.String(), "host key") {
		t.Errorf("probe of loopback: %d %s", w.Code, w.Body)
	}
	if got := hst.recorded(); len(got) != 0 {
		t.Errorf("a refused request is on record: %+v", got)
	}
}

func TestProvisioningSwitchedOffSaysSo(t *testing.T) {
	h, _, _ := setup(t, Config{})
	for name, handler := range map[string]http.HandlerFunc{"defaults": h.ProvisionDefaults, "host key": h.ProvisionHostKey,
		"add": h.ProvisionStart, "reset": h.ProvisionReset, "status": h.ProvisionStatus} {
		if w := call(handler, nil, `{}`); w.Code != http.StatusServiceUnavailable {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	if w := call(h.NodeTerminalStatus, nil, ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"enabled":false`) {
		t.Errorf("terminal status: %d %s", w.Code, w.Body)
	}
}

func TestWhatTheWizardIsOffered(t *testing.T) {
	h, _, c := setup(t, Config{Provisions: provision.NewRegistry(), TerminalEnabled: true})
	if w := call(h.ProvisionDefaults, nil, ""); !strings.Contains(w.Body.String(), "https://cluster.example:6443") || !strings.Contains(w.Body.String(), "+k3s1") {
		t.Errorf("defaults: %d %s", w.Code, w.Body)
	}
	if w := call(h.ProvisionOptionsHandler, nil, ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"cnis"`) {
		t.Errorf("options: %d %s", w.Code, w.Body)
	}
	if w := call(h.NodeTerminalStatus, nil, ""); !strings.Contains(w.Body.String(), "10.0.0.5") {
		t.Errorf("terminal status: %d %s", w.Code, w.Body)
	}
	if w := call(h.ProvisionStatus, map[string]string{"id": "nope"}, ""); w.Code != http.StatusNotFound {
		t.Errorf("status of no run: %d", w.Code)
	}
	c.refuse = true
	if w := call(h.NodeTerminalStatus, nil, ""); w.Code != http.StatusForbidden {
		t.Errorf("terminal status, refused: %d %s", w.Code, w.Body)
	}
}

func TestAStartedRunIsOnRecordAndCanBeRead(t *testing.T) {
	// 192.0.2.0/24 is a documentation network: the run can't reach anything
	for action, body := range map[string]string{
		"provision-reset": `{"provider":"k3s","node":` + sshMachine("192.0.2.10") + `,"confirmHost":"192.0.2.10"}`,
		"provision-node":  `{"node":` + sshMachine("192.0.2.10") + `,"token":"K10abcdef0123456789::server:abcdef0123456789","serverUrl":"https://10.0.0.1:6443"}`,
	} {
		h, hst, _ := setup(t, Config{Provisions: provision.NewRegistry()})
		handler := h.ProvisionReset
		if action == "provision-node" {
			handler = h.ProvisionStart
		}
		w := call(handler, nil, body)
		var started machine.Started
		if err := json.Unmarshal(w.Body.Bytes(), &started); w.Code != http.StatusAccepted || err != nil || started.JobID == "" {
			t.Fatalf("%s: %d %s", action, w.Code, w.Body)
		}
		if got := hst.recorded(); len(got) == 0 || got[0] != (record{action, "", "192.0.2.10"}) {
			t.Errorf("%s: recorded %+v", action, got)
		}
		if w := call(h.ProvisionStatus, map[string]string{"id": started.JobID}, ""); w.Code != http.StatusOK {
			t.Errorf("%s status: %d %s", action, w.Code, w.Body)
		}
	}
}

func TestTheTerminalLoginSettlesWhatWillBeDialed(t *testing.T) {
	var refused, closed []string
	h, _, _ := setup(t, Config{TerminalEnabled: true,
		TerminalRefused: func(r string) { refused = append(refused, r) }, TerminalClosed: func(r string) { closed = append(closed, r) }})
	r := httptest.NewRequest("GET", "/x", nil)
	got, err := h.PrepareTerminal(context.Background(), r, []byte(sshMachine("10.0.0.5")))
	if err != nil || got.Address != "10.0.0.5:22" || got.Cols != 80 || got.Rows != 24 || got.AuthType != "password" {
		t.Fatalf("%+v %v", got, err)
	}
	for name, first := range map[string]string{"not JSON": "{", "no login": `{}`, "not a node": sshMachine("10.0.0.6")} {
		if _, err := h.PrepareTerminal(context.Background(), r, []byte(first)); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if _, ok := h.AuthorizeTerminal(httptest.NewRecorder(), r); !ok {
		t.Error("refused")
	}
	h.TerminalRefused(provision.TerminalRate)
	h.TerminalClosed("revoked")
	if len(refused) != 1 || len(closed) != 1 {
		t.Errorf("counted: %v %v", refused, closed)
	}
}

// What a run asks of the cluster: its version, the nodes it has, and whether the new one became ready.
func TestWhatARunAsksOfTheCluster(t *testing.T) {
	_, hst, c := setup(t, Config{})
	cs, ctx := hst.Clientset(), context.Background()
	if v := serverVersionFor(ctx, "kubeadm", cs); v != "v1.35.0+k3s1" {
		t.Errorf("version: %q", v)
	}
	if ids := existingNodes(cs)(ctx); len(ids) != 1 || ids[0].SystemUUID != "abc" {
		t.Errorf("nodes: %+v", ids)
	}
	log := func(string) {}
	if err := waitForNode(cs)(ctx, "node-1", log); err != nil {
		t.Errorf("a ready node: %v", err)
	}
	c.refuse = true
	if err := waitForNode(cs)(ctx, "node-1", log); err == nil || errors.Is(err, context.Canceled) {
		t.Errorf("a refusal is fatal: %v", err)
	}
	if existingNodes(cs)(ctx) != nil || k3sServerVersion(ctx, cs) != "" || serverVersionFor(ctx, "kubeadm", cs) != "" {
		t.Error("a refused list says something")
	}
}
