package k8s

import (
	"context"
	"strings"
	"testing"
	"time"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/f1nn17/vinaire/backend/internal/netguard"
)

// Roadmap Phase 163: port-forward and the du exec open sockets of their own, which client-go does not send through
// rest.Config.Dial. The cloud metadata address is refused by the guard before anything is sent.
func TestUpgradedConnectionsGoThroughTheDialGuard(t *testing.T) {
	cfg := &rest.Config{Host: "https://169.254.169.254:6443", Dial: netguard.DialContext(true)}
	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	_, err = DialPodPort(ctx, cs, cfg, "a", "p", 80)
	if err == nil || !strings.Contains(err.Error(), "refusing to connect") {
		t.Errorf("port-forward went around the dial guard: %v", err)
	}
	_, _, err = MeasureMount(ctx, cs, cfg, "a", ClaimMount{Pod: "p", Container: "c", Path: "/data"})
	if err == nil || !strings.Contains(err.Error(), "refusing to connect") {
		t.Errorf("the du exec went around the dial guard: %v", err)
	}
}
