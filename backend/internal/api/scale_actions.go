package api

import (
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/go-chi/chi/v5"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/f1nn17/vinaire/backend/internal/k8s"
	"github.com/f1nn17/vinaire/backend/internal/scaledown"
)

// This file holds Roadmap Phase 33's write actions — Scale (Deployment/
// StatefulSet), Pause/Resume rollout (Deployment), and pod-level Delete.
// Same authorization model as Phase 9's three actions and Phase 24's
// cluster management: the caller's own Kubernetes RBAC decides what's
// actually allowed, not a check here — an unauthorized attempt gets a
// real 403 back from the Kubernetes API itself.

type scaleRequest struct {
	Replicas int32 `json:"replicas"`
	// ConfirmClaimDeletion: the person said yes to the volume claims of the removed pods being deleted
	// (StatefulSets only, Roadmap Phase 172).
	ConfirmClaimDeletion bool `json:"confirmClaimDeletion"`
}

func decodeScaleRequest(w http.ResponseWriter, r *http.Request) (scaleRequest, bool) {
	var req scaleRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&req); err != nil || req.Replicas < 0 {
		respondError(w, http.StatusBadRequest, `request body must be {"replicas": <non-negative integer>}`)
		return req, false
	}
	return req, true
}

// ScaleDeployment handles POST /api/v1/deployments/{namespace}/{name}/scale.
func (h *Handler) ScaleDeployment(w http.ResponseWriter, r *http.Request) {
	_, clientset, ok := h.resolveCluster(w, r)
	if !ok {
		return
	}
	namespace := chi.URLParam(r, "namespace")
	name := chi.URLParam(r, "name")

	req, ok := decodeScaleRequest(w, r)
	if !ok {
		return
	}

	if err := k8s.ScaleDeployment(r.Context(), clientset, namespace, name, req.Replicas); err != nil {
		respondK8sError(w, err)
		return
	}

	h.auditLog(r, "scale", namespace, name, "replicas", req.Replicas)
	respondJSON(w, map[string]string{"status": "ok"})
}

// ScaleStatefulSet handles POST /api/v1/statefulsets/{namespace}/{name}/scale.
func (h *Handler) ScaleStatefulSet(w http.ResponseWriter, r *http.Request) {
	_, clientset, ok := h.resolveCluster(w, r)
	if !ok {
		return
	}
	namespace := chi.URLParam(r, "namespace")
	name := chi.URLParam(r, "name")

	req, ok := decodeScaleRequest(w, r)
	if !ok {
		return
	}

	// Looked at as the caller before anything is written: a failure to look refuses.
	extra := []any{"replicas", req.Replicas}
	if !req.ConfirmClaimDeletion {
		live, err := clientset.AppsV1().StatefulSets(namespace).Get(r.Context(), name, metav1.GetOptions{})
		if err != nil {
			respondK8sError(w, fmt.Errorf("nothing was changed, the volume claims couldn't be checked: %w", err))
			return
		}
		after := live.DeepCopy()
		after.Spec.Replicas = &req.Replicas
		if n, deletes := scaledown.DeletesClaims(live, after); deletes {
			h.auditLog(r, "scale-refused", namespace, name, extra...)
			respondClaimDeletion(w, "this removes pods and their volume claims (PVC) would be deleted: nothing was changed; confirm to go on",
				map[string]any{"statefulSets": []scaledown.StatefulSet{{Namespace: namespace, Name: name, Replicas: n}}})
			return
		}
	} else {
		extra = append(extra, "confirmedClaimDeletion", true)
	}

	if err := k8s.ScaleStatefulSet(r.Context(), clientset, namespace, name, req.Replicas); err != nil {
		respondK8sError(w, err)
		return
	}

	h.auditLog(r, "scale", namespace, name, extra...)
	respondJSON(w, map[string]string{"status": "ok"})
}

// PauseDeploymentRollout handles POST /api/v1/deployments/{namespace}/{name}/pause.
func (h *Handler) PauseDeploymentRollout(w http.ResponseWriter, r *http.Request) {
	_, clientset, ok := h.resolveCluster(w, r)
	if !ok {
		return
	}
	namespace := chi.URLParam(r, "namespace")
	name := chi.URLParam(r, "name")

	if err := k8s.PauseDeploymentRollout(r.Context(), clientset, namespace, name); err != nil {
		respondK8sError(w, err)
		return
	}

	h.auditLog(r, "pause-rollout", namespace, name)
	respondJSON(w, map[string]string{"status": "ok"})
}

// ResumeDeploymentRollout handles POST /api/v1/deployments/{namespace}/{name}/resume.
func (h *Handler) ResumeDeploymentRollout(w http.ResponseWriter, r *http.Request) {
	_, clientset, ok := h.resolveCluster(w, r)
	if !ok {
		return
	}
	namespace := chi.URLParam(r, "namespace")
	name := chi.URLParam(r, "name")

	if err := k8s.ResumeDeploymentRollout(r.Context(), clientset, namespace, name); err != nil {
		respondK8sError(w, err)
		return
	}

	h.auditLog(r, "resume-rollout", namespace, name)
	respondJSON(w, map[string]string{"status": "ok"})
}

// DeletePod handles DELETE /api/v1/pods/{namespace}/{name}.
func (h *Handler) DeletePod(w http.ResponseWriter, r *http.Request) {
	_, clientset, ok := h.resolveCluster(w, r)
	if !ok {
		return
	}
	namespace := chi.URLParam(r, "namespace")
	name := chi.URLParam(r, "name")

	if err := k8s.DeletePod(r.Context(), clientset, namespace, name); err != nil {
		respondK8sError(w, err)
		return
	}

	h.auditLog(r, "delete-pod", namespace, name)
	respondJSON(w, map[string]string{"status": "ok"})
}
