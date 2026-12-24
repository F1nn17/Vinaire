package main

import (
	"os"
	"regexp"
	"testing"

	"sigs.k8s.io/yaml"
)

// Roadmap Phase 141: every alert of the chart has a promtool test in which it fires and one in which it stays silent
// (scripts/alerts/alerts_test.yaml; `promtool test rules` itself runs in CI, scripts/test-alerts.sh).
func TestEveryAlertIsTestedFiringAndSilent(t *testing.T) {
	rules, err := os.ReadFile("../charts/vinaire/templates/prometheusrule.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, m := range regexp.MustCompile(`(?m)^\s*- alert: (\w+)`).FindAllStringSubmatch(string(rules), -1) {
		names = append(names, m[1])
	}
	if len(names) == 0 {
		t.Fatal("no alerts found in the template")
	}
	raw, err := os.ReadFile("../scripts/alerts/alerts_test.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Tests []struct {
			Cases []struct {
				Name string           `json:"alertname"`
				Exp  []map[string]any `json:"exp_alerts"`
			} `json:"alert_rule_test"`
		} `json:"tests"`
	}
	if err := yaml.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	fires, silent := map[string]bool{}, map[string]bool{}
	for _, test := range file.Tests {
		for _, c := range test.Cases {
			if len(c.Exp) > 0 {
				fires[c.Name] = true
			} else {
				silent[c.Name] = true
			}
		}
	}
	for _, n := range names {
		if !fires[n] {
			t.Errorf("alert %s has no test in which it fires", n)
		}
		if !silent[n] {
			t.Errorf("alert %s has no test in which it stays silent", n)
		}
	}
}
