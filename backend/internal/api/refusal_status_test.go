package api

import (
	"net/http"
	"strings"
	"testing"
)

// Roadmap Phase 173: what the cluster refuses is answered as refused. The pod page said "not found" to a person whose
// right to the pod had just been taken away.
func TestAPodOrSecretTheClusterRefusesIsNotReportedAsMissing(t *testing.T) {
	hs := newHarness(t, "token")
	hs.api.refuse = true
	for name, c := range map[string]struct {
		handler http.HandlerFunc
		body    string
	}{
		"pod":    {hs.h.PodDetail, ""},
		"reveal": {hs.h.RevealSecretKey, `{"key":"password"}`},
	} {
		w := hs.act(c.handler, map[string]string{"namespace": "app", "name": "web"}, c.body)
		if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "the cluster says no") {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
}
