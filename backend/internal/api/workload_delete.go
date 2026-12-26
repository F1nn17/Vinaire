package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/go-chi/chi/v5"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/f1nn17/vinaire/backend/internal/k8s"
	"github.com/f1nn17/vinaire/backend/internal/scaledown"
)

// deleteWorkload builds the handler of DELETE /api/v1/{statefulsets,daemonsets,jobs}/{namespace}/{name}:
// a plain Delete as the caller (the cluster's RBAC decides), audited as `action`. These are the
// writes the Workloads lists' multi-select and the pages' Delete button use on those kinds.
func (h *Handler) deleteWorkload(action string, del func(r *http.Request, cs *kubernetes.Clientset, namespace, name string) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		_, clientset, ok := h.resolveCluster(w, r)
		if !ok {
			return
		}
		namespace := chi.URLParam(r, "namespace")
		name := chi.URLParam(r, "name")
		if !k8sNameRe.MatchString(namespace) || !k8sNameRe.MatchString(name) {
			respondError(w, http.StatusBadRequest, "invalid namespace or name")
			return
		}
		if err := del(r, clientset, namespace, name); err != nil {
			respondK8sError(w, err)
			return
		}
		h.auditLog(r, action, namespace, name)
		respondJSON(w, map[string]string{"status": "ok"})
	}
}

// DeleteStatefulSet handles DELETE /api/v1/statefulsets/{namespace}/{name}. A set with whenDeleted: Delete takes its
// volume claims with it, so it is deleted only with {"confirmClaimDeletion": true} (Roadmap Phase 172). It is looked
// at as the caller first; a failure to look refuses.
func (h *Handler) DeleteStatefulSet(w http.ResponseWriter, r *http.Request) {
	_, clientset, ok := h.resolveCluster(w, r)
	if !ok {
		return
	}
	namespace, name := chi.URLParam(r, "namespace"), chi.URLParam(r, "name")
	if !k8sNameRe.MatchString(namespace) || !k8sNameRe.MatchString(name) {
		respondError(w, http.StatusBadRequest, "invalid namespace or name")
		return
	}
	var b struct {
		ConfirmClaimDeletion bool `json:"confirmClaimDeletion"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&b); err != nil && !errors.Is(err, io.EOF) {
		respondError(w, http.StatusBadRequest, "invalid request body: "+err.Error())
		return
	}
	var extra []any
	if b.ConfirmClaimDeletion {
		extra = []any{"confirmedClaimDeletion", true}
	} else {
		live, err := clientset.AppsV1().StatefulSets(namespace).Get(r.Context(), name, metav1.GetOptions{})
		switch {
		case apierrors.IsNotFound(err): // the delete says so
		case err != nil:
			respondK8sError(w, fmt.Errorf("nothing was deleted, the volume claims couldn't be checked: %w", err))
			return
		case scaledown.DeletedWithClaims(live):
			h.auditLog(r, "delete-statefulset-refused", namespace, name)
			respondClaimDeletion(w, "deleting this StatefulSet deletes its volume claims (PVC): nothing was changed; confirm to go on",
				map[string]any{"statefulSets": []scaledown.StatefulSet{{Namespace: namespace, Name: name, Replicas: scaledown.Count(live), Removed: true}}})
			return
		}
	}
	if err := k8s.DeleteStatefulSet(r.Context(), clientset, namespace, name); err != nil {
		respondK8sError(w, err)
		return
	}
	h.auditLog(r, "delete-statefulset", namespace, name, extra...)
	respondJSON(w, map[string]string{"status": "ok"})
}

// DeleteDaemonSet handles DELETE /api/v1/daemonsets/{namespace}/{name}.
func (h *Handler) DeleteDaemonSet(w http.ResponseWriter, r *http.Request) {
	h.deleteWorkload("delete-daemonset", func(r *http.Request, cs *kubernetes.Clientset, ns, name string) error {
		return k8s.DeleteDaemonSet(r.Context(), cs, ns, name)
	})(w, r)
}

// DeleteJob handles DELETE /api/v1/jobs/{namespace}/{name}.
func (h *Handler) DeleteJob(w http.ResponseWriter, r *http.Request) {
	h.deleteWorkload("delete-job", func(r *http.Request, cs *kubernetes.Clientset, ns, name string) error {
		return k8s.DeleteJob(r.Context(), cs, ns, name)
	})(w, r)
}

// refuseSystem stops a delete aimed at the cluster's own namespaces, and at the `kubernetes` Service
// that every cluster has in `default` (it is how pods reach the API server).
func refuseSystem(w http.ResponseWriter, r *http.Request, kind string) bool {
	ns, name := chi.URLParam(r, "namespace"), chi.URLParam(r, "name")
	if reservedNamespaces[ns] {
		respondError(w, http.StatusBadRequest, "namespace "+ns+" is a system namespace; its "+kind+"s can't be deleted from Vinaire")
		return true
	}
	if kind == "service" && ns == "default" && name == "kubernetes" {
		respondError(w, http.StatusBadRequest, "the kubernetes Service is how pods reach the API server; it can't be deleted from Vinaire")
		return true
	}
	return false
}

// DeleteService handles DELETE /api/v1/services/{namespace}/{name} (owner's decision of 2026-10-10).
func (h *Handler) DeleteService(w http.ResponseWriter, r *http.Request) {
	if refuseSystem(w, r, "service") {
		return
	}
	h.deleteWorkload("delete-service", func(r *http.Request, cs *kubernetes.Clientset, ns, name string) error {
		return k8s.DeleteService(r.Context(), cs, ns, name)
	})(w, r)
}

// DeleteIngress handles DELETE /api/v1/ingresses/{namespace}/{name} (owner's decision of 2026-10-10).
func (h *Handler) DeleteIngress(w http.ResponseWriter, r *http.Request) {
	if refuseSystem(w, r, "ingress") {
		return
	}
	h.deleteWorkload("delete-ingress", func(r *http.Request, cs *kubernetes.Clientset, ns, name string) error {
		return k8s.DeleteIngress(r.Context(), cs, ns, name)
	})(w, r)
}
