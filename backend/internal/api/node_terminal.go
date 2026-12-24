package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/time/rate"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/f1nn17/vinaire/backend/internal/clusters"
	"github.com/f1nn17/vinaire/backend/internal/provision"
)

// The node terminal (owner's decision of 2026-12-23): an SSH shell on a node of the cluster, with the login the
// person types each time. Off unless the operator switches it on (NODE_TERMINAL_ENABLED) — see AGENTS.md.

// Opening one is an outbound login attempt of the caller's choosing: a few, then one every few seconds.
var nodeTerminalLimiter = NewWriteRateLimiter(rate.Every(6*time.Second), 5)

type nodeAddress struct {
	Node         string `json:"node"`
	Address      string `json:"address"`
	ControlPlane bool   `json:"controlPlane"`
}

type nodeTerminalStatus struct {
	Enabled bool          `json:"enabled"`
	Nodes   []nodeAddress `json:"nodes"`
}

// addressRank: IPs before names — an IP is what will really be dialed.
var addressRank = map[corev1.NodeAddressType]int{
	corev1.NodeInternalIP: 0, corev1.NodeExternalIP: 1, corev1.NodeInternalDNS: 2, corev1.NodeExternalDNS: 3, corev1.NodeHostName: 4,
}

// ParseNodeTerminalCIDRs reads NODE_TERMINAL_ALLOWED_CIDRS: a comma-separated list of networks in CIDR form.
// Empty means no restriction beyond "an address of a node". Anything else that doesn't parse is an error, so a
// typo can't quietly leave the terminal open wider than the operator meant.
func ParseNodeTerminalCIDRs(s string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	if strings.TrimSpace(s) == "" {
		return out, nil
	}
	for _, part := range strings.Split(s, ",") {
		prefix, err := netip.ParsePrefix(strings.TrimSpace(part))
		if err != nil || prefix.Addr().Is4In6() {
			return nil, fmt.Errorf("%q is not a network in CIDR form (like 10.0.0.0/24)", strings.TrimSpace(part))
		}
		out = append(out, prefix.Masked())
	}
	return out, nil
}

// ipAllowed says whether the address about to be dialed is inside one of the allowed networks (any, if none).
func ipAllowed(allowed []netip.Prefix, ip string) bool {
	if len(allowed) == 0 {
		return true
	}
	addr, err := netip.ParseAddr(ip)
	if err != nil {
		return false
	}
	addr = addr.Unmap()
	return slices.ContainsFunc(allowed, func(p netip.Prefix) bool { return p.Contains(addr) })
}

// nodeAddresses lists where the cluster's nodes say they can be reached: control-plane nodes first, a node's IPs
// before its names.
func nodeAddresses(nodes []corev1.Node) []nodeAddress {
	var control, workers []nodeAddress
	for _, n := range nodes {
		_, isControl := n.Labels["node-role.kubernetes.io/control-plane"]
		if !isControl {
			_, isControl = n.Labels["node-role.kubernetes.io/master"]
		}
		addresses := slices.Clone(n.Status.Addresses)
		slices.SortStableFunc(addresses, func(a, b corev1.NodeAddress) int { return addressRank[a.Type] - addressRank[b.Type] })
		for _, a := range addresses {
			switch a.Type {
			case corev1.NodeInternalIP, corev1.NodeExternalIP, corev1.NodeInternalDNS, corev1.NodeExternalDNS, corev1.NodeHostName:
				entry := nodeAddress{Node: n.Name, Address: a.Address, ControlPlane: isControl}
				if isControl {
					control = append(control, entry)
				} else {
					workers = append(workers, entry)
				}
			}
		}
	}
	return append(control, workers...)
}

func isNodeAddress(nodes []nodeAddress, host string) bool {
	for _, n := range nodes {
		if host != "" && strings.EqualFold(n.Address, host) {
			return true
		}
	}
	return false
}

