// Package scaledown says when a change to a StatefulSet would delete volume claims (Roadmap Phase 172). Every
// server path that lowers, moves or removes a StatefulSet asks it before it writes; the UI asks the person.
package scaledown

import (
	appsv1 "k8s.io/api/apps/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// StatefulSet names one whose claims a change would delete and how many replicas it would be left with. Removed
// means the StatefulSet itself goes away, and Replicas is what it has now.
type StatefulSet struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Replicas  int32  `json:"replicas"`
	Removed   bool   `json:"removed,omitempty"`
}

// DeletedWithClaims says whether deleting the live StatefulSet deletes its volume claims too (whenDeleted: Delete).
// How many pods it has doesn't matter: the claims of a set scaled to zero go with it as well.
func DeletedWithClaims(live *appsv1.StatefulSet) bool {
	p := live.Spec.PersistentVolumeClaimRetentionPolicy
	return len(live.Spec.VolumeClaimTemplates) > 0 && p != nil && p.WhenDeleted == appsv1.DeletePersistentVolumeClaimRetentionPolicyType
}

// DeletesClaimsObjects is DeletesClaims for objects as the dynamic client returns them: the live one and what the
// server says it would store.
func DeletesClaimsObjects(live, dry map[string]any) (int32, bool, error) {
	var before, after appsv1.StatefulSet
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(live, &before); err != nil {
		return 0, false, err
	}
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(dry, &after); err != nil {
		return 0, false, err
	}
	n, deletes := DeletesClaims(&before, &after)
	return n, deletes, nil
}

// ordinals is the range of pod ordinals a spec asks for: [start, start+n). Unset replicas means 1.
func ordinals(s *appsv1.StatefulSet) (start, n int32) {
	n = 1
	if s.Spec.Replicas != nil {
		n = *s.Spec.Replicas
	}
	if s.Spec.Ordinals != nil {
		start = s.Spec.Ordinals.Start
	}
	return start, n
}

// Count is the number of replicas s asks for.
func Count(s *appsv1.StatefulSet) int32 {
	_, n := ordinals(s)
	return n
}

// DeletesClaims says whether turning before into after removes pods whose volume claims are then deleted, and how many
// replicas remain. after is the object as it would be stored: the policy that counts is the one in effect once
// applied, so a change that switches whenScaled to Delete while it removes pods counts. A pod is removed by fewer
// replicas, or by moving spec.ordinals.start.
func DeletesClaims(before, after *appsv1.StatefulSet) (int32, bool) {
	p := after.Spec.PersistentVolumeClaimRetentionPolicy
	if len(after.Spec.VolumeClaimTemplates) == 0 || p == nil || p.WhenScaled != appsv1.DeletePersistentVolumeClaimRetentionPolicyType {
		return 0, false
	}
	s0, n0 := ordinals(before)
	s1, n1 := ordinals(after)
	removed := n0 > 0 && (s1 > s0 || int64(s1)+int64(n1) < int64(s0)+int64(n0))
	return n1, removed
}
