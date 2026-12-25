package signin

// The sign-in half of the loop that keeps every replica in step with the saved settings (internal/api/configsync.go).

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"log/slog"
	"time"

	"github.com/f1nn17/vinaire/backend/internal/authn"
)

// oidcRetryEvery limits how often a saved sign-in that can't be switched on (Keycloak unreachable) is retried.
const oidcRetryEvery = 30 * time.Second

// oidcApplied is what this replica last switched on: the document's hash, a hash of what needs a new discovery
// (issuer, client, secret, redirect, mode), and when a try last failed.
type oidcApplied struct {
	set      bool
	hash     [32]byte
	cfg      [32]byte
	failedAt time.Time
	failHash [32]byte
}

func hashDoc(raw []byte) [32]byte { return sha256.Sum256(raw) }

// oidcCfgKey hashes what needs a new OIDC discovery when it changes; AllowToken alone does not.
func oidcCfgKey(s *storedOIDC) [32]byte {
	b, _ := json.Marshal([]string{s.Issuer, s.ClientID, s.ClientSecret, s.RedirectURL, s.mode(), s.LegacyAdoptIssuer, s.KeyedBy}) // #nosec G117 -- hashed at once, never kept or sent
	return sha256.Sum256(b)
}

// markOIDCApplied records that this replica now runs exactly the sign-in settings of doc (s: nil when it
// holds none). The caller holds oidcMu.
func (h *Handler) markOIDCApplied(doc []byte, s *storedOIDC) {
	a := oidcApplied{set: true, hash: hashDoc(doc)}
	if s != nil {
		a.cfg = oidcCfgKey(s)
	}
	h.cfg.State.applied = a
}

// ReconcileOIDC makes the sign-in match the saved settings (Roadmap Phase 116): Keycloak switched on, changed
// or off elsewhere, and "allow pasting a token" turned off or on elsewhere, take effect here within one
// interval. A saved sign-in that can't be switched on (Keycloak unreachable, a bad secret) leaves the previous
// state running and is retried; it is never turned into "no sign-in". The saved policy "pasting a token is turned off"
// is applied even when Keycloak can't be switched on (it must not reopen what an administrator closed; the sign-in
// page says why nobody can sign in here until Keycloak answers), and an unreadable document keeps the last policy.
// It reports whether the saved settings are read and applied (false: kept what was running).
func (h *Handler) ReconcileOIDC(ctx context.Context) bool {
	if h.cfg.Auth == nil || h.cfg.Auth.Mode != authn.ModeToken || h.cfg.Docs == nil {
		return true
	}
	st := h.cfg.State
	st.oidcMu.Lock()
	defer st.oidcMu.Unlock()
	raw, err := h.cfg.Docs.LoadDoc(ctx, authDocName)
	if err != nil {
		h.host.Warn("oidc-read", "keycloak sign-in: couldn't re-read the saved settings, keeping the current ones", "error", err)
		return false
	}
	hash := hashDoc(raw)
	if on, _ := h.cfg.Auth.SignInMethods(); st.applied.set && st.applied.hash == hash && on == (st.applied.cfg != [32]byte{}) {
		return true // nothing changed and this process still runs what it applied
	}
	var s *storedOIDC
	if len(raw) > 0 {
		var v storedOIDC
		if err := json.Unmarshal(raw, &v); err != nil {
			h.host.Warn("oidc-parse", "keycloak sign-in: the saved settings can't be read, keeping the current ones", "error", err)
			return false
		}
		if v.Issuer != "" {
			s = &v
		}
	}
	if s == nil { // removed: pasting a token is open again
		h.cfg.Auth.DisableOIDC()
		h.cfg.State.mu.Lock()
		h.cfg.State.pendingErr = ""
		h.cfg.State.mu.Unlock()
		h.markOIDCApplied(raw, nil)
		return true
	}
	h.cfg.Auth.SetTokenLoginPolicy(s.AllowToken)
	if st.applied.set && st.applied.cfg == oidcCfgKey(s) {
		if on, _ := h.cfg.Auth.SignInMethods(); on { // only the "allow a pasted token" switch moved
			if err := h.cfg.Auth.SetTokenLogin(s.AllowToken); err != nil {
				h.host.Warn("oidc-token", "keycloak sign-in: couldn't apply the token-login setting", "error", err)
				return false
			}
			st.applied.hash = hash
			return true
		}
	}
	if time.Since(st.applied.failedAt) < oidcRetryEvery && st.applied.failHash == hash {
		return false
	}
	adopt := s.LegacyAdoptIssuer
	if adopt == "" && s.KeyedBy == "" {
		adopt = s.Issuer
	}
	previousBroker := h.cfg.Auth.IdentityBroker()
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	h.cfg.Auth.SetIdentityBroker(h.brokerFor(s.mode(), adopt))
	if err := h.cfg.Auth.ConfigureOIDC(cctx, h.oidcHTTPClient(), s.Issuer, s.ClientID, s.ClientSecret, s.RedirectURL, s.AllowToken); err != nil {
		h.cfg.Auth.SetIdentityBroker(previousBroker)
		st.applied.failedAt, st.applied.failHash = time.Now(), hash
		h.cfg.State.mu.Lock()
		h.cfg.State.pendingErr = err.Error()
		h.cfg.State.mu.Unlock()
		slog.Warn("keycloak sign-in is saved but couldn't be switched on here, keeping the previous state and retrying", "issuer", s.Issuer, "error", err)
		return false
	}
	h.cfg.State.mu.Lock()
	h.cfg.State.pendingErr = ""
	h.cfg.State.mu.Unlock()
	h.markOIDCApplied(raw, s)
	slog.Info("keycloak sign-in applied from the saved settings", "issuer", s.Issuer)
	return true
}
