package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	"golang.org/x/time/rate"
	"k8s.io/client-go/kubernetes"
	metricsclientset "k8s.io/metrics/pkg/client/clientset/versioned"

	"github.com/f1nn17/vinaire/backend/internal/api/nodes"
	"github.com/f1nn17/vinaire/backend/internal/clusters"
	"github.com/f1nn17/vinaire/backend/internal/provision"
)

// Nodes are the handlers of the node routes (internal/api/nodes). Call it once the Handler is configured.
func (h *Handler) Nodes() *nodes.Handler {
	return nodes.New(nodesHost{areaHost{h}}, nodes.Config{
		Provisions:      h.Provisions,
		TerminalEnabled: h.NodeTerminalEnabled,
		TerminalCIDRs:   h.NodeTerminalCIDRs,
		TerminalRefused: h.NodeTerminalRefused,
		TerminalClosed:  h.NodeTerminalClosed,
	})
}

// Both calls dial a machine of the caller's choosing: a few per person, then one every few seconds. Stricter than the
// general write limiter. Kept here, not in the area, so that every Handler of the area shares the same buckets.
var (
	hostKeyProbeLimiter = NewWriteRateLimiter(rate.Every(6*time.Second), 5)
	nodeTerminalLimiter = NewWriteRateLimiter(rate.Every(6*time.Second), 5)
)

// nodesHost is this package as internal/api/nodes sees it.
type nodesHost struct{ areaHost }

// areaCluster is nodes.Cluster. The entry stays in this package: the area reaches only the caller's clients.
type areaCluster struct {
	h         *Handler
	entry     *clusters.Entry
	clientset *kubernetes.Clientset
}

func (c areaCluster) Clientset() *kubernetes.Clientset { return c.clientset }

func (c areaCluster) Metrics(r *http.Request) *metricsclientset.Clientset {
	return c.h.metricsFor(r, c.entry)
}

func (c areaCluster) Kubeadm() bool { return c.entry.Type() == clusters.TypeKubeadm }

func (c areaCluster) Server() string {
	if c.entry.RESTConfig == nil {
		return ""
	}
	return c.entry.RESTConfig.Host
}

func (a nodesHost) Cluster(w http.ResponseWriter, r *http.Request) (nodes.Cluster, bool) {
	entry, clientset, ok := a.h.resolveCluster(w, r)
	if !ok {
		return nil, false
	}
	return areaCluster{a.h, entry, clientset}, true
}

func (a nodesHost) SocketClientset(r *http.Request) (*kubernetes.Clientset, error) {
	_, cfg, ok := a.h.resolveRESTConfig(discardResponse{}, withCluster(r))
	if !ok {
		return nil, errors.New("unknown cluster")
	}
	clientset, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, errors.New("kubernetes client unavailable")
	}
	return clientset, nil
}

func (a nodesHost) SecureTransport(w http.ResponseWriter, r *http.Request) bool {
	return a.h.requireSecureTransport(w, r)
}

func (nodesHost) AllowHostKeyProbe(r *http.Request) bool {
	return hostKeyProbeLimiter.limiterFor(ownerKey(r)).Allow()
}

func (nodesHost) AllowTerminal(r *http.Request) bool {
	return nodeTerminalLimiter.limiterFor(ownerKey(r)).Allow()
}

func (nodesHost) Owner(r *http.Request) string { return ownerKey(r) }

func (nodesHost) ReadTimeout() time.Duration { return ClusterReadTimeout }

// NodeTerminalGate is what stream.ServeNodeTerminal asks before it connects (it can't be named there: stream
// doesn't import this package).
func (h *Handler) NodeTerminalGate() NodeTerminalGate { return NodeTerminalGate{h} }

// NodeTerminalGate implements stream.NodeTerminalGate. It takes the area's handlers at each call, so what is configured
// after the gate was made (the metrics counters) still counts.
type NodeTerminalGate struct{ h *Handler }

// withCluster: a WebSocket can't send the X-Cluster header, so the cluster comes as ?cluster=.
func withCluster(r *http.Request) *http.Request {
	c := r.Clone(r.Context())
	c.Header.Set(clusterHeader, r.URL.Query().Get("cluster"))
	return c
}

// Authorize lets the request open a terminal, or writes why not, and names the registry entry the stream is bound to.
func (g NodeTerminalGate) Authorize(w http.ResponseWriter, r *http.Request) (*clusters.Entry, bool) {
	cluster, ok := g.h.Nodes().AuthorizeTerminal(w, withCluster(r))
	c, isArea := cluster.(areaCluster)
	if !ok || !isArea {
		return nil, false
	}
	return c.entry, true
}

// Prepare settles what the first message asks to dial.
func (g NodeTerminalGate) Prepare(ctx context.Context, r *http.Request, first []byte) (provision.NodeTerminalTarget, error) {
	return g.h.Nodes().PrepareTerminal(ctx, r, first)
}

// Refused counts a terminal that was not opened.
func (g NodeTerminalGate) Refused(reason string) { g.h.Nodes().TerminalRefused(reason) }

// Closed counts a terminal the guard closed.
func (g NodeTerminalGate) Closed(reason string) { g.h.Nodes().TerminalClosed(reason) }

// discardResponse swallows resolveRESTConfig's error answer: after the upgrade there is no HTTP response left.
type discardResponse struct{}

func (discardResponse) Header() http.Header         { return http.Header{} }
func (discardResponse) Write(p []byte) (int, error) { return len(p), nil }
func (discardResponse) WriteHeader(int)             {}
