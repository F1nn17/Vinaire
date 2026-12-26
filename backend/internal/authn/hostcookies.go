package authn

import (
	"context"
	"net/http"
)

// hostPrefix: a browser takes such a cookie only with Secure, Path=/ and without Domain.
const hostPrefix = "__Host-"

func (m *Manager) cookieName(base string) string {
	if m.HostOnlyCookies {
		return hostPrefix + base
	}
	return base
}

// cookie reads one of Vinaire's own cookies. With HostOnlyCookies a second one of the same name is not chosen between:
// neither is read.
func (m *Manager) cookie(r *http.Request, base string) (*http.Cookie, error) {
	name := m.cookieName(base)
	if m.HostOnlyCookies && len(r.CookiesNamed(name)) != 1 {
		return nil, http.ErrNoCookie
	}
	return r.Cookie(name)
}

// SessionByID is Authenticate for a request that names its session on the server's side (an app's own host, where the
// session cookie is never sent): the same renewal, the same refusal. In ModeDisabled there is no session to name.
func (m *Manager) SessionByID(ctx context.Context, id string) (*Session, bool) {
	if m.Mode == ModeDisabled || id == "" {
		return nil, false
	}
	return m.sessionByID(ctx, id)
}
