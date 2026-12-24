# A minimal ClusterRole for Vinaire

Part of [AGENTS.md](../../AGENTS.md): the text here is a rule, exactly as if it stood there. Read it before you change what it describes.
Words like "above" refer to the order these texts had in AGENTS.md before Roadmap Phase 145.

### Example: a minimal ClusterRole for Vinaire (not cluster-admin)

Since Phase 10 makes the *caller's own* RBAC the only authorization check,
whoever logs in needs a real RBAC binding — pasting a token for a
ServiceAccount with no role bound to it just gets `403` on everything. This
mirrors what `internal/api`'s handlers actually call — read-only, matching
this file's core rule, plus the three write verbs Phase 9 allows:

```yaml
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  name: vinaire-viewer
rules:
  - apiGroups: ["", "apps", "batch", "networking.k8s.io"]
    resources:
      [
        "pods",
        "deployments",
        "statefulsets",
        "daemonsets",
        "jobs",
        "configmaps",
        "secrets",
        "services",
        "endpoints",
        "ingresses",
        "ingressclasses",
        "networkpolicies",
        "cronjobs",
        "events",
        "replicasets",
        "serviceaccounts",
        "persistentvolumeclaims",
        "persistentvolumes",
        "nodes",
        # Phase 27's Namespaces page.
        "namespaces",
        "resourcequotas",
        "limitranges",
      ]
    verbs: ["get", "list", "watch"]
  # metrics-server's aggregated API (Phase 3's Pod CPU/Memory gauges, the
  # Dashboard's cluster-wide usage, and Phase 19's per-node usage) is a
  # separate API group from core Pods/Nodes above — granting "pods"/"nodes"
  # doesn't imply this. Every metrics call already degrades to "unavailable"
  # rather than failing outright, so a missing grant here silently shows "—"
  # everywhere instead of an obvious error — easy to miss.
  - apiGroups: ["metrics.k8s.io"]
    resources: ["pods", "nodes"]
    verbs: ["get", "list"]
  # pods/log and pods/exec are separate RBAC subresources — granting
  # "pods" above does NOT imply either of these. Without this block, Pod
  # detail's Logs/Terminal tabs open a WebSocket that connects fine and
  # then immediately gets a 403 from the Kubernetes API itself, which
  # looks like a Vinaire bug rather than a missing RBAC grant.
  - apiGroups: [""]
    resources: ["pods/log"]
    verbs: ["get"]
  - apiGroups: [""]
    resources: ["pods/exec"]
    verbs: ["create"]
  # Phase 26's Forward port: also a separate subresource, and a read-style
  # access path (nothing is mutated) — but it reaches inside a pod, so it's
  # granted explicitly. Omit it to disable the feature for this identity.
  - apiGroups: [""]
    resources: ["pods/portforward"]
    verbs: ["create"]
  # Phase 45: history search reaches Loki through the API server's service proxy,
  # as the caller — only for Loki's own Services. The API server authorizes a service proxy
  # by "scheme:service:port" (what Vinaire asks for), so that is what resourceNames lists.
  - apiGroups: [""]
    resources: ["services/proxy"]
    resourceNames: ["http:loki:3100", "http:loki-gateway:80", "http:loki-read:3100", "http:loki-query-frontend:3100"]
    verbs: ["get"]
  # Phase 37: metrics are read from the Prometheus found in the cluster the same
  # way — as the caller, through the service proxy, for Prometheus's own names only.
  - apiGroups: [""]
    resources: ["services/proxy"]
    resourceNames: ["http:prometheus-server:80", "http:prometheus:9090", "http:prometheus-operated:9090", "http:kube-prometheus-stack-prometheus:9090", "http:vmsingle:8429", "http:prometheus-alertmanager:9093", "http:alertmanager:9093", "http:kube-prometheus-stack-alertmanager:9093"]
    verbs: ["get"]
  - apiGroups: ["storage.k8s.io"]
    resources: ["storageclasses"]
    verbs: ["get", "list", "watch"]
  - apiGroups: ["rbac.authorization.k8s.io"]
    resources: ["roles", "rolebindings", "clusterroles", "clusterrolebindings"]
    verbs: ["get", "list", "watch"]
  - apiGroups: ["gateway.networking.k8s.io"]
    resources: ["gateways", "httproutes"]
    verbs: ["get", "list", "watch"]
  - apiGroups: ["apiextensions.k8s.io"]
    resources: ["customresourcedefinitions"]
    verbs: ["get", "list", "watch"]
  # Phase 15's generic CRD viewer can only list a CRD's *instances* if this
  # role also grants read on that CRD's own API group — there's no way to
  # grant this generically without a full apiGroups: ["*"] wildcard, which
  # would cross the "not cluster-admin" line this file draws elsewhere. List
  # the actual groups installed on your cluster here instead (this example:
  # a k3d dev cluster with Traefik Hub, Gateway API, and k3s/Helm-controller
  # CRDs) and add more as new CRDs show up — the Custom Resources page will
  # 403 on any CRD instance whose group isn't listed here, same as any other
  # RBAC gap.
  - apiGroups: ["hub.traefik.io", "traefik.io", "helm.cattle.io", "k3s.cattle.io"]
    resources: ["*"]
    verbs: ["get", "list", "watch"]
  # Phase 9's three write actions (restart/delete/rollback all patch or
  # delete the Deployment object itself) plus Phase 33's Pause/Resume
  # (also a plain Deployment patch) — omit this whole block for a
  # read-only login.
  - apiGroups: ["apps"]
    resources: ["deployments"]
    verbs: ["patch", "delete"]
  # Phase 33's Scale control — a separate subresource from "deployments"/
  # "statefulsets" above, needs its own grant (the same way pods/log and
  # pods/exec are separate from "pods" earlier in this file).
  - apiGroups: ["apps"]
    resources: ["deployments/scale", "statefulsets/scale"]
    verbs: ["get", "update"]
  # Phase 33's pod-level Delete (owned pods: effectively a restart once
  # the controller recreates them; bare pods: gone for good).
  - apiGroups: [""]
    resources: ["pods"]
    verbs: ["delete"]
  # Phase 28's Marketplace: Helm keeps each release as a Secret
  # (type helm.sh/release.v1) in the release's namespace, so installing,
  # upgrading, rolling back and uninstalling need these on Secrets — on top of
  # whatever the chart itself creates (Deployments, Services, ClusterRoles,
  # CRDs...), which is the caller's RBAC too. Listing releases needs the
  # cluster-wide list on Secrets already granted above. Omit for a catalog that
  # can browse but not install.
  - apiGroups: [""]
    resources: ["secrets"]
    verbs: ["create", "update", "delete"]
  # Phase 36: permission to change Vinaire ITSELF. These resources don't exist in
  # the cluster — they are names for the permission, asked with a
  # SelfSubjectAccessReview as the caller. The chart creates this role unbound
  # (<fullname>-admin); bind it to whoever administers Vinaire. It is NOT cluster
  # admin and grants nothing inside Kubernetes: bind it IN ADDITION to the viewer
  # role (and to <fullname>-installer to install charts), never instead of them.
  - apiGroups: ["vinaire.io"]
    resources: ["clusters", "gitops"]
    verbs: ["create", "update", "delete"]
  # Roadmap Phase 42: reading the audit log (the audit viewer).
  - apiGroups: ["vinaire.io"]
    resources: ["audit"]
    verbs: ["get"]
  # Roadmap Phase 47: setting up sign-in through Keycloak from the UI.
  - apiGroups: ["vinaire.io"]
    resources: ["auth"]
    verbs: ["get", "create", "update", "delete"]
  # Phase 29's Argo CD mode: listing Applications needs read on them (grant
  # the group like any other CRD above), "Sync now" a patch. Native mode needs
  # nothing here — it applies as the source's own ServiceAccount.
  - apiGroups: ["argoproj.io"]
    resources: ["applications"]
    verbs: ["patch"]
  # Phase 40's node lifecycle (cordon/drain/labels/taints/delete node) — the chart
  # ships this as the separate <fullname>-node-admin role.
  - apiGroups: [""]
    resources: ["nodes"]
    verbs: ["patch", "delete"]
  - apiGroups: [""]
    resources: ["pods/eviction"]
    verbs: ["create"]
  # Phase 44's RBAC management — the chart ships this as <fullname>-rbac-admin.
  - apiGroups: ["rbac.authorization.k8s.io"]
    resources: ["rolebindings", "clusterrolebindings"]
    verbs: ["create", "delete"]
  - apiGroups: ["authorization.k8s.io"]
    resources: ["subjectaccessreviews"]
    verbs: ["create"]
  # Phase 27's namespace delete — irreversible and cascading; omit unless
  # this identity should be able to remove whole namespaces.
  - apiGroups: [""]
    resources: ["namespaces"]
    verbs: ["delete"]
  # Phase 30's "Add node": the gate is a SelfSubjectAccessReview for `create`
  # on `nodes` — omit it and the Add node dialog returns a 403. (Joining a
  # node doesn't call this API itself — the node registers on its own — so
  # this grant is purely "may this identity grow the cluster".)
  - apiGroups: [""]
    resources: ["nodes"]
    verbs: ["create"]
  # Phase 25's generic YAML create/update. Vinaire imposes no allowlist of
  # its own here — grant only the kinds this identity should be able to
  # write; anything not granted returns a real 403. Example: Deployments
  # and ConfigMaps only. (Secrets `create`/`update` here also allows the
  # "+ Create" Secret template — omit it if that's not wanted.)
  - apiGroups: ["apps"]
    resources: ["deployments"]
    verbs: ["create", "update"]
  - apiGroups: [""]
    resources: ["configmaps"]
    verbs: ["create", "update"]
```

Bind it cluster-wide or to a single namespace (`RoleBinding` instead of
`ClusterRoleBinding`, same `roleRef`) depending on how much of the cluster
that identity should see — Vinaire enforces nothing beyond what the binding
already grants. Then create a ServiceAccount and a **bounded-duration**
token to paste into Vinaire's login screen:

```bash
kubectl create serviceaccount vinaire-viewer -n <namespace>
kubectl create clusterrolebinding vinaire-viewer \
  --clusterrole=vinaire-viewer --serviceaccount=<namespace>:vinaire-viewer
kubectl create token vinaire-viewer -n <namespace> --duration=1h
```

`--duration` directly sets the session's own TTL (Phase 10 reads it from
the token's `exp` claim) — don't hand out tokens with no expiry for
anything but a throwaway local test.
