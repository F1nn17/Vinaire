// Roadmap Phase 122: the restore rehearsal of docs/key-backup.md on a real cluster. The registry Secret is written,
// the Secret is saved out like `kubectl get secret -o yaml`, deleted, and restored into another namespace — with the
// key, the registry comes back; with another key, it is refused, never read as empty. Needs a cluster in the current
// kubeconfig; skipped without one.
//
//go:build integration

package integration

import (
	"context"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/f1nn17/vinaire/backend/internal/clusters"
)

func TestTheRegistrySecretSurvivesABackupAndARestoreIntoAnotherNamespace(t *testing.T) {
	cfg, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(clientcmd.NewDefaultClientConfigLoadingRules(), nil).ClientConfig()
	if err != nil {
		t.Skipf("no cluster: %v", err)
	}
	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	const src, dst = "vinaire-restore-src", "vinaire-restore-dst"
	for _, ns := range []string{src, dst} {
		_, err := cs.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}}, metav1.CreateOptions{})
		if err != nil {
			t.Fatal(err)
		}
		ns := ns
		t.Cleanup(func() { _ = cs.CoreV1().Namespaces().Delete(context.Background(), ns, metav1.DeleteOptions{}) })
	}

	key, err := clusters.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	store, err := clusters.NewSecretStoreFor(cs, src, key)
	if err != nil {
		t.Fatal(err)
	}
	want := []clusters.StoredCluster{{Name: "prod", Server: "https://10.0.0.1:6443", Token: "PROD-TOKEN-VALUE", CAData: "ca", Origin: clusters.OriginToken}}
	if err := store.Save(ctx, want); err != nil {
		t.Fatal(err)
	}

	// the backup: what `kubectl -n src get secret vinaire-clusters -o yaml` holds, minus the identity of the old object
	saved, err := cs.CoreV1().Secrets(src).Get(ctx, "vinaire-clusters", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := cs.CoreV1().Secrets(src).Delete(ctx, "vinaire-clusters", metav1.DeleteOptions{}); err != nil { // the loss
		t.Fatal(err)
	}
	restore := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: saved.Name, Namespace: dst}, Type: saved.Type, Data: saved.Data}
	if _, err := cs.CoreV1().Secrets(dst).Create(ctx, restore, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}

	// restored with its key: the registry is back
	again, err := clusters.NewSecretStoreFor(cs, dst, key)
	if err != nil {
		t.Fatal(err)
	}
	got, err := again.Load(ctx)
	if err != nil || len(got) != 1 || got[0].Token != "PROD-TOKEN-VALUE" {
		t.Fatalf("restored registry: %v %v", got, err)
	}

	// restored with another key: refused, not an empty registry the next save would overwrite
	other, _ := clusters.GenerateKey()
	wrong, err := clusters.NewSecretStoreFor(cs, dst, other)
	if err != nil {
		t.Fatal(err)
	}
	if list, err := wrong.Load(ctx); err == nil {
		t.Fatalf("the registry was read with the wrong key: %v", list)
	}
}
