package clusters

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

// Many people signing in at once must all get a session: another replica changing the Secret in between is retried
// well past a handful of times, and one replica's own logins never write at the same time.
func TestABurstOfSignInsIsNotRefused(t *testing.T) {
	cs := fake.NewSimpleClientset(&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: sessionsSecretName, Namespace: "x"}})
	var conflicts, inFlight, overlaps atomic.Int32
	cs.PrependReactor("get", "secrets", func(k8stesting.Action) (bool, runtime.Object, error) {
		if inFlight.Add(1) > 1 {
			overlaps.Add(1)
		}
		return false, nil, nil
	})
	cs.PrependReactor("patch", "secrets", func(k8stesting.Action) (bool, runtime.Object, error) {
		inFlight.Add(-1)
		if conflicts.Add(1) <= 12 { // another replica, twelve times in a row
			return true, nil, apierrors.NewConflict(schema.GroupResource{Resource: "secrets"}, sessionsSecretName, nil)
		}
		return false, nil, nil
	})
	b := NewSessionBackend(cs, "x")
	var wg sync.WaitGroup
	var failed atomic.Int32
	for i := range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			key := "s-" + string(rune('a'+i%26)) + string(rune('a'+i/26))
			if err := b.PutGuarded(context.Background(), key, func(map[string][]byte) ([]byte, error) { return []byte("v"), nil }); err != nil {
				failed.Add(1)
			}
		}()
	}
	wg.Wait()
	if failed.Load() != 0 || overlaps.Load() != 0 {
		t.Fatalf("%d of 50 sign-ins failed, %d writes overlapped", failed.Load(), overlaps.Load())
	}
}
