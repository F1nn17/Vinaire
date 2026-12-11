package main

import (
	"encoding/json"
	"os"
	"regexp"
	"testing"

	"github.com/f1nn17/vinaire/backend/internal/authn"
)

// oidc.usernameClaim: whatever the chart's schema lets through, the backend must accept too — otherwise the install succeeds and the
// Deployment refuses to start on "OIDC_USERNAME_CLAIM must be a claim name". The schema may be stricter, never looser.
func TestChartUsernameClaimSchemaIsNoLooserThanTheBackend(t *testing.T) {
	raw, err := os.ReadFile("../charts/vinaire/values.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	var schema struct {
		Properties struct {
			OIDC struct {
				Properties struct {
					UsernameClaim struct {
						Pattern string `json:"pattern"`
					} `json:"usernameClaim"`
				} `json:"properties"`
			} `json:"oidc"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatal(err)
	}
	pat := schema.Properties.OIDC.Properties.UsernameClaim.Pattern
	if pat == "" {
		t.Fatal("the schema has no pattern for oidc.usernameClaim")
	}
	re := regexp.MustCompile(pat)
	for _, v := range []string{"", "upn", "preferred_username", "https://corp.example/name", "urn:corp:name", "a.b-c", "has space", "semi;colon",
		"quote\"", "new\nline", "$(x)", "ünï", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"} {
		if re.MatchString(v) && !authn.ValidUsernameClaim(v) {
			t.Errorf("the schema accepts %q but the backend refuses it", v)
		}
	}
}
