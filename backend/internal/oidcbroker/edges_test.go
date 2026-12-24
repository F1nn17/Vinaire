package oidcbroker

// The boundaries and refusals the mutation run of Roadmap Phase 137 showed no test would notice (Phase 143).

import (
	"context"
	"errors"
	"strings"
	"testing"

	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	corev1 "k8s.io/api/core/v1"

	"github.com/f1nn17/vinaire/backend/internal/authn"
)

func TestAccountNameKeepsTheEdgeLettersAndDigitsAndStopsAtForty(t *testing.T) {
	for in, want := range map[string]string{"az09": "oidc-az09", "Z": "oidc-z", "0": "oidc-0", "9": "oidc-9", "a/b": "oidc-a-b"} {
		if got := AccountName(in, "s"); got != want {
			t.Errorf("AccountName(%q) = %q, want %q", in, got, want)
		}
	}
	if got := AccountName(strings.Repeat("a", 60), "s"); got != "oidc-"+strings.Repeat("a", 40) {
		t.Errorf("a long name is cut at 40: %d %q", len(got), got)
	}
}

func TestNewAccountNameAcceptsOneToSixteenHashCharactersAndNothingElse(t *testing.T) {
	for hexLen, want := range map[int]int{-1: 6, 0: 6, 1: 1, 12: 12, 16: 16, 17: 6} {
		got := NewAccountName("bo", testIssuer, "s", hexLen)
		if n := len(got) - len("oidc-bo-"); n != want {
			t.Errorf("hexLen %d gave %d hash characters, want %d (%s)", hexLen, n, want, got)
		}
	}
}

func TestClipDropsControlCharactersAndKeepsSpaces(t *testing.T) {
	if got := clip("a b\x00c\x1fd\x7fe\nf", 100); got != "a bcdef" {
		t.Errorf("clip = %q", got)
	}
	if got := clip("abcdef", 3); got != "abc" {
		t.Errorf("clip = %q", got)
	}
}

func TestABrokerMissingEitherPartRefusesBothSignInAndRenewal(t *testing.T) {
	id := authn.Identity{Issuer: testIssuer, Subject: "s", Username: "u"}
	for name, b := range map[string]*Broker{
		"no clientset": {Namespace: ns},
		"no namespace": {Clientset: fake.NewSimpleClientset()},
	} {
		if _, err := b.TokenFor(context.Background(), id); !errors.Is(err, ErrNotConfigured) {
			t.Errorf("%s, sign-in: %v", name, err)
		}
		if _, err := b.RenewToken(context.Background(), id); !errors.Is(err, ErrNotConfigured) {
			t.Errorf("%s, renewal: %v", name, err)
		}
	}
}

func TestRenewalNeedsBothAUsableSubjectAndAUsableIssuer(t *testing.T) {
	b, cs, _ := newBroker(t)
	for name, id := range map[string]authn.Identity{
		"bad subject": {Issuer: testIssuer, Subject: "has space"},
		"bad issuer":  {Issuer: "ftp://x", Subject: "s"},
	} {
		if _, err := b.RenewToken(context.Background(), id); err == nil || errors.Is(err, authn.ErrAccountGone) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if n := len(cs.Actions()); n != 0 {
		t.Errorf("an unusable identity still reached the cluster: %d calls", n)
	}
}

// The name is taken and the label lookup did not show the account (a race): it is used only when both labels say
// it is this person's and Vinaire's.
func TestAnAccountFoundByItsNameIsUsedOnlyWhenBothLabelsMatch(t *testing.T) {
	const sub = "sub-race"
	name := NewAccountName("dora", testIssuer, sub, 6)
	mine := IdentityLabel(testIssuer, sub)
	for _, c := range []struct {
		what   string
		labels map[string]string
		reused bool
	}{
		{"ours", map[string]string{LabelSubject: mine, LabelManagedBy: "vinaire"}, true},
		{"another subject", map[string]string{LabelSubject: "other", LabelManagedBy: "vinaire"}, false},
		{"not ours", map[string]string{LabelSubject: mine, LabelManagedBy: "someone"}, false},
		{"no labels", nil, false},
	} {
		b, cs, _ := newBroker(t, &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Labels: c.labels}})
		cs.PrependReactor("list", "serviceaccounts", func(k8stesting.Action) (bool, runtime.Object, error) {
			return true, &corev1.ServiceAccountList{}, nil
		})
		tok, err := b.TokenFor(context.Background(), authn.Identity{Issuer: testIssuer, Subject: sub, Username: "dora"})
		if err != nil {
			t.Fatalf("%s: %v", c.what, err)
		}
		if got := tok.KubernetesUser == "system:serviceaccount:"+ns+":"+name; got != c.reused {
			t.Errorf("%s: reused %v, want %v (%s)", c.what, got, c.reused, tok.KubernetesUser)
		}
	}
}

