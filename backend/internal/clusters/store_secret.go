package clusters

// The registry and documents in a Secret, when Vinaire runs in a cluster.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/f1nn17/vinaire/backend/internal/kubeclient"
)

// SecretStore persists as a Secret in this backend's own namespace, written
// with the backend's own in-cluster identity — never the logged-in caller's
// token, since this is Vinaire managing its own configuration, not browsing a
// target cluster's resources.
type SecretStore struct {
	clientset kubernetes.Interface
	namespace string
	cipher    *Cipher
	// mu serialises this process's read-modify-writes of the Secret; the resourceVersion check in updateKey
	// does the same between processes (replicas).
	mu sync.Mutex
}

// NewSecretStore builds a SecretStore from the pod's own in-cluster identity.
// The encryption key comes from envKey (CLUSTER_STORE_KEY) if set, otherwise
// from — and on first run generated into — the Secret vinaire-clusters-key.
// If neither works (typically an older install whose Role predates that
// Secret) the store still works but writes unencrypted, as Phase 24 did, and
// says so loudly; Encrypted() lets the UI warn too.
func NewSecretStore(ctx context.Context, envKey string, previous ...string) (*SecretStore, bool) {
	s, ok, _ := NewSecretStoreOpts(ctx, StoreOptions{EnvKey: envKey, Previous: previous})
	return s, ok
}

// NewSecretStoreOpts is NewSecretStore with a key provider (Roadmap Phase 49). With a
// provider, failing to obtain the key is an error — the store never silently falls back
// to storing clusters unencrypted.
func NewSecretStoreOpts(ctx context.Context, opts StoreOptions) (*SecretStore, bool, error) {
	restConfig, err := rest.InClusterConfig()
	if err != nil {
		return nil, false, nil
	}
	namespaceBytes, err := os.ReadFile(serviceAccountNamespaceFile)
	if err != nil {
		return nil, false, nil
	}
	// Vinaire's own writes (the registry, the shared sessions) go through this client: with client-go's 5 requests a
	// second, 200 people signing in together mostly ran out of time (Roadmap Phase 140).
	kubeclient.Apply(restConfig)
	clientset, err := kubernetes.NewForConfig(restConfig)
	if err != nil {
		return nil, false, nil
	}
	s := &SecretStore{clientset: clientset, namespace: strings.TrimSpace(string(namespaceBytes))}

	key, err := s.resolveKey(ctx, opts)
	if err != nil {
		if opts.Provider != nil || errors.Is(err, ErrKeyUnavailable) {
			return nil, true, fmt.Errorf("cluster store: %w", err)
		}
		slog.Warn("cluster store: no encryption key available — added clusters will be stored UNENCRYPTED. Set CLUSTER_STORE_KEY, or let Vinaire manage the Secret "+storeKeySecretName+" (grant it get/create in the cluster-manager Role)", "error", err)
		return s, true, nil
	}
	prev, perr := ParseKeys(strings.Join(opts.Previous, ","))
	if perr != nil {
		slog.Warn("cluster store: CLUSTER_STORE_KEY_PREVIOUS is invalid — ignoring it", "error", perr)
		prev = nil
	}
	if s.cipher, err = NewCipher(key, prev...); err != nil {
		if opts.Provider != nil {
			return nil, true, fmt.Errorf("cluster store: invalid encryption key: %w", err)
		}
		slog.Warn("cluster store: invalid encryption key — storing unencrypted", "error", err)
	}
	return s, true, nil
}

// NewSecretStoreFor is a SecretStore over a given client and namespace with a given key (nil: unencrypted). It
// exists for tests and tools that run outside a pod (the restore rehearsal against a real cluster); the server
// uses NewSecretStoreOpts, which takes its identity and namespace from the pod it runs in.
func NewSecretStoreFor(clientset kubernetes.Interface, namespace string, key []byte) (*SecretStore, error) {
	s := &SecretStore{clientset: clientset, namespace: namespace}
	if key != nil {
		c, err := NewCipher(key)
		if err != nil {
			return nil, err
		}
		s.cipher = c
	}
	return s, nil
}

// resolveKey: CLUSTER_STORE_KEY if set (simple mode; not together with a provider), else
// the key kept in the Secret vinaire-clusters-key — raw, or wrapped by the provider.
func (s *SecretStore) resolveKey(ctx context.Context, opts StoreOptions) ([]byte, error) {
	if opts.EnvKey != "" {
		if opts.Provider != nil {
			return nil, errors.New("CLUSTER_STORE_KEY and KEY_PROVIDER are both set — use one: the key from the environment, or a key provider")
		}
		return ParseKey(opts.EnvKey)
	}
	return resolveDataKey(ctx, secretKeyBackend{s}, opts.Provider, opts.Rewrap)
}

// Clientset and Namespace expose the pod's own in-cluster identity and namespace, for
// the few things that belong to Vinaire itself (the leader-election Lease).
func (s *SecretStore) Clientset() kubernetes.Interface { return s.clientset }

func (s *SecretStore) Namespace() string { return s.namespace }

func (s *SecretStore) Kind() string { return "secret" }

func (s *SecretStore) Encrypted() bool { return s.cipher != nil }

