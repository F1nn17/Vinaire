// Package nodes is the REST handlers of the cluster's machines: the node pages and their actions (Roadmap Phase 40),
// adding and resetting a node over SSH (Phases 30 and 35) and the REST half of the node terminal (Phase 135; the socket is
// internal/stream). An area split off internal/api (docs/adr/split-api-by-area.md): it knows nothing of sessions, the
// cluster registry or the audit log, and asks its Host for what it needs of them.
package nodes

import (
	"net/http"
	"net/netip"
	"time"

	"k8s.io/client-go/kubernetes"
	metricsclientset "k8s.io/metrics/pkg/client/clientset/versioned"

	"github.com/f1nn17/vinaire/backend/internal/provision"
)

// Cluster is the cluster a request names, seen as the caller.
type Cluster interface {
	// Clientset is the caller's own.
	Clientset() *kubernetes.Clientset
	// Metrics is the caller's metrics client, nil when the cluster serves no metrics.
	Metrics(r *http.Request) *metricsclientset.Clientset
	// Kubeadm says the cluster is registered as a kubeadm one.
	Kubeadm() bool
	// Server is the API address as Vinaire knows it, or "".
	Server() string
}

// Host is what this area needs of the API it is part of. Every client it gives out is the caller's own: the area has no
// way to reach Vinaire's identity.
type Host interface {
	// Cluster resolves the cluster the request names. On false the answer has been written.
	Cluster(w http.ResponseWriter, r *http.Request) (Cluster, bool)
	// SocketClientset is the same for a WebSocket that has upgraded: the cluster comes from the query, and there is no
	// HTTP answer left to write, so a refusal is the error.
	SocketClientset(r *http.Request) (*kubernetes.Clientset, error)

	// SecureTransport refuses credentials over plain http. On false the answer has been written.
	SecureTransport(w http.ResponseWriter, r *http.Request) bool
	// AllowHostKeyProbe and AllowTerminal are the per-person limits of the two calls that dial a machine of the caller's
	// choosing.
	AllowHostKeyProbe(r *http.Request) bool
	AllowTerminal(r *http.Request) bool
	// Owner identifies who started a run, so only they can watch it.
	Owner(r *http.Request) string
	// ReadTimeout bounds a read of the cluster.
	ReadTimeout() time.Duration

	Audit(r *http.Request, action, namespace, name string, extra ...any)
}

// Config is the area's own settings.
type Config struct {
	// Provisions tracks the SSH runs; nil disables provisioning.
	Provisions *provision.Registry
	// TerminalEnabled: the SSH terminal on the nodes (NODE_TERMINAL_ENABLED), off by default.
	TerminalEnabled bool
	// TerminalCIDRs: the networks the terminal may connect into (NODE_TERMINAL_ALLOWED_CIDRS); empty = any.
	TerminalCIDRs []netip.Prefix
	// TerminalRefused and TerminalClosed count, for /metrics, a terminal not opened and one the guard closed; nil: not.
	TerminalRefused, TerminalClosed func(reason string)
}

// Handler answers the node routes.
type Handler struct {
	host Host
	cfg  Config
}

// New builds the handlers over host.
func New(host Host, cfg Config) *Handler { return &Handler{host: host, cfg: cfg} }

// clientset is the caller's client of the request's cluster. On false the answer has been written.
func (h *Handler) clientset(w http.ResponseWriter, r *http.Request) (*kubernetes.Clientset, bool) {
	cluster, ok := h.host.Cluster(w, r)
	if !ok {
		return nil, false
	}
	return cluster.Clientset(), true
}
