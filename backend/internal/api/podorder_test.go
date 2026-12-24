package api

import (
	"cmp"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// byStorageKey must order exactly as the keys "namespace/name" do, also where one namespace starts with another:
// "-" sorts before "/", digits and letters after it.
func TestByStorageKeyOrdersAsTheKeys(t *testing.T) {
	names := []string{"a", "a-b", "a1", "ab", "b", "kube", "kube-system"}
	var pods []*corev1.Pod
	for _, ns := range names {
		for _, n := range []string{"x", "y-1"} {
			pods = append(pods, &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: n}})
		}
	}
	for _, a := range pods {
		for _, b := range pods {
			want := cmp.Compare(a.Namespace+"/"+a.Name, b.Namespace+"/"+b.Name)
			if got := byStorageKey(a, b); cmp.Compare(got, 0) != want {
				t.Errorf("%s/%s against %s/%s: %d, want %d", a.Namespace, a.Name, b.Namespace, b.Name, got, want)
			}
		}
	}
}
