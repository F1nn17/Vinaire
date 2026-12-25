package api

import (
	"context"
	"net/http"
	"strings"
	"testing"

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
	if w := hs.call(hs.h.SignIn().GroupRolesGet, "GET", "viewer"); w.Code != http.StatusForbidden {
		t.Errorf("read without the right: %d", w.Code)
	}
	if w := hs.post(hs.h.SignIn().GroupRolesPut, "PUT", "viewer", map[string]any{"rules": []any{}}); w.Code != http.StatusForbidden {
		t.Errorf("write without the right: %d", w.Code)
	}
	if w := hs.call(hs.h.SignIn().GroupRolesGet, "GET", ""); w.Code != http.StatusUnauthorized {
		t.Errorf("read without a session: %d", w.Code)
	}
	if rules := savedRules(hs); rules != "" {
		t.Error("a refused caller changed the rules")
	}
}

func TestGroupRulesAreSavedSealedAndTheNextReadSeesThem(t *testing.T) {
	docs := newFakeDocs(true)
	hs := groupRolesHarness(t, docs)
	w := hs.post(hs.h.SignIn().GroupRolesPut, "PUT", "admin", map[string]any{"rules": []oidcbroker.GroupRule{{Group: "/team/ops", Role: "reader", Namespaces: []string{"dev", "apps"}}}})
	if w.Code != http.StatusOK {
		t.Fatalf("put: %d %s", w.Code, w.Body)
	}
	if string(docs.docs["group-roles"]) == "" {
		t.Fatal("nothing was saved to the settings document")
	}
	src := hs.h.SignIn().GroupRulesSource()
	if src == nil {
		t.Fatal("no source although the feature is available")
	}
	rules, err := src(t.Context())
	if err != nil || len(rules) != 1 || rules[0].Group != "team/ops" || rules[0].Namespaces[0] != "apps" {
		t.Fatalf("rules read back: %+v %v", rules, err)
	}
	g := hs.call(hs.h.SignIn().GroupRolesGet, "GET", "admin")
	if g.Code != http.StatusOK || !strings.Contains(g.Body.String(), `"available":true`) || !strings.Contains(g.Body.String(), "team/ops") {
		t.Errorf("get: %d %s", g.Code, g.Body)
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
		w := hs.post(hs.h.SignIn().GroupRolesPut, "PUT", "admin", jsonRaw(body))
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	if r := savedRules(hs); r != "" {
		t.Errorf("a refused body was saved: %s", r)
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
		if hs.h.SignIn().GroupRulesSource() != nil {
			t.Errorf("%s: a rules source exists, so the broker would bind", name)
		}
		if w := hs.post(hs.h.SignIn().GroupRolesPut, "PUT", "admin", jsonRaw(oneRule)); w.Code != http.StatusConflict {
			t.Errorf("%s: put %d", name, w.Code)
		}
		g := hs.call(hs.h.SignIn().GroupRolesGet, "GET", "admin")
		if g.Code != http.StatusOK || !strings.Contains(g.Body.String(), `"available":false`) || strings.Contains(g.Body.String(), `"reason":""`) {
			t.Errorf("%s: get %d %s", name, g.Code, g.Body)
		}
	}
}

// savedRules is the saved document of the rules, "" when nothing was saved.
func savedRules(hs *harness) string {
	raw, _ := hs.h.AuthDocs.LoadDoc(context.Background(), "group-roles")
	return string(raw)
}
