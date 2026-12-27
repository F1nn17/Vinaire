package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"

	"github.com/f1nn17/vinaire/backend/internal/authn"
	"github.com/f1nn17/vinaire/backend/internal/clusters"
	"github.com/f1nn17/vinaire/backend/internal/originrule"
	"github.com/f1nn17/vinaire/backend/internal/stream"
)

// ---- OriginGuard -----------------------------------------------------------------

func TestOriginGuard(t *testing.T) {
	reached := false
	h := OriginGuard(originrule.Rule{Allowed: []string{"https://vinaire.example.com", "http://localhost:3100"}})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reached = true
	}))
	cases := []struct {
		name    string
		method  string
		path    string
		headers map[string]string
		host    string
		want    int
	}{
		{"cross-site POST", "POST", "/api/v1/clusters", map[string]string{"Origin": "https://evil.example"}, "vinaire.example.com", 403},
		{"cross-site DELETE", "DELETE", "/api/v1/clusters/x", map[string]string{"Origin": "https://evil.example", "Sec-Fetch-Site": "cross-site"}, "vinaire.example.com", 403},
		{"null origin", "POST", "/api/v1/auth/login", map[string]string{"Origin": "null"}, "vinaire.example.com", 403},
		{"cross-site, no Origin", "POST", "/api/v1/x", map[string]string{"Sec-Fetch-Site": "cross-site"}, "vinaire.example.com", 403},
		{"same origin", "POST", "/api/v1/x", map[string]string{"Origin": "https://vinaire.example.com"}, "vinaire.example.com", 200},
		{"same origin by host", "PUT", "/api/v1/x", map[string]string{"Origin": "http://10.0.0.5:8080"}, "10.0.0.5:8080", 200},
		{"allowed origin", "POST", "/api/v1/x", map[string]string{"Origin": "http://localhost:3100"}, "localhost:8080", 200},
		{"allowed origin with a trailing slash", "POST", "/api/v1/x", map[string]string{"Origin": "http://localhost:3100/"}, "localhost:8080", 200},
		{"curl: no browser headers", "POST", "/api/v1/x", nil, "vinaire.example.com", 200},
		{"safe method is never checked", "GET", "/api/v1/x", map[string]string{"Origin": "https://evil.example"}, "vinaire.example.com", 200},
		{"preflight", "OPTIONS", "/api/v1/x", map[string]string{"Origin": "https://evil.example"}, "vinaire.example.com", 200},
		{"port-forward proxy: the sandboxed page itself", "POST", "/proxy/c/ns/pod/8080/save", map[string]string{"Origin": "null"}, "vinaire.example.com", 200},
		{"port-forward proxy: sandboxed page, fetch metadata", "POST", "/proxy/c/ns/pod/8080/save", map[string]string{"Origin": "null", "Sec-Fetch-Site": "cross-site"}, "vinaire.example.com", 200},
		{"port-forward proxy: same origin", "POST", "/proxy/c/ns/pod/8080/save", map[string]string{"Origin": "https://vinaire.example.com", "Sec-Fetch-Site": "same-origin"}, "vinaire.example.com", 200},
		{"port-forward proxy: no browser headers", "POST", "/proxy/c/ns/pod/8080/save", nil, "vinaire.example.com", 200},
		{"port-forward proxy: another site", "POST", "/proxy/c/ns/pod/8080/save", map[string]string{"Origin": "https://evil.example", "Sec-Fetch-Site": "cross-site"}, "vinaire.example.com", 403},
		{"port-forward proxy: another site, old browser", "POST", "/proxy/c/ns/pod/8080/save", map[string]string{"Origin": "https://evil.example"}, "vinaire.example.com", 403},
		{"port-forward proxy: cross-site without Origin", "POST", "/proxy/c/ns/pod/8080/save", map[string]string{"Sec-Fetch-Site": "same-site"}, "vinaire.example.com", 403},
		{"garbage origin", "POST", "/api/v1/x", map[string]string{"Origin": "::::"}, "vinaire.example.com", 403},
	}
	for _, c := range cases {
		reached = false
		r := httptest.NewRequest(c.method, c.path, nil)
		r.Host = c.host
		for k, v := range c.headers {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != c.want || reached != (c.want == 200) {
			t.Errorf("%s: status %d (handler reached=%v), want %d", c.name, w.Code, reached, c.want)
		}
	}
}

