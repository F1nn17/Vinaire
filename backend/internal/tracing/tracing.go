// Package tracing makes Vinaire's requests visible to an OpenTelemetry collector (Roadmap Phase 121).
//
// It is off unless the operator sets TRACING_ENABLED=true and OTEL_EXPORTER_OTLP_ENDPOINT (or the
// _TRACES_ variant). The endpoint comes from the operator's environment, never from a request. What a span
// carries is deliberately small: the HTTP method, the matched route pattern (never the URL, the query, a
// header, a cookie or a body — names of pods and tokens can sit in those), the status code and the request id.
// An incoming W3C traceparent is honoured, so a trace that starts at the ingress continues here, and the trace
// id is put into the access log line, which is what ties a log line to a trace.
package tracing

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.26.0"
	"go.opentelemetry.io/otel/trace"
)

// Enabled reports whether the operator asked for tracing.
func Enabled() bool {
	return strings.EqualFold(os.Getenv("TRACING_ENABLED"), "true") &&
		(os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT") != "" || os.Getenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT") != "")
}

// Setup installs the tracer provider and returns the middleware and a shutdown function that flushes spans.
// With tracing off it returns a pass-through middleware and a no-op shutdown.
func Setup(ctx context.Context, version string) (func(http.Handler) http.Handler, func(context.Context) error, error) {
	if !Enabled() {
		return func(next http.Handler) http.Handler { return next }, func(context.Context) error { return nil }, nil
	}
	exp, err := otlptracehttp.New(ctx) // reads the OTEL_EXPORTER_OTLP_* environment (endpoint, headers, TLS)
	if err != nil {
		return nil, nil, fmt.Errorf("trace exporter: %w", err)
	}
	res, err := resource.Merge(resource.Default(), resource.NewSchemaless(
		semconv.ServiceName(envOr("OTEL_SERVICE_NAME", "vinaire")),
		semconv.ServiceVersion(version),
	))
	if err != nil {
		return nil, nil, fmt.Errorf("trace resource: %w", err)
	}
	tp := sdktrace.NewTracerProvider(
		sdktrace.WithBatcher(exp, sdktrace.WithBatchTimeout(5*time.Second)),
		sdktrace.WithResource(res),
		sdktrace.WithSampler(sdktrace.ParentBased(sdktrace.TraceIDRatioBased(sampleRatio()))),
	)
	otel.SetTracerProvider(tp)
	prop := propagation.TraceContext{}
	otel.SetTextMapPropagator(prop)
	return Middleware(tp.Tracer("vinaire"), prop), tp.Shutdown, nil
}

func envOr(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}

// sampleRatio is TRACING_SAMPLE_RATIO (0..1, default 0.1): a busy installation does not need every request.
func sampleRatio() float64 {
	var f float64
	if _, err := fmt.Sscanf(os.Getenv("TRACING_SAMPLE_RATIO"), "%g", &f); err != nil || f < 0 || f > 1 {
		return 0.1
	}
	return f
}

// Middleware records one span per request. It must sit inside chi's router-aware stack for the route pattern to
// be known when the request ends (the span is renamed then); the span's start is the outermost point it is mounted at.
func Middleware(tracer trace.Tracer, prop propagation.TextMapPropagator) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := prop.Extract(r.Context(), propagation.HeaderCarrier(r.Header))
			ctx, span := tracer.Start(ctx, r.Method, trace.WithSpanKind(trace.SpanKindServer))
			defer span.End()
			ww := middleware.NewWrapResponseWriter(w, r.ProtoMajor)
			next.ServeHTTP(ww, r.WithContext(ctx))
			route := "unmatched"
			if rc := chi.RouteContext(r.Context()); rc != nil && rc.RoutePattern() != "" {
				route = rc.RoutePattern()
			}
			status := ww.Status()
			if status == 0 {
				status = http.StatusOK
			}
			span.SetName(r.Method + " " + route)
			span.SetAttributes(
				attribute.String("http.request.method", r.Method),
				attribute.String("http.route", route),
				attribute.Int("http.response.status_code", status),
				attribute.String("vinaire.request_id", middleware.GetReqID(r.Context())),
			)
			if status >= 500 {
				span.SetStatus(codes.Error, http.StatusText(status))
			}
		})
	}
}

// TraceID is the id of the trace the request belongs to, or "" when tracing is off or the request is not sampled.
func TraceID(ctx context.Context) string {
	sc := trace.SpanContextFromContext(ctx)
	if !sc.IsValid() {
		return ""
	}
	return sc.TraceID().String()
}
