package authn

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"
)

// Back-channel logout (Roadmap Phase 124, OpenID Connect Back-Channel Logout 1.0). When a person signs out of the identity
// provider (or an administrator ends their SSO session, or disables them) the provider POSTs a signed *logout token* to
// Vinaire and the Vinaire sessions of that person end at once, instead of at the next renewal. Without it the exposure
// after a sign-out elsewhere was at most one credential lifetime (Phase 84); with it, seconds.
//
// The token is verified like an ID token (signature from the provider's keys, issuer, audience = Vinaire's client, expiry)
// and then held to what the specification adds: the `events` claim names the back-channel-logout event, there is no
// `nonce`, there is a `sub` or a `sid`, a `jti` that has not been seen, and it was issued recently. Anything else is
// refused — a logout token must never be usable as a sign-in, and an ID token must never be usable as a logout.

const logoutEvent = "http://schemas.openid.net/event/backchannel-logout"

// Errors of BackchannelLogout. All but ErrLogoutStore are the caller's token being wrong (400); ErrLogoutStore is ours (500: retry).
var (
	ErrLogoutNotConfigured = errors.New("sign-in through an identity provider is not configured")
	ErrLogoutInvalid       = errors.New("not a valid logout token")
	ErrLogoutStore         = errors.New("the session store could not end the sessions")
)

const (
	logoutMaxAge  = 5 * time.Minute // a logout token older than this is not honoured (and the jti memory need not be longer)
	logoutMaxSkew = time.Minute
	logoutSeenMax = 10000
)

// LogoutMatch says which sessions a logout token ends: this issuer's, for this subject and/or this provider session.
type LogoutMatch struct{ Issuer, Subject, Sid string }

// matches: the issuer must be the session's, the subject (when the token names one) must be the session's, and the
// provider session id (when the token names one) must be the session's — except that a session made before Vinaire kept
// the sid is ended by its subject alone, and is left alone by a token that names a sid only (it can't be told whose it is).
func (m LogoutMatch) matches(s *Session) bool {
	if s == nil || m.Issuer == "" || s.Issuer != m.Issuer || (m.Subject == "" && m.Sid == "") {
		return false
	}
	if m.Subject != "" && s.Subject != m.Subject {
		return false
	}
	if m.Sid != "" {
		if s.Sid != "" {
			return s.Sid == m.Sid
		}
		return m.Subject != ""
	}
	return true
}

// MatchRevoker is a Store that can end sessions by who they were made for. Both stores do.
type MatchRevoker interface {
	RevokeMatching(m LogoutMatch) (int, error)
}

type logoutSeen struct {
	mu   sync.Mutex
	jtis map[string]time.Time
}

// forget takes a jti back: a logout whose sessions could not be ended must be retryable with the same token (the provider
// retries a 5xx with the very token it sent), so it is not "used" until the sessions are really ended.
func (l *logoutSeen) forget(jti string) {
	l.mu.Lock()
	delete(l.jtis, jti)
	l.mu.Unlock()
}

// first reports whether jti has not been used within the window, and remembers it.
func (l *logoutSeen) first(jti string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.jtis == nil {
		l.jtis = map[string]time.Time{}
	}
	if len(l.jtis) >= logoutSeenMax {
		for k, t := range l.jtis {
			if now.Sub(t) > logoutMaxAge {
				delete(l.jtis, k)
			}
		}
		if len(l.jtis) >= logoutSeenMax {
			clear(l.jtis) // bounded memory beats perfect accounting; the iat window still limits a replay
		}
	}
	if t, ok := l.jtis[jti]; ok && now.Sub(t) <= logoutMaxAge {
		return false
	}
	l.jtis[jti] = now
	return true
}

type logoutClaims struct {
	Subject string                     `json:"sub"`
	Sid     string                     `json:"sid"`
	Jti     string                     `json:"jti"`
	Events  map[string]json.RawMessage `json:"events"`
	Nonce   *json.RawMessage           `json:"nonce"`
}

// sidFromClaims reads the provider-session id out of an ID token's claims.
func sidFromClaims(claims map[string]any) string {
	s, _ := claims["sid"].(string)
	if len(s) > 256 {
		return ""
	}
	return s
}

// BackchannelLogout verifies a logout token and ends the sessions it names; it returns how many ended (0 is a success: the
// person had none here). The token is never logged or returned.
func (m *Manager) BackchannelLogout(ctx context.Context, raw string) (LogoutMatch, int, error) {
	oc := m.getOIDC()
	if oc == nil {
		return LogoutMatch{}, 0, ErrLogoutNotConfigured
	}
	if raw == "" || len(raw) > 16<<10 {
		return LogoutMatch{}, 0, fmt.Errorf("%w: missing or too long", ErrLogoutInvalid)
	}
	tok, err := oc.verifier.Verify(oc.ctx(ctx), raw)
	if err != nil {
		return LogoutMatch{}, 0, fmt.Errorf("%w: %v", ErrLogoutInvalid, err)
	}
	var c logoutClaims
	if err := tok.Claims(&c); err != nil {
		return LogoutMatch{}, 0, fmt.Errorf("%w: claims", ErrLogoutInvalid)
	}
	now := time.Now()
	switch {
	case c.Nonce != nil:
		return LogoutMatch{}, 0, fmt.Errorf("%w: it has a nonce (an ID token is not a logout token)", ErrLogoutInvalid)
	case c.Events == nil || c.Events[logoutEvent] == nil:
		return LogoutMatch{}, 0, fmt.Errorf("%w: no back-channel logout event", ErrLogoutInvalid)
	case c.Subject == "" && c.Sid == "":
		return LogoutMatch{}, 0, fmt.Errorf("%w: neither sub nor sid", ErrLogoutInvalid)
	case c.Jti == "" || len(c.Jti) > 256:
		return LogoutMatch{}, 0, fmt.Errorf("%w: no jti", ErrLogoutInvalid)
	case tok.IssuedAt.IsZero() || now.Sub(tok.IssuedAt) > logoutMaxAge || tok.IssuedAt.Sub(now) > logoutMaxSkew:
		return LogoutMatch{}, 0, fmt.Errorf("%w: not issued just now", ErrLogoutInvalid)
	}
	if !m.logouts.first(c.Jti, now) {
		return LogoutMatch{}, 0, fmt.Errorf("%w: already used", ErrLogoutInvalid)
	}
	match := LogoutMatch{Issuer: tok.Issuer, Subject: c.Subject, Sid: c.Sid}
	rev, ok := m.Sessions.(MatchRevoker)
	if !ok {
		m.logouts.forget(c.Jti)
		return match, 0, ErrLogoutStore
	}
	n, err := rev.RevokeMatching(match)
	if errors.Is(err, ErrNotReplicated) {
		// ended: the token stays used, and the caller records that no replica confirmed it
		return match, n, err
	}
	if err != nil {
		// not ended (or not all): the provider will send the same token again, and it must be accepted then
		m.logouts.forget(c.Jti)
		return match, n, fmt.Errorf("%w: %v", ErrLogoutStore, err)
	}
	return match, n, nil
}
