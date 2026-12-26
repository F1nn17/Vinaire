package api

import (
	"net/http"

	"github.com/f1nn17/vinaire/backend/internal/api/signin"
)

// SignIn are the handlers of the sign-in routes (internal/api/signin). Call it once the Handler is configured.
func (h *Handler) SignIn() *signin.Handler {
	return signin.New(signinHost{areaHost{h}}, signin.Config{
		Auth: h.Auth, Docs: h.AuthDocs, TrustedProxies: h.TrustedProxies,
		AllowInsecure: h.OIDCAllowInsecure, AllowHTTPPrivate: h.OIDCAllowHTTPPrivate,
		BrokerClientset: h.BrokerClientset, BrokerNamespace: h.BrokerNamespace, BrokerTTL: h.BrokerTTL,
		GroupRolesEnabled: h.GroupRolesEnabled, RolePrefix: h.RolePrefix, Version: h.Version,
		State: &h.signin,
	})
}

// signinHost is this package as internal/api/signin sees it.
type signinHost struct{ areaHost }

func (a signinHost) RequireRight(w http.ResponseWriter, r *http.Request, resource, verb string) bool {
	return a.h.requireVinaireRight(w, r, resource, verb)
}

func (a signinHost) SecureTransport(w http.ResponseWriter, r *http.Request) bool {
	return a.h.requireSecureTransport(w, r)
}

func (signinHost) CallerName(r *http.Request) string { return callerName(r) }

func (a signinHost) Warn(key, msg string, args ...any) { a.h.warnEvery(key, msg, args...) }

func (a signinHost) AuditBackground(action, name, identity string, detail map[string]any) {
	a.h.AuditBackground(action, name, identity, detail)
}
