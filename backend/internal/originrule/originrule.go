// Package originrule says which browser Origin is Vinaire's own. It is shared by the CSRF guard of the REST API
// (api.OriginGuard) and by the WebSocket upgraders (stream.originChecker), so the two cannot disagree.
package originrule

import (
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"

	"github.com/f1nn17/vinaire/backend/internal/trustedproxy"
)

// Rule is what the operator configured. The zero value knows nothing about https and compares the host only.
type Rule struct {
	// Allowed are whole origins (scheme, host, port) named by CORS_ALLOWED_ORIGINS.
	Allowed []string
	// Proxies are the reverse proxies whose X-Forwarded-Proto is believed.
	Proxies trustedproxy.Set
	// SecureCookie says that people sign in with a Secure session cookie, so the site is an https one. Leave it false
	// without sign-in: there is no cookie, and Vinaire may well be served over plain http.
	SecureCookie bool
}

// SameSite says whether origin is the site r was sent to: the same host, and not its plain-http twin when the site is
// known to be https (Roadmap Phase 169).
func (p Rule) SameSite(r *http.Request, origin string) bool {
	u, err := url.Parse(origin)
	return err == nil && u.Host != "" && u.Host == r.Host && !p.downgraded(r, u)
}

// Downgraded says whether origin is refused only for being http: the right host, on a site that is https. It serves to
// tell the person what is wrong.
func (p Rule) Downgraded(r *http.Request, origin string) bool {
	u, err := url.Parse(origin)
	return err == nil && u.Host != "" && u.Host == r.Host && p.downgraded(r, u)
}

// downgraded: the backend behind a TLS-terminating proxy sees plain http, so "this request is https" comes only from
// its own TLS, a listed proxy, or the Secure cookie. A browser keeps a Secure cookie over http on a loopback address
// (kubectl port-forward, local development), so the cookie says nothing about those.
func (p Rule) downgraded(r *http.Request, u *url.URL) bool {
	if u.Scheme != "http" { // url.Parse lower-cases the scheme
		return false
	}
	return p.Proxies.IsHTTPS(r) || (p.SecureCookie && !loopback(u.Hostname()))
}

// Sighting remembers that a browser showed an https page of this host on a request Vinaire saw as plain http: a TLS
// proxy stands in front that is not among the trusted ones (Roadmap Phase 172). It is a single yes or no, per process
// since start, and nothing from the request is kept. A nil Sighting remembers nothing.
type Sighting struct{ seen atomic.Bool }

// Seen says whether it has happened.
func (s *Sighting) Seen() bool { return s != nil && s.seen.Load() }

// Observe looks at one request. Only where the rule cannot refuse the http twin of the site: with a Secure cookie it
// already does. It changes no decision.
func (s *Sighting) Observe(p Rule, r *http.Request) {
	if s == nil || p.SecureCookie || r.TLS != nil || p.Proxies.IsHTTPS(r) {
		return
	}
	if u, err := url.Parse(r.Header.Get("Origin")); err == nil && u.Scheme == "https" && u.Host != "" && u.Host == r.Host {
		s.seen.Store(true)
	}
}

func loopback(host string) bool {
	host = strings.ToLower(host)
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
