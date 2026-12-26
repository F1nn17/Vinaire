package clusteradmin

// The area alone, over two API servers that only answer HTTP and a host that keeps what it is told: what is saved, what
// goes live, what is refused and what is put on record. That the right asked for is checked against the cluster as the
// caller, that credentials need TLS and that a record names the person is internal/api's test (security_test.go,
// rotate_test.go, configsync_test.go, audit_actions_test.go).

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/f1nn17/vinaire/backend/internal/clusters"
	"github.com/f1nn17/vinaire/backend/internal/provision"
)

// apiServer answers /version, the UID of kube-system and a yes to every access review.
func apiServer(t *testing.T, uid string) *httptest.Server {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		reply := func(v any) { _ = json.NewEncoder(w).Encode(v) }
		switch r.URL.Path {
		case "/version":
			reply(map[string]any{"major": "1", "minor": "35", "gitVersion": "v1.35.0+k3s1"})
		case "/api/v1/namespaces/kube-system":
			reply(map[string]any{"apiVersion": "v1", "kind": "Namespace", "metadata": map[string]any{"name": "kube-system", "uid": uid}})
		case "/apis/authorization.k8s.io/v1/selfsubjectaccessreviews":
			reply(map[string]any{"kind": "SelfSubjectAccessReview", "apiVersion": "authorization.k8s.io/v1", "status": map[string]any{"allowed": true}})
		default:
			reply(map[string]any{"kind": "List", "apiVersion": "v1", "items": []any{}})
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func ca(s *httptest.Server) string {
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: s.Certificate().Raw}))
}

func kubeconfig(s *httptest.Server) string {
	return fmt.Sprintf(`apiVersion: v1
kind: Config
current-context: edge
contexts: [{name: edge, context: {cluster: c, user: u}}]
clusters: [{name: c, cluster: {server: %q, certificate-authority-data: %s}}]
users: [{name: u, user: {token: KUBECONFIG-TOKEN}}]
`, s.URL, base64.StdEncoding.EncodeToString([]byte(ca(s))))
}

type host struct {
	mayNot, plain bool
	home          *rest.Config
	mu            sync.Mutex
	rights        []string
	audited       []string
}

func (h *host) RequireRight(w http.ResponseWriter, _ *http.Request, resource, verb string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.rights = append(h.rights, resource+"/"+verb)
	if h.mayNot {
		w.WriteHeader(http.StatusForbidden)
		return false
	}
	return true
}
func (h *host) SecureTransport(w http.ResponseWriter, _ *http.Request) bool {
	if h.plain {
		w.WriteHeader(http.StatusBadRequest)
		return false
	}
	return true
}
func (h *host) Clientset(http.ResponseWriter, *http.Request) (*kubernetes.Clientset, bool) {
	return kubernetes.NewForConfigOrDie(h.home), true
}
func (h *host) Owner(*http.Request) string  { return "owner" }
func (h *host) Warn(string, string, ...any) {}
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

type store struct {
	mu     sync.Mutex
	list   []clusters.StoredCluster
	broken bool
}

func (s *store) Load(context.Context) ([]clusters.StoredCluster, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.broken {
		return nil, errors.New("the store is down")
	}
	return append([]clusters.StoredCluster(nil), s.list...), nil
}
func (s *store) Save(_ context.Context, l []clusters.StoredCluster) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.broken {
		return errors.New("the store is down")
	}
	s.list = append([]clusters.StoredCluster(nil), l...)
	return nil
}
func (s *store) Kind() string    { return "memory" }
func (s *store) Encrypted() bool { return true }

func area(t *testing.T) (*Handler, *host, *store, *httptest.Server) {
	t.Helper()
	home, edge := apiServer(t, "home-uid"), apiServer(t, "edge-uid")
	cfg := &rest.Config{Host: home.URL, BearerToken: "backend-token", TLSClientConfig: rest.TLSClientConfig{CAData: []byte(ca(home))}}
	cfg.ContentType = "application/json"
	entry, err := clusters.EntryFromRESTConfig("home", cfg, "")
	if err != nil {
		t.Fatal(err)
	}
	reg := clusters.NewRegistry()
	entry.Removable = false // the deployment's own
	reg.Add(entry)
	t.Cleanup(func() {
		for _, n := range reg.Names() {
			reg.Remove(n)
		}
	})
	h, s := &host{home: cfg}, &store{}
	return New(h, Config{Registry: reg, Store: s, Provisions: provision.NewRegistry(), Now: time.Now, State: &State{}}), h, s, edge
}

