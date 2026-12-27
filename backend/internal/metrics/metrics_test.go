package metrics

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
)

func render(t *testing.T, r *Registry) string {
	t.Helper()
	var b strings.Builder
	if err := r.WriteText(&b); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func TestExpositionFormatGolden(t *testing.T) {
	r := NewRegistry()
	c := r.NewCounterVec("vinaire_x_total", "A counter.", "a", "b")
	c.Inc("1", "z")
	c.Inc("1", "z")
	c.Inc("0", `q"\`+"\n")
	g := r.NewGaugeVec("vinaire_g", "A gauge.")
	g.Set(2.5)
	h := r.NewHistogramVec("vinaire_h_seconds", "A histogram.", []float64{0.1, 1}, "route")
	h.Observe(0.05, "/r")
	h.Observe(0.5, "/r")
	h.Observe(7, "/r")
	want := `# HELP vinaire_g A gauge.
# TYPE vinaire_g gauge
vinaire_g 2.5
# HELP vinaire_h_seconds A histogram.
# TYPE vinaire_h_seconds histogram
vinaire_h_seconds_bucket{route="/r",le="0.1"} 1
vinaire_h_seconds_bucket{route="/r",le="1"} 2
vinaire_h_seconds_bucket{route="/r",le="+Inf"} 3
vinaire_h_seconds_sum{route="/r"} 7.55
vinaire_h_seconds_count{route="/r"} 3
# HELP vinaire_x_total A counter.
# TYPE vinaire_x_total counter
vinaire_x_total{a="0",b="q\"\\\n"} 1
vinaire_x_total{a="1",b="z"} 2
`
	if got := render(t, r); got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestLabelSetsAreCapped(t *testing.T) {
	r := NewRegistry()
	c := r.NewCounterVec("vinaire_c_total", "c", "v")
	for i := 0; i < DefaultMaxSeries*3; i++ {
		c.Inc(fmt.Sprintf("v%d", i))
	}
	out := render(t, r)
	lines := 0
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "vinaire_c_total{") {
			lines++
		}
	}
	if lines != DefaultMaxSeries+1 {
		t.Fatalf("%d series, want %d (cap + other)", lines, DefaultMaxSeries+1)
	}
	if !strings.Contains(out, `vinaire_c_total{v="other"} `+fmt.Sprint(DefaultMaxSeries*2)) {
		t.Fatalf("the overflow was not folded into other:\n%s", out)
	}
}

func TestLongAndInvalidLabelValuesAreBounded(t *testing.T) {
	r := NewRegistry()
	c := r.NewCounterVec("vinaire_c_total", "c", "v")
	c.Inc(strings.Repeat("a", 10000))
	c.Inc("\xff\xfe")
	out := render(t, r)
	if len(out) > 1000 || !utf8.ValidString(out) {
		t.Fatalf("unbounded or invalid output: %d bytes", len(out))
	}
}

func TestConcurrentUse(t *testing.T) {
	a := NewApp("test")
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				a.ObserveLogin("token", "ok")
				a.ObserveRenewal("renewed")
				_ = a.Reg.WriteText(&strings.Builder{})
			}
		}()
	}
	wg.Wait()
	if !strings.Contains(render(t, a.Reg), `vinaire_auth_logins_total{method="token",result="ok"} 1600`) {
		t.Fatal("lost updates")
	}
}

func TestMiddlewareUsesTheRoutePatternNeverTheRawPath(t *testing.T) {
	a := NewApp("test")
	r := chi.NewRouter()
	r.Use(a.Middleware)
	r.Get("/api/v1/pods/{namespace}/{name}", func(w http.ResponseWriter, _ *http.Request) {})
	r.Post("/api/v1/secrets/{namespace}/{name}/reveal", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(403) })
	for _, req := range []*http.Request{
		httptest.NewRequest("GET", "/api/v1/pods/prod-secret-ns/my-db-0?token=abc", nil),
		httptest.NewRequest("POST", "/api/v1/secrets/prod/passwords/reveal", nil),
		httptest.NewRequest("GET", "/no/such/path/user-alice", nil),
		httptest.NewRequest("BREW", "/no/such/path", nil),
	} {
		req.Header.Set("Authorization", "Bearer sekret")
		req.RemoteAddr = "203.0.113.9:1234"
		r.ServeHTTP(httptest.NewRecorder(), req)
	}
	out := render(t, a.Reg)
	for _, bad := range []string{"prod-secret-ns", "my-db-0", "passwords", "alice", "abc", "sekret", "203.0.113.9", "BREW"} {
		if strings.Contains(out, bad) {
			t.Errorf("request data %q leaked into the metrics", bad)
		}
	}
	for _, want := range []string{
		`vinaire_http_requests_total{route="/api/v1/pods/{namespace}/{name}",method="GET",code_class="2xx"} 1`,
		`vinaire_http_requests_total{route="/api/v1/secrets/{namespace}/{name}/reveal",method="POST",code_class="4xx"} 1`,
		`vinaire_http_requests_total{route="unmatched",method="GET",code_class="4xx"} 1`,
		`vinaire_http_requests_total{route="unmatched",method="OTHER",code_class="4xx"} 1`,
		`vinaire_http_request_duration_seconds_count{route="/api/v1/pods/{namespace}/{name}"} 1`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %s", want)
		}
	}
}

// FuzzNoRequestDataBecomesALabel: whatever the path, method and headers, a request produces at most one request
// series and its route label is either the registered pattern or "unmatched" - never the request's own path.
func FuzzNoRequestDataBecomesALabel(f *testing.F) {
	f.Add("/api/v1/pods/ns/name", "GET", "Zm9v")
	f.Add("/x/\"}\n# HELP", "P\"OST", "a\nb")
	f.Fuzz(func(t *testing.T, path, method, hdr string) {
		a := NewApp("test")
		r := chi.NewRouter()
		r.Use(a.Middleware)
		r.Get("/api/v1/pods/{namespace}/{name}", func(http.ResponseWriter, *http.Request) {})
		req, err := http.NewRequest("GET", "http://x/", nil)
		if err != nil {
			t.Skip()
		}
		req.URL.Path = path
		req.Method = method
		req.Header.Set("X-Probe", hdr)
		r.ServeHTTP(httptest.NewRecorder(), req)
		out := render(t, a.Reg)
		n := 0
		for _, line := range strings.Split(out, "\n") {
			if !strings.HasPrefix(line, "vinaire_http_requests_total{") {
				continue
			}
			n++
			if !strings.Contains(line, `route="/api/v1/pods/{namespace}/{name}"`) && !strings.Contains(line, `route="unmatched"`) {
				t.Fatalf("unexpected route label for path %q: %q", path, line)
			}
			if !strings.Contains(line, `method="OTHER"`) && !httpMethods[method] {
				t.Fatalf("method %q became a label: %q", method, line)
			}
		}
		if n != 1 {
			t.Fatalf("%d request series for one request", n)
		}
	})
}

func TestUnknownLoginAndRenewalValuesAreDropped(t *testing.T) {
	a := NewApp("test")
	a.ObserveLogin("alice@example.com", "ok")
	a.ObserveLogin("token", "10.0.0.1")
	a.ObserveRenewal("whatever")
	out := render(t, a.Reg)
	if strings.Contains(out, "vinaire_auth_logins_total{") || strings.Contains(out, "vinaire_session_renewals_total{") {
		t.Fatalf("unknown values became series:\n%s", out)
	}
	var nilApp *App
	nilApp.ObserveLogin("token", "ok") // nil-safe
}

func TestCollectors(t *testing.T) {
	a := NewApp("v1.2.3")
	a.AddReadiness(func() bool { return true })
	last := time.Unix(1700000000, 0)
	a.AddConfigFreshness(func() (time.Time, bool) { return last, true })
	out := render(t, a.Reg)
	for _, want := range []string{
		`vinaire_build_info{version="v1.2.3"} 1`,
		"vinaire_readyz_ok 1",
		"vinaire_config_sync_last_fresh_timestamp_seconds 1.7e+09",
		"vinaire_config_sync_stale 1",
		"vinaire_go_goroutines ",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}

func TestListenerServesOnlyGetMetrics(t *testing.T) {
	srv := NewServer(":0", NewApp("test"))
	do := func(method, path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		srv.Handler.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader("body")))
		return w
	}
	if w := do("GET", "/metrics"); w.Code != 200 || !strings.Contains(w.Body.String(), "vinaire_build_info") {
		t.Fatalf("GET /metrics: %d", w.Code)
	}
	if w := do("POST", "/metrics"); w.Code != 405 || w.Header().Get("Allow") != "GET" {
		t.Fatalf("POST /metrics: %d", w.Code)
	}
	for _, p := range []string{"/", "/metrics/", "/healthz", "/api/v1/pods", "/debug/pprof/", "/metrics/x"} {
		if w := do("GET", p); w.Code != 404 {
			t.Errorf("GET %s: %d, want 404", p, w.Code)
		}
	}
	if srv.ReadHeaderTimeout == 0 || srv.WriteTimeout == 0 {
		t.Error("timeouts missing")
	}
}

func TestValidateAddr(t *testing.T) {
	for addr, ok := range map[string]bool{":9090": true, "127.0.0.1:9090": true, ":8080": false, "9090": false, ":0": false, ":abc": false, "": false} {
		if err := ValidateAddr(addr, "8080"); (err == nil) != ok {
			t.Errorf("%q: %v", addr, err)
		}
	}
}

// Roadmap Phase 141: every node terminal series starts at zero (an alert can see the first one), an unknown word never becomes
// a label, and the gauges report what is open and the replica's limit.
func TestNodeTerminalMetrics(t *testing.T) {
	a := NewApp("1.0.0")
	a.ObserveTerminalRefusal("auth") // before AddNodeTerminal: nothing to count into, and no panic
	a.AddNodeTerminal(func() (int, int) { return 2, 5 }, []string{"auth", "limit-total"}, []string{"idle-timeout"})
	a.ObserveTerminalRefusal("limit-total")
	a.ObserveTerminalRefusal("root@10.0.0.1: permission denied")
	a.ObserveTerminalClosed("nonsense")
	var b strings.Builder
	if err := a.Reg.WriteText(&b); err != nil {
		t.Fatal(err)
	}
	out := b.String()
	for _, want := range []string{
		`vinaire_node_terminal_refusals_total{reason="auth"} 0`, `vinaire_node_terminal_refusals_total{reason="limit-total"} 1`,
		`vinaire_node_terminal_closed_total{reason="idle-timeout"} 0`, "vinaire_node_terminals_open 2", "vinaire_node_terminal_slots 5",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	for _, bad := range []string{"10.0.0.1", "nonsense"} {
		if strings.Contains(out, bad) {
			t.Errorf("%q became a label", bad)
		}
	}
}

func TestPanicsAreCountedByKnownPlaceOnly(t *testing.T) {
	a := NewApp("1.0.0")
	observe := a.AddPanics([]string{"search", "gitops"})
	observe("search")
	observe("nonsense")
	var b strings.Builder
	if err := a.Reg.WriteText(&b); err != nil {
		t.Fatal(err)
	}
	out := b.String()
	for _, want := range []string{`vinaire_panics_recovered_total{where="search"} 1`, `vinaire_panics_recovered_total{where="gitops"} 0`} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	if strings.Contains(out, "nonsense") {
		t.Error("an unknown place became a label")
	}
}

// Roadmap Phase 174: the number of grants, with no label of any kind.
func TestTheForwardGrantsGaugeHasNoLabels(t *testing.T) {
	a := NewApp("v1")
	n := 3
	a.AddForwardGrants(func() int { return n })
	var b strings.Builder
	if err := a.Reg.WriteText(&b); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.String(), "\nvinaire_port_forward_grants 3\n") {
		t.Errorf("no gauge in:\n%s", b.String())
	}
}