// A name that exists but can't be read is not ours either.
func TestAnAccountThatCannotBeReadIsNotUsed(t *testing.T) {
	const sub = "sub-unreadable"
	name := NewAccountName("eve", testIssuer, sub, 6)
	b, cs, _ := newBroker(t, &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns}})
	cs.PrependReactor("get", "serviceaccounts", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{
			LabelSubject: IdentityLabel(testIssuer, sub), LabelManagedBy: "vinaire"}}}, errors.New("no")
	})
	tok, err := b.TokenFor(context.Background(), authn.Identity{Issuer: testIssuer, Subject: sub, Username: "eve"})
	if err != nil {
		t.Fatal(err)
	}
	if tok.KubernetesUser == "system:serviceaccount:"+ns+":"+name {
		t.Error("used an account it could not read")
	}
}

func TestOwnsNeedsEveryProperty(t *testing.T) {
	b := &Broker{Namespace: ns, RolePrefix: prefix2}
	labels := func() map[string]string {
		return map[string]string{LabelManagedBy: "vinaire", LabelGroupRole: "reader"}
	}
	ref := rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: "vin-reader"}
	subs := []rbacv1.Subject{b.subject("acc")}
	if !b.owns(labels(), "reader", ref, subs, "acc") {
		t.Fatal("its own binding is not recognised")
	}
	notManaged, otherRole := labels(), labels()
	notManaged[LabelManagedBy] = "helm"
	otherRole[LabelGroupRole] = "viewer"
	badGroup, badKind, badName := ref, ref, ref
	badGroup.APIGroup, badKind.Kind, badName.Name = "x", "Role", "cluster-admin"
	for what, got := range map[string]bool{
		"not managed":   b.owns(notManaged, "reader", ref, subs, "acc"),
		"role label":    b.owns(otherRole, "reader", ref, subs, "acc"),
		"api group":     b.owns(labels(), "reader", badGroup, subs, "acc"),
		"kind":          b.owns(labels(), "reader", badKind, subs, "acc"),
		"role name":     b.owns(labels(), "reader", badName, subs, "acc"),
		"two subjects":  b.owns(labels(), "reader", ref, append(subs, b.subject("other")), "acc"),
		"other account": b.owns(labels(), "reader", ref, subs, "other"),
		"no subjects":   b.owns(labels(), "reader", ref, nil, "acc"),
	} {
		if got {
			t.Errorf("%s: still counted as its own", what)
		}
	}
}

func TestRuleLimitsAreInclusiveAndErrorsNameTheRule(t *testing.T) {
	longest := strings.Repeat("g", MaxGroupLen)
	if _, ok := NormalizeGroup(longest); !ok {
		t.Error("a group name of the maximum length is refused")
	}
	if _, ok := NormalizeGroup(longest + "g"); ok {
		t.Error("an over-long group name is accepted")
	}
	if got, ok := NormalizeGroup("/team a"); !ok || got != "team a" {
		t.Errorf("a space is part of a name: %q %v", got, ok)
	}
	rules := make([]GroupRule, MaxRules)
	for i := range rules {
		rules[i] = GroupRule{Group: "g" + strings.Repeat("x", i), Role: "reader"}
	}
	if _, err := ValidateRules(rules); err != nil {
		t.Errorf("%d rules are allowed: %v", MaxRules, err)
	}
	many := make([]string, MaxNamespacesPerRule+1)
	for i := range many {
		many[i] = "n" + strings.Repeat("x", i)
	}
	if _, err := ValidateRules([]GroupRule{{Group: "g", Role: "reader", Namespaces: many[:MaxNamespacesPerRule]}}); err != nil {
		t.Errorf("%d namespaces are allowed: %v", MaxNamespacesPerRule, err)
	}
	good := GroupRule{Group: "ok", Role: "reader"}
	for what, bad := range map[string]GroupRule{
		"group":      {Group: "", Role: "reader"},
		"role":       {Group: "g", Role: "cluster-admin"},
		"too many":   {Group: "g", Role: "reader", Namespaces: many},
		"namespace":  {Group: "g", Role: "reader", Namespaces: []string{"Bad"}},
		"repetition": good,
	} {
		_, err := ValidateRules([]GroupRule{good, bad})
		if err == nil || !strings.HasPrefix(err.Error(), "rule 2") {
			t.Errorf("%s: the error must name rule 2: %v", what, err)
		}
	}
}

