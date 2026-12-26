package main

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"

	"github.com/f1nn17/vinaire/backend/internal/authn"
	"github.com/f1nn17/vinaire/backend/internal/config"
	"github.com/f1nn17/vinaire/backend/internal/forwardhost"
)

// Roadmap Phase 170 (docs/adr/port-forward-hosts.md).

// forwardDomainFor reads PORTFORWARD_DOMAIN and refuses a configuration the feature cannot be safe in.
func forwardDomainFor(cfg config.Config) (forwardhost.Domain, error) {
	d, err := forwardhost.Parse(cfg.PortForwardDomain)
	if err != nil || !d.Enabled() {
		return d, err
	}
	if !cfg.CookieSecure {
		return forwardhost.Domain{}, errors.New("PORTFORWARD_DOMAIN needs https: it cannot be used with COOKIE_SECURE=false (chart: cookie.secure). Unset it, or serve Vinaire over TLS")
	}
	if authn.Mode(cfg.AuthMode) == authn.ModeDisabled {
		return forwardhost.Domain{}, errors.New("PORTFORWARD_DOMAIN needs sign-in: it cannot be used with AUTH_MODE=disabled")
	}
	// Vinaire's own addresses must stay outside: everything under the domain reaches the proxy only
	for _, origin := range append([]string{cfg.FrontendURL}, cfg.CORSAllowedOrigins...) {
		if u, err := url.Parse(origin); err == nil && d.Contains(u.Hostname()) {
			return forwardhost.Domain{}, fmt.Errorf("%s is under PORTFORWARD_DOMAIN: give forwarded apps a domain of their own, which Vinaire is not on", origin)
		}
	}
	return d, nil
}

// forwardHosts hands every request whose Host is under the forwarded apps' domain to serve, and to nothing else. It
// reads r.Host only: no forwarded header can move a request from one side to the other.
func forwardHosts(d forwardhost.Domain, serve func(http.ResponseWriter, *http.Request, string)) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if apps, label := d.Classify(r.Host); apps {
				serve(w, r, label)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
