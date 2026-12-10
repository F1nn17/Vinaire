package clusters

import (
	"bytes"
	"context"
	"path/filepath"
	"sync"
	"testing"

	"k8s.io/client-go/kubernetes/fake"
)

// interleaved lets "another replica" finish its whole start between this replica's read (no key) and its create: the
// exact interleaving of two pods starting at once.
type interleaved struct {
	keyBackend
	other func()
	once  sync.Once
}

func (i *interleaved) create(ctx context.Context, raw []byte, wrapped, provider string) error {
	i.once.Do(i.other)
	return i.keyBackend.create(ctx, raw, wrapped, provider)
}

// Two replicas that start together must end up with ONE key. Before, the one that lost the race kept its own key in memory
// (and overwrote the Secret's), so it could not read the sessions the other sealed: random 401s on one replica.
func TestTwoReplicasStartingTogetherShareOneStoreKey(t *testing.T) {
	ctx := context.Background()
	s := &SecretStore{clientset: fake.NewSimpleClientset(), namespace: "vinaire"}
	kb := secretKeyBackend{s}

	var theirs []byte
	mine, err := resolveDataKey(ctx, &interleaved{keyBackend: kb, other: func() {
		var oerr error
		if theirs, oerr = resolveDataKey(ctx, kb, nil, false); oerr != nil {
			t.Error(oerr)
		}
	}}, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(theirs) != 32 || !bytes.Equal(mine, theirs) {
		t.Fatal("the replica that lost the race kept its own key instead of the stored one")
	}
	stored, _, _, _ := kb.read(ctx)
	if !bytes.Equal(stored, mine) {
		t.Fatal("the Secret does not hold the key both replicas use")
	}
}

func TestACreatedKeyIsNeverReplaced(t *testing.T) {
	ctx := context.Background()
	s := &SecretStore{clientset: fake.NewSimpleClientset(), namespace: "vinaire"}
	kb := secretKeyBackend{s}
	first, err := GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	if err := kb.create(ctx, first, "", ""); err != nil {
		t.Fatal(err)
	}
	second, _ := GenerateKey()
	if err := kb.create(ctx, second, "", ""); err != errKeyExists {
		t.Fatalf("a second create must report errKeyExists, got %v", err)
	}
	if stored, _, _, _ := kb.read(ctx); !bytes.Equal(stored, first) {
		t.Fatal("the stored key was replaced")
	}
}

func TestTheFileKeyIsNeverReplacedEither(t *testing.T) {
	ctx := context.Background()
	kb := fileKeyBackend{dir: filepath.Clean(t.TempDir())}
	first, _ := GenerateKey()
	if err := kb.create(ctx, first, "", ""); err != nil {
		t.Fatal(err)
	}
	second, _ := GenerateKey()
	if err := kb.create(ctx, second, "", ""); err != errKeyExists {
		t.Fatalf("got %v", err)
	}
	if stored, _, _, _ := kb.read(ctx); !bytes.Equal(stored, first) {
		t.Fatal("the stored key file was replaced")
	}
}
