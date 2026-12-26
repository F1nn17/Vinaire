package metrics

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"runtime"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
)

// Fixed label values. Anything a caller passes that is not one of these is not trusted as a label.
var (
	loginMethods = map[string]bool{"token": true, "oidc": true}
	loginResults = map[string]bool{"ok": true, "denied": true, "throttled": true, "error": true}
	renewResults = map[string]bool{"renewed": true, "unchanged": true, "ended": true}
	httpMethods  = map[string]bool{"GET": true, "HEAD": true, "POST": true, "PUT": true, "PATCH": true, "DELETE": true, "OPTIONS": true}
)

// App is Vinaire's own metrics: what the instrumentation points report to and what the listener serves.
type App struct {
	Reg *Registry

	httpRequests *CounterVec
	httpDuration *HistogramVec
	logins       *CounterVec
	renewals     *CounterVec

	terminalRefusals *CounterVec
	terminalClosed   *CounterVec
	terminalReasons  map[string]bool
	terminalCloses   map[string]bool
}

// NewApp builds the registry with exactly the metrics Vinaire exports. version must already be a validated version
// string (main passes versionFromEnv()).
func NewApp(version string) *App {
	r := NewRegistry()
	a := &App{Reg: r}
	a.httpRequests = r.NewCounterVec("vinaire_http_requests_total", "HTTP requests served, by route pattern, method and status class.", "route", "method", "code_class")
	a.httpDuration = r.NewHistogramVec("vinaire_http_request_duration_seconds", "HTTP request duration by route pattern.", DefBuckets, "route")
	a.logins = r.NewCounterVec("vinaire_auth_logins_total", "Sign-in attempts by method and result.", "method", "result")
	a.renewals = r.NewCounterVec("vinaire_session_renewals_total", "Session credential renewals by result.", "result")
	r.NewGaugeVec("vinaire_build_info", "Build information; the value is always 1.", "version").Set(1, version)
	r.AddCollector(runtimeCollector)
	return a
}

// AddNodeTerminal exports the node terminal's figures (Roadmap Phase 141): slots() is what is open now and how many this
// replica takes; refusals and closes are the only values the two counters' reason label can have. Every series starts at
// zero, so that the first refusal is an increase an alert can see.
func (a *App) AddNodeTerminal(slots func() (open, limit int), refusals, closes []string) {
	a.terminalRefusals = a.Reg.NewCounterVec("vinaire_node_terminal_refusals_total", "Node terminals not opened, by reason.", "reason")
	a.terminalClosed = a.Reg.NewCounterVec("vinaire_node_terminal_closed_total", "Node terminals closed by the guard (the session ended, idle, too long, the cluster changed), by reason.", "reason")
	a.terminalReasons, a.terminalCloses = map[string]bool{}, map[string]bool{}
	for _, r := range refusals {
		a.terminalReasons[r] = true
		a.terminalRefusals.Add(0, r)
	}
	for _, r := range closes {
		a.terminalCloses[r] = true
		a.terminalClosed.Add(0, r)
	}
	a.Reg.AddCollector(func(e *Emitter) {
		open, limit := slots()
		e.Gauge("vinaire_node_terminals_open", "Node terminals open on this replica.", float64(open))
		e.Gauge("vinaire_node_terminal_slots", "Node terminals this replica takes at once.", float64(limit))
	})
}

// ObserveTerminalRefusal and ObserveTerminalClosed count one, ignoring a word that is not in the fixed lists.
func (a *App) ObserveTerminalRefusal(reason string) {
	if a == nil || !a.terminalReasons[reason] {
		return
	}
	a.terminalRefusals.Inc(reason)
}

func (a *App) ObserveTerminalClosed(reason string) {
	if a == nil || !a.terminalCloses[reason] {
		return
	}
	a.terminalClosed.Inc(reason)
}

// AddPanics counts the recovered panics, of requests and of background goroutines (audit 13, W-2); places is the only
// values the label can have. It returns the observer.
func (a *App) AddPanics(places []string) func(where string) {
	c := a.Reg.NewCounterVec("vinaire_panics_recovered_total", "Recovered panics, by place.", "where")
	known := map[string]bool{}
	for _, p := range places {
		known[p] = true
		c.Add(0, p)
	}
	return func(where string) {
		if known[where] {
			c.Inc(where)
		}
	}
}

// AddSearch exports the search's queue and what it gave up on (audit 11, U-2): limit is "person" or "total", kinds is
// the only values the kind label can have. It returns the two observers.
func (a *App) AddSearch(kinds []string) (waited func(limit string, d time.Duration), unsearched func(kind string)) {
	wait := a.Reg.NewHistogramVec("vinaire_search_queue_wait_seconds", "Time a search list waited for a slot, by which limit it waited on.", DefBuckets, "limit")
	missed := a.Reg.NewCounterVec("vinaire_search_unsearched_total", "Kinds a search did not look through in time, by kind.", "kind")
	known := map[string]bool{}
	for _, k := range kinds {
		known[k] = true
		missed.Add(0, k)
	}
	return func(limit string, d time.Duration) {
			if limit == "person" || limit == "total" {
				wait.Observe(d.Seconds(), limit)
			}
		}, func(kind string) {
			if known[kind] {
				missed.Inc(kind)
			}
		}
}

