package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/f1nn17/vinaire/backend/internal/api/respond"
	"github.com/f1nn17/vinaire/backend/internal/helm"
	"github.com/f1nn17/vinaire/backend/internal/imagetags"
)

// Roadmap Phase 28: the application catalog. Browsing charts is read-only and
// needs no cluster at all; installing, upgrading, rolling back and uninstalling
// Helm releases are writes (see AGENTS.md) and run as the caller's own
// Kubernetes identity — `resolveRESTConfig` hands Helm the caller's config, so
// the cluster's RBAC decides what a chart may create. Every one is audited,
// without the values (they can hold passwords).

const maxCatalogBody = 1 << 20

func (h *Handler) catalogAvailable(w http.ResponseWriter) bool {
	if h.cfg.Catalog == nil || h.cfg.Releases == nil {
		respond.Error(w, http.StatusServiceUnavailable, "the application catalog is not configured")
		return false
	}
	return true
}

// respondHelmError maps what Helm and the catalog return to an HTTP status.
func respondHelmError(w http.ResponseWriter, err error) {
	var status apierrors.APIStatus
	switch {
	case errors.Is(err, helm.ErrInvalid):
		respond.Error(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, helm.ErrNotFound):
		respond.Error(w, http.StatusNotFound, err.Error())
	case errors.Is(err, helm.ErrConflict):
		respond.Error(w, http.StatusConflict, err.Error())
	case errors.Is(err, helm.ErrForbidden):
		respond.Error(w, http.StatusForbidden, err.Error())
	case errors.Is(err, context.DeadlineExceeded):
		respond.Error(w, http.StatusGatewayTimeout, "the operation timed out: "+err.Error())
	case errors.As(err, &status):
		respond.K8sError(w, err)
	default:
		respond.Error(w, http.StatusBadGateway, err.Error())
	}
}

// ---- browsing ---------------------------------------------------------------

// CatalogRepos handles GET /api/v1/catalog/repos.
func (h *Handler) CatalogRepos(w http.ResponseWriter, _ *http.Request) {
	if !h.catalogAvailable(w) {
		return
	}
	// Only what the UI shows — not the configuration's per-chart search tags.
	type repoView struct {
		Name         string `json:"name"`
		URL          string `json:"url"`
		Description  string `json:"description,omitempty"`
		Category     string `json:"category,omitempty"`
		OCI          bool   `json:"oci,omitempty"`
		Unmaintained bool   `json:"unmaintained,omitempty"`
	}
	var repos []repoView
	for _, r := range h.cfg.Catalog.Repos() {
		repos = append(repos, repoView{r.Name, r.URL, r.Description, r.Category, r.IsOCI(), r.Unmaintained})
	}
	respond.JSON(w, map[string]any{"repos": repos})
}

// CatalogSearch handles GET /api/v1/catalog/charts?search=&repo=&category=.
func (h *Handler) CatalogSearch(w http.ResponseWriter, r *http.Request) {
	if !h.catalogAvailable(w) {
		return
	}
	q := strings.TrimSpace(r.URL.Query().Get("search"))
	if len(q) > 100 {
		respond.Error(w, http.StatusBadRequest, "search is too long")
		return
	}
	respond.JSON(w, h.cfg.Catalog.SearchOpts(r.Context(), q, r.URL.Query().Get("repo"), r.URL.Query().Get("category"),
		helm.SearchOptions{
			IncludeDeprecated:   r.URL.Query().Get("deprecated") == "true",
			IncludeUnmaintained: r.URL.Query().Get("unmaintained") == "true",
			Role:                r.URL.Query().Get("role"),
		}))
}

// CatalogChart handles GET /api/v1/catalog/charts/{repo}/{chart}?version=.
func (h *Handler) CatalogChart(w http.ResponseWriter, r *http.Request) {
	if !h.catalogAvailable(w) {
		return
	}
	d, err := h.cfg.Catalog.Details(r.Context(), chi.URLParam(r, "repo"), chi.URLParam(r, "chart"), r.URL.Query().Get("version"))
	if err != nil {
		respondHelmError(w, err)
		return
	}
	respond.JSON(w, d)
}

