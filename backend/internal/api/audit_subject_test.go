package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/f1nn17/vinaire/backend/internal/audit"
	"github.com/f1nn17/vinaire/backend/internal/authn"
)

// Audit VNR-14: the audit record names a person by a stable key next to the display name. Two people with the same display name (a claim
// either of them may be able to edit) are told apart by it, and the viewer can filter on it.
func TestAuditRecordsTheStableIdentityNextToTheDisplayName(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.log")
	lg := audit.NewLogger(path)
	t.Cleanup(lg.Close)
	h := &Handler{Audit: lg}
	m, err := authn.NewManager(context.Background(), authn.ManagerConfig{AuthMode: "token"})
	if err != nil {
		t.Fatal(err)
	}
	act := func(sess *authn.Session) {
		sess.ID = authn.NewSessionID()
		sess.ExpiresAt = time.Now().Add(time.Hour)
		if err := m.Sessions.Create(sess); err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest("DELETE", "/api/v1/deployments/ns/web", nil)
		r.AddCookie(&http.Cookie{Name: "vinaire_session", Value: sess.ID})
		m.Middleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			h.auditLog(r, "delete-deployment", "ns", "web")
		})).ServeHTTP(httptest.NewRecorder(), r)
	}
	// the same display name, two different people (the same subject under two issuers is two people as well)
	a := &authn.Session{Username: "Ivan Petrov", Issuer: "https://idp/one", Subject: "sub-a", K8sToken: "ta", KubernetesUser: "oidc:ivan-a"}
	b := &authn.Session{Username: "Ivan Petrov", Issuer: "https://idp/one", Subject: "sub-b", K8sToken: "tb"}
	c := &authn.Session{Username: "Ivan Petrov", Issuer: "https://idp/two", Subject: "sub-a", K8sToken: "tc"}
	tok := &authn.Session{K8sToken: "pasted"}
	for _, s := range []*authn.Session{a, b, c, tok} {
		act(s)
	}
	res, err := h.Audit.Query(audit.Filter{}, 10)
	if err != nil || len(res.Entries) != 4 {
		t.Fatalf("entries: %v %v", res, err)
	}
	seen := map[string]bool{}
	for _, e := range res.Entries {
		if e.Subject == "" {
			t.Fatalf("a record without the stable identity: %+v", e)
		}
		if seen[e.Subject] {
			t.Fatalf("two different people share the stable identity %q", e.Subject)
		}
		seen[e.Subject] = true
	}
	for _, e := range res.Entries {
		switch e.Subject {
		case a.OwnerKey():
			if e.KubernetesUser != "oidc:ivan-a" || e.Identity != "Ivan Petrov" {
				t.Errorf("a: %+v", e)
			}
		case tok.OwnerKey():
			// a pasted token: the stable identity is the hash of the token, never the token
			if e.Subject[:6] != "token:" || e.Identity != tok.OwnerKey() {
				t.Errorf("token session: %+v", e)
			}
		}
	}
	// the filter by the stable identity returns that person's records only, whatever the name says
	only, err := h.Audit.Query(audit.Filter{Subject: b.OwnerKey()}, 10)
	if err != nil || len(only.Entries) != 1 || only.Entries[0].Subject != b.OwnerKey() {
		t.Fatalf("filter by subject: %+v %v", only, err)
	}
	byName, _ := h.Audit.Query(audit.Filter{Identity: "ivan"}, 10)
	if len(byName.Entries) != 3 {
		t.Fatalf("the display-name filter finds all three of them: %d", len(byName.Entries))
	}
}

// exec and the other background records hand the stable identity over in the detail; it ends up in its own fields, not in the detail.
func TestAuditBackgroundLiftsTheStableIdentityOutOfTheDetail(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.log")
	lg := audit.NewLogger(path)
	t.Cleanup(lg.Close)
	h := &Handler{Audit: lg}
	h.AuditBackground("exec", "pod-1", "Ivan Petrov", map[string]any{
		"namespace": "ns", audit.DetailSubject: "oidc:abc", audit.DetailKubernetesUser: "oidc:ivan"})
	res, err := h.Audit.Query(audit.Filter{Subject: "oidc:abc"}, 10)
	if err != nil || len(res.Entries) != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	e := res.Entries[0]
	if e.KubernetesUser != "oidc:ivan" || e.Detail["namespace"] != "ns" || e.Detail[audit.DetailSubject] != nil || e.Detail[audit.DetailKubernetesUser] != nil {
		t.Fatalf("%+v", e)
	}
}

// A log written before the fields existed is read as before.
func TestOldAuditRecordsWithoutTheStableIdentityStillRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.log")
	l := audit.NewLogger(path)
	t.Cleanup(l.Close)
	l.Write(audit.Entry{Action: "restart-deployment", Name: "web", Identity: "alice"})
	res, err := l.Query(audit.Filter{Identity: "alice"}, 10)
	if err != nil || len(res.Entries) != 1 || res.Entries[0].Subject != "" {
		t.Fatalf("%+v %v", res, err)
	}
}
