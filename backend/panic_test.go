package main

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A readiness check that panics means "not ready", not a dead process (audit 13, W-2).
func TestAPanickingReadinessCheckIsNotReady(t *testing.T) {
	if newReadiness(readyCheck{"broken", func(context.Context) error { panic("x") }}).evaluate(t.Context()) {
		t.Error("ready")
	}
}

// The router itself recovers a request's panic and does not print its value (Phase 159).
func TestTheRouterRecoversARequestWithoutQuotingThePanic(t *testing.T) {
	var logged bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	r, _, _ := testRouter(t)
	r.Get("/panic-for-test", func(http.ResponseWriter, *http.Request) { panic("SECRET") })

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/panic-for-test", nil))
	if rec.Code != http.StatusInternalServerError {
		t.Error(rec.Code)
	}
	if out := logged.String(); strings.Contains(out, "SECRET") || !strings.Contains(out, "route=/panic-for-test") {
		t.Error(out)
	}
}