// CatalogIcon handles GET /api/v1/catalog/icons/{repo}/{chart}: a chart's icon,
// fetched and checked by the backend (see internal/helm/icons.go) so the browser
// never contacts the host that serves it.
func (h *Handler) CatalogIcon(w http.ResponseWriter, r *http.Request) {
	if !h.catalogAvailable(w) {
		return
	}
	icon, err := h.cfg.Catalog.Icon(r.Context(), chi.URLParam(r, "repo"), chi.URLParam(r, "chart"))
	if err != nil {
		if errors.Is(err, helm.ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		respondHelmError(w, err)
		return
	}
	w.Header().Set("Content-Type", icon.ContentType)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; sandbox")
	w.Header().Set("Cache-Control", "private, max-age=86400")
	// #nosec G705 -- not HTML: the bytes were content-sniffed to a raster image or a script-free SVG (internal/helm/icons.go), and are served nosniff under a sandboxing CSP
	_, _ = w.Write(icon.Data)
}

// ---- releases (read) ----------------------------------------------------------

// CatalogReleases handles GET /api/v1/catalog/releases?namespace=.
func (h *Handler) CatalogReleases(w http.ResponseWriter, r *http.Request) {
	if !h.catalogAvailable(w) {
		return
	}
	cfg, ok := h.host.RESTConfig(w, r)
	if !ok {
		return
	}
	rels, err := h.cfg.Releases.List(r.Context(), cfg, r.URL.Query().Get("namespace"))
	if err != nil {
		respondHelmError(w, err)
		return
	}
	respond.JSON(w, map[string]any{"releases": rels})
}

// CatalogReleaseHistory handles GET /api/v1/catalog/releases/{namespace}/{name}/history.
func (h *Handler) CatalogReleaseHistory(w http.ResponseWriter, r *http.Request) {
	if !h.catalogAvailable(w) {
		return
	}
	cfg, ok := h.host.RESTConfig(w, r)
	if !ok {
		return
	}
	rels, err := h.cfg.Releases.History(r.Context(), cfg, chi.URLParam(r, "namespace"), chi.URLParam(r, "name"))
	if err != nil {
		respondHelmError(w, err)
		return
	}
	respond.JSON(w, map[string]any{"revisions": rels})
}

// CatalogReleaseValues handles GET /api/v1/catalog/releases/{namespace}/{name}/values:
// the values a release was installed with. They can hold passwords, so this is
// audited the way a Secret reveal is.
func (h *Handler) CatalogReleaseValues(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !h.catalogAvailable(w) {
		return
	}
	cfg, ok := h.host.RESTConfig(w, r)
	if !ok {
		return
	}
	ns, name := chi.URLParam(r, "namespace"), chi.URLParam(r, "name")
	vals, err := h.cfg.Releases.Values(r.Context(), cfg, ns, name)
	if err != nil {
		respondHelmError(w, err)
		return
	}
	h.host.Audit(r, "helm-reveal-values", ns, name)
	respond.JSON(w, map[string]string{"values": vals})
}

// ---- releases (write) ---------------------------------------------------------

type installBody struct {
	Repo            string `json:"repo"`
	Chart           string `json:"chart"`
	Version         string `json:"version"`
	Namespace       string `json:"namespace"`
	Release         string `json:"release"`
	Values          string `json:"values"` // YAML
	NodeName        string `json:"nodeName"`
	CreateNamespace bool   `json:"createNamespace"`
	Wait            bool   `json:"wait"`
	// AllowDeprecated is the explicit "yes, install this unmaintained chart".
	AllowDeprecated bool `json:"allowDeprecated"`
}

func decodeCatalogBody(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxCatalogBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		respond.Error(w, http.StatusBadRequest, "invalid request body: "+err.Error())
		return false
	}
	return true
}

