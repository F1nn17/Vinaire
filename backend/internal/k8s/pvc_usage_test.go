package k8s

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func claimPod(name string, phase corev1.PodPhase, mounts ...corev1.VolumeMount) corev1.Pod {
	return corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec: corev1.PodSpec{
			Volumes: []corev1.Volume{{Name: "data", VolumeSource: corev1.VolumeSource{
				PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "c"}}}},
			Containers: []corev1.Container{{Name: "app", VolumeMounts: mounts}},
		},
		Status: corev1.PodStatus{Phase: phase, ContainerStatuses: []corev1.ContainerStatus{
			{Name: "app", State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}}}},
	}
}

func TestFindClaimMount(t *testing.T) {
	whole := corev1.VolumeMount{Name: "data", MountPath: "/data"}
	sub := corev1.VolumeMount{Name: "data", MountPath: "/part", SubPath: "x"}

	m, ok := FindClaimMount([]corev1.Pod{claimPod("old", corev1.PodSucceeded, whole), claimPod("sub", corev1.PodRunning, sub), claimPod("web", corev1.PodRunning, whole)}, "c")
	if !ok || m.Pod != "web" || m.Path != "/data" || m.SubPathOnly {
		t.Fatalf("want the whole-volume mount of a running pod, got %+v %v", m, ok)
	}
	if m, ok = FindClaimMount([]corev1.Pod{claimPod("sub", corev1.PodRunning, sub)}, "c"); !ok || !m.SubPathOnly {
		t.Fatalf("a subPath mount is used when nothing better is there, got %+v %v", m, ok)
	}
	if _, ok = FindClaimMount([]corev1.Pod{claimPod("web", corev1.PodPending, whole)}, "c"); ok {
		t.Fatal("a pod that isn't running can't be measured from")
	}
	if _, ok = FindClaimMount([]corev1.Pod{claimPod("web", corev1.PodRunning, whole)}, "other"); ok {
		t.Fatal("another claim")
	}
}

func FuzzParseDU(f *testing.F) {
	f.Add("1024\t/data\n")
	f.Add("-5 /data")
	f.Add("99999999999999999999 /x")
	f.Add("du: not found")
	f.Fuzz(func(t *testing.T, out string) {
		if n, err := ParseDU(out); err == nil && (n < 0 || n%1024 != 0) {
			t.Fatalf("%q gave %d", out, n)
		}
	})
}

func TestParseDUAtTheEdgeOfInt64(t *testing.T) {
	if n, err := ParseDU("9007199254740991 /data"); err != nil || n != 9007199254740991*1024 {
		t.Fatalf("the largest size that fits: %d %v", n, err)
	}
	if n, err := ParseDU("9007199254740992 /data"); err == nil {
		t.Fatalf("one more would overflow, got %d", n)
	}
}
