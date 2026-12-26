// Package api holds HTTP handlers that shape internal/k8s's raw listers
// into the JSON responses the frontend expects. Response mapping and
// status/color derivation (business logic) lives here; internal/k8s stays
// a thin, read-only wrapper around the Kubernetes API itself.
package api

import (
	"fmt"
	"net/http"
	"net/netip"
	"time"

	apiextensionsclientset "k8s.io/apiextensions-apiserver/pkg/client/clientset/clientset"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/f1nn17/vinaire/backend/internal/api/clusteradmin"
	"github.com/f1nn17/vinaire/backend/internal/api/signin"
	"github.com/f1nn17/vinaire/backend/internal/audit"
	"github.com/f1nn17/vinaire/backend/internal/authn"
	"github.com/f1nn17/vinaire/backend/internal/backup"
	"github.com/f1nn17/vinaire/backend/internal/clusters"
	"github.com/f1nn17/vinaire/backend/internal/forwardhost"
	"github.com/f1nn17/vinaire/backend/internal/gitops"
	"github.com/f1nn17/vinaire/backend/internal/helm"
	"github.com/f1nn17/vinaire/backend/internal/k8s"
	"github.com/f1nn17/vinaire/backend/internal/originrule"
	"github.com/f1nn17/vinaire/backend/internal/provision"
	"github.com/f1nn17/vinaire/backend/internal/securitychecks"
	"github.com/f1nn17/vinaire/backend/internal/trustedproxy"
)

