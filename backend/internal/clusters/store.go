package clusters

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	metricsclientset "k8s.io/metrics/pkg/client/clientset/versioned"
	gatewayclientset "sigs.k8s.io/gateway-api/pkg/client/clientset/versioned"

	"github.com/f1nn17/vinaire/backend/internal/kubeclient"
)

// serviceAccountNamespaceFile is where every pod's own namespace is
// automatically mounted — the standard way to learn "what namespace am I
// running in" from inside a pod, without a POD_NAMESPACE env var.
const serviceAccountNamespaceFile = "/var/run/secrets/kubernetes.io/serviceaccount/namespace"

// clustersSecretName holds every dynamically-added cluster's connection
// details (cluster management via the web UI) — deliberately a Secret of
// its own, separate from anything else this app reads. Access to it is
// scoped by a dedicated, narrow Role bound only in this app's own
// namespace (see AGENTS.md's core rule) — never the broad, cluster-wide
// read-only ClusterRole every *browsed* cluster's resources go through.
const (
	clustersSecretName = "vinaire-clusters"
	clustersSecretKey  = "clusters.json"
	storeKeySecretName = "vinaire-clusters-key"
	storeKeySecretKey  = "key"
	// Roadmap Phase 49: with a key provider the Secret holds the data key only wrapped
	storeKeyWrappedKey  = "wrapped"
	storeKeyProviderKey = "provider"
	fileStoreName       = "clusters.enc"
	fileStoreKeyName    = "store.key"
)

// Origin records how a cluster was added.
const (
	OriginToken      = "token"      // Phase 24: server + bearer token
	OriginKubeconfig = "kubeconfig" // pasted/uploaded kubeconfig
	OriginDiscovered = "discovered" // found on this machine
	OriginSSHImport  = "ssh-import" // kubeconfig read off a server over SSH
	OriginSSHCreate  = "ssh-create" // cluster Vinaire installed over SSH
)

// StoredCluster is one dynamically-added cluster's connection details, as
// persisted (encrypted) by a Store. Phase 24 clusters carry Server/Token/CAData;
// Phase 34 clusters carry Kubeconfig — a single-context, fully inline
// kubeconfig (no file references, no exec plugins) — which also supports the
// client-certificate credentials k3s uses.
type StoredCluster struct {
	Name   string `json:"name"`
	Server string `json:"server"`
	Token  string `json:"token,omitempty"`
	CAData string `json:"caData,omitempty"`

	Kubeconfig string `json:"kubeconfig,omitempty"`
	Type       string `json:"type,omitempty"`
	Origin     string `json:"origin,omitempty"`
	// SSHHostKey is the SSH host key fingerprint the user confirmed when the
	// cluster was added over SSH, kept so the trust decision is on record.
	SSHHostKey string `json:"sshHostKey,omitempty"`
}

// Store persists the dynamically-added clusters. Callers load, modify in
// memory, then save the whole list back — there are only ever a handful, so
// this beats a per-cluster scheme with partial-update races.
type Store interface {
	Load(ctx context.Context) ([]StoredCluster, error)
	Save(ctx context.Context, list []StoredCluster) error
	// Kind says where the data lives ("secret" or "file"); Encrypted whether
	// it is sealed at rest (false only for an in-cluster install that hasn't
	// been granted access to the key Secret — see NewSecretStore).
	Kind() string
	Encrypted() bool
}

// DocStore keeps named, sealed documents next to the cluster registry (Roadmap
// Phase 29's GitOps configuration, which holds git and ServiceAccount tokens).
// Both stores implement it; the document is sealed with the same key as the
// registry. Encrypted() on the Store says whether that is really so — a caller
// that stores credentials must refuse to when it is not.
type DocStore interface {
	Store
	// LoadDoc returns the plaintext of the named document, or nil if it doesn't
	// exist yet.
	LoadDoc(ctx context.Context, name string) ([]byte, error)
	SaveDoc(ctx context.Context, name string, plain []byte) error
}

// registryName binds the sealed list of clusters to its role (enc:v2 AAD), so a sealed document of the
// store cannot be copied into the registry's place.
const registryName = "clusters"

