package api

import (
	"net/http"
	"strings"

	"github.com/f1nn17/vinaire/backend/internal/originrule"
)

// OriginGuard is CSRF defence in depth for every state-changing request
// (Roadmap Phase 36), on top of the session cookie's SameSite attribute: a
// browser always sends Origin (and Sec-Fetch-Site) on a cross-site POST, so a
// request that says it comes from somewhere other than this site or an allowed
// origin is refused before it reaches a handler. Requests that carry neither
// header (curl, scripts, tests) aren't browsers and can't be a CSRF vector, so
// they pass — they still need a valid session.
//
// Safe methods are left alone, except a protocol upgrade on /proxy/ (below). /proxy/ is NOT exempt but judged by a narrower rule (proxyOriginOK): a proxied pod's own
// page, in its opaque sandbox origin, legitimately POSTs to its own backend with "Origin: null", so that is let through
// — but a request naming another site as its origin, or a browser-marked cross-site one without an Origin, is refused
// (Roadmap Phase 116, VNR-07). A sandboxed page's own request is cross-site as far as the browser is concerned, so the
// session cookie rides on it only with SameSite=None; WithoutNullProxyOrigin (set by the router when the cookie is
// SameSite=None) therefore refuses "null" on /proxy/ too, since there it can't be told from a hostile sandboxed frame.
//
// A WebSocket handshake is a GET, and what follows it writes into the pod, so on /proxy/ a request that asks for a
// protocol upgrade is judged like a write (Roadmap Phase 166). SameSite does not help there: a page on a sibling
// subdomain is the same site, and its handshake carries the session cookie. Vinaire's own WebSocket endpoints are not
// under /proxy/ and check the Origin themselves (stream.originChecker).
//
// "This site" includes the scheme where the site is known to be https (originrule.Rule, Roadmap Phase 169): the page at
// http://<the same host> is someone else's to serve.
func OriginGuard(rule originrule.Rule, opts ...OriginOption) func(http.Handler) http.Handler {
	allowed := map[string]bool{}
	for _, o := range rule.Allowed {
		allowed[strings.TrimRight(o, "/")] = true
	}
	var cfg originOptions
	for _, o := range opts {
		o(&cfg)
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			proxied := strings.HasPrefix(r.URL.Path, "/proxy/")
			switch r.Method {
			case http.MethodGet, http.MethodHead, http.MethodOptions:
				if !proxied || !asksToUpgrade(r) {
					next.ServeHTTP(w, r)
					return
				}
			}
			ok := false
			if proxied {
				ok = proxyOriginOK(r, rule, allowed, cfg.refuseNullProxy || (cfg.refuseSiblingNull && r.Header.Get("Sec-Fetch-Site") == "same-site"))
			} else {
				ok = requestOriginOK(r, rule, allowed)
			}
			if !ok {
				msg := "cross-site request refused"
				if rule.Downgraded(r, r.Header.Get("Origin")) {
					msg += ": this page was opened over http, but Vinaire is set up for https - open it over https (a local trial without TLS: cookie.secure=false)"
				}
				http.Error(w, msg, http.StatusForbidden)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// asksToUpgrade reports whether r names a protocol to switch to. httputil.ReverseProxy passes one on only when a
// Connection token says "upgrade" as well; any non-empty Upgrade counts here, so the two cannot disagree the wrong way
// whatever the casing, the tokens or the protocol. Connection alone does not count: a front proxy may set it on every
// request, a page load included.
func asksToUpgrade(r *http.Request) bool {
	for _, v := range r.Header.Values("Upgrade") {
		if v != "" {
			return true
		}
	}
	return false
}

type originOptions struct{ refuseNullProxy, refuseSiblingNull bool }

// OriginOption tunes OriginGuard.
type OriginOption func(*originOptions)

// WithoutNullProxyOrigin makes the guard refuse "Origin: null" on /proxy/ as well (for a session cookie that is sent
// on cross-site requests, SameSite=None).
func WithoutNullProxyOrigin() OriginOption {
	return func(o *originOptions) { o.refuseNullProxy = true }
}

// WithoutSiblingNullOrigin refuses "Origin: null" on /proxy/ from a page of the same site: a sandboxed page's own request
// is cross-site, while a page on a sibling host can make its Origin "null" and still carry the session cookie (Roadmap
// Phase 170, where forwarded apps may live on such hosts).
func WithoutSiblingNullOrigin() OriginOption {
	return func(o *originOptions) { o.refuseSiblingNull = true }
}

// proxyOriginOK is requestOriginOK for /proxy/, where the opaque origin "null" of the sandboxed page is expected.
func proxyOriginOK(r *http.Request, rule originrule.Rule, allowed map[string]bool, refuseNull bool) bool {
	if r.Header.Get("Origin") == "null" {
		return !refuseNull
	}
	return requestOriginOK(r, rule, allowed)
}

func requestOriginOK(r *http.Request, rule originrule.Rule, allowed map[string]bool) bool {
	origin := r.Header.Get("Origin")
	site := r.Header.Get("Sec-Fetch-Site")
	if origin == "" {
		// A browser that says the request is cross-site but sends no Origin (it
		// can happen for some navigations) is refused; no header at all is a
		// non-browser client.
		return site == "" || site == "same-origin" || site == "none"
	}
	if origin == "null" {
		return false // a sandboxed or redirected context
	}
	if allowed[strings.TrimRight(origin, "/")] {
		return true
	}
	return rule.SameSite(r, origin)
}
