package oidcbroker

// Groups become rights (Roadmap Phase 127, owner's decision of 2026-12-16, which replaces the decision of 2026-10-24 that
// Vinaire never maps a provider's groups to roles).
//
// A ServiceAccount token carries no groups, so in the ServiceAccount mode a Keycloak group gives a person nothing by itself.
// An administrator can now say "this group gets this role" (GroupRule, saved sealed, edited under the right on auth.vinaire.io),
// and at every sign-in and every renewal the broker makes the person's RoleBindings match the groups the provider vouched for.
//
// What this must never do, and the tests hold it to:
//   - hand out anything but the chart's `reader` and `viewer` roles (AllowedRoles) — never cluster-admin, never a role of the
//     cluster's own; the cluster enforces the same from the other side: Vinaire's identity has `bind` on those two ClusterRoles
//     only (chart role `-group-roles`), so Kubernetes' escalation check refuses any other;
//   - touch a binding it did not make: only objects carrying our labels AND naming exactly this person's account are ever
//     changed or deleted;
//   - trust a group string: names are bounded, cleaned and only ever compared, never placed in a name, label or selector
//     (bindings are named from the person's identity digest and the role);
//   - change anything when the provider did not say what the groups are (a renewal without a fresh ID token).

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/f1nn17/vinaire/backend/internal/authn"
)

const (
	// LabelGroupRoleFor carries the identity digest of the person a binding was made for; LabelGroupRole the role.
	LabelGroupRoleFor = "vinaire.io/group-role-for"
	LabelGroupRole    = "vinaire.io/group-role"
	// AnnotationGroups lists the groups that earned the binding (for a person reading it in kubectl; never read back).
	AnnotationGroups = "vinaire.io/group-role-groups"

	MaxRules             = 100
	MaxNamespacesPerRule = 20
	MaxGroupLen          = 255
)

// AllowedRoles are the only roles a group may be given. Anything wider is a decision of its own.
var AllowedRoles = []string{"reader", "viewer"}

// GroupRule says: a person in Group gets Role, in the whole cluster (no Namespaces) or in each named namespace.
type GroupRule struct {
	Group      string   `json:"group"`
	Role       string   `json:"role"`
	Namespaces []string `json:"namespaces,omitempty"`
}

var nsRe = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)

// NormalizeGroup cleans a group name from a token: Keycloak's full path ("/team/admins") loses its leading slash. It returns
// false for a name that is empty, too long, not valid text or holds a control character.
func NormalizeGroup(s string) (string, bool) {
	s = strings.TrimPrefix(s, "/")
	if s == "" || len(s) > MaxGroupLen || !utf8.ValidString(s) {
		return "", false
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return "", false
		}
	}
	return s, true
}

