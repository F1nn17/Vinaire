package authn

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// maxUsernameRunes bounds a name taken from an identity provider's token. It is shown in the user menu and written to the audit log, and
// it is untrusted text: a provider (or a user who can edit their own profile there) chooses it.
const maxUsernameRunes = 128

// usernameFallbackClaims are tried, in this order, after the claim the operator named (OIDC_USERNAME_CLAIM). preferred_username is what
// Keycloak sends; Dex sends name and email; most providers send email.
var usernameFallbackClaims = []string{"preferred_username", "name", "email"}

// UsernameFromClaims picks the name a person is shown under from the claims of a verified ID token: the operator's claim if it holds text,
// else the first of preferred_username, name, email that does. It is for display and for the readable part of a ServiceAccount's name
// only — never an identity (that is issuer + subject) — so the result is cleaned: no control or format characters, no surrounding space,
// at most maxUsernameRunes characters. A claim that is not a string (a list, a number, an object) is skipped; nothing here ever fails.
func UsernameFromClaims(claims map[string]any, preferred string) string {
	order := make([]string, 0, 1+len(usernameFallbackClaims))
	if preferred != "" {
		order = append(order, preferred)
	}
	order = append(order, usernameFallbackClaims...)
	for _, name := range order {
		s, ok := claims[name].(string)
		if !ok {
			continue
		}
		if clean := cleanUsername(s); clean != "" {
			return clean
		}
	}
	return ""
}

func cleanUsername(s string) string {
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "")
	}
	var b strings.Builder
	n := 0
	for _, r := range s {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == unicode.ReplacementChar {
			continue
		}
		if n >= maxUsernameRunes {
			break
		}
		b.WriteRune(r)
		n++
	}
	return strings.TrimSpace(b.String())
}

// ValidUsernameClaim says whether name is acceptable as OIDC_USERNAME_CLAIM: a plain claim name (letters, digits and . _ : / -, up to 64
// characters; namespaced claims such as https://example.com/name are claim names too). Empty is valid and means the default.
func ValidUsernameClaim(name string) bool {
	if name == "" {
		return true
	}
	if len(name) > 64 {
		return false
	}
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_', r == ':', r == '/', r == '-':
		default:
			return false
		}
	}
	return true
}
