package signin

// The area alone, over a Keycloak that only answers HTTP and a host that keeps what it is told: what each route answers,
// what it refuses before it acts, what is saved and what is put on record. That the right asked for is checked against the
// cluster as the caller, that credentials need TLS and that a record names the person is internal/api's test
// (security_test.go, keycloak_test.go, audit_actions_test.go).

import (
	"context"
	"encoding/json"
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
	"k8s.io/client-go/kubernetes/fake"

	"github.com/f1nn17/vinaire/backend/internal/authn"
	"github.com/f1nn17/vinaire/backend/internal/clusters"
	"github.com/f1nn17/vinaire/backend/internal/oidcbroker"
	"github.com/f1nn17/vinaire/backend/internal/trustedproxy"
)

type host struct {
	mayNot, plain bool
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
func (h *host) CallerName(*http.Request) string { return "ann" }
func (h *host) Warn(string, string, ...any)     {}
func (h *host) Audit(_ *http.Request, action, _, _ string, _ ...any) {
	h.AuditBackground(action, "", "", nil)
}
func (h *host) AuditBackground(action, _, _ string, _ map[string]any) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.audited = append(h.audited, action)
}

type docs struct {
	mu        sync.Mutex
	saved     map[string][]byte
	encrypted bool
	broken    bool
}

func newDocs() *docs { return &docs{saved: map[string][]byte{}, encrypted: true} }

func (d *docs) Load(context.Context) ([]clusters.StoredCluster, error) { return nil, nil }
func (d *docs) Save(context.Context, []clusters.StoredCluster) error   { return nil }
func (d *docs) Kind() string                                           { return "fake" }
func (d *docs) Encrypted() bool                                        { return d.encrypted }
func (d *docs) LoadDoc(_ context.Context, name string) ([]byte, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.broken {
		return nil, errors.New("the store is down")
	}
	return d.saved[name], nil
}
func (d *docs) SaveDoc(_ context.Context, name string, plain []byte) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.broken {
		return errors.New("the store is down")
	}
	d.saved[name] = append([]byte(nil), plain...)
	return nil
}

// keycloakServer has the admin API, a client secret and OIDC discovery.
func keycloakServer(t *testing.T) *httptest.Server {
	var srv *httptest.Server
	var mu sync.Mutex
	clients := map[string]map[string]any{}
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.URL.Path == "/realms/master/protocol/openid-connect/token":
			_ = r.ParseForm()
			if r.Form.Get("password") != "kc-admin-pass" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"access_token":"t"}`))
		case r.URL.Path == "/realms/vinaire/.well-known/openid-configuration":
			_, _ = fmt.Fprintf(w, `{"issuer":%q,"authorization_endpoint":%q,"token_endpoint":%q,"jwks_uri":%q}`,
				srv.URL+"/realms/vinaire", srv.URL+"/auth", srv.URL+"/token", srv.URL+"/jwks")
		case r.Method == "POST" && r.URL.Path == "/admin/realms":
			w.WriteHeader(http.StatusCreated)
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/clients"):
			var out []map[string]any
			if c, ok := clients[r.URL.Query().Get("clientId")]; ok {
				out = append(out, c)
			}
			_ = json.NewEncoder(w).Encode(out)
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/clients"):
			var b map[string]any
			_ = json.NewDecoder(r.Body).Decode(&b)
			b["id"] = "cid"
			clients[b["clientId"].(string)] = b
			w.Header().Set("Location", r.URL.Path+"/cid")
			w.WriteHeader(http.StatusCreated)
		case strings.HasSuffix(r.URL.Path, "/client-secret"):
			_, _ = w.Write([]byte(`{"value":"SUPER-SECRET-CLIENT-VALUE"}`))
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/clients/cid"):
			_ = json.NewEncoder(w).Encode(clients["vinaire"])
		case r.Method == "PUT":
			w.WriteHeader(http.StatusNoContent)
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/users"):
			w.WriteHeader(http.StatusCreated)
		case r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/admin/realms/"):
			_, _ = w.Write([]byte(`{"realm":"vinaire"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func area(t *testing.T, mode string) (*Handler, *host, *docs) {
	t.Helper()
	mgr, err := authn.NewManager(context.Background(), authn.ManagerConfig{AuthMode: mode, CookieSameSite: "strict"})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"admin", "viewer"} {
		_ = mgr.Sessions.Create(&authn.Session{ID: "sess-" + name, K8sToken: name, ExpiresAt: time.Now().Add(time.Hour)})
	}
	h, d := &host{}, newDocs()
	return New(h, Config{Auth: mgr, Docs: d, AllowInsecure: true, BrokerClientset: fake.NewSimpleClientset(), BrokerNamespace: "vinaire-users",
		BrokerTTL: time.Hour, GroupRolesEnabled: true, RolePrefix: "vinaire", State: &State{}}), h, d
}

