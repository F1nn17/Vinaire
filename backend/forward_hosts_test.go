package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/f1nn17/vinaire/backend/internal/api"
	"github.com/f1nn17/vinaire/backend/internal/authn"
	"github.com/f1nn17/vinaire/backend/internal/clusters"
	"github.com/f1nn17/vinaire/backend/internal/config"
	"github.com/f1nn17/vinaire/backend/internal/forwardhost"
	"github.com/f1nn17/vinaire/backend/internal/originrule"
	"github.com/f1nn17/vinaire/backend/internal/stream"
)

// Roadmap Phase 170: with PORTFORWARD_DOMAIN, what is under the domain is not Vinaire, and Vinaire refuses what is.

const appHost = "abcdefghijklmnopqrstuvwxyz234567.ports.example.test"

func forwardRouter(t *testing.T, static string) *chi.Mux {
	t.Helper()
	cfg := config.Config{CookieSecure: true, PortForwardDomain: "ports.example.test", StaticDir: static}
	d, err := forwardDomainFor(cfg)
	if err != nil {
		t.Fatal(err)
	}
	auth, err := authn.NewManager(t.Context(), authn.ManagerConfig{AuthMode: "token", CookieSameSite: "strict", CookieSecure: true})
	if err != nil {
		t.Fatal(err)
	}
	h := api.NewHandler(clusters.NewRegistry(), auth, api.ObservabilityConfig{})
	h.ForwardHosts = d
	r := newRouter(routerDeps{
		cfg: cfg, auth: auth, h: h,
		streamHandler: unavailableWSHandler, logsHandler: unavailableWSHandler, execHandler: unavailableWSHandler,
		provisionStream: stream.ServeProvision(nil, auth, originrule.Rule{}, nil),
		writeLimiter:    api.NewWriteRateLimiter(100, 100),
	})
	if !auth.HostOnlyCookies {
		t.Fatal("Vinaire's cookies can be shadowed from a forwarded app")
	}
	if err := auth.Sessions.Create(&authn.Session{ID: "s", K8sToken: "t", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	return r
}

func serve(r http.Handler, method, host, path string, header map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	req.Host = host
	for k, v := range header {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func TestNothingOfVinaireAnswersOnAnAppsHost(t *testing.T) {
	static := t.TempDir()
	if err := os.WriteFile(filepath.Join(static, "index.html"), []byte("<html>VINAIRE-UI</html>"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := forwardRouter(t, static)
	signedIn := map[string]string{"Cookie": "__Host-vinaire_session=s"}
	walked := 0
	err := chi.Walk(r, func(method, path string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		walked++
		path = strings.NewReplacer("{", "", "}", "", "*", "x").Replace(path)
		// a label without a grant: the proxy's 401; a name that is no label: 404
		for host, want := range map[string]int{appHost: http.StatusUnauthorized, "vinaire.ports.example.test": http.StatusNotFound} {
			w := serve(r, method, host, path, signedIn)
			if w.Code != want || strings.Contains(w.Body.String(), "VINAIRE-UI") || w.Header().Get("Set-Cookie") != "" {
				t.Errorf("%s %s on %s: %d %q", method, path, host, w.Code, w.Body)
			}
		}
		return nil
	})
	if err != nil || walked < 100 {
		t.Fatalf("walked %d routes: %v", walked, err)
	}
	// a forwarded header moves nothing from one side to the other
	if w := serve(r, "GET", "vinaire.example.test", "/api/v1/port-forwards", map[string]string{"Cookie": "__Host-vinaire_session=s", "X-Forwarded-Host": appHost}); w.Code != 200 {
		t.Errorf("main host with X-Forwarded-Host: %d", w.Code)
	}
	if w := serve(r, "GET", appHost, "/healthz", map[string]string{"X-Forwarded-Host": "vinaire.example.test", "Forwarded": "host=vinaire.example.test"}); w.Code != http.StatusUnauthorized {
		t.Errorf("app's host with a forwarded header: %d", w.Code)
	}
}

func TestVinairesHostRefusesAForwardedAppsOrigin(t *testing.T) {
	r := forwardRouter(t, "")
	app := map[string]string{"Cookie": "__Host-vinaire_session=s", "Origin": "https://" + appHost, "Sec-Fetch-Site": "same-site"}
	err := chi.Walk(r, func(method, path string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		if method == http.MethodGet || method == http.MethodHead || method == http.MethodOptions {
			return nil
		}
		path = strings.NewReplacer("{", "", "}", "", "*", "x").Replace(path)
		if w := serve(r, method, "vinaire.example.test", path, app); w.Code != http.StatusForbidden {
			t.Errorf("%s %s from an app's origin: %d", method, path, w.Code)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// a page on an app's host can make its Origin "null" and still be the same site
	sandboxed := map[string]string{"Cookie": "__Host-vinaire_session=s", "Origin": "null", "Sec-Fetch-Site": "same-site"}
	if w := serve(r, "POST", "vinaire.example.test", "/proxy/c/n/p/80/", sandboxed); w.Code != http.StatusForbidden {
		t.Errorf("null from the same site on /proxy/: %d", w.Code)
	}
	// the session cookie's old name is not read, nor one of two
	for _, cookie := range []string{"vinaire_session=s", "__Host-vinaire_session=s; __Host-vinaire_session=s"} {
		if w := serve(r, "GET", "vinaire.example.test", "/api/v1/port-forwards", map[string]string{"Cookie": cookie}); w.Code != http.StatusUnauthorized {
			t.Errorf("cookie %q: %d", cookie, w.Code)
		}
	}
}

func TestTheMainPagesMayPostAFormToAnAppsHostOnlyWhenConfigured(t *testing.T) {
	static := t.TempDir()
	if err := os.WriteFile(filepath.Join(static, "index.html"), []byte("<html></html>"), 0o600); err != nil {
		t.Fatal(err)
	}
	on := serve(forwardRouter(t, static), "GET", "vinaire.example.test", "/", nil).Header().Get("Content-Security-Policy")
	if !strings.Contains(on, "; form-action 'self' https://*.ports.example.test;") {
		t.Errorf("CSP: %s", on)
	}
	off := cspIndex{}.policy("index.html", "h")
	if !strings.Contains(off, "; form-action 'self';") {
		t.Errorf("CSP without the feature: %s", off)
	}
}

func TestForwardedHostsAreRefusedWhereTheyCannotBeSafe(t *testing.T) {
	ok := config.Config{CookieSecure: true, AuthMode: "token", PortForwardDomain: "ports.example.test", FrontendURL: "/"}
	if d, err := forwardDomainFor(ok); err != nil || !d.Enabled() {
		t.Fatalf("%v", err)
	}
	if d, err := forwardDomainFor(config.Config{}); err != nil || d != (forwardhost.Domain{}) {
		t.Fatalf("unset is off: %v", err)
	}
	for name, change := range map[string]func(*config.Config){
		"cookie.secure=false": func(c *config.Config) { c.CookieSecure = false },
		"no sign-in":          func(c *config.Config) { c.AuthMode = "disabled" },
		"a bad name":          func(c *config.Config) { c.PortForwardDomain = "*.ports.example.test" },
		"Vinaire under it":    func(c *config.Config) { c.FrontendURL = "https://vinaire.ports.example.test" },
		"an origin under it":  func(c *config.Config) { c.CORSAllowedOrigins = []string{"https://x.ports.example.test"} },
	} {
		cfg := ok
		change(&cfg)
		if _, err := forwardDomainFor(cfg); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}
