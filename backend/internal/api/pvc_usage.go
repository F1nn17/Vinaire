package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"k8s.io/client-go/kubernetes"

	"github.com/f1nn17/vinaire/backend/internal/k8s"
)

const measureTimeout = 90 * time.Second

// du walks a whole volume: two at a time is enough for people clicking a button.
var measureSlots = make(chan struct{}, 2)

type pvcUsageResponse struct {
	UsedBytes   int64  `json:"usedBytes"`
	Used        string `json:"used"`
	Capacity    string `json:"capacity"`
	Pct         int    `json:"pct"`
	Pod         string `json:"pod"`
	Partial     bool   `json:"partial"`
	SubPathOnly bool   `json:"subPathOnly"`
}

// MeasurePVC runs du on the claim's mount inside a pod that already has it, as the caller (their RBAC must allow
// pods/exec) — see AGENTS.md. POST, because it runs a command: rate limited, origin checked and audited.
func (h *Handler) MeasurePVC(w http.ResponseWriter, r *http.Request) {
	_, cfg, ok := h.resolveRESTConfig(w, r)
	if !ok {
		return
	}
	namespace, name := chi.URLParam(r, "namespace"), chi.URLParam(r, "name")
	if !k8sNameRe.MatchString(namespace) || !k8sNameRe.MatchString(name) {
		respondError(w, http.StatusBadRequest, "invalid namespace or claim name")
		return
	}
	if namespace == "kube-system" || namespace == "kube-public" || namespace == "kube-node-lease" {
		respondError(w, http.StatusBadRequest, "namespace "+namespace+" is a system namespace; Vinaire runs nothing in it")
		return
	}
	clientset, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		respondError(w, http.StatusServiceUnavailable, "kubernetes client unavailable")
		return
	}
	pvc, err := k8s.GetPersistentVolumeClaim(r.Context(), clientset, namespace, name)
	if err != nil {
		respondK8sError(w, err)
		return
	}
	pods, err := k8s.ListPods(r.Context(), clientset, namespace)
	if err != nil {
		respondK8sError(w, err)
		return
	}
	mount, found := k8s.FindClaimMount(pods, name)
	if !found {
		respondError(w, http.StatusConflict, "no running pod mounts this claim, so there is nothing to measure it from")
		return
	}
	select {
	case measureSlots <- struct{}{}:
		defer func() { <-measureSlots }()
	default:
		respondError(w, http.StatusTooManyRequests, "other volumes are being measured; try again in a moment")
		return
	}
	// audited before it runs: a command in a pod is on record even if it never returns
	h.auditLog(r, "measure-pvc", namespace, name, "pod", mount.Pod, "container", mount.Container)
	ctx, cancel := context.WithTimeout(r.Context(), measureTimeout)
	defer cancel()
	used, partial, err := k8s.MeasureMount(ctx, clientset, cfg, namespace, mount)
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		respondError(w, http.StatusGatewayTimeout, "measuring took longer than 90 seconds and was stopped")
		return
	case err != nil:
		respondError(w, http.StatusUnprocessableEntity, "could not measure in pod "+mount.Pod+" (the image needs `du`, and you need the right to exec into pods): "+err.Error())
		return
	}
	out := pvcUsageResponse{UsedBytes: used, Used: binarySize(used), Pod: mount.Pod, Partial: partial, SubPathOnly: mount.SubPathOnly}
	if total, ok := pvc.Status.Capacity["storage"]; ok && total.Value() > 0 {
		out.Capacity = total.String()
		out.Pct = int(used * 100 / total.Value())
	}
	respondJSON(w, out)
}

// binarySize writes a size the way Kubernetes writes capacities (Ki, Mi, Gi), with one decimal.
func binarySize(n int64) string {
	units := []string{"B", "Ki", "Mi", "Gi", "Ti", "Pi"}
	v, i := float64(n), 0
	for v >= 1024 && i < len(units)-1 {
		v, i = v/1024, i+1
	}
	if i == 0 {
		return fmt.Sprintf("%d %s", n, units[i])
	}
	return fmt.Sprintf("%.1f %s", v, units[i])
}