// auditHelm records a Helm write — success or failure, since a failed install
// can still have created some of what the chart defines. Values are never
// included, and the error text is capped.
func (h *Handler) auditHelm(r *http.Request, action, namespace, release string, err error, extra ...any) {
	if err != nil {
		msg := err.Error()
		if len(msg) > 300 {
			msg = msg[:300] + "…"
		}
		action += "-failed"
		extra = append(extra, "error", msg)
	}
	h.host.Audit(r, action, namespace, release, extra...)
}

// CatalogInstall handles POST /api/v1/catalog/install.
func (h *Handler) CatalogInstall(w http.ResponseWriter, r *http.Request) {
	if !h.catalogAvailable(w) {
		return
	}
	cfg, ok := h.host.RESTConfig(w, r)
	if !ok {
		return
	}
	var b installBody
	if !decodeCatalogBody(w, r, &b) {
		return
	}
	req := helm.InstallRequest{
		Repo: b.Repo, Chart: b.Chart, Version: b.Version, Namespace: b.Namespace, Release: b.Release,
		ValuesYAML: b.Values, NodeName: b.NodeName, CreateNamespace: b.CreateNamespace, Wait: b.Wait, AllowDeprecated: b.AllowDeprecated,
	}
	// Refuse to start an install the caller's rights can't finish: it would fail
	// halfway, with some objects already created. (A failure of the check itself
	// doesn't block — the cluster's RBAC still decides during the install.)
	if pf, perr := h.cfg.Releases.Preflight(r.Context(), cfg, req); perr == nil && !pf.OK() {
		h.host.Audit(r, "helm-install-refused", b.Namespace, b.Release, "repo", b.Repo, "chart", b.Chart)
		respondInstallForbidden(w, pf)
		return
	} else if perr != nil && errors.Is(perr, helm.ErrInvalid) && !errors.Is(perr, helm.ErrRender) {
		respondHelmError(w, perr)
		return
	}
	res, err := h.cfg.Releases.Install(r.Context(), cfg, req)
	if err != nil {
		if !errors.Is(err, helm.ErrInvalid) { // a rejected request touched nothing
			h.auditHelm(r, "helm-install", b.Namespace, b.Release, err, "repo", b.Repo, "chart", b.Chart, "version", b.Version)
		}
		respondHelmError(w, err)
		return
	}
	h.auditHelm(r, "helm-install", b.Namespace, b.Release, nil,
		"repo", b.Repo, "chart", b.Chart, "version", res.Release.ChartVersion, "node", b.NodeName, "createNamespace", b.CreateNamespace)
	w.WriteHeader(http.StatusCreated)
	respond.JSON(w, res)
}

type upgradeBody struct {
	Repo     string `json:"repo"`
	Chart    string `json:"chart"`
	Version  string `json:"version"`
	Values   string `json:"values"`
	NodeName string `json:"nodeName"`
	Wait     bool   `json:"wait"`
	// ConfirmClaimDeletion: "yes, delete the volume claims of the pods this removes" (Roadmap Phase 172).
	ConfirmClaimDeletion bool `json:"confirmClaimDeletion"`
}

