// Package backups is the REST handlers of an instance's backups and restores (Roadmap Phase 77): the first area split off
// internal/api (docs/adr/split-api-by-area.md). It knows nothing of sessions, clusters or the audit log: what it needs of
// them it asks its Host.
package backups

import (
	"net/http"

	apiextensionsclientset "k8s.io/apiextensions-apiserver/pkg/client/clientset/clientset"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"

	"github.com/f1nn17/vinaire/backend/internal/backup"
)

// Host is what an area of the API needs of the API it is part of. Every client it gives out is the caller's own: an area
// has no way to reach Vinaire's identity.
type Host interface {
	// Clientset and Dynamic are the clients of the cluster the request names, as the caller. On false the answer has
	// been written.
	Clientset(w http.ResponseWriter, r *http.Request) (*kubernetes.Clientset, bool)
	Dynamic(w http.ResponseWriter, r *http.Request) (dynamic.Interface, *apiextensionsclientset.Clientset, bool)

	ValidName(name string) bool
	ReservedNamespace(namespace string) bool

	Audit(r *http.Request, action, namespace, name string, extra ...any)

	JSON(w http.ResponseWriter, v any)
	Error(w http.ResponseWriter, status int, message string)
	K8sError(w http.ResponseWriter, err error)
}

// Handler answers the backup routes.
type Handler struct {
	host Host
	cfg  *backup.Config // where dumps may go; nil: a volume claim only
}

// New builds the handlers over host. cfg may be nil.
func New(host Host, cfg *backup.Config) *Handler { return &Handler{host: host, cfg: cfg} }
