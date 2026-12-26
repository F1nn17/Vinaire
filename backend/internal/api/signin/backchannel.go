package signin

import (
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"golang.org/x/time/rate"

	"github.com/f1nn17/vinaire/backend/internal/api/respond"
	"github.com/f1nn17/vinaire/backend/internal/authn"
)

// The route is reached by the identity provider without a session, so it is open to the network and every call costs a signature
// check. It is limited PER SOURCE ADDRESS (a flood from one address can't use up the allowance of the address the provider calls
// from — the audit of 2026-12-16, finding B, found one shared bucket starving the real calls), with a much higher ceiling for the whole
// process as a last resort against a flood from many addresses. The source is trustedproxy.Set.ClientIP: behind an ingress it is
// the client only when that ingress is named in TRUSTED_PROXIES. The strongest control is still not to let anyone but the provider
// reach the path (docs/sso.md).
const (
	backchannelPerSourceRate  = 20
	backchannelPerSourceBurst = 40
	backchannelGlobalRate     = 200
	backchannelGlobalBurst    = 400
	backchannelMaxSources     = 10000
)

type sourceLimiter struct {
	mu      sync.Mutex
	global  *rate.Limiter
	sources map[string]*sourceBucket
}

type sourceBucket struct {
	l    *rate.Limiter
	last time.Time
}

func newSourceLimiter() *sourceLimiter {
	return &sourceLimiter{global: rate.NewLimiter(backchannelGlobalRate, backchannelGlobalBurst), sources: map[string]*sourceBucket{}}
}

// allow takes one token from the source's bucket and one from the process's; a request refused by its own source's bucket does not
// spend the shared allowance.
func (s *sourceLimiter) allow(source string, now time.Time) bool {
	s.mu.Lock()
	b := s.sources[source]
	if b == nil {
		if len(s.sources) >= backchannelMaxSources {
			for k, v := range s.sources {
				if now.Sub(v.last) > time.Minute {
					delete(s.sources, k)
				}
			}
			if len(s.sources) >= backchannelMaxSources {
				clear(s.sources) // bounded memory beats perfect accounting
			}
		}
		b = &sourceBucket{l: rate.NewLimiter(backchannelPerSourceRate, backchannelPerSourceBurst)}
		s.sources[source] = b
	}
	b.last = now
	s.mu.Unlock()
	if !b.l.AllowN(now, 1) {
		return false
	}
	return s.global.AllowN(now, 1)
}

var (
	backchannelLimitOnce sync.Once
	backchannelLimiter   *sourceLimiter
)

// BackchannelLogout handles POST /api/v1/auth/oidc/backchannel-logout (Roadmap Phase 124): the identity provider tells Vinaire that a
// person's SSO session ended, and the Vinaire sessions of that person end at once. There is no session to check: the proof is the
// signed logout token (authn.Manager.BackchannelLogout). The answers are the specification's: 200 for success (also when the person
// had no session here), 400 for a token that is not valid, 5xx when the sessions could not be ended — the provider retries on 5xx.
func (h *Handler) BackchannelLogout(w http.ResponseWriter, r *http.Request) {
	backchannelLimitOnce.Do(func() { backchannelLimiter = newSourceLimiter() })
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	if !backchannelLimiter.allow(h.cfg.TrustedProxies.ClientIP(r), time.Now()) {
		w.Header().Set("Retry-After", "1")
		respond.Error(w, http.StatusTooManyRequests, "too many logout requests")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 32<<10)
	if err := r.ParseForm(); err != nil {
		respond.Error(w, http.StatusBadRequest, "invalid_request")
		return
	}
	match, n, err := h.cfg.Auth.BackchannelLogout(r.Context(), r.PostForm.Get("logout_token"))
	switch {
	case err == nil, errors.Is(err, authn.ErrNotReplicated):
		who := (&authn.Session{Issuer: match.Issuer, Subject: match.Subject}).OwnerKey()
		if match.Subject == "" {
			who = "sid-only"
		}
		// The specification knows no "done, but unconfirmed": the sessions are ended, so it is a 200, and the audit record says
		// that no replica of the session store confirmed it.
		extra := []any{"target", who, "sessions_ended", n}
		if err != nil {
			extra = append(extra, "replica_confirmed", false)
		}
		h.host.Audit(r, "oidc-backchannel-logout", "", "", extra...)
		w.WriteHeader(http.StatusOK)
	case errors.Is(err, authn.ErrLogoutNotConfigured):
		respond.Error(w, http.StatusNotFound, "not configured")
	case errors.Is(err, authn.ErrLogoutStore):
		slog.Warn("back-channel logout: sessions could not be ended", "error", err)
		h.host.Audit(r, "oidc-backchannel-logout-failed", "", "", "sessions_ended", n)
		respond.Error(w, http.StatusServiceUnavailable, "the sessions could not be ended, try again")
	default:
		// the reason is the provider's to know; it holds no secret, but the token itself is never echoed
		slog.Info("back-channel logout refused", "reason", err.Error())
		respond.Error(w, http.StatusBadRequest, "invalid_request")
	}
}
