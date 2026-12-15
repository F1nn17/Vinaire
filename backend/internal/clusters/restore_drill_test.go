package clusters

import (
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
	"testing"
)

// The restore drill of docs/key-backup.md (Roadmap Phase 121): what an operator can and cannot get back from a
// backup of Vinaire's data directory. The tests are the proof that the runbook's claims are true.

func copyDir(t *testing.T, from, to string) {
	t.Helper()
	entries, err := os.ReadDir(from)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		b, err := os.ReadFile(filepath.Join(from, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(to, e.Name()), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// A copy of the whole data directory (data file + key file) restores the registry on a new machine.
func TestRestoringTheWholeDataDirectoryBringsTheRegistryBack(t *testing.T) {
	ctx := context.Background()
	src, dst := t.TempDir(), t.TempDir()
	st, err := NewFileStore(src, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Save(ctx, sample()); err != nil {
		t.Fatal(err)
	}
	copyDir(t, src, dst) // the backup, restored elsewhere
	restored, err := NewFileStore(dst, "")
	if err != nil {
		t.Fatal(err)
	}
	got, err := restored.Load(ctx)
	if err != nil || len(got) != 1 || got[0].Name != "prod" || got[0].Token != "PROD-TOKEN-VALUE" {
		t.Fatalf("restored registry: %v %v", got, err)
	}
}

// The data file alone is useless without its key — and a store opened without it does not pretend: it fails
// rather than showing an empty registry that the next save would then overwrite.
func TestTheDataFileWithoutItsKeyIsNotReadableAndNeverReadsAsEmpty(t *testing.T) {
	ctx := context.Background()
	src, dst := t.TempDir(), t.TempDir()
	st, err := NewFileStore(src, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Save(ctx, sample()); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(src, fileStoreName))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dst, fileStoreName), b, 0o600); err != nil { // data restored, key lost
		t.Fatal(err)
	}
	lost, err := NewFileStore(dst, "")
	if err != nil {
		return // refusing to open at all is just as safe
	}
	if got, err := lost.Load(ctx); err == nil {
		t.Fatalf("the data was read without its key: %v", got)
	}
}

// The data file plus a key kept elsewhere (CLUSTER_STORE_KEY from a secrets manager) is enough.
func TestTheDataFileWithTheKeyFromTheEnvironmentRestoresTheRegistry(t *testing.T) {
	ctx := context.Background()
	key, err := GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	env := base64.StdEncoding.EncodeToString(key)
	src, dst := t.TempDir(), t.TempDir()
	st, err := NewFileStore(src, env)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Save(ctx, sample()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(src, "store.key")); err == nil {
		t.Fatal("a key file was written although the key came from the environment")
	}
	b, _ := os.ReadFile(filepath.Join(src, fileStoreName))
	if err := os.WriteFile(filepath.Join(dst, fileStoreName), b, 0o600); err != nil {
		t.Fatal(err)
	}
	restored, err := NewFileStore(dst, env)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := restored.Load(ctx); err != nil || len(got) != 1 || got[0].Token != "PROD-TOKEN-VALUE" {
		t.Fatalf("restored with the environment key: %v %v", got, err)
	}
}