// call runs fn as the session "sess-admin" through the real auth middleware.
func call(h *Handler, fn http.HandlerFunc, method, body string, params ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "/x", strings.NewReader(body))
	r.Header.Set("Origin", "https://vinaire.example.com")
	r.AddCookie(&http.Cookie{Name: "vinaire_session", Value: "sess-admin"})
	rctx := chi.NewRouteContext()
	for i := 0; i+1 < len(params); i += 2 {
		rctx.URLParams.Add(params[i], params[i+1])
	}
	r = r.WithContext(context.WithValue(r.Context(), chi.RouteCtxKey, rctx))
	w := httptest.NewRecorder()
	h.cfg.Auth.Middleware(fn).ServeHTTP(w, r)
	return w
}

func want(t *testing.T, w *httptest.ResponseRecorder, code int, what string) {
	t.Helper()
	if w.Code != code {
		t.Fatalf("%s: %d %s, want %d", what, w.Code, w.Body, code)
	}
}

func setupBody(kc string) string {
	return `{"keycloakUrl":"` + kc + `","adminUser":"admin","adminPassword":"kc-admin-pass","user":"alice","userEmail":"alice@example.com","userPassword":"alice-password-1","allowTokenLogin":true,"backchannelLogout":true}`
}

func TestKeycloakIsSetUpReadChangedAndForgotten(t *testing.T) {
	h, host, d := area(t, "token")
	kc := keycloakServer(t)

	want(t, call(h, h.KeycloakThemeCheck, "GET", ""), 200, "theme check before the setup")
	want(t, call(h, h.KeycloakLoginTheme, "POST", `{}`), 409, "login theme before the setup")
	want(t, call(h, h.KeycloakTokenLogin, "PUT", `{"allow":false}`), 409, "token login before the setup")
	want(t, call(h, h.KeycloakSetup, "POST", `{"unknown":1}`), 400, "unknown field")
	want(t, call(h, h.KeycloakSetup, "POST", strings.Replace(setupBody(kc.URL), "kc-admin-pass", "wrong", 1)), 401, "wrong password")

	w := call(h, h.KeycloakSetup, "POST", setupBody(kc.URL))
	want(t, w, 200, "setup")
	if strings.Contains(w.Body.String(), "SUPER-SECRET") {
		t.Errorf("the answer carries the client secret: %s", w.Body)
	}
	if oidc, _ := h.cfg.Auth.SignInMethods(); !oidc {
		t.Fatal("sign-in is not on")
	}
	w = call(h, h.KeycloakStatus, "GET", "")
	want(t, w, 200, "status")
	if !strings.Contains(w.Body.String(), `"setUpBy":"ann"`) || strings.Contains(w.Body.String(), "SUPER-SECRET") {
		t.Errorf("status: %s", w.Body)
	}
	want(t, call(h, h.KeycloakThemeCheck, "GET", ""), 200, "theme check")
	call(h, h.KeycloakLoginTheme, "POST", `{"adminUser":"admin","adminPassword":"wrong"}`)
	call(h, h.KeycloakLoginTheme, "POST", `{"adminUser":"admin","adminPassword":"kc-admin-pass"}`)
	want(t, call(h, h.KeycloakTokenLogin, "PUT", `nonsense`), 400, "token login body")
	want(t, call(h, h.KeycloakTokenLogin, "PUT", `{"allow":false}`), 200, "token login off")

	// a restart: the saved sign-in comes back
	h.cfg.Auth.DisableOIDC()
	h.RestoreOIDC(context.Background())
	if oidc, token := h.cfg.Auth.SignInMethods(); !oidc || token {
		t.Errorf("after a restart: oidc=%v token=%v", oidc, token)
	}
	// back-channel logout: a token that isn't one
	want(t, call(h, h.BackchannelLogout, "POST", ""), 400, "back-channel logout without a token")

	want(t, call(h, h.KeycloakDisable, "DELETE", ""), 200, "disable")
	if string(d.saved[authDocName]) != "null" {
		t.Errorf("the saved settings: %s", d.saved[authDocName])
	}
	if !h.ReconcileOIDC(context.Background()) {
		t.Error("nothing saved is not a failure")
	}
	for _, a := range []string{"keycloak-setup-failed", "keycloak-setup", "keycloak-login-theme-failed", "keycloak-token-login", "keycloak-disable"} {
		if !slices.Contains(host.audited, a) {
			t.Errorf("no %q record in %v", a, host.audited)
		}
	}
}