// Where the site is https (here: a Secure session cookie), http://<the same host> is refused for writes and for a
// protocol upgrade through /proxy/ (Roadmap Phase 169).
func TestOriginGuardRefusesTheHTTPTwinOfAnHTTPSSite(t *testing.T) {
	h := OriginGuard(originrule.Rule{SecureCookie: true})(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	for _, c := range []struct {
		method, path, origin string
		upgrade              bool
		want                 int
	}{
		{"POST", "/api/v1/x", "https://vinaire.example.com", false, 200},
		{"POST", "/api/v1/x", "http://vinaire.example.com", false, 403},
		{"POST", "/proxy/c/ns/pod/80/save", "http://vinaire.example.com", false, 403},
		{"GET", "/proxy/c/ns/pod/80/ws", "http://vinaire.example.com", true, 403},
		{"GET", "/proxy/c/ns/pod/80/ws", "https://vinaire.example.com", true, 200},
		{"GET", "/api/v1/x", "http://vinaire.example.com", false, 200},
	} {
		r := httptest.NewRequest(c.method, c.path, nil)
		r.Host = "vinaire.example.com"
		r.Header.Set("Origin", c.origin)
		if c.upgrade {
			r.Header.Set("Upgrade", "websocket")
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != c.want {
			t.Errorf("%s %s from %s: %d, want %d", c.method, c.path, c.origin, w.Code, c.want)
		}
		if c.want == 403 && !strings.Contains(w.Body.String(), "over http") {
			t.Errorf("%s %s: the refusal doesn't say why: %q", c.method, c.path, w.Body.String())
		}
	}
}

// ---- a fake Kubernetes API for the permission gate and caller-identity tests ------

type fakeAPI struct {
	srv *httptest.Server
	mu  sync.Mutex
	// allowed: bearer token -> set of "group/resource/verb" it may do
	allowed map[string]map[string]bool
	seen    []string       // Authorization headers of every request
	canned  map[string]any // path -> JSON answered to a GET (tests that need real objects)
	asked   []string       // "group/resource/verb" of every SelfSubjectAccessReview
	// noForward: bearer token -> may not `create pods/portforward` (which every token may until then)
	noForward map[string]bool
	// noReview: every SelfSubjectAccessReview fails
	noReview bool
	deleted  []string // path of every DELETE
	written  []string // "METHOD path" of every POST, PUT and PATCH that is not an access review
	refuse   bool     // every call but an access review is answered 403, as RBAC would
	// handle, when set, answers a request itself (and says so) before anything above: a test that needs a cluster
	// which keeps state, or a connection upgrade. It runs without the lock.
	handle func(http.ResponseWriter, *http.Request) bool
}

func newFakeAPI(t *testing.T) *fakeAPI {
	t.Helper()
	f := &fakeAPI{allowed: map[string]map[string]bool{}}
	f.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		handle := f.handle
		f.mu.Unlock()
		if handle != nil && !strings.HasSuffix(r.URL.Path, "/selfsubjectaccessreviews") && handle(w, r) {
			return
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		auth := r.Header.Get("Authorization")
		f.seen = append(f.seen, auth)
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/selfsubjectaccessreviews") {
			if f.noReview {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			body, _ := io.ReadAll(r.Body)
			var review struct {
				Spec struct {
					ResourceAttributes struct{ Group, Resource, Verb, Subresource string } `json:"resourceAttributes"`
				} `json:"spec"`
			}
			_ = json.Unmarshal(body, &review)
			ra := review.Spec.ResourceAttributes
			key := ra.Group + "/" + ra.Resource + "/" + ra.Verb
			f.asked = append(f.asked, key)
			token := strings.TrimPrefix(auth, "Bearer ")
			allowed := f.allowed[token][key]
			if ra.Subresource == "portforward" {
				allowed = !f.noForward[token]
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"kind": "SelfSubjectAccessReview", "apiVersion": "authorization.k8s.io/v1",
				"status": map[string]any{"allowed": allowed},
			})
			return
		}
		if f.refuse {
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure",
				"reason": "Forbidden", "code": 403, "message": "the cluster says no"})
			return
		}
		if r.Method == http.MethodDelete {
			f.deleted = append(f.deleted, r.URL.Path)
			_ = json.NewEncoder(w).Encode(map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Success"})
			return
		}
		if r.Method == http.MethodPost || r.Method == http.MethodPut || r.Method == http.MethodPatch {
			f.written = append(f.written, r.Method+" "+r.URL.Path)
			// what was canned for "METHOD path", else what was sent (the API answers a create with the object)
			if v, ok := f.canned[r.Method+" "+r.URL.Path]; ok {
				_ = json.NewEncoder(w).Encode(v)
				return
			}
			if body, _ := io.ReadAll(r.Body); r.Method != http.MethodPatch && json.Valid(body) {
				_, _ = w.Write(body)
				return
			}
		}
		if v, ok := f.canned[r.URL.Path]; ok && r.Method == http.MethodGet {
			_ = json.NewEncoder(w).Encode(v)
			return
		}
		// anything else (a metrics or gateway call): an empty list
		_ = json.NewEncoder(w).Encode(map[string]any{"kind": "List", "apiVersion": "v1", "items": []any{}})
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeAPI) grant(token string, rights ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.allowed[token] = map[string]bool{}
	for _, r := range rights {
		f.allowed[token][r] = true
	}
}

type harness struct {
	api  *fakeAPI
	h    *Handler
	mgr  *authn.Manager
	home *clusters.Entry
}

func newHarness(t *testing.T, mode string) *harness {
	t.Helper()
	f := newFakeAPI(t)
	cfg := &rest.Config{Host: f.srv.URL, BearerToken: "backend-token", TLSClientConfig: rest.TLSClientConfig{Insecure: true}}
	cfg.ContentType = "application/json" // client-go speaks protobuf by default; the fake API reads JSON
	entry, err := clusters.EntryFromRESTConfig("home", cfg, "")
	if err != nil {
		t.Fatal(err)
	}
	reg := clusters.NewRegistry()
	reg.Add(entry)
	mgr, err := authn.NewManager(context.Background(), authn.ManagerConfig{AuthMode: mode, CookieSameSite: "strict"})
	if err != nil {
		t.Fatal(err)
	}
	for _, tok := range []string{"admin", "viewer"} {
		_ = mgr.Sessions.Create(&authn.Session{ID: "sess-" + tok, K8sToken: tok, ExpiresAt: time.Now().Add(time.Hour)})
	}
	h := NewHandler(reg, mgr, ObservabilityConfig{})
	h.Guard = stream.Guard // as main wires it
	return &harness{api: f, h: h, mgr: mgr, home: entry}
}

// call runs handler as the logged-in `token` ("" = no cookie) through the real auth middleware.
func (hs *harness) call(handler http.HandlerFunc, method, token string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "/x", strings.NewReader("{}"))
	if token != "" {
		r.AddCookie(&http.Cookie{Name: "vinaire_session", Value: "sess-" + token})
	}
	w := httptest.NewRecorder()
	hs.mgr.Middleware(handler).ServeHTTP(w, r)
	return w
}

