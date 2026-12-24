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

// InsecureTLSAllowed says whether the operator allowed clusters added without a CA certificate to be reached without
// verifying their TLS certificate (CLUSTER_ALLOW_INSECURE_TLS=true; off by default, never for a real deployment).
func InsecureTLSAllowed() bool { return os.Getenv("CLUSTER_ALLOW_INSECURE_TLS") == "true" }