// CatalogUpgrade handles POST /api/v1/catalog/releases/{namespace}/{name}/upgrade.
func (h *Handler) CatalogUpgrade(w http.ResponseWriter, r *http.Request) {
	if !h.catalogAvailable(w) {
		return
	}
	cfg, ok := h.host.RESTConfig(w, r)
	if !ok {
		return
	}
	ns, name := chi.URLParam(r, "namespace"), chi.URLParam(r, "name")
	var b upgradeBody
	if !decodeCatalogBody(w, r, &b) {
		return
	}
	res, err := h.cfg.Releases.Upgrade(r.Context(), cfg, helm.UpgradeRequest{
		Repo: b.Repo, Chart: b.Chart, Version: b.Version, Namespace: ns, Release: name,
		ValuesYAML: b.Values, NodeName: b.NodeName, Wait: b.Wait, ConfirmClaimDeletion: b.ConfirmClaimDeletion,
	})
	if err != nil {
		if h.refusedForClaims(w, r, "helm-upgrade-refused", ns, name, err, "repo", b.Repo, "chart", b.Chart, "version", b.Version) {
			return
		}
		if !errors.Is(err, helm.ErrInvalid) {
			h.auditHelm(r, "helm-upgrade", ns, name, err, confirmedExtra(b.ConfirmClaimDeletion, "repo", b.Repo, "chart", b.Chart, "version", b.Version)...)
		}
		respondHelmError(w, err)
		return
	}
	h.auditHelm(r, "helm-upgrade", ns, name, nil, confirmedExtra(b.ConfirmClaimDeletion,
		"repo", b.Repo, "chart", b.Chart, "version", res.Release.ChartVersion, "revision", res.Release.Revision)...)
	respond.JSON(w, res)
}

type rollbackBody struct {
	Revision             int  `json:"revision"`
	ConfirmClaimDeletion bool `json:"confirmClaimDeletion"`
}

func confirmedExtra(confirmed bool, extra ...any) []any {
	if confirmed {
		extra = append(extra, "confirmedClaimDeletion", true)
	}
	return extra
}

// refusedForClaims answers a change that needs a yes to deleting volume claims: the usual {"error"} plus the list the
// UI asks about. Nothing was written.
func (h *Handler) refusedForClaims(w http.ResponseWriter, r *http.Request, action, namespace, release string, err error, extra ...any) bool {
	var claims *helm.ClaimsError
	if !errors.As(err, &claims) {
		return false
	}
	h.host.Audit(r, action, namespace, release, extra...)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusConflict)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error":         claims.Error(),
		"claimDeletion": map[string]any{"statefulSets": claims.StatefulSets},
	})
	return true
}

// CatalogRollback handles POST /api/v1/catalog/releases/{namespace}/{name}/rollback.
func (h *Handler) CatalogRollback(w http.ResponseWriter, r *http.Request) {
	if !h.catalogAvailable(w) {
		return
	}
	cfg, ok := h.host.RESTConfig(w, r)
	if !ok {
		return
	}
	ns, name := chi.URLParam(r, "namespace"), chi.URLParam(r, "name")
	var b rollbackBody
	if !decodeCatalogBody(w, r, &b) {
		return
	}
	if err := h.cfg.Releases.Rollback(r.Context(), cfg, ns, name, b.Revision, b.ConfirmClaimDeletion); err != nil {
		if h.refusedForClaims(w, r, "helm-rollback-refused", ns, name, err, "toRevision", strconv.Itoa(b.Revision)) {
			return
		}
		if !errors.Is(err, helm.ErrInvalid) {
			h.auditHelm(r, "helm-rollback", ns, name, err, confirmedExtra(b.ConfirmClaimDeletion, "toRevision", strconv.Itoa(b.Revision))...)
		}
		respondHelmError(w, err)
		return
	}
	h.auditHelm(r, "helm-rollback", ns, name, nil, confirmedExtra(b.ConfirmClaimDeletion, "toRevision", strconv.Itoa(b.Revision))...)
	respond.JSON(w, map[string]string{"status": "ok"})
}

type uninstallBody struct {
	ConfirmName          string `json:"confirmName"`
	ConfirmClaimDeletion bool   `json:"confirmClaimDeletion"`
}

