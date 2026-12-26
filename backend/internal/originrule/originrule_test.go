package originrule

import (
	"crypto/tls"
	"net/http/httptest"
	"testing"

	"github.com/f1nn17/vinaire/backend/internal/trustedproxy"
)

func TestSameSite(t *testing.T) {
	proxies, _, err := trustedproxy.Parse("10.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	plain := Rule{}
	secure := Rule{SecureCookie: true}
	behind := Rule{Proxies: proxies}
	cases := []struct {
		name, host, origin, peer, proto string
		tls                             bool
		rule                            Rule
		want                            bool
	}{
		{name: "plain-http install", host: "vinaire.lan", origin: "http://vinaire.lan", rule: plain, want: true},
		{name: "TLS ended at a proxy, the backend sees http", host: "vinaire.example", origin: "https://vinaire.example", rule: secure, want: true},
		{name: "http twin of a secure-cookie site", host: "vinaire.example", origin: "http://vinaire.example", rule: secure},
		{name: "scheme in capitals", host: "vinaire.example", origin: "HTTP://vinaire.example", rule: secure},
		{name: "http twin, own TLS", host: "vinaire.example", origin: "http://vinaire.example", tls: true, rule: plain},
		{name: "http twin, a listed proxy says https", host: "vinaire.example", origin: "http://vinaire.example", peer: "10.0.0.1:9", proto: "https", rule: behind},
		{name: "the header of anyone else is ignored", host: "vinaire.lan", origin: "http://vinaire.lan", peer: "10.0.0.2:9", proto: "https", rule: behind, want: true},
		{name: "a listed proxy says http", host: "vinaire.lan", origin: "http://vinaire.lan", peer: "10.0.0.1:9", proto: "http", rule: behind, want: true},
		{name: "port-forward to localhost keeps the Secure cookie", host: "localhost:8080", origin: "http://localhost:8080", rule: secure, want: true},
		{name: "loopback IPv4", host: "127.0.0.1:8080", origin: "http://127.0.0.1:8080", rule: secure, want: true},
		{name: "loopback IPv6", host: "[::1]:8080", origin: "http://[::1]:8080", rule: secure, want: true},
		{name: "a name that only starts like localhost", host: "localhost.example", origin: "http://localhost.example", rule: secure},
		{name: "another host", host: "vinaire.example", origin: "https://evil.example", rule: plain},
		{name: "null", host: "vinaire.example", origin: "null", rule: plain},
		{name: "no host", host: "", origin: "null", rule: plain},
	}
	for _, c := range cases {
		r := httptest.NewRequest("POST", "http://placeholder/x", nil)
		r.Host = c.host
		if c.peer != "" {
			r.RemoteAddr = c.peer
		}
		if c.proto != "" {
			r.Header.Set("X-Forwarded-Proto", c.proto)
		}
		if c.tls {
			r.TLS = &tls.ConnectionState{}
		}
		if got := c.rule.SameSite(r, c.origin); got != c.want {
			t.Errorf("%s: SameSite(%q) = %v, want %v", c.name, c.origin, got, c.want)
		}
	}
}
