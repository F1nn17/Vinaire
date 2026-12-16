package oidcbroker

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/f1nn17/vinaire/backend/internal/authn"
)

const prefix2 = "vin" // the chart's full name in these tests

func ruleSource(rules ...GroupRule) func(context.Context) ([]GroupRule, error) {
	return func(context.Context) ([]GroupRule, error) { return rules, nil }
}

func withRules(t *testing.T, rules ...GroupRule) (*Broker, *fake.Clientset, *[]string) {
	t.Helper()
	b, cs, ev := newBroker(t)
	b.GroupRules = ruleSource(rules...)
	b.RolePrefix = prefix2
	return b, cs, ev
}

func ident(groups ...string) authn.Identity {
	return authn.Identity{Issuer: testIssuer, Subject: "sub-alice", Username: "alice", Groups: groups, GroupsKnown: true}
}

func bindings(t *testing.T, cs *fake.Clientset) (crbs []rbacv1.ClusterRoleBinding, rbs []rbacv1.RoleBinding) {
	t.Helper()
	c, err := cs.RbacV1().ClusterRoleBindings().List(context.Background(), metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	r, err := cs.RbacV1().RoleBindings("").List(context.Background(), metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return c.Items, r.Items
}

func TestAGroupInARuleGivesTheChartRoleToThePersonsAccountOnly(t *testing.T) {
	b, cs, events := withRules(t, GroupRule{Group: "platform-readers", Role: "reader"})
	tok, err := b.TokenFor(context.Background(), ident("platform-readers", "other"))
	if err != nil {
		t.Fatal(err)
	}
	crbs, rbs := bindings(t, cs)
	if len(crbs) != 1 || len(rbs) != 0 {
		t.Fatalf("want one cluster binding, got %d and %d", len(crbs), len(rbs))
	}
	c := crbs[0]
	if c.RoleRef.Kind != "ClusterRole" || c.RoleRef.Name != "vin-reader" {
		t.Errorf("roleRef %+v", c.RoleRef)
	}
	wantUser := strings.TrimPrefix(tok.KubernetesUser, "system:serviceaccount:"+ns+":")
	if len(c.Subjects) != 1 || c.Subjects[0] != (rbacv1.Subject{Kind: "ServiceAccount", Name: wantUser, Namespace: ns}) {
		t.Errorf("subjects %+v", c.Subjects)
	}
	if c.Labels[LabelManagedBy] != "vinaire" || c.Labels[LabelGroupRole] != "reader" || c.Labels[LabelGroupRoleFor] != IdentityLabel(testIssuer, "sub-alice") {
		t.Errorf("labels %+v", c.Labels)
	}
	if !contains(*events, "group-roles-applied:"+wantUser) {
		t.Errorf("no audit event: %v", *events)
	}
}

func TestASecondSignInChangesNothingAndTheAuditIsQuiet(t *testing.T) {
	b, cs, events := withRules(t, GroupRule{Group: "g", Role: "viewer"})
	for i := 0; i < 3; i++ {
		if _, err := b.TokenFor(context.Background(), ident("g")); err != nil {
			t.Fatal(err)
		}
	}
	if crbs, _ := bindings(t, cs); len(crbs) != 1 {
		t.Fatalf("%d bindings after three sign-ins", len(crbs))
	}
	n := 0
	for _, e := range *events {
		if strings.HasPrefix(e, "group-roles-applied") {
			n++
		}
	}
	if n != 1 {
		t.Errorf("the audit says %d changes for one", n)
	}
}

func TestLeavingTheGroupTakesTheRightsBackAtTheNextSignIn(t *testing.T) {
	b, cs, _ := withRules(t, GroupRule{Group: "g", Role: "reader"}, GroupRule{Group: "h", Role: "viewer", Namespaces: []string{"dev"}})
	if _, err := b.TokenFor(context.Background(), ident("g", "h")); err != nil {
		t.Fatal(err)
	}
	crbs, rbs := bindings(t, cs)
	if len(crbs) != 1 || len(rbs) != 1 || rbs[0].Namespace != "dev" || rbs[0].RoleRef.Name != "vin-viewer" {
		t.Fatalf("after joining: %d cluster, %d namespace bindings", len(crbs), len(rbs))
	}
	if _, err := b.TokenFor(context.Background(), ident("h")); err != nil {
		t.Fatal(err)
	}
	if crbs, rbs = bindings(t, cs); len(crbs) != 0 || len(rbs) != 1 {
		t.Fatalf("after leaving g: %d cluster, %d namespace bindings", len(crbs), len(rbs))
	}
	if _, err := b.TokenFor(context.Background(), ident()); err != nil {
		t.Fatal(err)
	}
	if crbs, rbs = bindings(t, cs); len(crbs)+len(rbs) != 0 {
		t.Fatalf("a person with no groups still has %d bindings", len(crbs)+len(rbs))
	}
}

func TestRemovingTheRuleTakesTheRightsBackToo(t *testing.T) {
	rules := []GroupRule{{Group: "g", Role: "reader"}}
	b, cs, _ := withRules(t)
	b.GroupRules = func(context.Context) ([]GroupRule, error) { return rules, nil }
	if _, err := b.TokenFor(context.Background(), ident("g")); err != nil {
		t.Fatal(err)
	}
	rules = nil
	if _, err := b.TokenFor(context.Background(), ident("g")); err != nil {
		t.Fatal(err)
	}
	if crbs, _ := bindings(t, cs); len(crbs) != 0 {
		t.Fatal("the rule is gone but the binding stayed")
	}
}

func TestANamespaceRuleNeverGivesTheClusterWideRole(t *testing.T) {
	b, cs, _ := withRules(t, GroupRule{Group: "g", Role: "viewer", Namespaces: []string{"dev", "test"}})
	if _, err := b.TokenFor(context.Background(), ident("g")); err != nil {
		t.Fatal(err)
	}
	crbs, rbs := bindings(t, cs)
	if len(crbs) != 0 || len(rbs) != 2 {
		t.Fatalf("%d cluster and %d namespace bindings", len(crbs), len(rbs))
	}
}

func TestAMissingNamespaceIsSkippedNotFatal(t *testing.T) {
	b, cs, _ := withRules(t, GroupRule{Group: "g", Role: "reader", Namespaces: []string{"gone"}})
	cs.PrependReactor("create", "rolebindings", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewNotFound(schema.GroupResource{Resource: "namespaces"}, "gone")
	})
	if _, err := b.TokenFor(context.Background(), ident("g")); err != nil {
		t.Fatalf("a namespace that doesn't exist stopped the sign-in: %v", err)
	}
}

// A foreign binding must never be touched, whatever it looks like.
func TestOnlyBindingsMadeForThisPersonAreEverChanged(t *testing.T) {
	other := IdentityLabel(testIssuer, "sub-bob")
	mine := IdentityLabel(testIssuer, "sub-alice")
	foreign := []runtime.Object{
		&rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "admin-by-hand"}, RoleRef: rbacv1.RoleRef{Kind: "ClusterRole", Name: "cluster-admin"}},
		&rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: bindingName(other, "reader"), Labels: map[string]string{LabelManagedBy: "vinaire", LabelGroupRoleFor: other, LabelGroupRole: "reader"}}},
		// carries a person's label but not Vinaire's managed-by: not ours
		&rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "lookalike", Labels: map[string]string{LabelGroupRoleFor: mine, LabelGroupRole: "reader"}}},
	}
	b, cs, _ := withRules(t)
	for _, o := range foreign {
		if _, err := cs.RbacV1().ClusterRoleBindings().Create(context.Background(), o.(*rbacv1.ClusterRoleBinding), metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := b.TokenFor(context.Background(), ident()); err != nil {
		t.Fatal(err)
	}
	crbs, _ := bindings(t, cs)
	if len(crbs) != 3 {
		t.Fatalf("a foreign binding was removed: %d left of 3", len(crbs))
	}
}

func TestATamperedBindingOfOursIsReplacedNotTrusted(t *testing.T) {
	b, cs, _ := withRules(t, GroupRule{Group: "g", Role: "reader"})
	if _, err := b.TokenFor(context.Background(), ident("g")); err != nil {
		t.Fatal(err)
	}
	crbs, _ := bindings(t, cs)
	bad := crbs[0].DeepCopy()
	bad.RoleRef.Name = "cluster-admin" // someone edits the binding (roleRef is immutable in a real cluster; a fake allows it)
	if _, err := cs.RbacV1().ClusterRoleBindings().Update(context.Background(), bad, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.TokenFor(context.Background(), ident("g")); err != nil {
		t.Fatal(err)
	}
	crbs, _ = bindings(t, cs)
	if len(crbs) != 1 || crbs[0].RoleRef.Name != "vin-reader" {
		t.Fatalf("the tampered binding was kept: %+v", crbs)
	}
}

func TestWithoutAFreshStatementOfTheGroupsNothingChanges(t *testing.T) {
	b, cs, _ := withRules(t, GroupRule{Group: "g", Role: "reader"})
	if _, err := b.TokenFor(context.Background(), ident("g")); err != nil {
		t.Fatal(err)
	}
	// a renewal that brought no ID token: GroupsKnown is false, the groups are empty — which must not read as "left every group"
	if _, err := b.RenewToken(context.Background(), authn.Identity{Issuer: testIssuer, Subject: "sub-alice", Username: "alice"}); err != nil {
		t.Fatal(err)
	}
	if crbs, _ := bindings(t, cs); len(crbs) != 1 {
		t.Fatal("a renewal without the provider's answer removed the rights")
	}
	// and one that did bring it, with fewer groups, does
	if _, err := b.RenewToken(context.Background(), ident()); err != nil {
		t.Fatal(err)
	}
	if crbs, _ := bindings(t, cs); len(crbs) != 0 {
		t.Fatal("a renewal that said the groups were gone left the rights")
	}
}

func TestSwitchedOffNothingIsReadOrTouched(t *testing.T) {
	b, cs, _ := newBroker(t) // GroupRules nil
	if _, err := cs.RbacV1().ClusterRoleBindings().Create(context.Background(), &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "x"}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	cs.ClearActions()
	if _, err := b.TokenFor(context.Background(), ident("g")); err != nil {
		t.Fatal(err)
	}
	for _, a := range cs.Actions() {
		if a.GetResource().Resource == "clusterrolebindings" || a.GetResource().Resource == "rolebindings" {
			t.Fatalf("the broker touched %s with the feature off", a.GetResource().Resource)
		}
	}
}

func TestAFailureToApplyRefusesTheSignInAndMintsNoToken(t *testing.T) {
	b, cs, _ := withRules(t, GroupRule{Group: "g", Role: "reader"})
	cs.PrependReactor("create", "clusterrolebindings", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("forbidden")
	})
	_, err := b.TokenFor(context.Background(), ident("g"))
	if !errors.Is(err, ErrGroupRoles) {
		t.Fatalf("got %v", err)
	}
	b.GroupRules = func(context.Context) ([]GroupRule, error) { return nil, errors.New("unreadable") }
	if _, err = b.TokenFor(context.Background(), ident("g")); !errors.Is(err, ErrGroupRoles) {
		t.Fatalf("an unreadable rule list was ignored: %v", err)
	}
}

func TestASavedRuleThatIsNotValidIsNeverApplied(t *testing.T) {
	for _, r := range []GroupRule{
		{Group: "g", Role: "cluster-admin"},
		{Group: "g", Role: "admin"},
		{Group: "g", Role: "reader", Namespaces: []string{"Bad Name"}},
		{Group: "", Role: "reader"},
	} {
		b, cs, _ := withRules(t, r)
		if _, err := b.TokenFor(context.Background(), ident("g", "")); !errors.Is(err, ErrGroupRoles) {
			t.Errorf("rule %+v: got %v", r, err)
		}
		if crbs, rbs := bindings(t, cs); len(crbs)+len(rbs) != 0 {
			t.Errorf("rule %+v created a binding", r)
		}
	}
}

func TestNothingAProviderSendsReachesAName(t *testing.T) {
	evil := "x\"; drop; ../../ \n" + strings.Repeat("a", 50)
	b, cs, _ := withRules(t, GroupRule{Group: "/team/ops", Role: "reader"})
	if _, err := b.TokenFor(context.Background(), ident(evil, "/team/ops", "team/ops")); err != nil {
		t.Fatal(err)
	}
	crbs, _ := bindings(t, cs)
	if len(crbs) != 1 {
		t.Fatalf("%d bindings", len(crbs))
	}
	if strings.ContainsAny(crbs[0].Name, "/ \n\"") || strings.Contains(crbs[0].Name, "ops") {
		t.Errorf("a group name reached the binding's name: %q", crbs[0].Name)
	}
	for k, v := range crbs[0].Labels {
		if strings.Contains(k+v, "ops") {
			t.Errorf("a group name reached a label: %s=%s", k, v)
		}
	}
}

func TestTwoPeopleInTheSameGroupGetBindingsOfTheirOwn(t *testing.T) {
	b, cs, _ := withRules(t, GroupRule{Group: "g", Role: "reader"})
	for _, sub := range []string{"sub-alice", "sub-bob"} {
		id := ident("g")
		id.Subject = sub
		id.Username = strings.TrimPrefix(sub, "sub-")
		if _, err := b.TokenFor(context.Background(), id); err != nil {
			t.Fatal(err)
		}
	}
	crbs, _ := bindings(t, cs)
	if len(crbs) != 2 || crbs[0].Name == crbs[1].Name || crbs[0].Subjects[0] == crbs[1].Subjects[0] {
		t.Fatalf("%+v", crbs)
	}
	// alice leaves: bob keeps his
	if _, err := b.TokenFor(context.Background(), ident()); err != nil {
		t.Fatal(err)
	}
	crbs, _ = bindings(t, cs)
	if len(crbs) != 1 || !strings.Contains(crbs[0].Subjects[0].Name, "bob") {
		t.Fatalf("after alice left: %+v", crbs)
	}
}

func TestValidateRules(t *testing.T) {
	good, err := ValidateRules([]GroupRule{{Group: " /a/b ", Role: "reader", Namespaces: []string{"z", "a", "z"}}})
	if err != nil || len(good) != 1 || good[0].Group != "a/b" || strings.Join(good[0].Namespaces, ",") != "a,z" {
		t.Fatalf("%+v %v", good, err)
	}
	tooMany := make([]GroupRule, MaxRules+1)
	for i := range tooMany {
		tooMany[i] = GroupRule{Group: fmt.Sprint("g", i), Role: "reader"}
	}
	for name, in := range map[string][]GroupRule{
		"cluster-admin": {{Group: "g", Role: "cluster-admin"}},
		"empty role":    {{Group: "g"}},
		"empty group":   {{Group: "  ", Role: "reader"}},
		"slash only":    {{Group: "/", Role: "reader"}},
		"control":       {{Group: "a\x00b", Role: "reader"}},
		"long":          {{Group: strings.Repeat("a", 256), Role: "reader"}},
		"bad ns":        {{Group: "g", Role: "reader", Namespaces: []string{"UP"}}},
		"many ns":       {{Group: "g", Role: "reader", Namespaces: strings.Split(strings.Repeat("a,", 30)+"b", ",")}},
		"twice":         {{Group: "g", Role: "reader"}, {Group: "g", Role: "reader"}},
		"too many":      tooMany,
	} {
		if _, err := ValidateRules(in); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

func FuzzNormalizeGroup(f *testing.F) {
	for _, s := range []string{"", "/", "a", "/a/b", "a\nb", strings.Repeat("é", 200), "\xff", "a b"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		out, ok := NormalizeGroup(s)
		if !ok {
			return
		}
		if out == "" || len(out) > MaxGroupLen || strings.ContainsAny(out, "\x00\n\r\t\x7f") {
			t.Fatalf("accepted %q as %q", s, out)
		}
	})
}

func FuzzBindingNamesAreAlwaysValid(f *testing.F) {
	for _, s := range []string{"a", "sub|x", "é", ""} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, sub string) {
		name := bindingName(IdentityLabel("https://i", sub), "reader")
		if len(name) > 63 || strings.ContainsAny(name, "/ _ABCDEFGHIJKLMNOPQRSTUVWXYZ") {
			t.Fatalf("invalid name %q", name)
		}
	})
}
