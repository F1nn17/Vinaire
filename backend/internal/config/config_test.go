package config

import (
	"testing"
	"time"
)

func TestValidateCORSOrigins(t *testing.T) {
	for _, ok := range [][]string{nil, {"https://vinaire.example.com"}, {"http://localhost:3100", "https://a.example:8443/"}} {
		if err := ValidateCORSOrigins(ok); err != nil {
			t.Errorf("%v rejected: %v", ok, err)
		}
	}
	for _, bad := range []string{"*", "https://*.example.com", "vinaire.example.com", "ftp://x", "https://", "https://x.example/path", "https://x.example?q=1", "javascript:alert(1)"} {
		if err := ValidateCORSOrigins([]string{bad}); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestFrontendURLDefaultsToTheSameOriginWhenThisProcessServesTheUI(t *testing.T) {
	if got := defaultFrontendURLFor("/app/web"); got != "/" {
		t.Errorf("with STATIC_DIR set the browser must stay on this origin, got %q", got)
	}
	if got := defaultFrontendURLFor("  "); got != defaultFrontendURL {
		t.Errorf("a blank STATIC_DIR is no STATIC_DIR: got %q", got)
	}
	if got := defaultFrontendURLFor(""); got != "http://localhost:3100" {
		t.Errorf("the dev default changed: %q", got)
	}
}

func TestFrontendURLFromTheEnvironmentWins(t *testing.T) {
	t.Setenv("STATIC_DIR", "/app/web")
	t.Setenv("FRONTEND_URL", "https://vinaire.example.com")
	if got := Load().FrontendURL; got != "https://vinaire.example.com" {
		t.Errorf("got %q", got)
	}
	t.Setenv("FRONTEND_URL", "")
	if got := Load().FrontendURL; got != "/" {
		t.Errorf("an empty FRONTEND_URL with STATIC_DIR set should be %q, got %q", "/", got)
	}
}

// A mistyped SESSION_STALE_LIMIT must stop the start, not quietly switch the protection off (Roadmap Phase 112).
func TestStaleLimitIsParsedStrictly(t *testing.T) {
	for in, want := range map[string]time.Duration{"": 0, "0": 0, " 1m ": time.Minute, "90s": 90 * time.Second, "10s": 10 * time.Second} {
		if got, err := ParseStaleLimit(in); err != nil || got != want {
			t.Errorf("%q: %v, %v", in, got, err)
		}
	}
	for _, in := range []string{"60sec", "1 minute", "abc", "-1m", "5s", "1", "9.9s"} {
		if d, err := ParseStaleLimit(in); err == nil {
			t.Errorf("%q must be refused, got %v", in, d)
		}
	}
	t.Setenv("SESSION_STALE_LIMIT", "60sec")
	if c := Load(); c.SessionStaleLimitErr == "" || c.SessionStaleLimit != 0 {
		t.Errorf("Load must report the bad value: %+v", c.SessionStaleLimitErr)
	}
}

func TestCORSDefaultsToSameOriginOnly(t *testing.T) {
	t.Setenv(envCORSAllowedOrigin, "")
	if got := Load().CORSAllowedOrigins; len(got) != 0 {
		t.Errorf("no CORS_ALLOWED_ORIGINS must mean same origin only, got %v", got)
	}
	t.Setenv(envCORSAllowedOrigin, "https://ui.example.com")
	if got := Load().CORSAllowedOrigins; len(got) != 1 || got[0] != "https://ui.example.com" {
		t.Errorf("explicit value lost: %v", got)
	}
}
