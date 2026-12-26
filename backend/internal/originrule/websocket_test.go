package originrule

import (
	"net/http/httptest"
	"testing"

	"github.com/f1nn17/vinaire/backend/internal/trustedproxy"
)

// Roadmap Phase 173: the scheme of a WebSocket's Origin is judged behind a proxy that says wss.
func TestThePlainHTTPTwinIsRefusedOnAWebSocketBehindAProxyThatSaysWSS(t *testing.T) {
	proxies, _, err := trustedproxy.Parse("10.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	rule := Rule{Proxies: proxies}
	r := httptest.NewRequest("GET", "http://vinaire.home/api/v1/x", nil)
	r.RemoteAddr = "10.0.0.1:5000"
	r.Header.Set("X-Forwarded-Proto", "wss")
	if rule.SameSite(r, "http://vinaire.home") || !rule.SameSite(r, "https://vinaire.home") {
		t.Fatal("wss from a listed proxy is an https site")
	}
	r.Header.Set("X-Forwarded-Proto", "ws")
	if !rule.SameSite(r, "http://vinaire.home") {
		t.Fatal("ws is a plain-http site")
	}
}
