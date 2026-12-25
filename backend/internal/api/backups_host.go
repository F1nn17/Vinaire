package api

import (
	"net/http"

	apiextensionsclientset "k8s.io/apiextensions-apiserver/pkg/client/clientset/clientset"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"

	"github.com/f1nn17/vinaire/backend/internal/api/backups"
)

// Backups are the handlers of the backup routes (internal/api/backups). Call it once the Handler is configured.
func (h *Handler) Backups() *backups.Handler { return backups.New(areaHost{h}, h.Backup) }

// areaHost is this package as the areas split off it see it.
type areaHost struct{ h *Handler }

func (a areaHost) Clientset(w http.ResponseWriter, r *http.Request) (*kubernetes.Clientset, bool) {
	_, cs, ok := a.h.resolveCluster(w, r)
	return cs, ok
}

func (a areaHost) Dynamic(w http.ResponseWriter, r *http.Request) (dynamic.Interface, *apiextensionsclientset.Clientset, bool) {
	return a.h.resolveDynamic(w, r)
}

func (a areaHost) ValidName(name string) bool { return k8sNameRe.MatchString(name) }

func (a areaHost) ReservedNamespace(namespace string) bool { return reservedNamespaces[namespace] }

func (a areaHost) Audit(r *http.Request, action, namespace, name string, extra ...any) {
	a.h.auditLog(r, action, namespace, name, extra...)
}

func (areaHost) JSON(w http.ResponseWriter, v any) { respondJSON(w, v) }

func (areaHost) Error(w http.ResponseWriter, status int, message string) {
	respondError(w, status, message)
}

func (areaHost) K8sError(w http.ResponseWriter, err error) { respondK8sError(w, err) }