// Handler holds the dependencies HTTP handlers need. Clusters may be empty
// if the backend booted without a single reachable cluster (see main.go) —
// every handler must go through resolveCluster before using one. A given
// Entry's MetricsClientset/GatewayClientset may still be nil even when its
// Clientset isn't (no metrics-server / no Gateway API CRDs) — handlers
// using them must degrade gracefully rather than fail the whole request.
type Handler struct {
	// Version is the release this Vinaire is (VINAIRE_VERSION, set by the chart to the image tag); shown in the UI.
	Version string

	Clusters *clusters.Registry
	Auth     *authn.Manager

	// Guard ends a port-forwarded request with its session and its cluster (Roadmap Phase 165). main wires
	// stream.Guard — api does not import stream; without it the port-forward proxy refuses.
	Guard SessionGuard
	// ForwardHosts, when set (PORTFORWARD_DOMAIN), serves forwarded apps on hosts of their own (portforward_hosts.go).
	ForwardHosts forwardhost.Domain

	// TrustedProxies are the reverse proxies whose X-Forwarded-Proto is believed (TRUSTED_PROXIES; Roadmap Phase 96).
	// Zero value: nobody.
	TrustedProxies trustedproxy.Set

	// Install is what Vinaire knows about its own installation (Roadmap Phase 86), for the "This installation"
	// security checks. Nil: not known.
	Install *securitychecks.Installation
	// UnlistedProxy remembers an https page seen on a plain-http request (Roadmap Phase 172); nil: nothing is kept.
	UnlistedProxy *originrule.Sighting

	// search keeps each identity's object names for a few seconds (searchcache.go); the zero value is ready.
	search searchCache
	// listAccess keeps, for a few seconds, who may list what is served from the informers (podlist.go).
	listAccess listAccess
	// searchBudget is how long a search waits for its kinds; 0 means searchBudget (search.go). Tests set it.
	searchBudget time.Duration
	// SearchUnsearched is told a kind (a fixed word) a search gave no results for in time.
	SearchUnsearched func(kind string)

	// ClusterStore backs cluster management via the web UI
	// (internal/api/clusteradmin's AddCluster/RemoveCluster) — nil when this
	// backend isn't running in-cluster, in which case those two handlers
	// report themselves unavailable rather than failing.
	ClusterStore clusters.Store

	// DiscoveryPaths are extra kubeconfig files local discovery (Roadmap Phase
	// 34) should consider, from DISCOVERY_KUBECONFIG_PATHS.
	DiscoveryPaths []string

	// PrometheusURL/LokiURL/AlertmanagerURL back the Roadmap Phase 16
	// observability proxies (internal/api/observability.go) — empty means
	// "not configured," and every handler using one degrades to an
	// explicit `available: false` response rather than failing.
	PrometheusURL   string
	LokiURL         string
	AlertmanagerURL string

	// Audit is the durable sink for write actions (Phase 9) and secret
	// reveals (Phase 6) — see internal/audit and Handler.auditLog. Set
	// directly on the Handler after construction (main.go), since it's a
	// single additional piece of optional infrastructure, not part of the
	// per-cluster/per-request resolution the constructor params above are.
	Audit *audit.Logger

	// Provisions tracks Roadmap Phase 30 node-provisioning runs; nil disables
	// the feature. ProvisionAllowInsecure lets credentials travel over plain
	// HTTP (local development only — see requireSecureTransport).
	Provisions *provision.Registry
	// SSHDial opens a cluster run's SSH session; nil means provision.Dial. Only tests set it.
	SSHDial                provision.DialFunc
	ProvisionAllowInsecure bool

	// NodeTerminalEnabled: the SSH terminal on the cluster's nodes (NODE_TERMINAL_ENABLED), off by default.
	NodeTerminalEnabled bool
	// NodeTerminalCIDRs: the networks the node terminal may connect into (NODE_TERMINAL_ALLOWED_CIDRS); empty = any
	// address a Node object names.
	NodeTerminalCIDRs []netip.Prefix
	// NodeTerminalRefused and NodeTerminalClosed count, for /metrics, a terminal not opened and one the guard closed
	// (Roadmap Phase 141); nil when the metrics are off. They receive fixed words only.
	NodeTerminalRefused, NodeTerminalClosed func(reason string)

	// OIDCAllowHTTPPrivate (OIDC_ALLOW_HTTP_PRIVATE_NETWORK, a deliberate operator opt-in for a home
	// server without a certificate): Keycloak may be reached over plain http and its administrator's
	// password may arrive over plain http — but only on a private network (netguard.IsPrivate), never
	// across the internet.
	OIDCAllowHTTPPrivate bool

	// BrokerClientset/BrokerNamespace/BrokerTTL (Roadmap Phase 80): Vinaire's own identity and the one namespace
	// where the people who sign in through Keycloak get ServiceAccounts of their own (internal/oidcbroker). Nil/empty
	// when Vinaire doesn't run in a cluster or the namespace isn't configured.
	BrokerClientset kubernetes.Interface
	BrokerNamespace string
	BrokerTTL       time.Duration
	// GroupRolesEnabled (GROUP_ROLES_ENABLED, set by the chart's groupRoles.enabled; Roadmap Phase 127): the cluster has been told
	// Vinaire may bind the reader and viewer roles, so groups can become RoleBindings (internal/api/signin/grouproles.go).
	GroupRolesEnabled bool
	// RolePrefix (ROLE_PREFIX, set by the chart to its full name) is the prefix of the chart's ClusterRoles —
	// <prefix>-viewer, -installer, -node-admin, -rbac-admin, -lifecycle-admin, -admin — so the wizard can print
	// commands that name them. Empty outside the chart.
	RolePrefix string

	// Roadmap Phase 28: the Helm application catalog and release operations.
	// nil means "not configured" and the endpoints answer 503.
	Catalog  *helm.Catalog
	Releases *helm.Releases
	// Backup is the operator's backup configuration (Roadmap Phase 77b): the S3 targets dumps may go
	// to. nil means PVC targets only.
	Backup *backup.Config
	// InstallJobs runs Marketplace installs in the background so the UI can show progress.
	InstallJobs *helm.Jobs

	// Roadmap Phase 29: per-cluster GitOps mode and native sources. nil = off.
	GitOps *gitops.Manager

	// Roadmap Phase 47: sign-in through Keycloak, set up from the UI. AuthDocs is the
	// sealed document store (nil = unavailable); OIDCAllowInsecure lets the wizard
	// talk to an http:// Keycloak on loopback (local development only).
	AuthDocs          clusters.DocStore
	OIDCAllowInsecure bool
	signin            signin.State
	clusterState      clusteradmin.State
	// ConfigMaxStaleness (CONFIG_MAX_STALENESS, Roadmap VAI-07): how long the applied security settings may go without a
	// successful refresh before the replica refuses new sign-ins and reports not ready. 0: no limit (the default).
	ConfigMaxStaleness time.Duration
	// Roadmap Phase 116: what the reconcile loop shares with the handlers that change saved settings.
	cfgsync configSyncState
}