func marshalList(c *Cipher, list []StoredCluster) ([]byte, error) {
	data, err := json.Marshal(list)
	if err != nil {
		return nil, fmt.Errorf("marshal clusters: %w", err)
	}
	if c != nil {
		data = c.SealFor(data, registryName)
	}
	return data, nil
}

// unmarshalList decodes the stored registry. reseal says it should be written
// back: it was sealed with a previous key (a key rotation), or not sealed at all.
func unmarshalList(c *Cipher, data []byte) (stored []StoredCluster, reseal bool, err error) {
	stored = []StoredCluster{}
	if len(data) == 0 {
		return stored, false, nil
	}
	if IsSealed(data) && c == nil {
		return nil, false, errors.New("the stored clusters are encrypted but no key is available")
	}
	if c != nil {
		if data, reseal, err = c.OpenReportFor(data, registryName); err != nil {
			return nil, false, err
		}
	}
	if err := json.Unmarshal(data, &stored); err != nil {
		return nil, false, fmt.Errorf("parse stored clusters: %w", err)
	}
	return stored, reseal, nil
}

// --- Secret store (running in-cluster) ---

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
func (s *SecretStore) Namespace() string               { return s.namespace }

func (s *SecretStore) Kind() string    { return "secret" }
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

// RegistryUpdater is a Store that can change the list atomically (both of ours can).
type RegistryUpdater interface {
	UpdateList(ctx context.Context, fn func([]StoredCluster) ([]StoredCluster, error)) error
}

// DocUpdater is a DocStore that can change a document atomically.
type DocUpdater interface {
	UpdateDoc(ctx context.Context, name string, fn func(plain []byte) ([]byte, bool, error)) error
}

// UpdateRegistry changes the registry without losing a concurrent change: fn receives the list as it is stored
// right now and returns the list to keep. A store without UpdateList falls back to Load + Save (a caller that
// has other replicas must use one that has it).
func UpdateRegistry(ctx context.Context, st Store, fn func([]StoredCluster) ([]StoredCluster, error)) error {
	if u, ok := st.(RegistryUpdater); ok {
		return u.UpdateList(ctx, fn)
	}
	list, err := st.Load(ctx)
	if err != nil {
		return err
	}
	next, err := fn(list)
	if err != nil {
		return err
	}
	return st.Save(ctx, next)
}

// UpdateDocument is UpdateRegistry for a named document.
func UpdateDocument(ctx context.Context, st DocStore, name string, fn func(plain []byte) ([]byte, bool, error)) error {
	if u, ok := st.(DocUpdater); ok {
		return u.UpdateDoc(ctx, name, fn)
	}
	plain, err := st.LoadDoc(ctx, name)
	if err != nil {
		return err
	}
	next, write, err := fn(plain)
	if err != nil || !write {
		return err
	}
	return st.SaveDoc(ctx, name, next)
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

// openDoc unseals a stored document (nil in, nil out); reseal as for unmarshalList.
func openDoc(c *Cipher, data []byte, bound string) (plain []byte, reseal bool, err error) {
	if len(data) == 0 {
		return nil, false, nil
	}
	if IsSealed(data) {
		if c == nil {
			return nil, false, errors.New("the stored document is encrypted but no key is available")
		}
		return c.OpenReportFor(data, bound)
	}
	return data, true, nil
}

// --- File store (running outside a cluster, e.g. a home server) ---

// FileStore persists to <dir>/clusters.enc (mode 0600, directory 0700),
// sealed with a key from envKey (CLUSTER_STORE_KEY) or, absent that, a
// randomly generated <dir>/store.key (0600) — comparable to an SSH private key
// sitting in ~/.ssh.
type FileStore struct {
	dir    string
	cipher *Cipher
	mu     sync.Mutex // UpdateList / UpdateDoc: one process, so one lock is the whole of "atomic"
}

// NewFileStore opens (creating if needed) the data directory.
func NewFileStore(dir, envKey string, previous ...string) (*FileStore, error) {
	return NewFileStoreOpts(context.Background(), dir, StoreOptions{EnvKey: envKey, Previous: previous})
}

// NewFileStoreOpts is NewFileStore with a key provider (Roadmap Phase 49): the key file
// then holds only the wrapped key.
func NewFileStoreOpts(ctx context.Context, dir string, opts StoreOptions) (*FileStore, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create data directory: %w", err)
	}
	var key []byte
	var err error
	switch {
	case opts.EnvKey != "" && opts.Provider != nil:
		return nil, errors.New("CLUSTER_STORE_KEY and KEY_PROVIDER are both set — use one: the key from the environment, or a key provider")
	case opts.EnvKey != "":
		key, err = ParseKey(opts.EnvKey)
	default:
		key, err = resolveDataKey(ctx, fileKeyBackend{dir}, opts.Provider, opts.Rewrap)
	}
	if err != nil {
		return nil, err
	}
	prev, err := ParseKeys(strings.Join(opts.Previous, ","))
	if err != nil {
		return nil, err
	}
	c, err := NewCipher(key, prev...)
	if err != nil {
		return nil, err
	}
	return &FileStore{dir: dir, cipher: c}, nil
}