// ---- the permission gate on Vinaire's own configuration -------------------------------

func TestVinaireGateAllowsOnlyThoseWhoWereGranted(t *testing.T) {
	hs := newHarness(t, "token")
	hs.api.grant("admin", "vinaire.io/clusters/create", "vinaire.io/clusters/update", "vinaire.io/clusters/delete",
		"vinaire.io/gitops/create", "vinaire.io/gitops/update", "vinaire.io/gitops/delete", "vinaire.io/audit/get",
		"vinaire.io/auth/get", "vinaire.io/auth/create", "vinaire.io/auth/update", "vinaire.io/auth/delete")
	hs.api.grant("viewer", "/pods/list") // can do things in the cluster, but not change Vinaire

	gated := map[string]http.HandlerFunc{
		"add cluster":          hs.h.ClusterAdmin().AddCluster,
		"import kubeconfig":    hs.h.ClusterAdmin().ImportKubeconfig,
		"discover clusters":    hs.h.ClusterAdmin().DiscoverClusters,
		"add discovered":       hs.h.ClusterAdmin().AddDiscoveredCluster,
		"set cluster type":     hs.h.ClusterAdmin().SetClusterType,
		"remove cluster":       hs.h.ClusterAdmin().RemoveCluster,
		"ssh import":           hs.h.ClusterAdmin().ClusterSSHStart("import"),
		"ssh create":           hs.h.ClusterAdmin().ClusterSSHStart("create"),
		"gitops mode":          hs.h.GitOpsSetMode,
		"gitops add source":    hs.h.GitOpsAddSource,
		"gitops remove source": hs.h.GitOpsRemoveSource,
		"gitops sync source":   hs.h.GitOpsSyncSource,
		"audit viewer":         hs.h.AuditLog,
		"audit verify":         hs.h.AuditVerify,
		"rotate credentials":   hs.h.ClusterAdmin().RotateClusterCredentials,
		"sessions list":        hs.h.SignIn().Sessions,
		"session revoke":       hs.h.SignIn().RevokeSession,
		"keycloak status":      hs.h.SignIn().KeycloakStatus,
		"keycloak setup":       hs.h.SignIn().KeycloakSetup,
		"keycloak theme check": hs.h.SignIn().KeycloakThemeCheck,
		"keycloak login theme": hs.h.SignIn().KeycloakLoginTheme,
		"keycloak token login": hs.h.SignIn().KeycloakTokenLogin,
		"keycloak disable":     hs.h.SignIn().KeycloakDisable,
	}
	for name, handler := range gated {
		w := hs.call(handler, "POST", "viewer")
		if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "vinaire.io") {
			t.Errorf("%s as an ordinary user: %d %s", name, w.Code, w.Body)
		}
		if w := hs.call(handler, "POST", ""); w.Code != http.StatusUnauthorized {
			t.Errorf("%s with no session: %d", name, w.Code)
		}
		// the administrator gets past the gate (whatever the handler then says about the empty body)
		if w := hs.call(handler, "POST", "admin"); w.Code == http.StatusForbidden || w.Code == http.StatusUnauthorized {
			t.Errorf("%s as the granted administrator was refused: %d %s", name, w.Code, w.Body)
		}
	}

	// the right asked about is the specific one for the action
	hs.api.mu.Lock()
	asked := strings.Join(hs.api.asked, " ")
	hs.api.mu.Unlock()
	for _, want := range []string{"vinaire.io/clusters/create", "vinaire.io/clusters/update", "vinaire.io/clusters/delete", "vinaire.io/gitops/create", "vinaire.io/gitops/delete"} {
		if !strings.Contains(asked, want) {
			t.Errorf("never asked the cluster about %s", want)
		}
	}
	// one right isn't another: cluster-add permission doesn't open GitOps
	hs.api.grant("viewer", "vinaire.io/clusters/create")
	if w := hs.call(hs.h.GitOpsAddSource, "POST", "viewer"); w.Code != http.StatusForbidden {
		t.Errorf("clusters.create must not imply gitops.create: %d", w.Code)
	}
}

