// Package catalog is the REST handlers of the applications: the Helm catalog, releases and install jobs (Roadmap Phase 28),
// the installed instances and their version upgrade (Phases 77a and 77d) and what the cluster offers an install (75b). An
// area split off internal/api (docs/adr/split-api-by-area.md): it knows nothing of sessions, the cluster registry or the
// audit log, and asks its Host for what it needs of them.
package catalog

import (
	"net/http"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/f1nn17/vinaire/backend/internal/helm"
)

// Host is what this area needs of the API it is part of. Every client it gives out is the caller's own: the area has no
// way to reach Vinaire's identity.
type Host interface {
	// RESTConfig and Clientset resolve the cluster the request names, as the caller. On false the answer has been written.
	RESTConfig(w http.ResponseWriter, r *http.Request) (*rest.Config, bool)
	Clientset(w http.ResponseWriter, r *http.Request) (*kubernetes.Clientset, bool)

	ValidName(name string) bool
	ReservedNamespace(namespace string) bool
	// Owner identifies who started an install, so only they can watch or cancel it.
	Owner(r *http.Request) string

	Audit(r *http.Request, action, namespace, name string, extra ...any)
}

// Config is the area's own settings. A nil Catalog or Releases means "not configured" (503); a nil Jobs, no background
// installs.
type Config struct {
	Catalog  *helm.Catalog
	Releases *helm.Releases
	// Jobs runs Marketplace installs in the background so the UI can show progress.
	Jobs *helm.Jobs
}

// Handler answers the application routes.
type Handler struct {
	host Host
	cfg  Config
}

// New builds the handlers over host.
func New(host Host, cfg Config) *Handler { return &Handler{host: host, cfg: cfg} }
