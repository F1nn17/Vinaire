package api

import (
	"net/http/httptest"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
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
