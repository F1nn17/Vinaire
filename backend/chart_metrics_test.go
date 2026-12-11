package main

import (
	"strings"
	"testing"

	"helm.sh/helm/v3/pkg/chart/loader"
	"helm.sh/helm/v3/pkg/chartutil"
	"helm.sh/helm/v3/pkg/engine"
)

// renderChartWithAPIs is renderChartSDK with extra API versions the cluster is said to serve (a CRD's group).
func renderChartWithAPIs(t *testing.T, vals map[string]any, apis ...string) (string, error) {
	t.Helper()
	ch, err := loader.Load("../charts/vinaire")
	if err != nil {
		t.Fatal(err)
	}
	caps := chartutil.DefaultCapabilities.Copy()
	caps.APIVersions = append(caps.APIVersions, apis...)
	rv, err := chartutil.ToRenderValues(ch, vals, chartutil.ReleaseOptions{Name: "vinaire", Namespace: "vinaire", IsInstall: true}, caps)
	if err != nil {
		return "", err
	}
	out, err := engine.Render(ch, rv)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	for _, v := range out {
		b.WriteString(v)
	}
	return b.String(), nil
}

// Roadmap Phase 117: the Prometheus endpoint is off by default - no port, no variable, no Service, no ServiceMonitor.
func TestChartHasNoMetricsByDefault(t *testing.T) {
	out, err := renderChartWithAPIs(t, nil, "monitoring.coreos.com/v1")
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"METRICS_ADDR", "-metrics\n", "kind: ServiceMonitor", "name: metrics\n", "containerPort: 9090"} {
		if strings.Contains(out, bad) {
			t.Errorf("a default render contains %q", bad)
		}
	}
}

func TestChartRendersMetricsWhenEnabled(t *testing.T) {
	out, err := renderChartWithAPIs(t, map[string]any{"metrics": map[string]any{"enabled": true, "port": 9191}})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`name: METRICS_ADDR`, `value: ":9191"`, "containerPort: 9191", "name: vinaire-metrics", "type: ClusterIP", "targetPort: metrics"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q", want)
		}
	}
	if strings.Contains(out, "kind: ServiceMonitor") {
		t.Error("a ServiceMonitor without serviceMonitor.enabled")
	}
	// the metrics Service is not the UI's Service and the Ingress never points at it
	if strings.Contains(out, "port: 9191") && strings.Contains(out, "kind: Ingress") {
		t.Error("an Ingress next to the metrics port")
	}
}

func TestChartServiceMonitorNeedsTheCRD(t *testing.T) {
	vals := map[string]any{"metrics": map[string]any{"enabled": true, "serviceMonitor": map[string]any{"enabled": true, "labels": map[string]any{"release": "prom"}}}}
	without, err := renderChartWithAPIs(t, vals)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(without, "kind: ServiceMonitor") {
		t.Error("a ServiceMonitor on a cluster without monitoring.coreos.com/v1")
	}
	with, err := renderChartWithAPIs(t, vals, "monitoring.coreos.com/v1")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"kind: ServiceMonitor", "release: prom", "app.kubernetes.io/component: metrics", "port: metrics"} {
		if !strings.Contains(with, want) {
			t.Errorf("missing %q", want)
		}
	}
	// enabled=false of metrics wins over the ServiceMonitor switch
	off, err := renderChartWithAPIs(t, map[string]any{"metrics": map[string]any{"serviceMonitor": map[string]any{"enabled": true}}}, "monitoring.coreos.com/v1")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(off, "kind: ServiceMonitor") {
		t.Error("a ServiceMonitor with metrics.enabled=false")
	}
}

// The metrics port is opened by the NetworkPolicy only to the peers named, and never when none is named.
func TestChartNetworkPolicyOpensMetricsOnlyToNamedPeers(t *testing.T) {
	base := func(from []any) map[string]any {
		return map[string]any{"networkPolicy": map[string]any{"enabled": true},
			"metrics": map[string]any{"enabled": true, "networkPolicy": map[string]any{"from": from}}}
	}
	none, err := renderChartWithAPIs(t, base(nil))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(none, "port: 9090") && strings.Contains(none, "kind: NetworkPolicy") && strings.Contains(none, "the metrics port") {
		t.Error("the metrics port is open with nobody named")
	}
	named, err := renderChartWithAPIs(t, base([]any{map[string]any{"namespaceSelector": map[string]any{"matchLabels": map[string]any{"team": "mon"}}}}))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(named, "the metrics port") || !strings.Contains(named, "team: mon") {
		t.Errorf("the named peer is missing:\n%s", named)
	}
	if strings.Contains(named, "ipBlock:\n            cidr: 0.0.0.0/0\n            except: [\"169.254.0.0/16\"]\n      ports:\n        - {port: 9090") {
		t.Error("egress to the metrics port")
	}
}

func TestChartRefusesMetricsOnThePublicPort(t *testing.T) {
	if _, err := renderChartWithAPIs(t, map[string]any{"metrics": map[string]any{"enabled": true, "port": 8080}}); err == nil {
		t.Error("metrics.port=8080 (the UI's port) was accepted")
	}
}
