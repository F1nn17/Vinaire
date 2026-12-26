package api

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"k8s.io/client-go/rest"

	"github.com/f1nn17/vinaire/backend/internal/authn"
	"github.com/f1nn17/vinaire/backend/internal/clusters"
	"github.com/f1nn17/vinaire/backend/internal/trustedproxy"
)

// A session whose credential was accepted by one cluster must never be presented to another registered cluster: its
// API server never vouched for it, and the token would be handed to whoever runs that server.
func TestASessionIsNotServedOnAnotherClustersAPI(t *testing.T) {
	hs := newHarness(t, "token")
	cfg := &rest.Config{Host: hs.api.srv.URL, BearerToken: "other-backend-token", TLSClientConfig: rest.TLSClientConfig{Insecure: true}}
	other, err := clusters.EntryFromRESTConfig("other", cfg, "")
	if err != nil {
		t.Fatal(err)
	}
	hs.h.Clusters.Add(other)
	_ = hs.mgr.Sessions.Create(&authn.Session{ID: "sess-bound", K8sToken: "viewer", Cluster: "home", ExpiresAt: time.Now().Add(time.Hour)})

	probe := func(cluster string) int {
		r := httptest.NewRequest(http.MethodGet, "/x", nil)
		r.AddCookie(&http.Cookie{Name: "vinaire_session", Value: "sess-bound"})
		if cluster != "" {
			r.Header.Set("X-Cluster", cluster)
		}
		w := httptest.NewRecorder()
		hs.mgr.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if _, cfg, ok := hs.h.resolveRESTConfig(w, r); ok {
				if cfg.BearerToken != "viewer" {
					t.Errorf("the session's own token was not used: %q", cfg.BearerToken)
				}
				w.WriteHeader(http.StatusOK)
			}
		})).ServeHTTP(w, r)
		return w.Code
	}
	if c := probe("home"); c != http.StatusOK {
		t.Fatalf("its own cluster: %d", c)
	}
	if c := probe(""); c != http.StatusOK {
		t.Fatalf("the default cluster: %d", c)
	}
	if c := probe("other"); c != http.StatusForbidden {
		t.Fatalf("another cluster: %d, want 403 — the token must not be sent there", c)
	}
	hs.mgr.TokenAcrossClusters = true
	if c := probe("other"); c != http.StatusOK {
		t.Fatalf("with SESSION_TOKEN_ALL_CLUSTERS: %d", c)
	}
}

// Credentials-taking cluster routes refuse plain http before they read the body.
func TestAddingAClusterNeedsTLS(t *testing.T) {
	hs := newHarness(t, "token")
	hs.api.grant("admin", "vinaire.io/clusters/create")
	for name, h := range map[string]http.HandlerFunc{
		"add cluster":    hs.h.ClusterAdmin().AddCluster,
		"import":         hs.h.ClusterAdmin().ImportKubeconfig,
		"preview import": hs.h.ClusterAdmin().PreviewKubeconfig,
	} {
		w := hs.call(h, http.MethodPost, "admin")
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "HTTPS") {
			t.Errorf("%s over plain http: %d %s", name, w.Code, w.Body)
		}
	}
	hs.h.ProvisionAllowInsecure = true // past the transport rule the request is judged on its content
	if w := hs.call(hs.h.ClusterAdmin().AddCluster, http.MethodPost, "admin"); strings.Contains(w.Body.String(), "HTTPS") {
		t.Errorf("the opt-out is ignored: %d %s", w.Code, w.Body)
	}
}

// The audit trail names who acted even for a pasted token the cluster could not name, and the client address comes
// from trustedproxy only.
func TestAuditNamesTheCallerAndUsesTheTrustedClientAddress(t *testing.T) {
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(old)

	hs := newHarness(t, "token")
	run := func() {
		r := httptest.NewRequest(http.MethodPost, "/x", nil)
		r.RemoteAddr = "10.0.0.5:4444"
		r.Header.Set("X-Forwarded-For", "198.51.100.77")
		r.AddCookie(&http.Cookie{Name: "vinaire_session", Value: "sess-viewer"})
		hs.mgr.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hs.h.auditLog(r, "test-action", "ns", "n")
		})).ServeHTTP(httptest.NewRecorder(), r)
	}
	run()
	out := buf.String()
	owner := (&authn.Session{K8sToken: "viewer"}).OwnerKey()
	if !strings.Contains(out, "user="+owner) {
		t.Errorf("an unnamed token must be audited as its owner key, got: %s", out)
	}
	if strings.Contains(out, "198.51.100.77") || !strings.Contains(out, "remote_addr=10.0.0.5") {
		t.Errorf("an untrusted X-Forwarded-For was believed: %s", out)
	}

	buf.Reset()
	set, _, err := trustedproxy.Parse("10.0.0.0/8")
	if err != nil {
		t.Fatal(err)
	}
	hs.h.TrustedProxies = set
	run()
	if !strings.Contains(buf.String(), "remote_addr=198.51.100.77") {
		t.Errorf("a named proxy's client address was not used: %s", buf.String())
	}
}