// ObservabilityConfig groups the optional observability-stack URLs
// (Roadmap Phase 16) NewHandler takes, since they're conceptually one unit
// distinct from the cluster registry/auth manager.
type ObservabilityConfig struct {
	PrometheusURL   string
	LokiURL         string
	AlertmanagerURL string
}

func NewHandler(registry *clusters.Registry, auth *authn.Manager, obs ObservabilityConfig) *Handler {
	return &Handler{
		Clusters:        registry,
		Auth:            auth,
		PrometheusURL:   obs.PrometheusURL,
		LokiURL:         obs.LokiURL,
		AlertmanagerURL: obs.AlertmanagerURL,
	}
}

// clusterHeader is how the frontend picks which configured cluster a
// request targets (Roadmap Phase 11). Empty/absent means "the default
// cluster" (the first one configured).
const clusterHeader = "X-Cluster"

// resolveRESTConfig picks the cluster.Entry this request targets and
// returns the *rest.Config the caller should use against it — authenticated
// as the caller's own logged-in identity outside ModeDisabled (Roadmap
// Phase 10 — see internal/clusters.Entry.RESTConfigForToken), not as the
// backend's own service account: authorization is therefore whatever the
// real Kubernetes API/RBAC decides on each call, not a separate app-level
// check here. It writes the response itself and returns ok=false on any
// failure (unknown cluster, unreachable cluster, or no session).
// resolveCluster and resolveDynamic both build their specific client type
// from this shared resolution so the cluster/auth logic lives in one place.
func (h *Handler) resolveRESTConfig(w http.ResponseWriter, r *http.Request) (*clusters.Entry, *rest.Config, bool) {
	name := r.Header.Get(clusterHeader)
	entry, ok := h.Clusters.Resolve(name)
	if !ok {
		respondError(w, http.StatusBadRequest, fmt.Sprintf("unknown cluster %q", name))
		return nil, nil, false
	}
	if entry == nil || entry.Clientset == nil {
		respondError(w, http.StatusServiceUnavailable, "kubernetes client unavailable")
		return nil, nil, false
	}

	sess, authenticated := authn.FromContext(r.Context())
	if !authenticated {
		respondError(w, http.StatusUnauthorized, "unauthenticated")
		return nil, nil, false
	}
	if h.Auth.Mode == authn.ModeDisabled {
		return entry, entry.RESTConfig, true
	}
	token, err := h.Auth.TokenForCluster(sess, entry.Name)
	if err != nil {
		// the session's credential was accepted by another cluster: never hand it to this one
		respondError(w, http.StatusForbidden, "this session is signed in to another cluster ("+sess.Cluster+") — sign in to this cluster to use it")
		return nil, nil, false
	}
	return entry, entry.RESTConfigForToken(token), true
}

// resolveCluster is resolveRESTConfig plus building a typed Kubernetes
// clientset from it. In ModeDisabled it reuses the Entry's own pre-built
// Clientset rather than constructing an equivalent new one.
func (h *Handler) resolveCluster(w http.ResponseWriter, r *http.Request) (*clusters.Entry, *kubernetes.Clientset, bool) {
	entry, _, clientset, ok := h.resolveClusterConfig(w, r)
	return entry, clientset, ok
}

