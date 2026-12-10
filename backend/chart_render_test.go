package main

import (
	"strings"
	"testing"

	"helm.sh/helm/v3/pkg/chart/loader"
	"helm.sh/helm/v3/pkg/chartutil"
	"helm.sh/helm/v3/pkg/engine"
)

// renderChartSDK renders the chart in ../charts/vinaire with the given overrides (the schema is validated too) and
// returns the concatenated manifests.
func renderChartSDK(t *testing.T, vals map[string]any) (string, error) {
	t.Helper()
	ch, err := loader.Load("../charts/vinaire")
	if err != nil {
		t.Fatal(err)
	}
	rv, err := chartutil.ToRenderValues(ch, vals, chartutil.ReleaseOptions{Name: "vinaire", Namespace: "vinaire", IsInstall: true}, chartutil.DefaultCapabilities)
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

func TestChartProbes(t *testing.T) {
	out, err := renderChartSDK(t, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"startupProbe:", "path: /readyz", "failureThreshold: 36"} {
		if !strings.Contains(out, want) {
			t.Errorf("the Deployment lacks %q", want)
		}
	}
}

// authMode=disabled with the cluster reachable from outside is refused unless the person says they understand.
func TestChartRefusesDisabledAuthOnAnExposedInstall(t *testing.T) {
	bad := []map[string]any{
		{"authMode": "disabled", "ingress": map[string]any{"enabled": true}},
		{"authMode": "disabled", "service": map[string]any{"type": "NodePort"}},
		{"authMode": "disabled", "service": map[string]any{"type": "LoadBalancer"}},
	}
	for _, v := range bad {
		if _, err := renderChartSDK(t, v); err == nil || !strings.Contains(err.Error(), "iUnderstandNoAuthentication") {
			t.Errorf("%v: accepted or wrong error: %v", v, err)
		}
	}
	ok := []map[string]any{
		{"authMode": "disabled"},
		{"authMode": "token", "ingress": map[string]any{"enabled": true}},
		{"authMode": "disabled", "ingress": map[string]any{"enabled": true}, "auth": map[string]any{"iUnderstandNoAuthentication": true}},
	}
	for _, v := range ok {
		if _, err := renderChartSDK(t, v); err != nil {
			t.Errorf("%v: %v", v, err)
		}
	}
}

func TestChartInsecureTokenLoginIsOffUnlessAsked(t *testing.T) {
	out, err := renderChartSDK(t, nil)
	if err != nil || strings.Contains(out, "AUTH_ALLOW_INSECURE_TOKEN_LOGIN") {
		t.Fatalf("default: %v", err)
	}
	out, err = renderChartSDK(t, map[string]any{"auth": map[string]any{"allowInsecureTokenLogin": true}})
	if err != nil || !strings.Contains(out, "AUTH_ALLOW_INSECURE_TOKEN_LOGIN") {
		t.Fatalf("on: %v", err)
	}
	if _, err := renderChartSDK(t, map[string]any{"auth": map[string]any{"allowInsecureTokenLogin": "yes"}}); err == nil {
		t.Fatal("the schema accepted a string")
	}
}
