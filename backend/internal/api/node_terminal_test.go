package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

func TestTheNodeTerminalOnlyReachesTheClustersNodes(t *testing.T) {
	nodes := nodeAddresses([]corev1.Node{
		{ObjectMeta: metav1.ObjectMeta{Name: "w"}, Status: corev1.NodeStatus{Addresses: []corev1.NodeAddress{{Type: corev1.NodeInternalIP, Address: "10.0.0.2"}}}},
		{ObjectMeta: metav1.ObjectMeta{Name: "cp", Labels: map[string]string{"node-role.kubernetes.io/control-plane": "true"}},
			Status: corev1.NodeStatus{Addresses: []corev1.NodeAddress{{Type: corev1.NodeInternalIP, Address: "10.0.0.1"}, {Type: corev1.NodeHostName, Address: "cp"}}}},
	})
	if len(nodes) != 3 || nodes[0].Node != "cp" || !nodes[0].ControlPlane {
		t.Fatalf("control-plane first: %+v", nodes)
	}
	for _, ok := range []string{"10.0.0.1", "10.0.0.2", "CP"} {
		if !isNodeAddress(nodes, ok) {
			t.Errorf("%q is a node", ok)
		}
	}
	for _, no := range []string{"", "10.0.0.3", "github.com", "127.0.0.1"} {
		if isNodeAddress(nodes, no) {
			t.Errorf("%q must be refused", no)
		}
	}
}

func TestTheNodeTerminalIsOffByDefault(t *testing.T) {
	w := httptest.NewRecorder()
	if _, _, ok := (&Handler{}).authorizeNodeTerminal(w, httptest.NewRequest("GET", "/", nil)); ok || w.Code != 503 {
		t.Fatalf("switched off must answer 503, got %d %v", w.Code, ok)
	}
}

// nodesClient is a client of an API server whose Node objects name these addresses.
func nodesClient(t *testing.T, addresses ...corev1.NodeAddress) *kubernetes.Clientset {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(corev1.NodeList{
			TypeMeta: metav1.TypeMeta{Kind: "NodeList", APIVersion: "v1"},
			Items:    []corev1.Node{{ObjectMeta: metav1.ObjectMeta{Name: "n"}, Status: corev1.NodeStatus{Addresses: addresses}}},
		})
	}))
	t.Cleanup(srv.Close)
	client, err := kubernetes.NewForConfig(&rest.Config{Host: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	return client
}

// Whoever writes a Node object chooses its addresses: with allowedCIDRs the dialed IP must be inside them too.
func TestTheNodeTerminalStaysInsideTheAllowedNetworks(t *testing.T) {
	client := nodesClient(t,
		corev1.NodeAddress{Type: corev1.NodeInternalIP, Address: "10.0.0.5"},
		corev1.NodeAddress{Type: corev1.NodeExternalIP, Address: "203.0.113.9"})
	cidrs, err := ParseNodeTerminalCIDRs(" 10.0.0.0/24 ,fd00::/8")
	if err != nil {
		t.Fatal(err)
	}
	h := &Handler{NodeTerminalCIDRs: cidrs}
	if address, err := h.nodeTerminalAddress(context.Background(), client, "10.0.0.5", 22); err != nil || address != "10.0.0.5:22" {
		t.Fatalf("inside: %q %v", address, err)
	}
	if _, err := h.nodeTerminalAddress(context.Background(), client, "203.0.113.9", 22); err == nil || !strings.Contains(err.Error(), "allowedCIDRs") {
		t.Fatalf("a node address outside the networks must be refused: %v", err)
	}
	// a name is judged by the IP it resolves to
	named := nodesClient(t, corev1.NodeAddress{Type: corev1.NodeHostName, Address: "203.0.113.10"})
	if _, err := h.nodeTerminalAddress(context.Background(), named, "203.0.113.10", 22); err == nil {
		t.Fatal("outside")
	}
	if ipAllowed(cidrs, "not-an-ip") || !ipAllowed(cidrs, "::ffff:10.0.0.7") || !ipAllowed(nil, "8.8.8.8") {
		t.Fatal("ipAllowed")
	}
}

func TestNodeAddressesListIPsBeforeNames(t *testing.T) {
	got := nodeAddresses([]corev1.Node{{Status: corev1.NodeStatus{Addresses: []corev1.NodeAddress{
		{Type: corev1.NodeHostName, Address: "n"}, {Type: corev1.NodeExternalIP, Address: "203.0.113.1"}, {Type: corev1.NodeInternalIP, Address: "10.0.0.1"},
	}}}})
	if len(got) != 3 || got[0].Address != "10.0.0.1" || got[1].Address != "203.0.113.1" || got[2].Address != "n" {
		t.Fatalf("%+v", got)
	}
}

func FuzzParseNodeTerminalCIDRs(f *testing.F) {
	for _, s := range []string{"", "10.0.0.0/8", "10.0.0.0/8,fd00::/8", "10.0.0.1", "::ffff:10.0.0.0/104", ",", "0.0.0.0/33"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		out, err := ParseNodeTerminalCIDRs(s)
		if err != nil {
			return
		}
		if len(out) == 0 && strings.TrimSpace(s) != "" {
			t.Fatalf("%q was accepted and restricts nothing", s)
		}
		for _, p := range out {
			if !p.IsValid() {
				t.Fatalf("%q gave an invalid network", s)
			}
		}
	})
}
