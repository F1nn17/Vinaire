package authn

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"
)

// The groups an identity provider puts in the ID token (Roadmap Phase 127). They are untrusted text from outside: bounded,
// cleaned, only ever compared with the names an administrator saved in a rule, never placed in a name, a label or a selector.

const (
	// DefaultGroupsClaim is the claim Keycloak's group-membership mapper writes (and Vinaire's setup creates).
	DefaultGroupsClaim = "groups"
	maxGroups          = 200
	maxGroupName       = 255
)

// scopeRe is one extra scope: what real providers use (groups, offline_access, urn:… , https://…/scope), nothing that could split a request.
var scopeRe = regexp.MustCompile(`^[A-Za-z0-9._:/-]{1,64}$`)

// ParseExtraScopes reads the operator's OIDC_EXTRA_SCOPES (space- or comma-separated): scopes added to the sign-in request next to openid,
// profile and email — Dex and Okta, for example, send groups only when the scope "groups" is asked for. A bad entry is an error (the
// operator is told at start), duplicates are dropped, at most 10.
func ParseExtraScopes(s string) ([]string, error) {
	var out []string
	seen := map[string]bool{}
	for _, f := range strings.FieldsFunc(s, func(r rune) bool { return r == ' ' || r == ',' || r == '\t' || r == '\n' }) {
		if !scopeRe.MatchString(f) {
			return nil, fmt.Errorf("OIDC_EXTRA_SCOPES: %q is not a valid scope (letters, digits and . _ : / - only, up to 64)", f)
		}
		if !seen[f] {
			seen[f] = true
			out = append(out, f)
		}
	}
	if len(out) > 10 {
		return nil, fmt.Errorf("OIDC_EXTRA_SCOPES: at most 10 scopes")
	}
	return out, nil
}

// ValidGroupsClaim says whether name is acceptable as OIDC_GROUPS_CLAIM (the same rule as the username claim; empty means the default).
func ValidGroupsClaim(name string) bool { return ValidUsernameClaim(name) }

// GroupsFromClaims reads the groups claim (an array of strings, or one string) and returns the names cleaned (Keycloak's full path loses
// its leading slash), without duplicates, sorted, at most maxGroups of them. A name that is empty, too long, not valid text or
// holds a control character is dropped. A claim that is missing or of another shape gives none.
func GroupsFromClaims(claims map[string]any, claim string) []string {
	if claim == "" {
		claim = DefaultGroupsClaim
	}
	var raw []string
	switch v := claims[claim].(type) {
	case []any:
		for _, e := range v {
			if s, ok := e.(string); ok {
				raw = append(raw, s)
			}
		}
	case []string:
		raw = v
	case string:
		raw = []string{v}
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(raw))
	for _, s := range raw {
		s = strings.TrimPrefix(s, "/")
		if s == "" || len(s) > maxGroupName || !utf8.ValidString(s) || strings.ContainsFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
			continue
		}
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	sort.Strings(out)
	if len(out) > maxGroups {
		out = out[:maxGroups]
	}
	return out
}
