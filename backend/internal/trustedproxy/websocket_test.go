package trustedproxy

import "testing"

// Roadmap Phase 173: Traefik writes X-Forwarded-Proto: wss (or ws) on a WebSocket handshake.
func TestAWebSocketSchemeFromATrustedProxyCounts(t *testing.T) {
	s := mustParse(t, "10.42.0.15")
	for _, c := range []struct {
		remote string
		proto  []string
		want   bool
	}{
		{"10.42.0.15:1", []string{"wss"}, true},
		{"10.42.0.15:1", []string{"WSS"}, true},
		{"10.42.0.15:1", []string{"ws"}, false},
		{"10.42.0.15:1", []string{"ws, wss"}, true},
		{"10.42.0.15:1", []string{"wss, ws"}, false},
		{"10.42.0.15:1", []string{"wss", "http"}, false},
		{"10.42.0.15:1", []string{"wsss"}, false},
		{"10.42.0.16:1", []string{"wss"}, false},
	} {
		if got := s.IsHTTPS(req(c.remote, c.proto...)); got != c.want {
			t.Errorf("%s %q: %v, want %v", c.remote, c.proto, got, c.want)
		}
	}
}