func TestVinaireGateIsOffOnlyWithoutLogin(t *testing.T) {
	hs := newHarness(t, "disabled") // local development: no caller identity at all
	r := httptest.NewRequest("POST", "/x", nil)
	w := httptest.NewRecorder()
	hs.mgr.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !hs.h.requireVinaireRight(w, r, "clusters", "create") {
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})).ServeHTTP(w, r)
	if w.Code != http.StatusNoContent {
		t.Errorf("disabled auth mode must pass the gate: %d", w.Code)
	}
}

// ---- optional clients act as the caller -----------------------------------------------

func TestMetricsAndGatewayClientsUseTheCallersToken(t *testing.T) {
	hs := newHarness(t, "token")
	r := httptest.NewRequest("GET", "/x", nil)
	r.AddCookie(&http.Cookie{Name: "vinaire_session", Value: "sess-viewer"})
	var metricsOK, gatewayOK bool
	hs.mgr.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mc := hs.h.metricsFor(r, hs.home)
		gc := hs.h.gatewayFor(r, hs.home)
		metricsOK, gatewayOK = mc != nil, gc != nil
		if mc != nil {
			_, _ = mc.MetricsV1beta1().NodeMetricses().List(r.Context(), metav1.ListOptions{})
		}
		if gc != nil {
			_, _ = gc.GatewayV1().Gateways("").List(r.Context(), metav1.ListOptions{})
		}
	})).ServeHTTP(httptest.NewRecorder(), r)
	if !metricsOK || !gatewayOK {
		t.Fatalf("clients not built (metrics=%v gateway=%v)", metricsOK, gatewayOK)
	}
	hs.api.mu.Lock()
	defer hs.api.mu.Unlock()
	if len(hs.api.seen) == 0 {
		t.Fatal("no request reached the API")
	}
	for _, auth := range hs.api.seen {
		if auth != "Bearer viewer" {
			t.Errorf("a request used %q instead of the caller's own token — it would bypass the caller's RBAC", auth)
		}
	}
}