func call(fn http.HandlerFunc, method string, body any, params ...string) *httptest.ResponseRecorder {
	raw, isString := body.(string)
	if !isString {
		b, _ := json.Marshal(body)
		raw = string(b)
	}
	r := httptest.NewRequest(method, "/x", strings.NewReader(raw))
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

func TestAClusterIsAddedRotatedRetypedAndRemoved(t *testing.T) {
	h, host, s, edge := area(t)
	forgot := ""
	h.cfg.ForgetCluster = func(_ context.Context, name string) { forgot = name }
	add := map[string]string{"name": "edge", "server": edge.URL, "token": "OLD-TOKEN", "caData": ca(edge)}
	w := call(h.AddCluster, "POST", add)
	want(t, w, 200, "add")
	if strings.Contains(w.Body.String(), "OLD-TOKEN") {
		t.Errorf("the answer carries the token: %s", w.Body)
	}
	want(t, call(h.AddCluster, "POST", add), 409, "the same name")
	add["name"] = "again"
	want(t, call(h.AddCluster, "POST", add), 409, "the same cluster")
	want(t, call(h.ListClusters, "GET", ""), 200, "list")
	want(t, call(h.ClusterManagementInfo, "GET", ""), 200, "management")
	want(t, call(h.SetClusterType, "PUT", map[string]string{"type": "kind"}, "name", "edge"), 200, "type")
	want(t, call(h.SetClusterType, "PUT", map[string]string{"type": "nope"}, "name", "edge"), 400, "unknown type")
	want(t, call(h.SetClusterType, "PUT", map[string]string{"type": "kind"}, "name", "none"), 404, "no such cluster")
	want(t, call(h.RotateClusterCredentials, "PUT", map[string]string{"token": "NEW-TOKEN"}, "name", "edge"), 200, "rotate")
	if s.list[0].Token != "NEW-TOKEN" || s.list[0].Type != "kind" {
		t.Errorf("saved: %+v", s.list)
	}
	want(t, call(h.RotateClusterCredentials, "PUT", map[string]string{}, "name", "edge"), 400, "no token")
	want(t, call(h.RotateClusterCredentials, "PUT", map[string]string{"token": "x"}, "name", "home"), 404, "the deployment's own")
	want(t, call(h.RemoveCluster, "DELETE", "", "name", "home"), 400, "remove the deployment's own")
	want(t, call(h.RemoveCluster, "DELETE", "", "name", "none"), 404, "no such cluster")
	want(t, call(h.RemoveCluster, "DELETE", "", "name", "edge"), 200, "remove")
	if len(s.list) != 0 || forgot != "edge" {
		t.Errorf("saved %v, forgot %q", s.list, forgot)
	}
	for _, a := range []string{"add_cluster", "set_cluster_type", "rotate-cluster-credentials", "remove_cluster"} {
		if !host.recorded(a) {
			t.Errorf("no %q record in %v", a, host.audited)
		}
	}
}

func TestAKubeconfigIsPreviewedAndImported(t *testing.T) {
	h, _, s, edge := area(t)
	kc := kubeconfig(edge)
	w := call(h.PreviewKubeconfig, "POST", map[string]string{"kubeconfig": kc})
	want(t, w, 200, "preview")
	if strings.Contains(w.Body.String(), "KUBECONFIG-TOKEN") {
		t.Errorf("the preview carries the credential: %s", w.Body)
	}
	want(t, call(h.PreviewKubeconfig, "POST", map[string]string{"kubeconfig": " "}), 400, "nothing pasted")
	want(t, call(h.PreviewKubeconfig, "POST", map[string]string{"kubeconfig": "{"}), 400, "not a kubeconfig")
	want(t, call(h.PreviewKubeconfig, "POST", map[string]string{"kubeconfig": kc, "context": "none"}), 200, "a context that isn't there")
	want(t, call(h.ImportKubeconfig, "POST", "{"), 400, "not JSON")
	want(t, call(h.ImportKubeconfig, "POST", map[string]string{"kubeconfig": kc, "context": "none"}), 400, "no such context")
	s.broken = true
	want(t, call(h.ImportKubeconfig, "POST", map[string]string{"kubeconfig": kc}), 500, "a store that is down")
	s.broken = false
	want(t, call(h.ImportKubeconfig, "POST", map[string]string{"kubeconfig": kc}), 200, "import")
	want(t, call(h.RotateClusterCredentials, "PUT", map[string]string{"token": "x"}, "name", "edge"), 409, "a kubeconfig's credential")
	want(t, call(h.DiscoverClusters, "GET", ""), 200, "discover")
	want(t, call(h.AddDiscoveredCluster, "POST", `{}`), 400, "no candidate")
	want(t, call(h.AddDiscoveredCluster, "POST", map[string]string{"id": "none"}), 404, "no such candidate")
}

func TestWhatAChangeOfTheRegistryAsksForFirst(t *testing.T) {
	h, host, s, _ := area(t)
	host.mayNot = true
	for name, route := range map[string]struct {
		fn    http.HandlerFunc
		right string
	}{
		"add": {h.AddCluster, "clusters/create"}, "import": {h.ImportKubeconfig, "clusters/create"}, "discover": {h.DiscoverClusters, "clusters/create"},
		"add discovered": {h.AddDiscoveredCluster, "clusters/create"}, "type": {h.SetClusterType, "clusters/update"},
		"rotate": {h.RotateClusterCredentials, "clusters/update"}, "remove": {h.RemoveCluster, "clusters/delete"},
		"ssh import": {h.ClusterSSHStart(provision.ModeImport), "clusters/create"}, "ssh create": {h.ClusterSSHStart(provision.ModeCreate), "clusters/create"},
	} {
		host.rights = nil
		want(t, call(route.fn, "POST", `{}`), 403, name)
		if !slices.Equal(host.rights, []string{route.right}) {
			t.Errorf("%s asked for %v, want %s", name, host.rights, route.right)
		}
	}
	host.mayNot, host.plain = false, true
	for name, fn := range map[string]http.HandlerFunc{
		"add": h.AddCluster, "import": h.ImportKubeconfig, "preview": h.PreviewKubeconfig, "ssh": h.ClusterSSHStart(provision.ModeImport),
	} {
		want(t, call(fn, "POST", `{}`), 400, name+" over plain http")
	}
	if len(s.list) != 0 || len(host.audited) != 0 {
		t.Errorf("a refused caller changed something: %v %v", s.list, host.audited)
	}
}

func TestWithoutAStoreTheRegistryCannotChange(t *testing.T) {
	h, _, _, edge := area(t)
	h.cfg.Store = nil
	want(t, call(h.ClusterManagementInfo, "GET", ""), 200, "management")
	want(t, call(h.AddCluster, "POST", map[string]string{"name": "edge", "server": edge.URL, "token": "t"}), 503, "add")
	want(t, call(h.RemoveCluster, "DELETE", "", "name", "home"), 503, "remove")
	want(t, call(h.ClusterSSHStart(provision.ModeImport), "POST", `{}`), 503, "ssh")
	if !h.ReconcileClusters(context.Background()) {
		t.Error("no store is nothing to read, not a failure")
	}
}

type sshServer struct{ kubeconfig string }

func (s sshServer) Run(context.Context, string, func(string)) error { return nil }
func (s sshServer) Capture(context.Context, string) (string, error) { return s.kubeconfig, nil }
func (s sshServer) Close() error                                    { return nil }

func TestAClusterIsReadOverSSH(t *testing.T) {
	h, host, s, edge := area(t)
	h.cfg.SSHDial = func(context.Context, string, provision.Credentials, string) (provision.Runner, error) {
		return sshServer{kubeconfig(edge)}, nil
	}
	start := h.ClusterSSHStart(provision.ModeImport)
	node := map[string]any{"host": "192.0.2.10", "username": "root", "auth": map[string]string{"type": "password", "password": "pw"},
		"hostKeyFingerprint": "SHA256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"}
	req := func(change map[string]any) map[string]any {
		body := map[string]any{"name": "edge", "node": node, "provider": "k3s", "serverUrl": edge.URL}
		for k, v := range change {
			body[k] = v
		}
		return body
	}
	for name, change := range map[string]map[string]any{
		"unknown field": {"x": 1}, "unknown provider": {"provider": "none"}, "no node": {"node": map[string]any{}},
		"bad name": {"name": "a b"}, "bad address": {"address": "a_b"}, "bad url": {"serverUrl": "ftp://x"},
		"bad version": {"version": "1; rm"}, "bad type": {"type": "none"},
	} {
		want(t, call(start, "POST", req(change)), 400, name)
	}
	want(t, call(start, "POST", req(map[string]any{"name": "home"})), 409, "a name that is taken")
	want(t, call(h.ClusterSSHStart(provision.ModeCreate), "POST", req(map[string]any{"provider": "kubeadm", "kubeadm": map[string]string{"minor": "0.1"}})), 400, "bad kubeadm")
	if len(host.audited) != 0 {
		t.Fatalf("a refused request is on record: %v", host.audited)
	}
	want(t, call(start, "POST", req(map[string]any{"address": "edge.example"})), 202, "start")
	for end := time.Now().Add(10 * time.Second); !host.recorded("provision-cluster-succeeded"); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("no record: %v", host.audited)
		}
	}
	saved, _ := s.Load(context.Background())
	if len(saved) != 1 || saved[0].Name != "edge" || saved[0].SSHHostKey == "" {
		t.Errorf("saved: %+v", saved)
	}
}

