package api

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"k8s.io/client-go/kubernetes"

	"github.com/f1nn17/vinaire/backend/internal/k8s"
)

const measureTimeout = 90 * time.Second

// What Vinaire itself waits: a little longer than the `timeout` in the pod, so that one reports first.
const measureWait = measureTimeout + 10*time.Second

// measureCooldown: Kubernetes does not kill a command when its exec stream is closed, so in an image without
// `timeout` a du that outlived the wait goes on in the pod. After a measurement that took too long the same claim is
// not measured again for a while — otherwise each click would leave one more du behind, or walk the whole volume in
// vain (audit VNR-23). Kept in this replica's memory.
const measureCooldown = 10 * time.Minute

var measuring = newClaimGate(time.Now)

// claimGate lets one measurement of a claim run at a time and holds back the next after one that was given up on.
type claimGate struct {
	mu      sync.Mutex
	now     func() time.Time
	running map[string]bool
	until   map[string]time.Time
}

func newClaimGate(now func() time.Time) *claimGate {
	return &claimGate{now: now, running: map[string]bool{}, until: map[string]time.Time{}}
}

// take reserves the claim. refused says why not; done must be called once, with whether Vinaire stopped waiting
// while du may still be running.
func (g *claimGate) take(claim string) (done func(abandoned bool), refused string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for k, t := range g.until {
		if !g.now().Before(t) {
			delete(g.until, k)
		}
	}
	if g.running[claim] {
		return nil, "this claim is already being measured"
	}
	if _, held := g.until[claim]; held {
		return nil, "a measurement of this claim took too long a short while ago; try again in 10 minutes"
	}
	g.running[claim] = true
	return func(abandoned bool) {
		g.mu.Lock()
		defer g.mu.Unlock()
		delete(g.running, claim)
		if abandoned {
			g.until[claim] = g.now().Add(measureCooldown)
		}
	}, ""
}

// usedPercent is used/total in whole percent, without overflowing on absurd figures.
func usedPercent(used, total int64) int {
	if used <= 0 || total <= 0 {
		return 0
	}
	return int(min(float64(used)/float64(total)*100, math.MaxInt32))
}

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
	entry, cfg, ok := h.resolveRESTConfig(w, r)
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
	done, refused := measuring.take(entry.Name + "/" + namespace + "/" + name)
	if refused != "" {
		respondError(w, http.StatusTooManyRequests, refused)
		return
	}
	abandoned := false
	defer func() { done(abandoned) }()
	select {
	case measureSlots <- struct{}{}:
		defer func() { <-measureSlots }()
	default:
		respondError(w, http.StatusTooManyRequests, "other volumes are being measured; try again in a moment")
		return
	}
	// audited before it runs: a command in a pod is on record even if it never returns
	h.auditLog(r, "measure-pvc", namespace, name, "pod", mount.Pod, "container", mount.Container)
	ctx, cancel := context.WithTimeout(r.Context(), measureWait)
	defer cancel()
	used, partial, err := k8s.MeasureMount(ctx, clientset, cfg, namespace, mount)
	// timed out, or the person left (du is not killed by that), or `timeout` stopped it: wait before walking it again
	abandoned = ctx.Err() != nil || errors.Is(err, k8s.ErrDuStopped)
	switch {
	case errors.Is(err, k8s.ErrDuStopped):
		respondError(w, http.StatusGatewayTimeout, "measuring took longer than 90 seconds; du was stopped")
		return
	case errors.Is(err, context.DeadlineExceeded):
		respondError(w, http.StatusGatewayTimeout, "measuring took longer than 90 seconds; Vinaire stopped waiting, but du may still be running in the pod")
		return
	case err != nil:
		respondError(w, http.StatusUnprocessableEntity, "could not measure in pod "+mount.Pod+" (the image needs `du`, and you need the right to exec into pods): "+err.Error())
		return
	}
	out := pvcUsageResponse{UsedBytes: used, Used: binarySize(used), Pod: mount.Pod, Partial: partial, SubPathOnly: mount.SubPathOnly}
	if total, ok := pvc.Status.Capacity["storage"]; ok && total.Value() > 0 {
		out.Capacity = total.String()
		out.Pct = usedPercent(used, total.Value())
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