// CatalogUninstall handles DELETE /api/v1/catalog/releases/{namespace}/{name}.
// Like deleting a namespace, it needs the release's name repeated in the body.
func (h *Handler) CatalogUninstall(w http.ResponseWriter, r *http.Request) {
	if !h.catalogAvailable(w) {
		return
	}
	cfg, ok := h.host.RESTConfig(w, r)
	if !ok {
		return
	}
	ns, name := chi.URLParam(r, "namespace"), chi.URLParam(r, "name")
	var b uninstallBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&b); err != nil || b.ConfirmName != name {
		respond.Error(w, http.StatusBadRequest, `request body must be {"confirmName": "<the release's name>"}`)
		return
	}
	if err := h.cfg.Releases.Uninstall(r.Context(), cfg, ns, name, b.ConfirmClaimDeletion); err != nil {
		if h.refusedForClaims(w, r, "helm-uninstall-refused", ns, name, err) {
			return
		}
		if !errors.Is(err, helm.ErrInvalid) {
			h.auditHelm(r, "helm-uninstall", ns, name, err, confirmedExtra(b.ConfirmClaimDeletion)...)
		}
		respondHelmError(w, err)
		return
	}
	h.auditHelm(r, "helm-uninstall", ns, name, nil, confirmedExtra(b.ConfirmClaimDeletion)...)
	// Roadmap Phase 59: Helm leaves a StatefulSet's volume claims (and any a chart marks to be
	// kept) behind. Say which, so the data left in the namespace isn't a surprise.
	respond.JSON(w, map[string]any{"status": "ok", "leftovers": helm.LeftoverClaims(r.Context(), cfg, ns, name)})
}

// respondInstallForbidden answers an install the caller lacks rights for: the
// usual {"error"} plus the structured list the UI turns into a checklist.
func respondInstallForbidden(w http.ResponseWriter, pf *helm.PreflightResult) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusForbidden)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error":   "you don't have the permissions this chart needs: " + pf.String(),
		"missing": pf.Missing,
	})
}

// CatalogInstallPreflight handles POST /api/v1/catalog/install/preflight: what
// installing this chart with these values would need, and what the caller lacks.
// Nothing is created — the chart is rendered locally and the cluster is only
// asked access questions, as the caller.
func (h *Handler) CatalogInstallPreflight(w http.ResponseWriter, r *http.Request) {
	if !h.catalogAvailable(w) {
		return
	}
	cfg, ok := h.host.RESTConfig(w, r)
	if !ok {
		return
	}
	var b installBody
	if !decodeCatalogBody(w, r, &b) {
		return
	}
	pf, err := h.cfg.Releases.Preflight(r.Context(), cfg, helm.InstallRequest{
		Repo: b.Repo, Chart: b.Chart, Version: b.Version, Namespace: b.Namespace, Release: b.Release,
		ValuesYAML: b.Values, NodeName: b.NodeName, CreateNamespace: b.CreateNamespace, AllowDeprecated: b.AllowDeprecated,
	})
	if err != nil {
		// The chart asks for a value the request didn't give (`required`, `fail`): that is an answer,
		// not a failure — say which values, so the install page can ask for them before installing.
		var problem *helm.RenderProblem
		if errors.As(err, &problem) {
			respond.JSON(w, map[string]any{
				"objects": 0, "missing": []any{}, "created": []any{}, "volumes": []any{}, "warnings": []any{},
				"problem": problem,
			})
			return
		}
		respondHelmError(w, err)
		return
	}
	respond.JSON(w, pf)
}

// CatalogInstallManifest handles POST /api/v1/catalog/install/manifest: the YAML this install would
// apply, rendered locally with the given values, Secret values redacted (Roadmap Phase 59). Nothing
// is created — like the preflight, it is a read as the caller.
func (h *Handler) CatalogInstallManifest(w http.ResponseWriter, r *http.Request) {
	if !h.catalogAvailable(w) {
		return
	}
	cfg, ok := h.host.RESTConfig(w, r)
	if !ok {
		return
	}
	var b installBody
	if !decodeCatalogBody(w, r, &b) {
		return
	}
	manifest, truncated, err := h.cfg.Releases.RenderManifest(r.Context(), cfg, helm.InstallRequest{
		Repo: b.Repo, Chart: b.Chart, Version: b.Version, Namespace: b.Namespace, Release: b.Release,
		ValuesYAML: b.Values, NodeName: b.NodeName, CreateNamespace: b.CreateNamespace, AllowDeprecated: b.AllowDeprecated,
	})
	if err != nil {
		respondHelmError(w, err)
		return
	}
	respond.JSON(w, map[string]any{"manifest": manifest, "truncated": truncated})
}

