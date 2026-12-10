package clusters

import (
	"context"
	"fmt"
	"sync"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

// Roadmap Phase 116: the registry is changed by one version-checked read-modify-write, so two adds or removes
// never lose each other.

func names(list []StoredCluster) map[string]bool {
	out := map[string]bool{}
	for _, c := range list {
		out[c.Name] = true
	}
	return out
}

func TestConcurrentRegistryAddsAreAllKept(t *testing.T) {
	ctx := context.Background()
	st := &SecretStore{clientset: fake.NewSimpleClientset(), namespace: "vinaire"}
	const n = 12
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			name := fmt.Sprintf("c%d", i)
			err := UpdateRegistry(ctx, st, func(list []StoredCluster) ([]StoredCluster, error) {
				return append(append([]StoredCluster(nil), list...), StoredCluster{Name: name, Server: "https://x"}), nil
			})
			if err != nil {
				t.Error(err)
			}
		}(i)
	}
	wg.Wait()
	got, err := st.Load(ctx)
	if err != nil || len(got) != n {
		t.Fatalf("%d clusters kept of %d: %v %v", len(got), n, names(got), err)
	}
}

// a write by another replica lands between our read and our write: the update is refused (Conflict) and
// recomputed from the fresh data, so both changes are present
func TestARegistryWriteThatLosesTheRaceIsRecomputedNotLost(t *testing.T) {
	ctx := context.Background()
	cs := fake.NewSimpleClientset()
	st := &SecretStore{clientset: cs, namespace: "vinaire"}
	if err := st.Save(ctx, []StoredCluster{{Name: "first", Server: "https://1"}}); err != nil {
		t.Fatal(err)
	}
	gvr := schema.GroupVersionResource{Version: "v1", Resource: "secrets"}
	injected := false
	cs.PrependReactor("update", "secrets", func(k8stesting.Action) (bool, runtime.Object, error) {
		if injected {
			return false, nil, nil
		}
		injected = true
		obj, err := cs.Tracker().Get(gvr, "vinaire", clustersSecretName)
		if err != nil {
			t.Fatal(err)
		}
		sec := obj.(*corev1.Secret).DeepCopy()
		other, _ := marshalList(nil, []StoredCluster{{Name: "first", Server: "https://1"}, {Name: "by-the-other-replica", Server: "https://2"}})
		sec.Data[clustersSecretKey] = other
		if err := cs.Tracker().Update(gvr, sec, "vinaire"); err != nil {
			t.Fatal(err)
		}
		return true, nil, apierrors.NewConflict(schema.GroupResource{Resource: "secrets"}, clustersSecretName, fmt.Errorf("the object has been modified"))
	})

	calls := 0
	err := UpdateRegistry(ctx, st, func(list []StoredCluster) ([]StoredCluster, error) {
		calls++
		return append(append([]StoredCluster(nil), list...), StoredCluster{Name: "mine", Server: "https://3"}), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	got, _ := st.Load(ctx)
	have := names(got)
	if !have["first"] || !have["by-the-other-replica"] || !have["mine"] || len(got) != 3 {
		t.Fatalf("a change was lost: %v", have)
	}
	if calls != 2 {
		t.Errorf("the change was computed %d times, want a recompute on fresh data", calls)
	}
}

func TestADocumentUpdateKeepsTheOtherKeysAndSeesTheFreshValue(t *testing.T) {
	ctx := context.Background()
	st := &SecretStore{clientset: fake.NewSimpleClientset(), namespace: "vinaire"}
	if err := st.Save(ctx, []StoredCluster{{Name: "c"}}); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveDoc(ctx, "d", []byte("one")); err != nil {
		t.Fatal(err)
	}
	if err := UpdateDocument(ctx, st, "d", func(p []byte) ([]byte, bool, error) { return append(p, "+two"...), true, nil }); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.LoadDoc(ctx, "d"); string(got) != "one+two" {
		t.Errorf("doc = %q", got)
	}
	if l, _ := st.Load(ctx); len(l) != 1 {
		t.Errorf("the registry was disturbed: %v", l)
	}
	// nothing to change: nothing written
	if err := UpdateDocument(ctx, st, "d", func([]byte) ([]byte, bool, error) { return nil, false, nil }); err != nil {
		t.Fatal(err)
	}
}

func TestTheFileStoreSerialisesUpdates(t *testing.T) {
	ctx := context.Background()
	fs, err := NewFileStore(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_ = UpdateRegistry(ctx, fs, func(l []StoredCluster) ([]StoredCluster, error) {
				return append(append([]StoredCluster(nil), l...), StoredCluster{Name: fmt.Sprintf("c%d", i)}), nil
			})
		}(i)
	}
	wg.Wait()
	if got, _ := fs.Load(ctx); len(got) != 8 {
		t.Fatalf("kept %d of 8", len(got))
	}
}
