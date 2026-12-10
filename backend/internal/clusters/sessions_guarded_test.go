package clusters

import (
	"context"
	"errors"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

// PutGuarded decides against the Secret as the write sees it: when the version-checked patch is refused because
// another replica wrote first, the decision is made again over the new content (VAI-03).
func TestPutGuardedDecidesAgainAfterAConflict(t *testing.T) {
	ctx := context.Background()
	cs := fake.NewSimpleClientset(&corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: sessionsSecretName, Namespace: "vinaire", ResourceVersion: "1"},
		Data:       map[string][]byte{"s-a": []byte("a")},
	})
	conflicts := 0
	cs.PrependReactor("patch", "secrets", func(k8stesting.Action) (bool, runtime.Object, error) {
		if conflicts == 0 {
			conflicts++
			// the other replica got in first
			// (through the tracker: the fake clientset holds its lock while a reactor runs)
			_ = cs.Tracker().Update(schema.GroupVersionResource{Version: "v1", Resource: "secrets"}, &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Name: sessionsSecretName, Namespace: "vinaire", ResourceVersion: "2"},
				Data:       map[string][]byte{"s-a": []byte("a"), "s-b": []byte("b")},
			}, "vinaire")
			return true, nil, apierrors.NewConflict(schema.GroupResource{Resource: "secrets"}, sessionsSecretName, errors.New("changed"))
		}
		return false, nil, nil
	})
	b := backend(cs)

	var seen []int
	err := b.PutGuarded(ctx, "s-c", func(cur map[string][]byte) ([]byte, error) {
		seen = append(seen, len(cur))
		if len(cur) >= 2 {
			return nil, errors.New("full")
		}
		return []byte("c"), nil
	})
	if err == nil || err.Error() != "full" {
		t.Fatalf("the second decision must see the other replica's session and refuse: %v (saw %v)", err, seen)
	}
	if len(seen) != 2 || seen[0] != 1 || seen[1] != 2 {
		t.Fatalf("build ran over %v, want [1 2]", seen)
	}
	sec, _ := cs.CoreV1().Secrets("vinaire").Get(ctx, sessionsSecretName, metav1.GetOptions{})
	if _, wrote := sec.Data["s-c"]; wrote {
		t.Fatal("a refused session was written")
	}
}

func TestPutGuardedCreatesTheSecretOnFirstUse(t *testing.T) {
	cs := fake.NewSimpleClientset()
	b := backend(cs)
	if err := b.PutGuarded(context.Background(), "s-x", func(cur map[string][]byte) ([]byte, error) {
		if len(cur) != 0 {
			t.Fatalf("unexpected content %v", cur)
		}
		return []byte("v"), nil
	}); err != nil {
		t.Fatal(err)
	}
	sec, err := cs.CoreV1().Secrets("vinaire").Get(context.Background(), sessionsSecretName, metav1.GetOptions{})
	if err != nil || string(sec.Data["s-x"]) != "v" {
		t.Fatalf("%v %v", sec, err)
	}
}