// ---- install jobs (progress) ----------------------------------------------------

func (h *Handler) installJobsAvailable(w http.ResponseWriter) bool {
	if !h.catalogAvailable(w) {
		return false
	}
	if h.cfg.Jobs == nil {
		respond.Error(w, http.StatusServiceUnavailable, "background installs are not configured")
		return false
	}
	return true
}

// CatalogStartInstallJob handles POST /api/v1/catalog/install-jobs: the same
// install as POST /catalog/install, run in the background as the caller so the
// UI can poll its progress. Audited exactly like a direct install (the outcome,
// when it ends), and a request that is refused or invalid touches nothing.
func (h *Handler) CatalogStartInstallJob(w http.ResponseWriter, r *http.Request) {
	if !h.installJobsAvailable(w) {
		return
	}
	cfg, ok := h.host.RESTConfig(w, r)
	if !ok {
		return
	}
	var b installBody
	if !decodeCatalogBody(w, r, &b) {
		return
	}
	req := helm.InstallRequest{
		Repo: b.Repo, Chart: b.Chart, Version: b.Version, Namespace: b.Namespace, Release: b.Release,
		ValuesYAML: b.Values, NodeName: b.NodeName, CreateNamespace: b.CreateNamespace, Wait: b.Wait, AllowDeprecated: b.AllowDeprecated,
	}
	// The job outlives this request, but it must keep the caller's identity for
	// the audit line it writes when it ends.
	detached := r.Clone(context.WithoutCancel(r.Context()))
	job, err := h.cfg.Jobs.StartInstall(h.cfg.Releases, cfg, h.host.Owner(r), req, func(res *helm.InstallResult, err error) {
		switch {
		case err == nil:
			h.auditHelm(detached, "helm-install", b.Namespace, b.Release, nil,
				"repo", b.Repo, "chart", b.Chart, "version", res.Release.ChartVersion, "node", b.NodeName, "createNamespace", b.CreateNamespace)
		case errors.Is(err, helm.ErrForbidden) && strings.Contains(err.Error(), "permissions this chart needs"):
			h.host.Audit(detached, "helm-install-refused", b.Namespace, b.Release, "repo", b.Repo, "chart", b.Chart)
		case errors.Is(err, context.Canceled):
			h.host.Audit(detached, "helm-install-cancelled", b.Namespace, b.Release, "repo", b.Repo, "chart", b.Chart)
		case errors.Is(err, helm.ErrInvalid):
			// a rejected request touched nothing
		default:
			h.auditHelm(detached, "helm-install", b.Namespace, b.Release, err, "repo", b.Repo, "chart", b.Chart, "version", b.Version)
		}
	}, helm.WithRollbackHook(func(err error) {
		// Roadmap Phase 60: the release was taken back (or it couldn't be). Audited on its own,
		// without values, like every other Helm write.
		h.auditHelm(detached, "helm-install-rollback", b.Namespace, b.Release, err, "repo", b.Repo, "chart", b.Chart)
	}))
	if err != nil {
		if errors.Is(err, helm.ErrTooManyJobs) {
			respond.Error(w, http.StatusTooManyRequests, err.Error())
			return
		}
		respondHelmError(w, err)
		return
	}
	w.WriteHeader(http.StatusAccepted)
	respond.JSON(w, map[string]string{"id": job.ID})
}

type installPod struct {
	Name   string `json:"name"`
	Phase  string `json:"phase"`
	Ready  int    `json:"ready"`
	Total  int    `json:"total"`
	Reason string `json:"reason,omitempty"`
}