func TestEveryRouteAsksForItsRightFirst(t *testing.T) {
	h, host, d := area(t, "token")
	host.mayNot = true
	routes := map[string]struct {
		fn    http.HandlerFunc
		right string
	}{
		"status": {h.KeycloakStatus, "auth/get"}, "setup": {h.KeycloakSetup, "auth/create"}, "theme check": {h.KeycloakThemeCheck, "auth/get"},
		"login theme": {h.KeycloakLoginTheme, "auth/update"}, "token login": {h.KeycloakTokenLogin, "auth/update"},
		"disable": {h.KeycloakDisable, "auth/delete"}, "group rules": {h.GroupRolesGet, "auth/get"}, "save group rules": {h.GroupRolesPut, "auth/update"},
		"sessions": {h.Sessions, "auth/get"}, "revoke": {h.RevokeSession, "auth/delete"},
	}
	for name, route := range routes {
		host.rights = nil
		want(t, call(h, route.fn, "POST", `{}`), 403, name)
		if !slices.Equal(host.rights, []string{route.right}) {
			t.Errorf("%s asked for %v, want %s", name, host.rights, route.right)
		}
	}
	if len(d.saved) != 0 || len(host.audited) != 0 {
		t.Errorf("a refused caller changed something: %v %v", d.saved, host.audited)
	}
}

func TestWhatTheSetupRefuses(t *testing.T) {
	h, host, d := area(t, "token")
	kc := keycloakServer(t)
	d.encrypted = false
	want(t, call(h, h.KeycloakSetup, "POST", setupBody(kc.URL)), 409, "an unencrypted store")
	d.encrypted = true
	host.plain = true
	want(t, call(h, h.KeycloakSetup, "POST", setupBody(kc.URL)), 400, "plain http")
	want(t, call(h, h.KeycloakLoginTheme, "POST", `{}`), 400, "plain http")
	host.plain = false
	h.cfg.AllowInsecure = false
	want(t, call(h, h.KeycloakSetup, "POST", setupBody(kc.URL)), 400, "an http Keycloak")
	h.cfg.AllowHTTPPrivate = true
	want(t, call(h, h.KeycloakSetup, "POST", setupBody("http://203.0.113.9")), 400, "plain http to a public address")
	h.cfg.Docs = nil
	want(t, call(h, h.KeycloakSetup, "POST", setupBody(kc.URL)), 503, "no store")
	want(t, call(h, h.KeycloakStatus, "GET", ""), 200, "status with no store")
	for _, mode := range []string{"disabled"} {
		off, _, _ := area(t, mode)
		want(t, call(off, off.KeycloakSetup, "POST", setupBody(kc.URL)), 409, mode)
		want(t, call(off, off.KeycloakStatus, "GET", ""), 200, mode)
		want(t, call(off, off.RevokeSession, "DELETE", "", "ref", "12345678"), 409, mode)
		want(t, call(off, off.Sessions, "GET", ""), 200, mode)
		if ok, why := off.groupRolesAvailable(); ok || why == "" {
			t.Errorf("group rules in %s mode: %v %q", mode, ok, why)
		}
	}
}

func TestSessionsAreListedAndEnded(t *testing.T) {
	h, host, _ := area(t, "token")
	w := call(h, h.Sessions, "GET", "")
	want(t, w, 200, "list")
	if strings.Contains(w.Body.String(), "sess-viewer") {
		t.Errorf("the list carries a cookie value: %s", w.Body)
	}
	want(t, call(h, h.RevokeSession, "DELETE", "", "ref", "short"), 404, "a ref that is none")
	want(t, call(h, h.RevokeSession, "DELETE", "", "ref", "0123456789"), 404, "no such session")
	want(t, call(h, h.RevokeSession, "DELETE", "", "ref", authn.Ref("sess-viewer")), 200, "revoke")
	if !slices.Contains(host.audited, "session-revoke") {
		t.Errorf("no record: %v", host.audited)
	}
	want(t, call(h, h.WhoAmI, "GET", ""), 200, "who am I")
	r := httptest.NewRecorder()
	h.WhoAmI(r, httptest.NewRequest("GET", "/x", nil))
	want(t, r, 401, "who am I without a session")
}