// With a SameSite=None cookie the sandboxed page's "null" origin can't be told from a hostile frame: refused on /proxy/ too.
func TestOriginGuardRefusesNullProxyOriginWhenTheCookieIsSameSiteNone(t *testing.T) {
	h := OriginGuard(originrule.Rule{}, WithoutNullProxyOrigin())(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	r := httptest.NewRequest("POST", "/proxy/c/ns/pod/8080/save", nil)
	r.Host = "vinaire.example.com"
	r.Header.Set("Origin", "null")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusForbidden {
		t.Fatalf("status %d, want 403", w.Code)
	}
}

// "Origin: null" on /proxy/ from a sibling subdomain's frame is refused, with or without forwarded apps on their own
// hosts (Roadmap Phase 170). The sandboxed proxied page's own requests are "cross-site" to the browser and still pass.
func TestOriginGuardRefusesASiblingsNullOriginOnProxy(t *testing.T) {
	h := OriginGuard(originrule.Rule{SecureCookie: true})(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	for name, c := range map[string]struct {
		method, site string
		want         int
	}{
		"a sibling's form":                  {"POST", "same-site", 403},
		"a sibling's delete":                {"DELETE", "same-site", 403},
		"the sandboxed page's form":         {"POST", "cross-site", 200},
		"the sandboxed page's preflight":    {"OPTIONS", "cross-site", 200},
		"the sandboxed page's write":        {"PUT", "cross-site", 200},
		"a browser without fetch metadata":  {"POST", "", 200},
		"same-origin with no referrer sent": {"POST", "same-origin", 200},
	} {
		r := httptest.NewRequest(c.method, "/proxy/c/ns/pod/8080/save", nil)
		r.Header.Set("Origin", "null")
		if c.site != "" {
			r.Header.Set("Sec-Fetch-Site", c.site)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != c.want {
			t.Errorf("%s: status %d, want %d", name, w.Code, c.want)
		}
	}
}