func TestAHostnameIsChecked(t *testing.T) {
	for name, ok := range map[string]bool{"a.example": true, "a-1": true, "": false, "-a": false, "a-": false, "a..b": false, "a_b": false,
		strings.Repeat("a", 64): false, strings.Repeat("a.", 127): false} {
		if validHostname(name) != ok {
			t.Errorf("%q: %v", name, !ok)
		}
	}
}

func TestTheRegistryFollowsTheSavedOne(t *testing.T) {
	h, _, s, edge := area(t)
	ctx := context.Background()
	sc := clusters.StoredCluster{Name: "edge", Server: edge.URL, Token: "t1", CAData: ca(edge)}
	s.list = []clusters.StoredCluster{sc}
	if !h.ReconcileClusters(ctx) {
		t.Fatal("read")
	}
	first, ok := h.cfg.Registry.Get("edge")
	if !ok {
		t.Fatal("a cluster saved elsewhere did not appear")
	}
	s.list[0].Type = "kind"
	h.ReconcileClusters(ctx)
	if e, _ := h.cfg.Registry.Get("edge"); e != first || e.Type() != "kind" {
		t.Error("a type change must not rebuild the entry")
	}
	s.list[0].Token = "t2"
	h.ReconcileClusters(ctx)
	if e, _ := h.cfg.Registry.Get("edge"); e == first || e.RESTConfig.BearerToken != "t2" {
		t.Error("a replaced credential must rebuild the entry")
	}

	// saved details that can't be applied: the old entry stays, for at most MaxStaleness
	now := time.Now()
	h.cfg.Now = func() time.Time { return now }
	h.cfg.MaxStaleness = time.Minute
	s.list[0] = clusters.StoredCluster{Name: "edge", Server: edge.URL, Kubeconfig: "{"}
	h.ReconcileClusters(ctx)
	if _, ok := h.cfg.Registry.Get("edge"); !ok {
		t.Fatal("dropped at once")
	}
	now = now.Add(2 * time.Minute)
	h.ReconcileClusters(ctx)
	if _, ok := h.cfg.Registry.Get("edge"); ok {
		t.Error("still running past the limit")
	}

	s.list[0] = sc
	h.ReconcileClusters(ctx)
	s.broken = true
	if h.ReconcileClusters(ctx) {
		t.Error("a store that can't be read is not fresh")
	}
	if _, ok := h.cfg.Registry.Get("edge"); !ok {
		t.Error("an unreadable store must not wipe the registry")
	}
	s.broken, s.list = false, nil
	h.ReconcileClusters(ctx)
	if _, ok := h.cfg.Registry.Get("edge"); ok {
		t.Error("a cluster removed elsewhere is still here")
	}
	if _, ok := h.cfg.Registry.Get("home"); !ok {
		t.Error("the deployment's own cluster was dropped")
	}
}
