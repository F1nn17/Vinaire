package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/f1nn17/vinaire/backend/internal/authn"
)

type snapshotKV struct {
	authn.KV
	err   error
	calls int
}

func (k *snapshotKV) Snapshot(context.Context) (map[string][]byte, error) {
	k.calls++
	return nil, k.err
}

func probe(rd *readiness) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	rd.handle(w, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	return w
}

// /readyz is 503 while the sessions' Secret cannot be read — a replica that cannot see the shared sessions is alive
// (/healthz) but must not be sent traffic — and 200 again once it can. The body never says which check failed.
func TestReadyzFollowsTheSessionStore(t *testing.T) {
	kv := &snapshotKV{err: errors.New("secrets \"vinaire-sessions\" is forbidden: token abc123")}
	rd := newReadiness(sessionStoreCheck(kv))
	now := time.Now()
	rd.now = func() time.Time { return now }

	w := probe(rd)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("secret unreadable: %d", w.Code)
	}
	if b := w.Body.String(); strings.Contains(b, "abc123") || strings.Contains(b, "forbidden") || strings.Contains(b, "session") {
		t.Fatalf("the body leaks the reason: %s", b)
	}
	// within the cache window a flood of probes costs one read
	probe(rd)
	if kv.calls != 1 {
		t.Fatalf("probes were not cached: %d reads", kv.calls)
	}
	kv.err = nil
	now = now.Add(readyCacheTTL + time.Second)
	if w := probe(rd); w.Code != http.StatusOK {
		t.Fatalf("secret readable again: %d", w.Code)
	}
}

// A check that hangs cannot hold the probe for longer than the check timeout.
func TestReadyzDoesNotWaitForAHangingCheck(t *testing.T) {
	block := make(chan struct{})
	defer close(block)
	rd := newReadiness(readyCheck{name: "slow", run: func(ctx context.Context) error { <-block; return nil }})
	start := time.Now()
	if w := probe(rd); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("hanging check: %d", w.Code)
	}
	if time.Since(start) > readyCheckTimeout+time.Second {
		t.Fatalf("took %s", time.Since(start))
	}
}

func TestReadyzIsReadyWithNoChecksAndIsOpen(t *testing.T) {
	if w := probe(newReadiness()); w.Code != http.StatusOK {
		t.Fatalf("no checks: %d", w.Code)
	}
	if w := probe(nil); w.Code != http.StatusOK {
		t.Fatalf("nil: %d", w.Code)
	}
	r, _, _ := testRouter(t)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("through the router without a session: %d", w.Code)
	}
}

func TestReadinessFailsWhileTheSecuritySettingsAreStale(t *testing.T) {
	stale := false
	rd := newReadiness(configFreshnessCheck(func() (time.Time, bool) { return time.Unix(0, 0), stale }))
	now := time.Unix(1000, 0)
	rd.now = func() time.Time { return now }
	get := func() int {
		w := httptest.NewRecorder()
		rd.handle(w, httptest.NewRequest("GET", "/readyz", nil))
		return w.Code
	}
	if get() != 200 {
		t.Fatal("not ready while fresh")
	}
	stale = true
	now = now.Add(10 * time.Second) // past the probe cache
	w := httptest.NewRecorder()
	rd.handle(w, httptest.NewRequest("GET", "/readyz", nil))
	if w.Code != 503 || strings.Contains(w.Body.String(), "settings") {
		t.Fatalf("%d %s: 503 with a generic body expected", w.Code, w.Body)
	}
	stale = false
	now = now.Add(10 * time.Second)
	if get() != 200 {
		t.Fatal("did not recover")
	}
}
