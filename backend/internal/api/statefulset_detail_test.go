package api

import (
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
)

// The ring's confirmation says what happens to the volumes from this word: "kept" for a StatefulSet
// whose policy deletes its claims would let data go unannounced.
func TestScaleDownClaims(t *testing.T) {
	claims := []corev1.PersistentVolumeClaim{{}}
	policy := func(whenScaled, whenDeleted appsv1.PersistentVolumeClaimRetentionPolicyType) *appsv1.StatefulSetPersistentVolumeClaimRetentionPolicy {
		return &appsv1.StatefulSetPersistentVolumeClaimRetentionPolicy{WhenScaled: whenScaled, WhenDeleted: whenDeleted}
	}
	del, retain := appsv1.DeletePersistentVolumeClaimRetentionPolicyType, appsv1.RetainPersistentVolumeClaimRetentionPolicyType

	for name, c := range map[string]struct {
		spec appsv1.StatefulSetSpec
		want string
	}{
		"no claim templates": {appsv1.StatefulSetSpec{PersistentVolumeClaimRetentionPolicy: policy(del, del)}, "none"},
		"no policy":          {appsv1.StatefulSetSpec{VolumeClaimTemplates: claims}, "kept"},
		"deleted only with the object": {appsv1.StatefulSetSpec{VolumeClaimTemplates: claims,
			PersistentVolumeClaimRetentionPolicy: policy(retain, del)}, "kept"},
		"deleted when scaled": {appsv1.StatefulSetSpec{VolumeClaimTemplates: claims,
			PersistentVolumeClaimRetentionPolicy: policy(del, retain)}, "deleted"},
	} {
		if got := buildStatefulSetDetail(appsv1.StatefulSet{Spec: c.spec}, nil, nil).ScaleDownClaims; got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}
