# Authentication and multi-cluster

Part of [AGENTS.md](../../AGENTS.md): the text here is a rule, exactly as if it stood there. Read it before you change what it describes.
Words like "above" refer to the order these texts had in AGENTS.md before Roadmap Phase 145.

## Authentication (Phase 10) and multi-cluster (Phase 11)

Every `/api/v1/*` request (except `/api/v1/auth/*` itself) requires a
session — `internal/authn.Manager.Middleware` reads an opaque, HttpOnly
`vinaire_session` cookie, looks it up in a server-side session store, and
attaches the resulting identity's real Kubernetes bearer token to the
request context. `AUTH_MODE` selects how that identity was established:
- `"token"` (default): `POST /api/v1/auth/login` takes a pasted Kubernetes
  ServiceAccount token directly; the session's TTL is read from the
  token's own JWT `exp` claim.
- `"oidc"`: a real Authorization Code + PKCE flow against Keycloak (or any
  OIDC provider) — entirely server-side in this Go process
  (`internal/authn/oidc.go`), never in the frontend. See `/keycloak` at the
  repo root for the dev instance.
- `"disabled"`: no login at all (local k3d dev only) — every request uses
  the backend's own kubeconfig-derived credentials, like every phase before
  Phase 10.

There is no separate app-level policy layer (no group→namespace allow-list
in this codebase) — with **one deliberate, narrow exception** (Phase 36): changes to
Vinaire's *own* state (add/remove/import/discover a cluster, change its type, GitOps mode
and sources, SSH cluster create/import) aren't Kubernetes actions, so no Kubernetes RBAC
rule covers them. They are gated by `Handler.requireVinaireRight`, which keeps the same
philosophy: it asks the cluster, with a `SelfSubjectAccessReview` **as the caller**, whether
they may `create`/`update`/`delete` the virtual resources `clusters.vinaire.io` /
`gitops.vinaire.io` on the registry's default cluster (the chart ships an unbound
`<fullname>-admin` ClusterRole). Any new handler that changes Vinaire's own
configuration MUST call it first (a test lists every gated handler). Reading the audit
log (`GET /api/v1/audit`, Roadmap Phase 42) is gated the same way — it shows every
user's activity — by `get` on `audit.vinaire.io`. Otherwise:
`internal/clusters.Entry.ClientsetForToken` builds a
per-request Kubernetes clientset authenticated as the caller's own
token/identity, so **the target cluster's real RBAC is what decides**
what a request can do — an unauthorized call gets a real `403`/`401` back
from the Kubernetes API itself (`respond.K8sError` in `internal/api/respond` maps that to
the right HTTP status), the same as `kubectl` would show. Adding an
app-level permission check on top of that is the kind of change that
should be raised first, same spirit as the core rule above.

Multi-cluster (Phase 11) lives in `internal/clusters` (`Registry`/`Entry`
per configured kubeconfig context, via `CLUSTER_CONTEXTS`). Every handler
resolves its target cluster from the `X-Cluster` request header (or the
first configured cluster if absent) before doing anything else — see
`Handler.resolveCluster`.

With `CLUSTER_CONTEXTS` unset (single-cluster mode), the one cluster's
display name in Vinaire's own UI comes from `CLUSTER_NAME` if set,
otherwise the resolved kubeconfig's current-context name (meaningless when
running in-cluster, where there's no kubeconfig file to read at all), and
only falls back to the literal word `"default"` if neither is available —
see `k8s.CurrentContextName` and `main.go`'s `buildClusterRegistry`.
Kubernetes has no self-reported cluster name the API exposes, so
`CLUSTER_NAME` is the only way to get something meaningful for a real
in-cluster deployment; the Helm chart (Phase 21) defaults it to the
release name.

**Cluster management via the web UI** extends this: `Registry` is no
longer populated once at startup and left read-only — `AddDynamic`/
`Remove` let a cluster be added or removed while the app is serving
traffic (guarded by `Registry`'s own mutex), each triggering a lifecycle
hook `main.go` wires up to start/stop that cluster's live-update informers
(`internal/stream.HubRegistry`, itself mutex-guarded for the same reason).
A cluster added this way (`POST /api/v1/clusters` — name + server URL +
bearer token + optional CA cert, from the Settings page) is durably
persisted via `internal/clusters.Store`, a Secret (`vinaire-clusters`) in
this backend's own namespace, written with its own in-cluster identity —
see the core rule above for the RBAC this needs. `Store` is only
constructed when the backend detects it's actually running in-cluster
(`clusters.NewStore`); outside a cluster, `Handler.ClusterStore` is `nil`
and `AddCluster`/`RemoveCluster` report themselves unavailable (503) rather
than pretending to work with nowhere to persist to. `Entry.Removable`
distinguishes an env-var-configured cluster (`false`, the Settings page
won't offer to remove it — it would just reappear on the next restart)
from one added dynamically (`true`, whether just added or restored from
`Store` at startup).