// CatalogInstallJob handles GET /api/v1/catalog/install-jobs/{id}: where the
// install is, and — once objects exist — how its pods are coming up (found by the
// standard app.kubernetes.io/instance label, read as the caller).
func (h *Handler) CatalogInstallJob(w http.ResponseWriter, r *http.Request) {
	if !h.installJobsAvailable(w) {
		return
	}
	job, ok := h.cfg.Jobs.Get(chi.URLParam(r, "id"), h.host.Owner(r))
	if !ok {
		respond.Error(w, http.StatusNotFound, "no such install")
		return
	}
	snap := job.Snapshot()
	out := map[string]any{"job": snap}
	if snap.Stage == helm.StageInstalling || snap.Stage == helm.StageDone {
		if cfg, ok := h.host.RESTConfig(w, r); ok {
			out["pods"] = installPods(r.Context(), cfg, snap.Namespace, snap.Release)
		} else {
			return
		}
	}
	respond.JSON(w, out)
}

func installPods(ctx context.Context, cfg *rest.Config, namespace, release string) []installPod {
	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil
	}
	list, err := cs.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{
		LabelSelector: "app.kubernetes.io/instance=" + release, Limit: 30,
	})
	if err != nil {
		return nil // can't list pods (RBAC, not created yet) — the progress just has no pod rows
	}
	pods := make([]installPod, 0, len(list.Items))
	for _, p := range list.Items {
		ip := installPod{Name: p.Name, Phase: string(p.Status.Phase), Total: len(p.Spec.Containers)}
		for _, st := range p.Status.ContainerStatuses {
			if st.Ready {
				ip.Ready++
			}
			if st.State.Waiting != nil && ip.Reason == "" {
				ip.Reason = st.State.Waiting.Reason // ContainerCreating, ImagePullBackOff, …
			}
		}
		for _, st := range p.Status.InitContainerStatuses {
			if st.State.Waiting != nil && ip.Reason == "" {
				ip.Reason = "init: " + st.State.Waiting.Reason
			}
		}
		pods = append(pods, ip)
	}
	return pods
}

// CatalogCancelInstallJob handles DELETE /api/v1/catalog/install-jobs/{id}: stops a running
// install. Before Helm starts that is all; once it is creating objects (Roadmap Phase 60) Helm is
// interrupted and the release it began is uninstalled — as the caller, like the install. On an
// install that already failed after Helm began, the same call undoes it. The job's owner only.
func (h *Handler) CatalogCancelInstallJob(w http.ResponseWriter, r *http.Request) {
	if !h.installJobsAvailable(w) {
		return
	}
	job, ok := h.cfg.Jobs.Get(chi.URLParam(r, "id"), h.host.Owner(r))
	if !ok {
		respond.Error(w, http.StatusNotFound, "no such install")
		return
	}
	if job.Cancel() {
		respond.JSON(w, map[string]bool{"cancelled": true})
		return
	}
	cfg, ok := h.host.RESTConfig(w, r)
	if !ok {
		return
	}
	if h.cfg.Jobs.RollbackFailed(h.cfg.Releases, cfg, job) {
		respond.JSON(w, map[string]bool{"rollingBack": true})
		return
	}
	respond.Error(w, http.StatusConflict, "this install isn't running and has nothing to roll back")
}

var imageTags = imagetags.New()

// ImageTags handles GET /api/v1/images/tags?image=: the tags of an image on Docker Hub or quay.io,
// newest versions first, for the "install from an image" page. A read of a public registry,
// anonymous; the request names an image, never a URL (see internal/imagetags).
func (h *Handler) ImageTags(w http.ResponseWriter, r *http.Request) {
	res, err := imageTags.Tags(r.Context(), r.URL.Query().Get("image"))
	if err != nil {
		if errors.Is(err, imagetags.ErrUnsupported) {
			respond.JSON(w, imagetags.Result{Tags: []imagetags.Tag{}})
			return
		}
		respond.Error(w, http.StatusBadGateway, err.Error())
		return
	}
	respond.JSON(w, res)
}
