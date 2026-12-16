package api

import (
	"errors"
	"log/slog"
	"net/http"
	"sync"

	"golang.org/x/time/rate"

	"github.com/f1nn17/vinaire/backend/internal/authn"
)

// backchannelLimit caps how often anyone may ask this process to verify a logout token: the route is reached by the identity
// provider without a session, so it is open to the network and every call costs a signature check.
var (
	backchannelLimitOnce sync.Once
	backchannelLimiter   *rate.Limiter
)

// BackchannelLogout handles POST /api/v1/auth/oidc/backchannel-logout (Roadmap Phase 124): the identity provider tells Vinaire that a
// person's SSO session ended, and the Vinaire sessions of that person end at once. There is no session to check: the proof is the
// signed logout token (authn.Manager.BackchannelLogout). The answers are the specification's: 200 for success (also when the person
// had no session here), 400 for a token that is not valid, 5xx when the sessions could not be ended — the provider retries on 5xx.
func (h *Handler) BackchannelLogout(w http.ResponseWriter, r *http.Request) {
	backchannelLimitOnce.Do(func() { backchannelLimiter = rate.NewLimiter(20, 40) })
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	if !backchannelLimiter.Allow() {
		w.Header().Set("Retry-After", "1")
		respondError(w, http.StatusTooManyRequests, "too many logout requests")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 32<<10)
	if err := r.ParseForm(); err != nil {
		respondError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	match, n, err := h.Auth.BackchannelLogout(r.Context(), r.PostForm.Get("logout_token"))
	switch {
	case err == nil:
		who := (&authn.Session{Issuer: match.Issuer, Subject: match.Subject}).OwnerKey()
		if match.Subject == "" {
			who = "sid-only"
		}
		h.auditLog(r, "oidc-backchannel-logout", "", "", "target", who, "sessions_ended", n)
		w.WriteHeader(http.StatusOK)
	case errors.Is(err, authn.ErrLogoutNotConfigured):
		respondError(w, http.StatusNotFound, "not configured")
	case errors.Is(err, authn.ErrLogoutStore):
		slog.Warn("back-channel logout: sessions could not be ended", "error", err)
		h.auditLog(r, "oidc-backchannel-logout-failed", "", "", "sessions_ended", n)
		respondError(w, http.StatusServiceUnavailable, "the sessions could not be ended, try again")
	default:
		// the reason is the provider's to know; it holds no secret, but the token itself is never echoed
		slog.Info("back-channel logout refused", "reason", err.Error())
		respondError(w, http.StatusBadRequest, "invalid_request")
	}
}