// ValidateRules checks a whole rule list and returns the cleaned list (group names normalised, namespaces sorted and unique).
func ValidateRules(in []GroupRule) ([]GroupRule, error) {
	if len(in) > MaxRules {
		return nil, fmt.Errorf("at most %d rules", MaxRules)
	}
	out := make([]GroupRule, 0, len(in))
	seen := map[string]bool{}
	for i, r := range in {
		g, ok := NormalizeGroup(strings.TrimSpace(r.Group))
		if !ok {
			return nil, fmt.Errorf("rule %d: the group name is empty, too long (%d at most) or holds a control character", i+1, MaxGroupLen)
		}
		if !contains(AllowedRoles, r.Role) {
			return nil, fmt.Errorf("rule %d: the role must be one of %s", i+1, strings.Join(AllowedRoles, ", "))
		}
		if len(r.Namespaces) > MaxNamespacesPerRule {
			return nil, fmt.Errorf("rule %d: at most %d namespaces", i+1, MaxNamespacesPerRule)
		}
		ns := map[string]bool{}
		for _, n := range r.Namespaces {
			if !nsRe.MatchString(n) {
				return nil, fmt.Errorf("rule %d: %q is not a namespace name", i+1, n)
			}
			ns[n] = true
		}
		list := make([]string, 0, len(ns))
		for n := range ns {
			list = append(list, n)
		}
		sort.Strings(list)
		key := g + "\x00" + r.Role + "\x00" + strings.Join(list, ",")
		if seen[key] {
			return nil, fmt.Errorf("rule %d repeats an earlier one", i+1)
		}
		seen[key] = true
		out = append(out, GroupRule{Group: g, Role: r.Role, Namespaces: list})
	}
	return out, nil
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

type bindingKey struct{ role, namespace string } // namespace "" is cluster-wide

// bindingName is derived from the person's identity digest and the role only: nothing a provider sent reaches it.
func bindingName(identityLabel, role string) string {
	return "vinaire-gr-" + identityLabel[:20] + "-" + role
}

// desired is what the rules give a person in these groups.
func desired(rules []GroupRule, groups []string) (map[bindingKey][]string, error) {
	have := map[string]bool{}
	for _, g := range groups {
		if n, ok := NormalizeGroup(g); ok {
			have[n] = true
		}
	}
	out := map[bindingKey][]string{}
	for _, r := range rules {
		g, ok := NormalizeGroup(r.Group)
		if !ok || !contains(AllowedRoles, r.Role) {
			return nil, fmt.Errorf("a saved rule is not valid (group %q, role %q)", clip(r.Group, 40), clip(r.Role, 20))
		}
		if !have[g] {
			continue
		}
		if len(r.Namespaces) == 0 {
			out[bindingKey{r.Role, ""}] = append(out[bindingKey{r.Role, ""}], g)
			continue
		}
		for _, n := range r.Namespaces {
			if !nsRe.MatchString(n) {
				return nil, fmt.Errorf("a saved rule names an invalid namespace %q", clip(n, 40))
			}
			out[bindingKey{r.Role, n}] = append(out[bindingKey{r.Role, n}], g)
		}
	}
	return out, nil
}

// ErrGroupRoles wraps a failure to make the bindings match: the sign-in is refused (a person must not keep rights the
// groups no longer give, nor be let in with fewer than the rules say without anyone noticing).
var ErrGroupRoles = errors.New("couldn't apply the rights of the person's groups")

func (b *Broker) roleName(role string) string { return b.RolePrefix + "-" + role }

func (b *Broker) subject(account string) rbacv1.Subject {
	return rbacv1.Subject{Kind: "ServiceAccount", Name: account, Namespace: b.Namespace}
}

// owns says a binding is one this broker made for this person's account and still says what it should.
func (b *Broker) owns(labels map[string]string, role string, ref rbacv1.RoleRef, subs []rbacv1.Subject, account string) bool {
	return labels[LabelManagedBy] == "vinaire" && labels[LabelGroupRole] == role &&
		ref.APIGroup == rbacv1.GroupName && ref.Kind == "ClusterRole" && ref.Name == b.roleName(role) &&
		len(subs) == 1 && subs[0] == b.subject(account)
}

// applyGroupRoles makes the person's group-granted bindings match their groups. It does nothing when the feature is off
// (no rule source) or when the provider did not say what the groups are.
func (b *Broker) applyGroupRoles(ctx context.Context, account string, id authn.Identity) error {
	if b.GroupRules == nil || !id.GroupsKnown {
		return nil
	}
	if b.RolePrefix == "" {
		return fmt.Errorf("%w: no role prefix is configured", ErrGroupRoles)
	}
	rules, err := b.GroupRules(ctx)
	if err != nil {
		return fmt.Errorf("%w: the rules can't be read: %v", ErrGroupRoles, err)
	}
	want, err := desired(rules, id.Groups)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrGroupRoles, err)
	}
	label := IdentityLabel(id.Issuer, id.Subject)
	sel := LabelGroupRoleFor + "=" + label + "," + LabelManagedBy + "=vinaire"
	rbac := b.Clientset.RbacV1()

	crbs, err := rbac.ClusterRoleBindings().List(ctx, metav1.ListOptions{LabelSelector: sel})
	if err != nil {
		return fmt.Errorf("%w: list the cluster bindings: %v", ErrGroupRoles, err)
	}
	rbs, err := rbac.RoleBindings(metav1.NamespaceAll).List(ctx, metav1.ListOptions{LabelSelector: sel})
	if err != nil {
		return fmt.Errorf("%w: list the namespace bindings: %v", ErrGroupRoles, err)
	}

	kept := map[bindingKey]bool{}
	removed := 0
	for _, c := range crbs.Items {
		role := c.Labels[LabelGroupRole]
		k := bindingKey{role, ""}
		if _, ok := want[k]; ok && b.owns(c.Labels, role, c.RoleRef, c.Subjects, account) && c.Name == bindingName(label, role) {
			kept[k] = true
			continue
		}
		if err := rbac.ClusterRoleBindings().Delete(ctx, c.Name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("%w: remove %s: %v", ErrGroupRoles, c.Name, err)
		}
		removed++
	}
	for _, r := range rbs.Items {
		role := r.Labels[LabelGroupRole]
		k := bindingKey{role, r.Namespace}
		if _, ok := want[k]; ok && b.owns(r.Labels, role, r.RoleRef, r.Subjects, account) && r.Name == bindingName(label, role) {
			kept[k] = true
			continue
		}
		if err := rbac.RoleBindings(r.Namespace).Delete(ctx, r.Name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("%w: remove %s/%s: %v", ErrGroupRoles, r.Namespace, r.Name, err)
		}
		removed++
	}

	added, skipped := 0, 0
	keys := make([]bindingKey, 0, len(want))
	for k := range want {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].role != keys[j].role {
			return keys[i].role < keys[j].role
		}
		return keys[i].namespace < keys[j].namespace
	})
	for _, k := range keys {
		if kept[k] {
			continue
		}
		groups := want[k]
		sort.Strings(groups)
		meta := metav1.ObjectMeta{
			Name:        bindingName(label, k.role),
			Labels:      map[string]string{LabelManagedBy: "vinaire", LabelGroupRoleFor: label, LabelGroupRole: k.role},
			Annotations: map[string]string{AnnotationGroups: clip(strings.Join(groups, ", "), 500)},
		}
		ref := rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: b.roleName(k.role)}
		subs := []rbacv1.Subject{b.subject(account)}
		var cerr error
		if k.namespace == "" {
			_, cerr = rbac.ClusterRoleBindings().Create(ctx, &rbacv1.ClusterRoleBinding{ObjectMeta: meta, RoleRef: ref, Subjects: subs}, metav1.CreateOptions{})
		} else {
			meta.Namespace = k.namespace
			_, cerr = rbac.RoleBindings(k.namespace).Create(ctx, &rbacv1.RoleBinding{ObjectMeta: meta, RoleRef: ref, Subjects: subs}, metav1.CreateOptions{})
		}
		switch {
		case cerr == nil:
			added++
		case apierrors.IsAlreadyExists(cerr):
			// ours from a race (another replica signed the same person in): leave it, the next pass compares it
		case apierrors.IsNotFound(cerr) && k.namespace != "":
			skipped++ // the namespace doesn't exist (yet): the person simply doesn't get that part
		default:
			return fmt.Errorf("%w: create the %s binding: %v", ErrGroupRoles, k.role, cerr)
		}
	}
	if added+removed+skipped > 0 {
		b.audit("group-roles-applied", account, id.Username, map[string]any{
			"serviceAccount": b.Namespace + "/" + account, "subject": id.Subject, "added": added, "removed": removed, "skipped": skipped,
		})
	}
	return nil
}
