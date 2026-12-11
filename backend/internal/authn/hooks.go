package authn

import (
	"context"
	"net/http"
)

// Hooks lets the process observe sign-ins and renewals (the optional metrics endpoint) without this package
// importing it. Every field may be nil. A hook receives fixed words only - never a user, token, address or session id.
type Hooks struct {
	// Login is called once per sign-in attempt: method "token" or "oidc"; result "ok", "denied", "throttled" or "error".
	Login func(method, result string)
	// Renewal is called once per renewal attempt: result "renewed", "unchanged" or "ended".
	Renewal func(result string)
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(code int) {
	if s.status == 0 {
		s.status = code
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusRecorder) Write(b []byte) (int, error) {
	if s.status == 0 {
		s.status = http.StatusOK
	}
	return s.ResponseWriter.Write(b)
}

func loginResult(status int) string {
	switch {
	case status == 0 || (status >= 200 && status < 400):
		return "ok"
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return "denied"
	case status == http.StatusTooManyRequests:
		return "throttled"
	}
	return "error"
}

func (m *Manager) observeLogin(method string, h http.HandlerFunc, w http.ResponseWriter, r *http.Request) {
	if m.Hooks.Login == nil {
		h(w, r)
		return
	}
	rec := &statusRecorder{ResponseWriter: w}
	h(rec, r)
	m.Hooks.Login(method, loginResult(rec.status))
}

// HandleTokenLogin handles POST /api/v1/auth/login (see handleTokenLogin) and reports its outcome to Hooks.Login.
func (m *Manager) HandleTokenLogin(w http.ResponseWriter, r *http.Request) {
	m.observeLogin("token", m.handleTokenLogin, w, r)
}

// HandleOIDCCallback handles GET /api/v1/auth/oidc/callback (see handleOIDCCallback) and reports its outcome to
// Hooks.Login.
func (m *Manager) HandleOIDCCallback(w http.ResponseWriter, r *http.Request) {
	m.observeLogin("oidc", m.handleOIDCCallback, w, r)
}

// renew does one renewal (doRenew) and reports the outcome to Hooks.Renewal: nil is a session that ended, the same
// session a credential that stayed as it was, a new one a renewed credential.
func (m *Manager) renew(ctx context.Context, sess *Session) *Session {
	out := m.doRenew(ctx, sess)
	if m.Hooks.Renewal != nil {
		switch {
		case out == nil:
			m.Hooks.Renewal("ended")
		case out == sess:
			m.Hooks.Renewal("unchanged")
		default:
			m.Hooks.Renewal("renewed")
		}
	}
	return out
}
