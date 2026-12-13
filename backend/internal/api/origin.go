package api

import (
	"net/http"
	"net/url"
	"strings"
)

// OriginGuard is CSRF defence in depth for every state-changing request
// (Roadmap Phase 36), on top of the session cookie's SameSite attribute: a
// browser always sends Origin (and Sec-Fetch-Site) on a cross-site POST, so a
// request that says it comes from somewhere other than this site or an allowed
// origin is refused before it reaches a handler. Requests that carry neither
// header (curl, scripts, tests) aren't browsers and can't be a CSRF vector, so
// they pass — they still need a valid session.
//
// Safe methods are left alone. /proxy/ is NOT exempt but judged by a narrower rule (proxyOriginOK): a proxied pod's own
// page, in its opaque sandbox origin, legitimately POSTs to its own backend with "Origin: null", so that is let through
// — but a request naming another site as its origin, or a browser-marked cross-site one without an Origin, is refused
// (Roadmap Phase 116, VNR-07). A sandboxed page's own request is cross-site as far as the browser is concerned, so the
// session cookie rides on it only with SameSite=None; WithoutNullProxyOrigin (set by the router when the cookie is
// SameSite=None) therefore refuses "null" on /proxy/ too, since there it can't be told from a hostile sandboxed frame.
func OriginGuard(allowedOrigins []string, opts ...OriginOption) func(http.Handler) http.Handler {
	allowed := map[string]bool{}
	for _, o := range allowedOrigins {
		allowed[strings.TrimRight(o, "/")] = true
	}
	var cfg originOptions
	for _, o := range opts {
		o(&cfg)
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Method {
			case http.MethodGet, http.MethodHead, http.MethodOptions:
				next.ServeHTTP(w, r)
				return
			}
			ok := false
			if strings.HasPrefix(r.URL.Path, "/proxy/") {
				ok = proxyOriginOK(r, allowed, cfg.refuseNullProxy)
			} else {
				ok = requestOriginOK(r, allowed)
			}
			if !ok {
				http.Error(w, "cross-site request refused", http.StatusForbidden)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

type originOptions struct{ refuseNullProxy bool }

// OriginOption tunes OriginGuard.
type OriginOption func(*originOptions)

// WithoutNullProxyOrigin makes the guard refuse "Origin: null" on /proxy/ as well (for a session cookie that is sent
// on cross-site requests, SameSite=None).
func WithoutNullProxyOrigin() OriginOption {
	return func(o *originOptions) { o.refuseNullProxy = true }
}

// proxyOriginOK is requestOriginOK for /proxy/, where the opaque origin "null" of the sandboxed page is expected.
func proxyOriginOK(r *http.Request, allowed map[string]bool, refuseNull bool) bool {
	if r.Header.Get("Origin") == "null" {
		return !refuseNull
	}
	return requestOriginOK(r, allowed)
}

func requestOriginOK(r *http.Request, allowed map[string]bool) bool {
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
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	return u.Host == r.Host // same origin
}