// details records what each audited change said it did.
func details(b *Broker) *[]map[string]any {
	var out []map[string]any
	b.Audit = func(action, _, _ string, d map[string]any) {
		if action == "group-roles-applied" {
			out = append(out, d)
		}
	}
	return &out
}

func wantCounts(t *testing.T, got *[]map[string]any, added, removed, skipped int) {
	t.Helper()
	if len(*got) != 1 {
		t.Fatalf("want one audit record, got %d: %v", len(*got), *got)
	}
	d := (*got)[0]
	if d["added"] != added || d["removed"] != removed || d["skipped"] != skipped {
		t.Errorf("counts %v/%v/%v, want %d/%d/%d", d["added"], d["removed"], d["skipped"], added, removed, skipped)
	}
	*got = nil
}

func TestTheAuditCountsWhatWasAddedRemovedAndSkipped(t *testing.T) {
	b, cs, _ := withRules(t, GroupRule{Group: "g", Role: "reader"}, GroupRule{Group: "g", Role: "viewer", Namespaces: []string{"dev"}},
		GroupRule{Group: "h", Role: "viewer"}, GroupRule{Group: "h", Role: "reader", Namespaces: []string{"qa"}})
	got := details(b)
	ctx := context.Background()
	sign := func(groups ...string) {
		t.Helper()
		if _, err := b.TokenFor(ctx, ident(groups...)); err != nil {
			t.Fatal(err)
		}
	}
	sign("g")
	wantCounts(t, got, 2, 0, 0)
	sign("g") // the same groups: the namespaced binding is recognised too, so nothing is done or said
	if len(*got) != 0 {
		t.Fatalf("a sign-in that changes nothing was audited: %v", *got)
	}
	sign("h") // as many added as removed
	wantCounts(t, got, 2, 2, 0)
	sign() // only removals, one of each kind
	wantCounts(t, got, 0, 2, 0)
	cs.PrependReactor("create", "rolebindings", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewNotFound(schema.GroupResource{Resource: "namespaces"}, "gone")
	})
	sign("g") // one added, one skipped
	wantCounts(t, got, 1, 0, 1)
}

func TestOnlyAMissingNamespaceIsSkippedEveryOtherFailureRefuses(t *testing.T) {
	gr := schema.GroupResource{Resource: "rolebindings"}
	for what, c := range map[string]struct {
		rule     GroupRule
		resource string
		err      error
	}{
		"forbidden in a namespace": {GroupRule{Group: "g", Role: "reader", Namespaces: []string{"dev"}}, "rolebindings", apierrors.NewForbidden(gr, "x", errors.New("no"))},
		"cluster role not found":   {GroupRule{Group: "g", Role: "reader"}, "clusterrolebindings", apierrors.NewNotFound(gr, "x")},
	} {
		b, cs, _ := withRules(t, c.rule)
		cs.PrependReactor("create", c.resource, func(k8stesting.Action) (bool, runtime.Object, error) { return true, nil, c.err })
		if _, err := b.TokenFor(context.Background(), ident("g")); !errors.Is(err, ErrGroupRoles) {
			t.Errorf("%s: %v", what, err)
		}
	}
}

func TestBindingsAreCreatedInAStableOrder(t *testing.T) {
	spaces := []string{"e", "a", "d", "b", "c"}
	b, cs, _ := withRules(t, GroupRule{Group: "g", Role: "viewer", Namespaces: spaces},
		GroupRule{Group: "g", Role: "reader", Namespaces: spaces}, GroupRule{Group: "g", Role: "reader"}, GroupRule{Group: "g", Role: "viewer"})
	if _, err := b.TokenFor(context.Background(), ident("g")); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, a := range cs.Actions() {
		if a.GetVerb() != "create" || !strings.HasSuffix(a.GetResource().Resource, "rolebindings") {
			continue
		}
		o := a.(k8stesting.CreateAction).GetObject().(metav1.Object)
		got = append(got, o.GetLabels()[LabelGroupRole]+"/"+o.GetNamespace())
	}
	want := "reader/ reader/a reader/b reader/c reader/d reader/e viewer/ viewer/a viewer/b viewer/c viewer/d viewer/e"
	if strings.Join(got, " ") != want {
		t.Errorf("order: %v", got)
	}
}
