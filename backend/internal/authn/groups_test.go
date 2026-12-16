package authn

import (
	"strings"
	"testing"
)

func TestGroupsFromClaims(t *testing.T) {
	long := strings.Repeat("g", 256)
	many := make([]any, 0, 300)
	for i := 0; i < 300; i++ {
		many = append(many, "g"+strings.Repeat("x", i%7)+string(rune('a'+i%26))+string(rune('a'+(i/26)%26)))
	}
	cases := []struct {
		name   string
		claims map[string]any
		claim  string
		want   string
	}{
		{"keycloak full paths lose the slash", map[string]any{"groups": []any{"/team/admins", "/ops"}}, "", "ops,team/admins"},
		{"duplicates and order", map[string]any{"groups": []any{"b", "a", "b", "/a"}}, "", "a,b"},
		{"a single string", map[string]any{"groups": "solo"}, "", "solo"},
		{"another claim name", map[string]any{"roles": []any{"x"}, "groups": []any{"y"}}, "roles", "x"},
		{"missing claim", map[string]any{"sub": "u"}, "", ""},
		{"wrong shape", map[string]any{"groups": map[string]any{"a": 1}}, "", ""},
		{"numbers are not groups", map[string]any{"groups": []any{1, 2.5, true, nil, "ok"}}, "", "ok"},
		{"empty and slash only", map[string]any{"groups": []any{"", "/", "//"}}, "", "/"},
		{"control characters dropped", map[string]any{"groups": []any{"a\nb", "c\x00", "d"}}, "", "d"},
		{"too long dropped", map[string]any{"groups": []any{long, "short"}}, "", "short"},
		{"not text dropped", map[string]any{"groups": []any{"\xff\xfe", "fine"}}, "", "fine"},
	}
	for _, c := range cases {
		if got := strings.Join(GroupsFromClaims(c.claims, c.claim), ","); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
	if n := len(GroupsFromClaims(map[string]any{"groups": many}, "")); n > maxGroups {
		t.Errorf("%d groups kept, the cap is %d", n, maxGroups)
	}
}

func TestValidGroupsClaim(t *testing.T) {
	for _, ok := range []string{"", "groups", "https://example.com/groups", "cognito:groups"} {
		if !ValidGroupsClaim(ok) {
			t.Errorf("%q refused", ok)
		}
	}
	for _, bad := range []string{"a b", "a\n", strings.Repeat("a", 65), "g;x", "g\"x"} {
		if ValidGroupsClaim(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
}

func FuzzGroupsFromClaims(f *testing.F) {
	for _, s := range []string{"", "/", "a", "/a/b", "a\nb", "\xff", strings.Repeat("é", 300)} {
		f.Add(s, s)
	}
	f.Fuzz(func(t *testing.T, a, b string) {
		out := GroupsFromClaims(map[string]any{"groups": []any{a, b, 3}}, "")
		if len(out) > maxGroups {
			t.Fatal("over the cap")
		}
		seen := map[string]bool{}
		for _, g := range out {
			if g == "" || len(g) > maxGroupName || strings.ContainsAny(g, "\x00\n\r\t\x7f") || seen[g] {
				t.Fatalf("bad group %q from %q %q", g, a, b)
			}
			seen[g] = true
		}
	})
}

func TestParseExtraScopes(t *testing.T) {
	got, err := ParseExtraScopes("groups, offline_access  groups\tcustom:scope")
	if err != nil || len(got) != 3 || got[0] != "groups" || got[1] != "offline_access" || got[2] != "custom:scope" {
		t.Fatalf("%v %v", got, err)
	}
	if got, err := ParseExtraScopes(""); err != nil || len(got) != 0 {
		t.Errorf("empty: %v %v", got, err)
	}
	for _, bad := range []string{"a\"b", "groups;x", "a=b", "é", strings.Repeat("a", 65), "a b c d e f g h i j k"} {
		if _, err := ParseExtraScopes(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

// Whatever the operator writes, an accepted scope can never split or inject into the authorization request.
func FuzzParseExtraScopes(f *testing.F) {
	for _, s := range []string{"groups", "a b", "x,y", "\x00", "a%20b", "é"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		got, err := ParseExtraScopes(s)
		if err != nil {
			return
		}
		for _, sc := range got {
			if !scopeRe.MatchString(sc) {
				t.Fatalf("accepted %q", sc)
			}
		}
	})
}