func (f *FileStore) Kind() string    { return "file" }
func (f *FileStore) Encrypted() bool { return true }

func (f *FileStore) Load(ctx context.Context) ([]StoredCluster, error) {
	data, err := os.ReadFile(filepath.Join(f.dir, fileStoreName))
	if errors.Is(err, os.ErrNotExist) {
		return []StoredCluster{}, nil
	}
	if err != nil {
		return nil, err
	}
	list, reseal, err := unmarshalList(f.cipher, data)
	if err == nil && reseal && len(list) > 0 {
		if serr := f.Save(ctx, list); serr != nil {
			slog.Warn("cluster store: couldn't re-encrypt the registry with the current key", "error", serr)
		} else {
			slog.Info("cluster store: re-encrypted the registry with the current key")
		}
	}
	return list, err
}

// UpdateList: see SecretStore.UpdateList. A file belongs to one process, so a mutex is enough.
func (f *FileStore) UpdateList(ctx context.Context, fn func([]StoredCluster) ([]StoredCluster, error)) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	list, err := f.Load(ctx)
	if err != nil {
		return err
	}
	next, err := fn(list)
	if err != nil {
		return err
	}
	return f.Save(ctx, next)
}

// UpdateDoc: see SecretStore.UpdateDoc.
func (f *FileStore) UpdateDoc(ctx context.Context, name string, fn func(plain []byte) ([]byte, bool, error)) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	plain, err := f.LoadDoc(ctx, name)
	if err != nil {
		return err
	}
	next, write, err := fn(plain)
	if err != nil || !write {
		return err
	}
	return f.SaveDoc(ctx, name, next)
}

// Save writes atomically (temp file + rename) so a crash never leaves a
// half-written registry.
func (f *FileStore) Save(_ context.Context, list []StoredCluster) error {
	data, err := marshalList(f.cipher, list)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(f.dir, fileStoreName+".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil && !errors.Is(err, os.ErrPermission) {
		// Windows has no POSIX modes; ignore there, enforce everywhere else.
		slog.Debug("cluster store: chmod not supported", "error", err)
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(f.dir, fileStoreName))
}

// EntryFromStored builds a live Entry from persisted details: a stored
// kubeconfig (Phase 34) or a {server, token, caData} triple (Phase 24). An
// empty CAData on the latter is verified against the system roots; it skips
// verification only when the operator set CLUSTER_ALLOW_INSECURE_TLS=true.
func EntryFromStored(sc StoredCluster) (*Entry, error) {
	var restConfig *rest.Config
	if sc.Kubeconfig != "" {
		var err error
		if restConfig, err = RESTConfigFromKubeconfig([]byte(sc.Kubeconfig)); err != nil {
			return nil, fmt.Errorf("stored kubeconfig for %s: %w", sc.Name, err)
		}
	} else {
		restConfig = &rest.Config{Host: sc.Server, BearerToken: sc.Token}
		guardDial(restConfig)
		if sc.CAData != "" {
			restConfig.TLSClientConfig = rest.TLSClientConfig{CAData: []byte(sc.CAData)}
		} else if InsecureTLSAllowed() {
			// the operator's explicit, documented opt-out (CLUSTER_ALLOW_INSECURE_TLS=true): no CA means no verification
			slog.Warn("cluster has no CA certificate and CLUSTER_ALLOW_INSECURE_TLS is set: its TLS certificate is NOT verified", "cluster", sc.Name)
			restConfig.TLSClientConfig = rest.TLSClientConfig{Insecure: true}
		}
		// otherwise an empty CAData verifies the server against the system roots: a cluster with a self-signed
		// certificate must be added with its CA, and a connection that can't be verified fails visibly
	}
	entry, err := newEntry(sc.Name, restConfig, sc.Type, true)
	if err != nil {
		return nil, err
	}
	entry.Fingerprint = StoredFingerprint(sc)
	return entry, nil
}