func (h *Handler) clusterNodeAddresses(ctx context.Context, clientset *kubernetes.Clientset) ([]nodeAddress, error) {
	list, err := clientset.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	return nodeAddresses(list.Items), nil
}

// NodeTerminalStatus handles GET /api/v1/nodes/terminal: whether the operator allows it and which addresses may
// be connected to.
func (h *Handler) NodeTerminalStatus(w http.ResponseWriter, r *http.Request) {
	out := nodeTerminalStatus{Enabled: h.NodeTerminalEnabled, Nodes: []nodeAddress{}}
	if !out.Enabled {
		respondJSON(w, out)
		return
	}
	_, clientset, ok := h.resolveCluster(w, r)
	if !ok {
		return
	}
	nodes, err := h.clusterNodeAddresses(r.Context(), clientset)
	if err != nil {
		respondK8sError(w, err)
		return
	}
	out.Nodes = append(out.Nodes, nodes...)
	respondJSON(w, out)
}

// NodeTerminalHostKey reads the SSH host key of one of the cluster's nodes, for the person to compare.
func (h *Handler) NodeTerminalHostKey(w http.ResponseWriter, r *http.Request) {
	_, clientset, ok := h.authorizeNodeTerminal(w, r)
	if !ok {
		return
	}
	var req hostKeyRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, `request body must be {"host": "...", "port": 22}`)
		return
	}
	if req.Port == 0 {
		req.Port = 22
	}
	listCtx, cancelList := context.WithTimeout(r.Context(), ClusterReadTimeout)
	defer cancelList()
	address, err := h.nodeTerminalAddress(listCtx, clientset, req.Host, req.Port)
	if err != nil {
		respondError(w, http.StatusBadRequest, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	info, err := provision.FetchHostKey(ctx, address)
	if err != nil {
		respondError(w, http.StatusBadGateway, hostKeyProbeFailed)
		return
	}
	respondJSON(w, hostKeyResponse{Fingerprint: info.Fingerprint, KeyType: info.KeyType, Address: address})
}

// authorizeNodeTerminal: switched on, a secure transport, the right to create nodes (who may grow the cluster may
// log in to its machines), and not too fast.
func (h *Handler) authorizeNodeTerminal(w http.ResponseWriter, r *http.Request) (*clusters.Entry, *kubernetes.Clientset, bool) {
	if !h.NodeTerminalEnabled {
		h.terminalRefused(provision.TerminalDisabled)
		respondError(w, http.StatusServiceUnavailable, "the node terminal is switched off (chart value nodeTerminal.enabled)")
		return nil, nil, false
	}
	if !h.requireSecureTransport(w, r) {
		h.terminalRefused(provision.TerminalTransport)
		return nil, nil, false
	}
	entry, clientset, ok := h.resolveCluster(w, r)
	if !ok {
		h.terminalRefused(provision.TerminalCluster)
		return nil, nil, false
	}
	if !requireNodeCreate(r.Context(), w, clientset) {
		h.terminalRefused(provision.TerminalForbidden)
		return nil, nil, false
	}
	if !nodeTerminalLimiter.limiterFor(ownerKey(r)).Allow() {
		h.terminalRefused(provision.TerminalRate)
		respondError(w, http.StatusTooManyRequests, "too many attempts — wait a little and try again")
		return nil, nil, false
	}
	return entry, clientset, true
}

func (h *Handler) terminalRefused(reason string) {
	if h.NodeTerminalRefused != nil {
		h.NodeTerminalRefused(reason)
	}
}

// Refused and Closed implement stream.NodeTerminalGate.
func (g NodeTerminalGate) Refused(reason string) { g.h.terminalRefused(reason) }

func (g NodeTerminalGate) Closed(reason string) {
	if g.h.NodeTerminalClosed != nil {
		g.h.NodeTerminalClosed(reason)
	}
}

// nodeTerminalAddress is the host:port to dial, only if host is an address a Node object of the cluster names. That
// stops a mistake, not somebody who may create Node objects (they write the addresses): the boundary the operator
// controls is NodeTerminalCIDRs, checked against the IP that will really be dialed.
func (h *Handler) nodeTerminalAddress(ctx context.Context, clientset *kubernetes.Clientset, host string, port int) (string, error) {
	if !sshPortAllowed(port) {
		return "", errors.New("that port is not allowed for SSH on this installation (default: 22; the operator can list more in PROVISION_SSH_PORTS)")
	}
	nodes, err := h.clusterNodeAddresses(ctx, clientset)
	if err != nil {
		return "", errors.New("couldn't list the cluster's nodes")
	}
	if !isNodeAddress(nodes, host) {
		return "", errors.New("that is not an address of a node of this cluster")
	}
	ip, err := provision.ValidateTarget(ctx, host, port, "")
	if err != nil {
		return "", err
	}
	if !ipAllowed(h.NodeTerminalCIDRs, ip) {
		return "", errors.New("that address is outside the networks the operator allows for the node terminal (chart value nodeTerminal.allowedCIDRs)")
	}
	return net.JoinHostPort(ip, strconv.Itoa(port)), nil
}

type nodeTerminalStart struct {
	provisionTarget
	Cols int `json:"cols"`
	Rows int `json:"rows"`
}

// NodeTerminalGate is what stream.ServeNodeTerminal asks before it connects (it can't be named there: stream
// already imports this package).
func (h *Handler) NodeTerminalGate() NodeTerminalGate { return NodeTerminalGate{h} }

// NodeTerminalGate implements stream.NodeTerminalGate.
type NodeTerminalGate struct{ h *Handler }

// withCluster: a WebSocket can't send the X-Cluster header, so the cluster comes as ?cluster=.
func withCluster(r *http.Request) *http.Request {
	c := r.Clone(r.Context())
	c.Header.Set(clusterHeader, r.URL.Query().Get("cluster"))
	return c
}

func (g NodeTerminalGate) Authorize(w http.ResponseWriter, r *http.Request) (*clusters.Entry, bool) {
	entry, _, ok := g.h.authorizeNodeTerminal(w, withCluster(r))
	return entry, ok
}

func (g NodeTerminalGate) Prepare(ctx context.Context, r *http.Request, first []byte) (provision.NodeTerminalTarget, error) {
	var req nodeTerminalStart
	if err := json.Unmarshal(first, &req); err != nil {
		return provision.NodeTerminalTarget{}, errors.New("the first message must be the login")
	}
	if req.Port == 0 {
		req.Port = 22
	}
	target, err := req.toTarget("server")
	if err != nil {
		return provision.NodeTerminalTarget{}, err
	}
	_, cfg, ok := g.h.resolveRESTConfig(discardResponse{}, withCluster(r))
	if !ok {
		return provision.NodeTerminalTarget{}, errors.New("unknown cluster")
	}
	clientset, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return provision.NodeTerminalTarget{}, errors.New("kubernetes client unavailable")
	}
	address, err := g.h.nodeTerminalAddress(ctx, clientset, target.Host, target.Port)
	if err != nil {
		return provision.NodeTerminalTarget{}, err
	}
	if req.Cols < 1 || req.Cols > 1000 || req.Rows < 1 || req.Rows > 1000 {
		req.Cols, req.Rows = 80, 24
	}
	return provision.NodeTerminalTarget{
		Host: target.Host, Port: target.Port, Address: address, Creds: target.Creds, AuthType: req.Auth.Type,
		Fingerprint: target.HostKeyFingerprint, Cols: req.Cols, Rows: req.Rows,
	}, nil
}

// discardResponse swallows resolveRESTConfig's error answer: after the upgrade there is no HTTP response left.
type discardResponse struct{}

func (discardResponse) Header() http.Header         { return http.Header{} }
func (discardResponse) Write(p []byte) (int, error) { return len(p), nil }
func (discardResponse) WriteHeader(int)             {}
