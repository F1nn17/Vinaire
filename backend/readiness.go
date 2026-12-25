package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/f1nn17/vinaire/backend/internal/authn"
	"github.com/f1nn17/vinaire/backend/internal/clusters"
	"github.com/f1nn17/vinaire/backend/internal/safego"
)

// readyCheckTimeout bounds one readiness evaluation; readyCacheTTL keeps a flood of probes (or an attacker hitting
// the open /readyz) from turning into a flood of Kubernetes calls.
const (
	readyCheckTimeout = 2 * time.Second
	readyCacheTTL     = 3 * time.Second
)

// readyCheck is one thing that must work for Vinaire to serve: it returns an error when it does not.
type readyCheck struct {
	name string
	run  func(ctx context.Context) error
}

// readiness answers GET /readyz (Roadmap Phase 116): 200 when every check passes, 503 otherwise. /healthz stays the
// liveness probe (the process is alive); a replica that cannot read the shared sessions or reach its Kubernetes API is
// alive but must not receive traffic. The body is generic — which check failed goes to the log, never to the client.
type readiness struct {
	checks []readyCheck

	mu     sync.Mutex
	at     time.Time
	ready  bool
	called bool
	now    func() time.Time
}

func newReadiness(checks ...readyCheck) *readiness {
	return &readiness{checks: checks, now: time.Now}
}

func (rd *readiness) evaluate(ctx context.Context) bool {
	rd.mu.Lock()
	defer rd.mu.Unlock()
	if rd.called && rd.now().Sub(rd.at) < readyCacheTTL {
		return rd.ready
	}
	ctx, cancel := context.WithTimeout(ctx, readyCheckTimeout)
	defer cancel()
	ok := true
	for _, c := range rd.checks {
		done := make(chan error, 1)
		go func(c readyCheck) {
			defer func() {
				if v := recover(); v != nil {
					done <- safego.Report(safego.Readiness, v)
				}
			}()
			done <- c.run(ctx)
		}(c)
		var err error
		select {
		case err = <-done:
		case <-ctx.Done():
			err = ctx.Err()
		}
		if err != nil {
			slog.Warn("not ready", "check", c.name, "error", err)
			ok = false
			break
		}
	}
	rd.called, rd.ready, rd.at = true, ok, rd.now()
	return ok
}

func (rd *readiness) handle(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if rd == nil || rd.evaluate(r.Context()) {
		json.NewEncoder(w).Encode(map[string]string{"status": "ready"})
		return
	}
	w.WriteHeader(http.StatusServiceUnavailable)
	json.NewEncoder(w).Encode(map[string]string{"status": "not ready"})
}

// sessionStoreCheck: with shared sessions the Secret that holds them must be readable. A replica that cannot read it
// keeps serving its last view only until SESSION_STALE_LIMIT; readiness fails at once, so traffic moves to a replica
// that can.
func sessionStoreCheck(kv authn.KV) readyCheck {
	return readyCheck{name: "session store", run: func(ctx context.Context) error {
		_, err := kv.Snapshot(ctx)
		return err
	}}
}

// kubernetesAPICheck: the default cluster's API server answers /version (a public-info read; no data is returned).
func kubernetesAPICheck(registry *clusters.Registry) readyCheck {
	return readyCheck{name: "kubernetes api", run: func(ctx context.Context) error {
		d := registry.Default()
		if d == nil || d.Clientset == nil {
			return nil // intentionally absent: Vinaire can run with no cluster and says so in the UI
		}
		return d.Clientset.Discovery().RESTClient().Get().AbsPath("/version").Do(ctx).Error()
	}}
}

// configFreshnessCheck (CONFIG_MAX_STALENESS, Roadmap VAI-07): a replica whose applied security settings could not be
// refreshed within the limit is alive but must not receive traffic. The body of /readyz stays generic; the log says why.
func configFreshnessCheck(freshness func() (time.Time, bool)) readyCheck {
	return readyCheck{name: "security settings", run: func(ctx context.Context) error {
		if last, stale := freshness(); stale {
			return fmt.Errorf("the saved settings were last read and applied at %s", last.UTC().Format(time.RFC3339))
		}
		return nil
	}}
}