// StoredFingerprint identifies the connection details of a stored cluster (everything but its type and origin
// notes), so a replica can tell whether the entry it runs still matches the registry (Roadmap Phase 116).
func StoredFingerprint(sc StoredCluster) string {
	h := sha256.New()
	for _, part := range []string{sc.Name, sc.Server, sc.Token, sc.CAData, sc.Kubeconfig} {
		_, _ = h.Write([]byte(part))
		_, _ = h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// newEntry builds an Entry's clients from a REST config.
func newEntry(name string, restConfig *rest.Config, clusterType string, removable bool) (*Entry, error) {
	kubeclient.Apply(restConfig)
	clientset, err := kubernetes.NewForConfig(restConfig)
	if err != nil {
		return nil, fmt.Errorf("build clientset for %s: %w", name, err)
	}
	entry := &Entry{Name: name, Clientset: clientset, RESTConfig: restConfig, Removable: removable}
	entry.SetType(clusterType)
	if mc, err := metricsclientset.NewForConfig(restConfig); err == nil {
		entry.MetricsClientset = mc
	}
	if gc, err := gatewayclientset.NewForConfig(restConfig); err == nil {
		entry.GatewayClientset = gc
	}
	return entry, nil
}

// EntryFromRESTConfig builds a removable Entry straight from a REST config.
func EntryFromRESTConfig(name string, restConfig *rest.Config, clusterType string) (*Entry, error) {
	return newEntry(name, restConfig, clusterType, true)
}

// VerifyConnection does a minimal real API call to confirm entry's
// credentials actually work, before persisting them — adding a cluster via
// the web UI should fail loudly and immediately on bad credentials, not
// silently show up broken in every page that tries to use it.
func VerifyConnection(entry *Entry) error {
	if _, err := entry.Clientset.Discovery().ServerVersion(); err != nil {
		return fmt.Errorf("connect to cluster: %w", err)
	}
	return nil
}

// LoadDoc / SaveDoc: a document is <dir>/<name>.enc, sealed like clusters.enc.
func (f *FileStore) LoadDoc(ctx context.Context, name string) ([]byte, error) {
	data, err := os.ReadFile(filepath.Join(f.dir, name+".enc")) // #nosec G304 -- a fixed document name inside the data directory
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	plain, reseal, err := openDoc(f.cipher, data, "doc-"+name)
	if err == nil && reseal && len(plain) > 0 {
		if serr := f.SaveDoc(ctx, name, plain); serr != nil {
			slog.Warn("cluster store: couldn't re-encrypt a document with the current key", "document", name, "error", serr)
		}
	}
	return plain, err
}

func (f *FileStore) SaveDoc(_ context.Context, name string, plain []byte) error {
	tmp, err := os.CreateTemp(f.dir, name+".enc.tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil && !errors.Is(err, os.ErrPermission) {
		slog.Debug("doc store: chmod not supported", "error", err)
	}
	if _, err := tmp.Write(f.cipher.SealFor(plain, "doc-"+name)); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(f.dir, name+".enc"))
}

// InsecureTLSAllowed says whether the operator allowed clusters added without a CA certificate to be reached without
// verifying their TLS certificate (CLUSTER_ALLOW_INSECURE_TLS=true; off by default, never for a real deployment).
func InsecureTLSAllowed() bool { return os.Getenv("CLUSTER_ALLOW_INSECURE_TLS") == "true" }

// SessionSealer returns the cipher that seals shared sessions kept outside the store (a Redis, Roadmap Phase 125), and
// false when there is no key: a session holds a Kubernetes token and is never written unsealed.
func (s *SecretStore) SessionSealer() (*Cipher, bool) { return s.cipher, s.cipher != nil }

// SessionSealer: see SecretStore.SessionSealer.
func (s *FileStore) SessionSealer() (*Cipher, bool) { return s.cipher, s.cipher != nil }