const oneRule = `{"rules":[{"group":"/team/ops","role":"reader","namespaces":["apps","dev"]}]}`

func TestAGroupRuleChangedElsewhereIsSeenWithinTheCacheTime(t *testing.T) {
	a, _, d := area(t, "token")
	b, _, _ := area(t, "token")
	b.cfg.Docs = d
	src := b.GroupRulesSource()
	if r, _ := src(t.Context()); len(r) != 0 {
		t.Fatal("rules before any save")
	}
	want(t, call(a, a.GroupRolesPut, "PUT", oneRule), 200, "save")
	want(t, call(a, a.GroupRolesGet, "GET", ""), 200, "read")
	b.cfg.State.groupRules.mu.Lock()
	b.cfg.State.groupRules.at = time.Now().Add(-2 * groupRolesCacheTTL)
	b.cfg.State.groupRules.mu.Unlock()
	if r, _ := src(t.Context()); len(r) != 1 || r[0].Role != "reader" {
		t.Fatalf("the other replica read %+v", r)
	}
	want(t, call(a, a.GroupRolesPut, "PUT", `{"rules":[{"group":"ops","role":"admin"}]}`), 400, "a role that is never bound")
	d.broken = true
	want(t, call(a, a.GroupRolesGet, "GET", ""), 500, "read of a broken store")
	want(t, call(a, a.GroupRolesPut, "PUT", oneRule), 500, "save to a broken store")
	if a.ReconcileOIDC(t.Context()) {
		t.Error("a store that can't be read is not fresh")
	}
}

func TestTheAuditDetailOfRulesIsBounded(t *testing.T) {
	rules := make([]oidcbroker.GroupRule, 200)
	for i := range rules {
		rules[i] = oidcbroker.GroupRule{Group: "a-long-group-name", Role: "reader", Namespaces: []string{"apps", "dev"}}
	}
	if got := summarizeRules(rules); len(got) > 1600 || !strings.HasPrefix(got, "a-long-group-name→reader@apps,dev; ") {
		t.Errorf("%d: %.80s", len(got), got)
	}
}

// The point of Phase 80: a Keycloak on plain http can never be trusted by the API server, so the wizard must
// not offer that combination — it used to print --oidc-* flags that Kubernetes refuses.
func TestAnHTTPKeycloakIsNeverPairedWithTheAPIServerMode(t *testing.T) {
	h, _, _ := area(t, "token")
	if _, err := h.chooseIdentityMode(IdentityAPIServer, "http://192.168.88.5:8080"); err == nil {
		t.Fatal("an http Keycloak with the API-server mode must be refused")
	}
	if m, err := h.chooseIdentityMode("", "http://192.168.88.5:8080"); err != nil || m != IdentityServiceAccount {
		t.Fatalf("default for http: %q %v", m, err)
	}
	if m, err := h.chooseIdentityMode("", "https://keycloak.example.com"); err != nil || m != IdentityAPIServer {
		t.Fatalf("default for https: %q %v", m, err)
	}
	if m, err := h.chooseIdentityMode(IdentityServiceAccount, "https://keycloak.example.com"); err != nil || m != IdentityServiceAccount {
		t.Fatalf("https may choose service accounts too: %q %v", m, err)
	}
	if _, err := h.chooseIdentityMode("admin", "https://keycloak.example.com"); err == nil {
		t.Fatal("an unknown mode must be refused")
	}
}

func TestServiceAccountModeNeedsAClusterAndANamespace(t *testing.T) {
	for name, cfg := range map[string]Config{
		"no cluster":   {BrokerNamespace: "x"},
		"no namespace": {BrokerClientset: fake.NewSimpleClientset()},
	} {
		h := New(&host{}, cfg)
		if _, err := h.chooseIdentityMode(IdentityServiceAccount, "http://192.168.88.5"); err == nil {
			t.Errorf("%s: should be refused", name)
		}
		if ok, why := h.brokerAvailable(); ok || why == "" {
			t.Errorf("%s: brokerAvailable = %v %q", name, ok, why)
		}
		if h.brokerFor(IdentityServiceAccount, "") != nil {
			t.Errorf("%s: a broker was built without somewhere to work", name)
		}
	}
	h, _, _ := area(t, "token")
	if h.brokerFor(IdentityAPIServer, "") != nil {
		t.Error("the API-server mode has no broker")
	}
	b, ok := h.brokerFor(IdentityServiceAccount, "http://keycloak.home/realms/vinaire").(*oidcbroker.Broker)
	if !ok || b.AdoptLegacyIssuer != "http://keycloak.home/realms/vinaire" {
		t.Fatalf("the pinned issuer didn't reach the broker: %+v", b)
	}
}

