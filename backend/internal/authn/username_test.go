package authn

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestUsernameFromClaims(t *testing.T) {
	cases := []struct {
		name   string
		claims map[string]any
		claim  string
		want   string
	}{
		{"keycloak default", map[string]any{"preferred_username": "alice", "email": "a@x.io"}, "", "alice"},
		{"dex sends no preferred_username: name", map[string]any{"name": "admin", "email": "admin@example.com"}, "", "admin"},
		{"only an email", map[string]any{"email": "bob@example.com"}, "", "bob@example.com"},
		{"the operator's claim wins", map[string]any{"preferred_username": "alice", "upn": "alice@corp.local"}, "upn", "alice@corp.local"},
		{"a namespaced claim", map[string]any{"https://corp.example/name": "Alice A", "name": "x"}, "https://corp.example/name", "Alice A"},
		{"the operator's claim is missing: fall back", map[string]any{"preferred_username": "alice"}, "upn", "alice"},
		{"the operator's claim is empty text: fall back", map[string]any{"upn": "  ", "name": "carol"}, "upn", "carol"},
		{"a list is not a name", map[string]any{"upn": []any{"a"}, "name": "dave"}, "upn", "dave"},
		{"a number is not a name", map[string]any{"preferred_username": 7.0, "email": "e@x.io"}, "", "e@x.io"},
		{"nothing at all", map[string]any{}, "", ""},
		{"nil claims", nil, "upn", ""},
		{"control characters are dropped", map[string]any{"name": "al\x00i\nce‮"}, "", "alice"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := UsernameFromClaims(c.claims, c.claim); got != c.want {
				t.Fatalf("got %q, want %q", got, c.want)
			}
		})
	}
}

func TestUsernameIsBounded(t *testing.T) {
	got := UsernameFromClaims(map[string]any{"name": strings.Repeat("é", 1000)}, "")
	if n := utf8.RuneCountInString(got); n != maxUsernameRunes {
		t.Fatalf("got %d runes, want %d", n, maxUsernameRunes)
	}
}

func TestValidUsernameClaim(t *testing.T) {
	for _, ok := range []string{"", "upn", "preferred_username", "https://corp.example/name", "urn:corp:name", "a.b-c"} {
		if !ValidUsernameClaim(ok) {
			t.Errorf("%q should be valid", ok)
		}
	}
	for _, bad := range []string{"has space", "semi;colon", "quote\"", "new\nline", "$(x)", "ünï", strings.Repeat("a", 65)} {
		if ValidUsernameClaim(bad) {
			t.Errorf("%q should be refused", bad)
		}
	}
}

// A name comes from the identity provider and is shown and audited: whatever it holds, the result is valid text with no control or
// format characters and never longer than the bound.
func FuzzUsernameFromClaims(f *testing.F) {
	f.Add("alice", "upn")
	f.Add("\x00‮\xff", "")
	f.Add(strings.Repeat("x", 500), "name")
	f.Fuzz(func(t *testing.T, value, claim string) {
		got := UsernameFromClaims(map[string]any{"name": value, "upn": value, claim: value}, claim)
		if !utf8.ValidString(got) || utf8.RuneCountInString(got) > maxUsernameRunes {
			t.Fatalf("not valid or too long: %q", got)
		}
		for _, r := range got {
			if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) || r == 0x202e || r == 0x200b {
				t.Fatalf("control or format character %U in %q", r, got)
			}
		}
		if got != strings.TrimSpace(got) {
			t.Fatalf("surrounding space in %q", got)
		}
	})
}
