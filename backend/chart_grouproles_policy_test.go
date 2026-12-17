package main

import (
	"strings"
	"testing"
)

const vapAPI = "admissionregistration.k8s.io/v1/ValidatingAdmissionPolicy"

func groupRolesValues(policy any) map[string]any {
	gr := map[string]any{"enabled": true}
	if policy != nil {
		gr["admissionPolicy"] = policy
	}
	return map[string]any{
		"groupRoles": gr,
		"keycloak":   map[string]any{"serviceAccountSignIn": map[string]any{"enabled": true}},
	}
}

// Roadmap Phase 128 (VNR-17): with group rights on, the chart limits Vinaire's identity - which may delete any binding as far as RBAC
// goes - to its own bindings, through a ValidatingAdmissionPolicy that names exactly that ServiceAccount.
func TestGroupRolesRendersAnAdmissionPolicyForVinairesIdentity(t *testing.T) {
	out, err := renderChartWithAPIs(t, groupRolesValues(nil), vapAPI)
	if err != nil {
		t.Fatal(err)
	}
	out = strings.ReplaceAll(out, "\r\n", "\n")
	for _, want := range []string{
		"kind: ValidatingAdmissionPolicy\n", "kind: ValidatingAdmissionPolicyBinding", "failurePolicy: Fail", `validationActions: ["Deny"]`,
		`'system:serviceaccount:vinaire:vinaire'`, `operations: ["CREATE", "DELETE"]`, "oldObject", "startsWith('vinaire-gr-')",
		"app.kubernetes.io/managed-by", "vinaire.io/group-role-for", `value: "enforced"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q", want)
		}
	}
}

func TestGroupRolesPolicyAutoWithoutTheAPIOnlyWarns(t *testing.T) {
	out, err := renderChartWithAPIs(t, groupRolesValues(nil))
	if err != nil {
		t.Fatalf("auto must not fail on an older cluster: %v", err)
	}
	if strings.Contains(out, "kind: ValidatingAdmissionPolicy") {
		t.Error("a policy on a cluster without the API")
	}
	if !strings.Contains(out, `name: INSTALL_GROUP_ROLES_POLICY`) || !strings.Contains(out, `value: "missing"`) {
		t.Error("the warning fact is not set")
	}
}

func TestGroupRolesPolicyTrueFailsWithoutTheAPI(t *testing.T) {
	if _, err := renderChartWithAPIs(t, groupRolesValues(true)); err == nil || !strings.Contains(err.Error(), "ValidatingAdmissionPolicy") {
		t.Fatalf("want a failure naming the API, got %v", err)
	}
	if _, err := renderChartWithAPIs(t, groupRolesValues("maybe")); err == nil {
		t.Fatal("the schema must refuse any other word")
	}
	if _, err := renderChartWithAPIs(t, groupRolesValues(true), vapAPI); err != nil {
		t.Fatalf("true with the API: %v", err)
	}
}

func TestGroupRolesPolicyFalseAndGroupRolesOffRenderNoPolicy(t *testing.T) {
	out, err := renderChartWithAPIs(t, groupRolesValues(false), vapAPI)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "kind: ValidatingAdmissionPolicy") || !strings.Contains(out, `value: "missing"`) {
		t.Error("false must render no policy and report it as missing")
	}
	off, err := renderChartWithAPIs(t, nil, vapAPI)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(off, "kind: ValidatingAdmissionPolicy") || strings.Contains(off, "INSTALL_GROUP_ROLES_POLICY") {
		t.Error("a default render mentions the group-roles policy")
	}
}

// VNR-19: an offline render (no APIs known) in auto mode skips the policy; NOTES.txt must say so and how to fix it.
func TestGroupRolesNotesWarnWhenThePolicyIsMissing(t *testing.T) {
	notes, err := renderChartWithAPIs(t, groupRolesValues(nil))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"WARNING: groupRoles is on", "--api-versions admissionregistration.k8s.io/v1/ValidatingAdmissionPolicy"} {
		if !strings.Contains(notes, want) {
			t.Errorf("NOTES lacks %q", want)
		}
	}
	ok, err := renderChartWithAPIs(t, groupRolesValues(nil), vapAPI)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(ok, "WARNING: groupRoles is on") {
		t.Error("a warning although the policy is installed")
	}
}