func TestSettingsSavedBeforePhase80KeepTheirMode(t *testing.T) {
	if (&storedOIDC{}).mode() != IdentityAPIServer || (&storedOIDC{IdentityMode: IdentityServiceAccount}).mode() != IdentityServiceAccount {
		t.Fatal("an old setting must keep using the ID token")
	}
}

func reqFrom(remote string, xff ...string) *http.Request {
	r := httptest.NewRequest("POST", "http://vinaire.home/api/v1/auth/keycloak/setup", nil)
	r.RemoteAddr = remote
	for _, v := range xff {
		r.Header.Add("X-Forwarded-For", v)
	}
	return r
}

func TestClientOnPrivateNetwork(t *testing.T) {
	for name, tc := range map[string]struct {
		r    *http.Request
		want bool
	}{
		"a LAN client":                          {reqFrom("192.168.1.20:5000"), true},
		"a NetBird peer":                        {reqFrom("100.80.1.2:5000"), true},
		"a public client":                       {reqFrom("203.0.113.9:5000"), false},
		"a proxy on the LAN, client public":     {reqFrom("10.42.0.5:5000", "203.0.113.9"), false},
		"a proxy on the LAN, client on the LAN": {reqFrom("10.42.0.5:5000", "192.168.1.20"), true},
		"a chain that ends public":              {reqFrom("10.42.0.5:5000", "192.168.1.20, 198.51.100.7"), false},
		"a garbage forwarded address":           {reqFrom("10.42.0.5:5000", "not-an-ip"), false},
		"loopback is not private":               {reqFrom("127.0.0.1:5000"), false},
		"no port in the peer address":           {reqFrom("192.168.1.20"), false},
	} {
		if got := clientOnPrivateNetwork(tc.r); got != tc.want {
			t.Errorf("%s: got %v, want %v", name, got, tc.want)
		}
	}
}

// Without the operator's opt-in the administrator's password still needs TLS, whoever asks.
func TestKeycloakCredentialsNeedTLSUnlessThePrivateNetworkOptInIsOn(t *testing.T) {
	refusing := &host{plain: true}
	off := New(refusing, Config{})
	if off.requireSecureTransportOrPrivate(httptest.NewRecorder(), reqFrom("192.168.1.20:5000")) {
		t.Fatal("plain http from a LAN client must be refused when the opt-in is off")
	}
	on := New(refusing, Config{AllowHTTPPrivate: true})
	if !on.requireSecureTransportOrPrivate(httptest.NewRecorder(), reqFrom("192.168.1.20:5000")) {
		t.Error("plain http from a LAN client should be accepted with the opt-in")
	}
	if on.requireSecureTransportOrPrivate(httptest.NewRecorder(), reqFrom("203.0.113.9:5000")) {
		t.Error("plain http from a public client must still be refused")
	}
	if on.requireSecureTransportOrPrivate(httptest.NewRecorder(), reqFrom("10.42.0.5:5000", "203.0.113.9")) {
		t.Error("a public client behind a LAN proxy must still be refused")
	}
}

func TestThePublicOriginBelievesForwardedProtoOnlyFromANamedProxy(t *testing.T) {
	proxies, _, _ := trustedproxy.Parse("10.0.0.1")
	h := New(&host{}, Config{TrustedProxies: proxies})
	mk := func(peer string) *http.Request {
		r := httptest.NewRequest("POST", "http://vinaire.example/api/v1/auth/keycloak/setup", nil)
		r.RemoteAddr = peer
		r.Header.Set("X-Forwarded-Proto", "https")
		return r
	}
	if got := h.publicOrigin(mk("10.0.0.1:1")); got != "https://vinaire.example" {
		t.Errorf("from the named proxy: %s", got)
	}
	if got := h.publicOrigin(mk("198.51.100.9:1")); got != "http://vinaire.example" {
		t.Errorf("a stranger's header was believed: %s", got)
	}
	if got := New(&host{}, Config{}).publicOrigin(mk("10.0.0.1:1")); got != "http://vinaire.example" {
		t.Errorf("with nobody named: %s", got)
	}
}