// resolveClusterConfig is resolveCluster for the callers that also need the credential the client was made with.
func (h *Handler) resolveClusterConfig(w http.ResponseWriter, r *http.Request) (*clusters.Entry, *rest.Config, *kubernetes.Clientset, bool) {
	entry, cfg, ok := h.resolveRESTConfig(w, r)
	if !ok {
		return nil, nil, nil, false
	}
	if h.Auth.Mode == authn.ModeDisabled {
		return entry, cfg, entry.Clientset, true
	}

	clientset, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to build kubernetes client: "+err.Error())
		return nil, nil, nil, false
	}
	return entry, cfg, clientset, true
}

// resolveDynamic is resolveRESTConfig plus building the dynamic and
// apiextensions clients Phase 15's generic CRD viewer needs — there's no
// typed Go struct for an arbitrary CRD instance, so these clients work in
// unstructured data instead of the typed clientset every other handler
// uses.
func (h *Handler) resolveDynamic(w http.ResponseWriter, r *http.Request) (dynamic.Interface, *apiextensionsclientset.Clientset, bool) {
	_, cfg, ok := h.resolveRESTConfig(w, r)
	if !ok {
		return nil, nil, false
	}

	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to build dynamic client: "+err.Error())
		return nil, nil, false
	}
	apiext, err := apiextensionsclientset.NewForConfig(cfg)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to build apiextensions client: "+err.Error())
		return nil, nil, false
	}
	return dyn, apiext, true
}

func (h *Handler) Pods(w http.ResponseWriter, r *http.Request) {
	entry, cfg, clientset, ok := h.resolveClusterConfig(w, r)
	if !ok {
		return
	}
	namespace := r.URL.Query().Get("namespace")

	pods, err := h.listPods(r.Context(), entry, cfg, clientset, namespace)
	if err != nil {
		respondK8sError(w, err)
		return
	}

	rows := make([]WorkloadRow, 0, len(pods))
	for _, pod := range pods {
		rows = append(rows, PodRow(*pod))
	}
	respondJSON(w, rows)
}

func (h *Handler) Deployments(w http.ResponseWriter, r *http.Request) {
	_, clientset, ok := h.resolveCluster(w, r)
	if !ok {
		return
	}
	namespace := r.URL.Query().Get("namespace")

	deployments, err := k8s.ListDeployments(r.Context(), clientset, namespace)
	if err != nil {
		respondK8sError(w, err)
		return
	}

	rows := make([]WorkloadRow, 0, len(deployments))
	for _, d := range deployments {
		rows = append(rows, DeploymentRow(d))
	}
	respondJSON(w, rows)
}

func (h *Handler) StatefulSets(w http.ResponseWriter, r *http.Request) {
	_, clientset, ok := h.resolveCluster(w, r)
	if !ok {
		return
	}
	namespace := r.URL.Query().Get("namespace")

	sets, err := k8s.ListStatefulSets(r.Context(), clientset, namespace)
	if err != nil {
		respondK8sError(w, err)
		return
	}

	rows := make([]WorkloadRow, 0, len(sets))
	for _, s := range sets {
		rows = append(rows, StatefulSetRow(s))
	}
	respondJSON(w, rows)
}

func (h *Handler) DaemonSets(w http.ResponseWriter, r *http.Request) {
	_, clientset, ok := h.resolveCluster(w, r)
	if !ok {
		return
	}
	namespace := r.URL.Query().Get("namespace")

	sets, err := k8s.ListDaemonSets(r.Context(), clientset, namespace)
	if err != nil {
		respondK8sError(w, err)
		return
	}

	rows := make([]WorkloadRow, 0, len(sets))
	for _, ds := range sets {
		rows = append(rows, DaemonSetRow(ds))
	}
	respondJSON(w, rows)
}

func (h *Handler) Jobs(w http.ResponseWriter, r *http.Request) {
	_, clientset, ok := h.resolveCluster(w, r)
	if !ok {
		return
	}
	namespace := r.URL.Query().Get("namespace")

	jobs, err := k8s.ListJobs(r.Context(), clientset, namespace)
	if err != nil {
		respondK8sError(w, err)
		return
	}

	rows := make([]WorkloadRow, 0, len(jobs))
	for _, j := range jobs {
		rows = append(rows, JobRow(j))
	}
	respondJSON(w, rows)
}
