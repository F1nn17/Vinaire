package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/f1nn17/vinaire/backend/internal/trustedproxy"
)

func TestOnlyANamedProxyMayVouchForTLS(t *testing.T) {
	r := httptest.NewRequest("POST", "http://vinaire.home/api/v1/auth/keycloak/setup", nil)
	r.RemoteAddr = "203.0.113.9:5000"
	r.Header.Set("X-Forwarded-Proto", "https")
	w := httptest.NewRecorder()
	if (&Handler{}).requireSecureTransport(w, r) {
		t.Error("a client's own X-Forwarded-Proto: https must not be believed (Roadmap Phase 96)")
	}
	if w.Code != http.StatusBadRequest {
		t.Errorf("status %d", w.Code)
	}
	trusted, _, err := trustedproxy.Parse("203.0.113.9")
	if err != nil {
		t.Fatal(err)
	}
	if !(&Handler{TrustedProxies: trusted}).requireSecureTransport(httptest.NewRecorder(), r) {
		t.Error("https via a proxy the operator named must be accepted")
	}
}