// AddLiveUpdates exports what happened to the live-update events at each step (Roadmap Phase 144). fn gives the totals
// since the start; stage is a fixed list, so no label comes from a request.
func (a *App) AddLiveUpdates(fn func() (stages map[string]uint64, clients int64)) {
	a.Reg.AddCollector(func(e *Emitter) {
		stages, clients := fn()
		e.CounterSet("vinaire_stream_events_total", "Live-update events by what happened to them.", "stage", liveStages, stages)
		e.Gauge("vinaire_stream_clients", "Live-update connections open on this replica.", float64(clients))
	})
}

var liveStages = []string{"broadcast", "queued", "dropped", "discarded", "resync", "refused", "sent", "send_failed"}

// AddForwardGrants exports how many grants of the port-forward hosts the store holds (Roadmap Phase 174). One number:
// no label says whose they are or where they lead.
func (a *App) AddForwardGrants(count func() int) {
	a.Reg.AddCollector(func(e *Emitter) {
		e.Gauge("vinaire_port_forward_grants", "Forwarded apps opened on hosts of their own and not yet ended.", float64(count()))
	})
}

// AddReadiness exports vinaire_readyz_ok from fn (true: ready). fn must be cheap (the readiness check caches).
func (a *App) AddReadiness(fn func() bool) {
	a.Reg.AddCollector(func(e *Emitter) {
		v := 0.0
		if fn != nil && fn() {
			v = 1
		}
		e.Gauge("vinaire_readyz_ok", "1 when /readyz would answer 200, else 0.", v)
	})
}

// AddConfigFreshness exports when the saved settings were last read successfully and whether the replica considers
// them stale. fn may be nil (nothing is exported).
func (a *App) AddConfigFreshness(fn func() (time.Time, bool)) {
	if fn == nil {
		return
	}
	a.Reg.AddCollector(func(e *Emitter) {
		last, stale := fn()
		ts := 0.0
		if !last.IsZero() {
			ts = float64(last.UnixNano()) / 1e9
		}
		s := 0.0
		if stale {
			s = 1
		}
		e.Gauge("vinaire_config_sync_last_fresh_timestamp_seconds", "Unix time the saved settings were last read successfully (0: never).", ts)
		e.Gauge("vinaire_config_sync_stale", "1 when the saved settings could not be read for longer than the stale limit.", s)
	})
}

func runtimeCollector(e *Emitter) {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	e.Gauge("vinaire_go_goroutines", "Number of goroutines.", float64(runtime.NumGoroutine()))
	e.Gauge("vinaire_go_heap_alloc_bytes", "Bytes of allocated heap objects.", float64(m.HeapAlloc))
	e.Counter("vinaire_go_gc_cycles_total", "Completed garbage collection cycles.", float64(m.NumGC))
	e.Counter("vinaire_go_gc_pause_seconds_total", "Total time spent in garbage collection pauses.", float64(m.PauseTotalNs)/1e9)
}

// ObserveLogin counts one sign-in attempt. Unknown values are ignored rather than becoming labels.
func (a *App) ObserveLogin(method, result string) {
	if a == nil || !loginMethods[method] || !loginResults[result] {
		return
	}
	a.logins.Inc(method, result)
}

// ObserveRenewal counts one session renewal.
func (a *App) ObserveRenewal(result string) {
	if a == nil || !renewResults[result] {
		return
	}
	a.renewals.Inc(result)
}

// CodeClass is "2xx" and so on; a status that is no HTTP status is "other".
func CodeClass(status int) string {
	if status < 100 || status > 599 {
		return "other"
	}
	return strconv.Itoa(status/100) + "xx"
}

// RouteLabel is the label for a request's matched chi route pattern; the raw path is never used. A request no route
// matched is "unmatched".
func RouteLabel(pattern string) string {
	if pattern == "" {
		return "unmatched"
	}
	return pattern
}

// Middleware measures every request by its route PATTERN (e.g. /api/v1/pods/{namespace}/{name}), method and status.
// It reads nothing else from the request: no path, query, header, user, address or body.
func (a *App) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		ww := middleware.NewWrapResponseWriter(w, r.ProtoMajor) // keeps Flusher/Hijacker (WebSockets)
		next.ServeHTTP(ww, r)
		route := ""
		if rc := chi.RouteContext(r.Context()); rc != nil {
			route = rc.RoutePattern()
		}
		route = RouteLabel(route)
		method := r.Method
		if !httpMethods[method] {
			method = "OTHER"
		}
		status := ww.Status()
		if status == 0 { // nothing written: net/http answers 200 (a hijacked WebSocket too)
			status = http.StatusOK
		}
		a.httpRequests.Inc(route, method, CodeClass(status))
		a.httpDuration.Observe(time.Since(start).Seconds(), route)
	})
}

// Handler serves the registry in the text exposition format.
func (a *App) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		_ = a.Reg.WriteText(w)
	})
}

// ValidateAddr checks METRICS_ADDR: host:port with a numeric port, and not the public listener's port.
func ValidateAddr(addr, mainPort string) error {
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("METRICS_ADDR %q must be host:port, e.g. :9090: %w", addr, err)
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return fmt.Errorf("METRICS_ADDR %q has no valid port", addr)
	}
	if port == mainPort {
		return errors.New("METRICS_ADDR must not use the same port as PORT: /metrics has no sign-in and must never be on the public listener")
	}
	return nil
}

// NewServer is the separate listener: GET /metrics and nothing else, no body, short timeouts. Every other path is 404,
// every other method on /metrics is 405.
func NewServer(addr string, a *App) *http.Server {
	h := a.Handler()
	mux := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/metrics" {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		r.Body = http.NoBody
		h.ServeHTTP(w, r)
	})
	return &http.Server{
		Addr:              addr,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       30 * time.Second,
		MaxHeaderBytes:    8 << 10,
	}
}