// Load reads every persisted cluster. A missing Secret (nothing added yet)
// returns an empty, non-nil slice — not an error.
func (s *SecretStore) Load(ctx context.Context) ([]StoredCluster, error) {
	secret, err := s.clientset.CoreV1().Secrets(s.namespace).Get(ctx, clustersSecretName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return []StoredCluster{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get %s secret: %w", clustersSecretName, err)
	}
	list, reseal, err := unmarshalList(s.cipher, secret.Data[clustersSecretKey])
	if err == nil && reseal && s.cipher != nil && len(list) > 0 {
		// A key rotation (or a registry written before encryption existed):
		// re-seal with the current key now rather than at some later write.
		if serr := s.Save(ctx, list); serr != nil {
			slog.Warn("cluster store: couldn't re-encrypt the registry with the current key", "error", serr)
		} else {
			slog.Info("cluster store: re-encrypted the registry with the current key")
		}
	}
	return list, err
}

func (s *SecretStore) Save(ctx context.Context, list []StoredCluster) error {
	data, err := marshalList(s.cipher, list)
	if err != nil {
		return err
	}
	return s.putKey(ctx, clustersSecretKey, data)
}

// putKey writes one key of the registry Secret, leaving the others (the
// registry list and every document live side by side in it) untouched.
func (s *SecretStore) putKey(ctx context.Context, key string, data []byte) error {
	return s.updateKey(ctx, key, func([]byte) ([]byte, bool, error) { return data, true, nil })
}

// updateAttempts bounds the retries of a read-modify-write that keeps losing to another writer.
const updateAttempts = 8

// updateKey is the one read-modify-write of a key of the registry Secret (Roadmap Phase 116): it reads the
// Secret, hands the key's current bytes to fn, and writes the result back under the resourceVersion it read —
// a Conflict (another replica wrote in between) re-reads and calls fn again with the fresh data, so two
// writers never lose each other's change. fn returns the new bytes and whether to write at all.
func (s *SecretStore) updateKey(ctx context.Context, key string, fn func(old []byte) (data []byte, write bool, err error)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	secrets := s.clientset.CoreV1().Secrets(s.namespace)
	for attempt := 0; attempt < updateAttempts; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Duration(attempt) * 15 * time.Millisecond):
			}
		}
		secret, err := secrets.Get(ctx, clustersSecretName, metav1.GetOptions{})
		missing := apierrors.IsNotFound(err)
		if err != nil && !missing {
			return fmt.Errorf("get %s secret: %w", clustersSecretName, err)
		}
		var old []byte
		if !missing {
			old = secret.Data[key]
		}
		data, write, ferr := fn(old)
		if ferr != nil {
			return ferr
		}
		if !write {
			return nil
		}
		if missing {
			_, err = secrets.Create(ctx, &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Name: clustersSecretName, Namespace: s.namespace},
				Data:       map[string][]byte{key: data},
			}, metav1.CreateOptions{})
			if apierrors.IsAlreadyExists(err) {
				continue // someone created it between our Get and Create
			}
		} else {
			if secret.Data == nil {
				secret.Data = map[string][]byte{}
			}
			secret.Data[key] = data
			_, err = secrets.Update(ctx, secret, metav1.UpdateOptions{})
			if apierrors.IsConflict(err) {
				continue
			}
		}
		if err != nil {
			return fmt.Errorf("save %s secret: %w", clustersSecretName, err)
		}
		return nil
	}
	return fmt.Errorf("save %s secret: too many concurrent updates", clustersSecretName)
}

// UpdateList is the atomic form of Load + modify + Save: fn gets the list as it is now and returns the list to
// keep; a concurrent writer makes it run again on fresh data.
func (s *SecretStore) UpdateList(ctx context.Context, fn func([]StoredCluster) ([]StoredCluster, error)) error {
	return s.updateKey(ctx, clustersSecretKey, func(old []byte) ([]byte, bool, error) {
		list, _, err := unmarshalList(s.cipher, old)
		if err != nil {
			return nil, false, err
		}
		next, err := fn(list)
		if err != nil {
			return nil, false, err
		}
		data, err := marshalList(s.cipher, next)
		return data, err == nil, err
	})
}

// UpdateDoc is the same for a named document: fn gets its plaintext (nil if absent) and returns the new
// plaintext, and whether anything should be written.
func (s *SecretStore) UpdateDoc(ctx context.Context, name string, fn func(plain []byte) ([]byte, bool, error)) error {
	return s.updateKey(ctx, "doc-"+name, func(old []byte) ([]byte, bool, error) {
		plain, _, err := openDoc(s.cipher, old, "doc-"+name)
		if err != nil {
			return nil, false, err
		}
		next, write, err := fn(plain)
		if err != nil || !write {
			return nil, false, err
		}
		if s.cipher != nil {
			next = s.cipher.SealFor(next, "doc-"+name)
		}
		return next, true, nil
	})
}

// LoadDoc / SaveDoc: documents are stored under "doc-<name>" in the same Secret.
func (s *SecretStore) LoadDoc(ctx context.Context, name string) ([]byte, error) {
	secret, err := s.clientset.CoreV1().Secrets(s.namespace).Get(ctx, clustersSecretName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get %s secret: %w", clustersSecretName, err)
	}
	plain, reseal, err := openDoc(s.cipher, secret.Data["doc-"+name], "doc-"+name)
	if err == nil && reseal && s.cipher != nil && len(plain) > 0 {
		if serr := s.SaveDoc(ctx, name, plain); serr != nil {
			slog.Warn("cluster store: couldn't re-encrypt a document with the current key", "document", name, "error", serr)
		}
	}
	return plain, err
}

func (s *SecretStore) SaveDoc(ctx context.Context, name string, plain []byte) error {
	data := plain
	if s.cipher != nil {
		data = s.cipher.SealFor(plain, "doc-"+name)
	}
	return s.putKey(ctx, "doc-"+name, data)
}

// SessionSealer returns the cipher that seals shared sessions kept outside the store (a Redis, Roadmap Phase 125), and
// false when there is no key: a session holds a Kubernetes token and is never written unsealed.
func (s *SecretStore) SessionSealer() (*Cipher, bool) { return s.cipher, s.cipher != nil }
