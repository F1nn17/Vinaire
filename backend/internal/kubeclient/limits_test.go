package kubeclient

import (
	"testing"

	"k8s.io/client-go/rest"
)

func TestDefaultsAreRaisedAboveClientGo(t *testing.T) {
	t.Setenv("KUBE_CLIENT_QPS", "")
	t.Setenv("KUBE_CLIENT_BURST", "")
	cfg := Apply(&rest.Config{})
	if cfg.QPS < 50 || cfg.Burst < 100 {
		t.Fatalf("qps %v burst %d: the client-go defaults (5/10) made one cluster a bottleneck for every user", cfg.QPS, cfg.Burst)
	}
}

func TestOperatorValuesApplyAndGarbageDoesNot(t *testing.T) {
	t.Setenv("KUBE_CLIENT_QPS", "20")
	t.Setenv("KUBE_CLIENT_BURST", "")
	if q, b := Limits(); q != 20 || b != 40 {
		t.Fatalf("%v/%d", q, b)
	}
	for _, bad := range []string{"0", "-3", "abc", "1e9", "NaN"} {
		t.Setenv("KUBE_CLIENT_QPS", bad)
		if q, _ := Limits(); q != DefaultQPS {
			t.Fatalf("%q was accepted: %v", bad, q)
		}
	}
}

func TestACallersOwnLimitIsKept(t *testing.T) {
	cfg := Apply(&rest.Config{QPS: 3, Burst: 4})
	if cfg.QPS != 3 || cfg.Burst != 4 {
		t.Fatal("a deliberate limit was overwritten")
	}
}

func TestBurstIsNeverBelowQPS(t *testing.T) {
	t.Setenv("KUBE_CLIENT_QPS", "300")
	t.Setenv("KUBE_CLIENT_BURST", "10")
	if q, b := Limits(); float32(b) < q {
		t.Fatalf("%v/%d", q, b)
	}
}
