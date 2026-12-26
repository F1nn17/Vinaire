package scaledown

import (
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
)

func sts(replicas *int32, start int32, when appsv1.PersistentVolumeClaimRetentionPolicyType, claims bool) *appsv1.StatefulSet {
	s := &appsv1.StatefulSet{}
	s.Spec.Replicas = replicas
	if start != 0 {
		s.Spec.Ordinals = &appsv1.StatefulSetOrdinals{Start: start}
	}
	if when != "" {
		s.Spec.PersistentVolumeClaimRetentionPolicy = &appsv1.StatefulSetPersistentVolumeClaimRetentionPolicy{WhenScaled: when}
	}
	if claims {
		s.Spec.VolumeClaimTemplates = []corev1.PersistentVolumeClaim{{}}
	}
	return s
}

func TestDeletesClaims(t *testing.T) {
	n := func(v int32) *int32 { return &v }
	del, keep := appsv1.DeletePersistentVolumeClaimRetentionPolicyType, appsv1.RetainPersistentVolumeClaimRetentionPolicyType
	for name, c := range map[string]struct {
		before, after *appsv1.StatefulSet
		want          bool
	}{
		"fewer":                      {sts(n(3), 0, del, true), sts(n(1), 0, del, true), true},
		"to none":                    {sts(n(3), 0, del, true), sts(n(0), 0, del, true), true},
		"the same change sets it":    {sts(n(3), 0, keep, true), sts(n(2), 0, del, true), true},
		"unset replicas is one":      {sts(n(3), 0, del, true), sts(nil, 0, del, true), true},
		"the start moves up":         {sts(n(2), 0, del, true), sts(n(2), 1, del, true), true},
		"more":                       {sts(n(1), 0, del, true), sts(n(3), 0, del, true), false},
		"no pods yet":                {sts(n(0), 0, del, true), sts(n(0), 1, del, true), false},
		"kept claims":                {sts(n(3), 0, del, true), sts(n(1), 0, keep, true), false},
		"the default policy":         {sts(n(3), 0, "", true), sts(n(1), 0, "", true), false},
		"no claim templates":         {sts(n(3), 0, del, false), sts(n(1), 0, del, false), false},
		"only the policy is changed": {sts(n(3), 0, keep, true), sts(n(3), 0, del, true), false},
	} {
		if _, got := DeletesClaims(c.before, c.after); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}

func TestDeletedWithClaims(t *testing.T) {
	zero := int32(0)
	s := &appsv1.StatefulSet{Spec: appsv1.StatefulSetSpec{Replicas: &zero, VolumeClaimTemplates: []corev1.PersistentVolumeClaim{{}},
		PersistentVolumeClaimRetentionPolicy: &appsv1.StatefulSetPersistentVolumeClaimRetentionPolicy{WhenDeleted: appsv1.DeletePersistentVolumeClaimRetentionPolicyType}}}
	if !DeletedWithClaims(s) {
		t.Error("a set with no pods still takes its claims with it")
	}
	s.Spec.PersistentVolumeClaimRetentionPolicy.WhenDeleted = appsv1.RetainPersistentVolumeClaimRetentionPolicyType
	if DeletedWithClaims(s) {
		t.Error("Retain keeps them")
	}
	s.Spec.PersistentVolumeClaimRetentionPolicy = nil
	if DeletedWithClaims(s) {
		t.Error("no policy keeps them")
	}
}
