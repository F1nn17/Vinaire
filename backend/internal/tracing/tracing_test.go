package tracing

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func serve(t *testing.T, header http.Header, target string) *tracetest.SpanRecorder {
	t.Helper()
	rec := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))
	r := chi.NewRouter()
	r.Use(Middleware(tp.Tracer("test"), propagation.TraceContext{}))
	r.Get("/api/v1/pods/{namespace}/{name}", func(w http.ResponseWriter, r *http.Request) {
		if TraceID(r.Context()) == "" {
			t.Error("the handler sees no trace id")
		}
		w.WriteHeader(http.StatusTeapot)
	})
	req := httptest.NewRequest(http.MethodGet, target, nil)
	for k, v := range header {
		req.Header[k] = v
	}
	req.Header.Set("Cookie", "vinaire_session=SECRET-SESSION")
	req.Header.Set("Authorization", "Bearer SECRET-TOKEN")
	r.ServeHTTP(httptest.NewRecorder(), req)
	return rec
}

// What a span carries is the route pattern and the status — never the URL with a name or a query, a header or a cookie.
func TestASpanCarriesTheRouteNotTheURLOrAnySecret(t *testing.T) {
	rec := serve(t, nil, "/api/v1/pods/payments/db-0?token=SECRET-QUERY")
	spans := rec.Ended()
	if len(spans) != 1 {
		t.Fatalf("%d spans", len(spans))
	}
	s := spans[0]
	if s.Name() != "GET /api/v1/pods/{namespace}/{name}" {
		t.Fatalf("span name %q", s.Name())
	}
	dump := s.Name()
	for _, a := range s.Attributes() {
		dump += " " + string(a.Key) + "=" + a.Value.Emit()
	}
	for _, bad := range []string{"payments", "db-0", "SECRET"} {
		if strings.Contains(dump, bad) {
			t.Fatalf("the span leaks %q: %s", bad, dump)
		}
	}
	if !strings.Contains(dump, "418") {
		t.Fatalf("the status is missing: %s", dump)
	}
}

// A trace that begins at the ingress continues here.
func TestAnIncomingTraceparentIsContinued(t *testing.T) {
	h := http.Header{"Traceparent": {"00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01"}}
	rec := serve(t, h, "/api/v1/pods/a/b")
	spans := rec.Ended()
	if len(spans) != 1 || spans[0].SpanContext().TraceID().String() != "0af7651916cd43dd8448eb211c80319c" {
		t.Fatal("the incoming trace id was not kept")
	}
	if spans[0].Parent().SpanID().String() != "b7ad6b7169203331" {
		t.Fatal("the incoming span is not the parent")
	}
}

func TestTracingIsOffWithoutBothSettings(t *testing.T) {
	t.Setenv("TRACING_ENABLED", "true")
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "")
	if Enabled() {
		t.Fatal("enabled without an endpoint")
	}
	t.Setenv("TRACING_ENABLED", "")
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://collector:4318")
	if Enabled() {
		t.Fatal("enabled without TRACING_ENABLED")
	}
}
