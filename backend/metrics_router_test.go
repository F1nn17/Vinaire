package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/f1nn17/vinaire/backend/internal/api"
	"github.com/f1nn17/vinaire/backend/internal/authn"
	"github.com/f1nn17/vinaire/backend/internal/clusters"
	"github.com/f1nn17/vinaire/backend/internal/config"
	"github.com/f1nn17/vinaire/backend/internal/metrics"
	"github.com/f1nn17/vinaire/backend/internal/originrule"
	"github.com/f1nn17/vinaire/backend/internal/stream"
)

// Roadmap Phase 117: the public router measures by route pattern only, and never serves /metrics itself.
func TestPublicRouterMeasuresByPatternAndHasNoMetricsRoute(t *testing.T) {
	cfg := config.Config{}
	auth, err := authn.NewManager(t.Context(), authn.ManagerConfig{AuthMode: "token", CookieSameSite: "strict"})
	if err != nil {
		t.Fatal(err)
	}
	app := metrics.NewApp("test")
	auth.Hooks = authn.Hooks{Login: app.ObserveLogin, Renewal: app.ObserveRenewal}
	r := newRouter(routerDeps{
		cfg: cfg, auth: auth, h: api.NewHandler(clusters.NewRegistry(), auth, api.ObservabilityConfig{}),
		streamHandler: unavailableWSHandler, logsHandler: unavailableWSHandler, execHandler: unavailableWSHandler,
		provisionStream: stream.ServeProvision(nil, auth, originrule.Rule{Allowed: cfg.CORSAllowedOrigins}, nil),
		writeLimiter:    api.NewWriteRateLimiter(1, 1),
		metrics:         app.Middleware,
	})
	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/api/v1/pods/team-payroll/db-0", nil))
	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/api/v1/auth/config", nil))
	if w := httptest.NewRecorder(); true {
		r.ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
		if w.Code == http.StatusOK && strings.Contains(w.Body.String(), "vinaire_http_requests_total") {
			t.Fatal("the public router serves /metrics")
		}
	}
	var b strings.Builder
	if err := app.Reg.WriteText(&b); err != nil {
		t.Fatal(err)
	}
	out := b.String()
	// a request the session middleware turns away has only reached the /api/v1 subrouter: still a pattern, never the path
	if !strings.Contains(out, `route="/api/v1/*",method="GET",code_class="4xx"`) || !strings.Contains(out, `route="/api/v1/auth/config",method="GET",code_class="2xx"`) {
		t.Errorf("requests were not counted by their patterns:\n%s", out)
	}
	if strings.Contains(out, "team-payroll") || strings.Contains(out, "db-0") {
		t.Error("a namespace or name reached the metrics")
	}
}

func TestMetricsAreOffWithoutMetricsAddr(t *testing.T) {
	t.Setenv("METRICS_ADDR", "")
	if got := config.Load().MetricsAddr; got != "" {
		t.Fatalf("MetricsAddr = %q with the variable empty", got)
	}
	t.Setenv("METRICS_ADDR", " :9090 ")
	if got := config.Load().MetricsAddr; got != ":9090" {
		t.Fatalf("MetricsAddr = %q", got)
	}
}
