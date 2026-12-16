package api

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"k8s.io/client-go/kubernetes/fake"

	"github.com/f1nn17/vinaire/backend/internal/oidcbroker"
)

// Roadmap Phase 127: the rules that turn provider groups into chart roles are Vinaire's own configuration.

func groupRolesHarness(t *testing.T, docs *fakeDocs) *harness {
	t.Helper()
	hs := newHarness(t, "token")
	hs.h.AuthDocs = docs
	hs.h.BrokerClientset, hs.h.BrokerNamespace = fake.NewSimpleClientset(), "vinaire-users"
	hs.h.GroupRolesEnabled, hs.h.RolePrefix = true, "vinaire"
	hs.api.grant("admin", "vinaire.io/auth/get", "vinaire.io/auth/update")
	hs.api.grant("viewer", "/pods/list")
	return hs
}

const oneRule = `{"rules":[{"group":"/team/ops","role":"reader","namespaces":["apps","dev"]}]}`

func TestGroupRulesNeedTheRightToReadAndToChangeThem(t *testing.T) {
	hs := groupRolesHarness(t, newFakeDocs(true))
	if w := hs.call(hs.h.GroupRolesGet, "GET", "viewer"); w.Code != http.StatusForbidden {
		t.Errorf("read without the right: %d", w.Code)
	}
	if w := hs.post(hs.h.GroupRolesPut, "PUT", "viewer", map[string]any{"rules": []any{}}); w.Code != http.StatusForbidden {
		t.Errorf("write without the right: %d", w.Code)
	}
	if w := hs.call(hs.h.GroupRolesGet, "GET", ""); w.Code != http.StatusUnauthorized {
		t.Errorf("read without a session: %d", w.Code)
	}
	if rules, _ := hs.h.readGroupRules(t.Context()); len(rules) != 0 {
		t.Error("a refused caller changed the rules")
	}
}

func TestGroupRulesAreSavedSealedAndTheNextReadSeesThem(t *testing.T) {
	docs := newFakeDocs(true)
	hs := groupRolesHarness(t, docs)
	w := hs.post(hs.h.GroupRolesPut, "PUT", "admin", map[string]any{"rules": []oidcbroker.GroupRule{{Group: "/team/ops", Role: "reader", Namespaces: []string{"dev", "apps"}}}})
	if w.Code != http.StatusOK {
		t.Fatalf("put: %d %s", w.Code, w.Body)
	}
	if string(docs.docs[groupRolesDocName]) == "" {
		t.Fatal("nothing was saved to the settings document")
	}
	src := hs.h.GroupRulesSource()
	if src == nil {
		t.Fatal("no source although the feature is available")
	}
	rules, err := src(t.Context())
	if err != nil || len(rules) != 1 || rules[0].Group != "team/ops" || rules[0].Namespaces[0] != "apps" {
		t.Fatalf("rules read back: %+v %v", rules, err)
	}
	g := hs.call(hs.h.GroupRolesGet, "GET", "admin")
	if g.Code != http.StatusOK || !strings.Contains(g.Body.String(), `"available":true`) || !strings.Contains(g.Body.String(), "team/ops") {
		t.Errorf("get: %d %s", g.Code, g.Body)
	}
}

func TestAChangeMadeOnAnotherReplicaIsSeenWithinTheCacheTime(t *testing.T) {
	docs := newFakeDocs(true)
	a, b := groupRolesHarness(t, docs), groupRolesHarness(t, docs)
	src := b.h.GroupRulesSource()
	if r, _ := src(t.Context()); len(r) != 0 {
		t.Fatal("rules before any save")
	}
	if w := a.post(a.h.GroupRolesPut, "PUT", "admin", map[string]any{"rules": []oidcbroker.GroupRule{{Group: "ops", Role: "viewer"}}}); w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	b.h.groupRules.mu.Lock()
	b.h.groupRules.at = time.Now().Add(-2 * groupRolesCacheTTL)
	b.h.groupRules.mu.Unlock()
	if r, _ := src(t.Context()); len(r) != 1 || r[0].Role != "viewer" {
		t.Fatalf("the other replica read %+v", r)
	}
}

func TestGroupRulesRefuseWhatTheBrokerWouldNeverBind(t *testing.T) {
	hs := groupRolesHarness(t, newFakeDocs(true))
	for name, body := range map[string]string{
		"cluster-admin":     `{"rules":[{"group":"ops","role":"cluster-admin"}]}`,
		"installer":         `{"rules":[{"group":"ops","role":"installer"}]}`,
		"admin":             `{"rules":[{"group":"ops","role":"admin"}]}`,
		"unknown field":     `{"rules":[{"group":"ops","role":"reader","subjects":["x"]}]}`,
		"bad namespace":     `{"rules":[{"group":"ops","role":"reader","namespaces":["Bad_NS"]}]}`,
		"empty group":       `{"rules":[{"group":"","role":"reader"}]}`,
		"not an object":     `[]`,
		"control character": `{"rules":[{"group":"a\u0000b","role":"reader"}]}`,
	} {
		w := hs.post(hs.h.GroupRolesPut, "PUT", "admin", jsonRaw(body))
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	if r, _ := hs.h.readGroupRules(t.Context()); len(r) != 0 {
		t.Errorf("a refused body was saved: %+v", r)
	}
}

type jsonRaw string

func (j jsonRaw) MarshalJSON() ([]byte, error) { return []byte(j), nil }

func TestGroupRulesSaysWhyItCannotWorkHere(t *testing.T) {
	for name, mod := range map[string]func(*Handler){
		"off":         func(h *Handler) { h.GroupRolesEnabled = false },
		"no cluster":  func(h *Handler) { h.BrokerClientset = nil },
		"no prefix":   func(h *Handler) { h.RolePrefix = "" },
		"no store":    func(h *Handler) { h.AuthDocs = nil },
		"unencrypted": func(h *Handler) { h.AuthDocs = newFakeDocs(false) },
	} {
		hs := groupRolesHarness(t, newFakeDocs(true))
		mod(hs.h)
		if ok, why := hs.h.groupRolesAvailable(); ok || why == "" {
			t.Errorf("%s: available=%v why=%q", name, ok, why)
		}
		if hs.h.GroupRulesSource() != nil {
			t.Errorf("%s: a rules source exists, so the broker would bind", name)
		}
		if w := hs.post(hs.h.GroupRolesPut, "PUT", "admin", jsonRaw(oneRule)); w.Code != http.StatusConflict {
			t.Errorf("%s: put %d", name, w.Code)
		}
		g := hs.call(hs.h.GroupRolesGet, "GET", "admin")
		if g.Code != http.StatusOK || !strings.Contains(g.Body.String(), `"available":false`) {
			t.Errorf("%s: get %d %s", name, g.Code, g.Body)
		}
	}
}
