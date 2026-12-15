// Package kubeclient holds the one place that decides how fast Vinaire may talk to a Kubernetes API server
// (Roadmap Phase 121, found by the load test).
//
// client-go's default is 5 requests/s with a burst of 10 per client. Vinaire builds one client per cluster and
// every person's list/get request goes through it, so with the defaults a cluster saw at most five calls a
// second from the whole of Vinaire — 50 people opening a page queued for tens of seconds. The limits are
// raised to values an API server handles easily (it has its own priority and fairness) and can be set by the
// operator.
package kubeclient

import (
	"log/slog"
	"os"
	"strconv"

	"k8s.io/client-go/rest"
)

const (
	// DefaultQPS and DefaultBurst are Vinaire's defaults for requests per second to one cluster (client-go: 5 / 10).
	DefaultQPS   = 100
	DefaultBurst = 200
	maxQPS       = 5000
)

// Limits reads KUBE_CLIENT_QPS and KUBE_CLIENT_BURST. A value that is not a positive number within bounds is
// ignored (logged) and the default is used: a typo must not turn the limiter off or make it useless.
func Limits() (qps float32, burst int) {
	qps, burst = DefaultQPS, DefaultBurst
	if v := os.Getenv("KUBE_CLIENT_QPS"); v != "" {
		if f, err := strconv.ParseFloat(v, 32); err == nil && f >= 1 && f <= maxQPS {
			qps = float32(f)
			burst = int(f * 2)
		} else {
			slog.Warn("KUBE_CLIENT_QPS ignored: want a number from 1 to 5000", "value", v)
		}
	}
	if v := os.Getenv("KUBE_CLIENT_BURST"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 1 && n <= 2*maxQPS {
			burst = n
		} else {
			slog.Warn("KUBE_CLIENT_BURST ignored: want a whole number from 1 to 10000", "value", v)
		}
	}
	if float32(burst) < qps {
		burst = int(qps)
	}
	return qps, burst
}

// Apply sets the limits on cfg unless it already carries its own (a caller that set QPS deliberately keeps it).
func Apply(cfg *rest.Config) *rest.Config {
	if cfg == nil || cfg.QPS != 0 || cfg.Burst != 0 || cfg.RateLimiter != nil {
		return cfg
	}
	cfg.QPS, cfg.Burst = Limits()
	return cfg
}
