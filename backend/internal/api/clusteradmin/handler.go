// Package clusteradmin is the REST handlers of the cluster registry (Roadmap Phases 11, 34 and 49): the list, adding,
// importing and discovering a cluster, adding or creating one over SSH, its type and credentials, removing it, and the
// registry half of the replicas' settings loop (116). An area split off internal/api
// (docs/adr/split-api-by-area.md): it knows nothing of sessions or the audit log, and asks its Host for what it needs of
// the API.
package clusteradmin

import (
	"context"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"k8s.io/client-go/kubernetes"

	"github.com/f1nn17/vinaire/backend/internal/clusters"
	"github.com/f1nn17/vinaire/backend/internal/provision"
)

// Host is what this area needs of the API it is part of.
type Host interface {
	// RequireRight lets through a caller who may `verb` the virtual resource of vinaire.io; on false the answer has been
	// written. Every handler that changes the registry asks it first.
	RequireRight(w http.ResponseWriter, r *http.Request, resource, verb string) bool
	// SecureTransport refuses credentials over plain http. On false the answer has been written.
	SecureTransport(w http.ResponseWriter, r *http.Request) bool
	// Clientset is the caller's own, of the cluster the request names. On false the answer has been written.
	Clientset(w http.ResponseWriter, r *http.Request) (*kubernetes.Clientset, bool)
	// Owner identifies who started a run, so only they can watch it.
	Owner(r *http.Request) string
	// Warn logs a warning at most once a minute per key.
	Warn(key, msg string, args ...any)

	Audit(r *http.Request, action, namespace, name string, extra ...any)
}

// Config is the area's own settings. Unlike the other areas it holds the cluster registry and its store, which are what it
// is about: the entries carry Vinaire's own clients.
type Config struct {
	Registry *clusters.Registry
	// Store persists the clusters added through the UI; nil means management is unavailable.
	Store clusters.Store
	// Provisions tracks the SSH runs; nil disables provisioning. SSHDial nil means provision.Dial; only tests set it.
	Provisions *provision.Registry
	SSHDial    provision.DialFunc
	// DiscoveryPaths are extra kubeconfig files local discovery considers.
	DiscoveryPaths []string
	// ForgetCluster is told a cluster was removed (its GitOps sources go with it); nil: nothing to tell.
	ForgetCluster func(ctx context.Context, name string)
	// MaxStaleness (CONFIG_MAX_STALENESS) bounds how long replaced credentials stay in use; 0: no limit. Now is the clock.
	MaxStaleness time.Duration
	Now          func() time.Time
	// State outlives the Handler: every Handler of one process is given the same one.
	State *State
}

// State is what the handlers of one process share. The zero value is ready.
type State struct {
	// mu serialises every change of the cluster registry (the Secret write and the local registry that follows it) with
	// the reconcile loop, so the loop never sees a half-done add or remove.
	mu     sync.Mutex
	failed map[string]string // fingerprints a rebuild already failed for: logged once, not every tick
	// gen is bumped, under mu, by every local change of the registry (Roadmap VNR-13). The reconcile loop reads the
	// stored registry WITHOUT the lock (a slow API server must not block the add/remove handlers), remembers the
	// generation before the read and drops the read if it changed: a late, old read never rolls a newer write back.
	gen atomic.Uint64
	// When a cluster whose saved connection details changed elsewhere (a rotated or revoked credential) could not be
	// rebuilt here, the old one keeps running: this is since when (guarded by mu). With CONFIG_MAX_STALENESS set it is
	// kept at most that long (Roadmap Phase 118, audit VAI-07), then the cluster is dropped on this replica until the
	// saved details can be applied.
	badSince map[string]time.Time
}

// lock takes mu; the function it returns bumps the generation and releases it: `defer st.lock()()`.
func (st *State) lock() func() {
	st.mu.Lock()
	return func() {
		st.gen.Add(1)
		st.mu.Unlock()
	}
}

// Handler answers the cluster routes.
type Handler struct {
	host Host
	cfg  Config
}

// New builds the handlers over host.
func New(host Host, cfg Config) *Handler { return &Handler{host: host, cfg: cfg} }
