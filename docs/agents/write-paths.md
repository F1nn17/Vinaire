# Write paths

Part of [AGENTS.md](../../AGENTS.md): the text here is a rule, exactly as if it stood there. Read it before you change what it describes.
Words like "above" refer to the order these texts had in AGENTS.md before Roadmap Phase 145.

**What's actually allowed to write, today** — and nothing beyond this list:
- `POST /api/v1/deployments/{namespace}/{name}/restart` — annotation patch
  (`kubectl rollout restart`'s mechanism).
- `DELETE /api/v1/deployments/{namespace}/{name}` — a plain `Delete()`.
- `POST /api/v1/deployments/{namespace}/{name}/rollback` — patches
  `spec.template` from a prior revision's ReplicaSet.
- `POST /api/v1/deployments/{namespace}/{name}/scale` and
  `POST /api/v1/statefulsets/{namespace}/{name}/scale` (Roadmap Phase 33)
  — via the Scale subresource (`UpdateScale`), not a direct `spec.replicas`
  patch.
- `POST /api/v1/deployments/{namespace}/{name}/pause` /
  `.../resume` (Phase 33) — patches `spec.paused`
  (`kubectl rollout pause`/`resume`'s mechanism).
- Node lifecycle (Roadmap Phase 40, `internal/k8s/node_actions.go`,
  `internal/api/nodes/actions.go`) — all as the caller, each audited:
  `POST /api/v1/nodes/{name}/cordon` and `/uncordon` (merge patch of
  `spec.unschedulable`); `POST /api/v1/nodes/{name}/drain` (cordon, then pods
  evicted through the **Eviction API**, so PodDisruptionBudgets are honoured —
  a pod a budget protects is retried ≤ 75 s and reported as *pending*, never
  deleted instead; DaemonSet and mirror pods are skipped; pods with no controller
  need `evictUnmanaged` and pods with an emptyDir need `deleteLocalData`, the
  analogues of kubectl's `--force` / `--delete-emptydir-data`; the body must
  repeat the node's name; audited `drain-node` with counts);
  `PUT /api/v1/nodes/{name}/labels` (set/remove in one merge patch; keys and values
  validated, `kubernetes.io/hostname` refused); `PUT /api/v1/nodes/{name}/taints`
  (the whole list, replaced under the resourceVersion it was read at; key/value/effect
  validated); `DELETE /api/v1/nodes/{name}` (the Node *object* only — the body must
  repeat the name; the machine and kubelet are untouched). `GET
  .../drain-plan` is a read. Audited `cordon-node`, `uncordon-node`, `drain-node`,
  `label-node`, `taint-node`, `delete-node`. The chart ships these rights as the
  separate, unbound `<fullname>-node-admin` role (nodes get/list/watch/patch/delete,
  pods get/list, `pods/eviction` create) — not folded into viewer.
- RBAC bindings (Roadmap Phase 44, `internal/api/rbac_actions.go`,
  `internal/k8s/rbac_actions.go`) — as the caller, audited: `POST
  /api/v1/rbac/bindings` creates a **RoleBinding** or **ClusterRoleBinding** to a
  User, Group or ServiceAccount; `DELETE /api/v1/rbac/rolebindings/{namespace}/{name}`
  and `.../clusterrolebindings/{name}` remove one. **Vinaire never creates or edits a
  Role or ClusterRole** — it hands out permissions that already exist, it can't invent
  new ones. Guard rails: a cluster-wide grant needs the role's name typed
  (`confirmName`) and may only name a ClusterRole; names, subjects and namespaces are
  strictly validated; created bindings carry `app.kubernetes.io/managed-by: vinaire`
  and a `vinaire.io/created-by` annotation; deletes need the binding's name typed and
  refuse `system:*` and `cluster-admin`; and because every call is the caller's own,
  **Kubernetes' escalation check applies** (you can't bind a role with rights you lack
  unless the cluster gave you `bind` on it — the chart's `-rbac-admin` role grants
  `bind` only for the chart's `-reader` and `-viewer` roles; `-installer`/`-admin` cluster-wide are cluster-admin-equivalent, so they are
  handed out with `kubectl`). `POST /api/v1/rbac/check` (a
  SubjectAccessReview) and `GET /api/v1/rbac/subject` are reads. Audited
  `rbac-bind`, `rbac-bind-failed`, `rbac-unbind`.
- `DELETE /api/v1/statefulsets/{namespace}/{name}`, `DELETE /api/v1/daemonsets/{namespace}/{name}` and
  `DELETE /api/v1/jobs/{namespace}/{name}` (owner's decision of 2026-10-09, so that the multi-select and the
  Delete button work on every Workloads tab, not only Deployments and Pods) — a plain `Delete()` as the caller, with
  **background propagation** (the pods are removed by the garbage collector, as with `kubectl delete`; a Job needs it
  spelled out because client-go's default for batch/v1 orphans them). A StatefulSet's volume claims stay. Names are
  validated, each call is audited (`delete-statefulset`/`delete-daemonset`/`delete-job`), and the UI's bulk run makes
  the user type the number of objects. The chart's `-installer` role grants these verbs; `-viewer` does not.
- "Install from an image" (Roadmap Phase 67, `frontend/src/lib/images/presets.ts`, `app/(shell)/marketplace/image`) adds **no
  write path**: the page builds a StatefulSet, a Secret and a Service and creates them one by one through the generic YAML create
  above, as the caller. Rules to keep: the presets name only the publishers' official images; every typed value is validated by a
  pattern before it reaches YAML; passwords are generated in the browser, written only into the Secret and never put in an
  environment value or shown in the preview; the Secret and the Service carry an `ownerReference` to the StatefulSet. The tag list
  (`GET /api/v1/images/tags`, `internal/imagetags`) is a read of two fixed public registries (Docker Hub, quay.io) through
  `internal/netguard`: the request names an image checked against a strict pattern, never a URL or a host, and a `next` link in a
  registry's answer is followed only if it stays on that registry.
- "Publish a Service outside" (Routing page, `frontend/src/components/network/PublishServiceModal.tsx`) adds **no write path**:
  it builds one more Service (NodePort or LoadBalancer, same selector and ports as an existing Service, never touching that one)
  and creates it through the generic YAML create above, as the caller.
- `DELETE /api/v1/services/{namespace}/{name}` and `DELETE /api/v1/ingresses/{namespace}/{name}` (owner's decision of
  2026-10-10, so that Services & Ingress has a multi-select and a Delete like the workload lists) — plain `Delete()` calls as the
  caller (`internal/api/workload_delete.go`); names validated, system namespaces refused, and so is the `kubernetes` Service of
  `default`. Audited as `delete-service` / `delete-ingress`. Editing needs no endpoint of its own: a row opens the generic
  resource page whose YAML tab uses Phase 25's apply. The chart's `-installer` role grants the verbs; `-viewer` does not.
- `DELETE /api/v1/secrets/{namespace}/{name}` (owner's decision of 2026-10-09, so that what an uninstalled chart
  leaves behind — a database's password Secret — can be removed) — a plain `Delete()` on one Secret, as the caller
  (`internal/api/secrets.go`). The body must repeat the Secret's name (`{"confirmName": ...}`), `kube-system`/
  `kube-public`/`kube-node-lease` are refused, and so is a Helm release record (type `helm.sh/release.v1`, `409`: deleting
  it makes Helm forget a release that is still running — uninstall it instead). Audited as `delete-secret` (namespace,
  name, type — never a value). The chart's `-installer` role grants the verb; `-viewer` does not.
- `DELETE /api/v1/pods/{namespace}/{name}` (Phase 33) — a plain `Delete()`
  on the Pod itself (not the Deployment). If the pod has a controller
  (`OwnerReferences` non-empty), the controller recreates it — effectively
  a restart; a bare pod is gone for good. The frontend tells the two cases
  apart (`PodDetailResponse.HasController`) and shows "Restart" vs.
  "Delete" accordingly — the backend's `Delete()` call is identical either
  way.
- `DELETE /api/v1/pvcs/{namespace}/{name}` (owner's decision of 2026-10-09, so that the volume claims
  Helm leaves behind after an uninstall or a rolled-back install can be removed) — a plain `Delete()` on one
  PersistentVolumeClaim, as the caller. Irreversible (with the usual `Delete` reclaim policy the data goes
  with the claim), so, in `internal/api/storage.go`: the body must repeat the claim's name
  (`{"confirmName": ...}` — the UI makes the user type it), `kube-system`/`kube-public`/`kube-node-lease`
  are refused, and a claim that a pod still mounts is refused with `409` naming the pods. Audited as
  `delete-pvc` (namespace, name, the PersistentVolume and the class — never anything from inside the
  volume). The chart's `-installer` role grants the verb; `-viewer` does not.
- Measuring a volume claim (owner's decision of 2026-12-23, Phase 133; `internal/api/pvc_usage.go`, `internal/k8s/pvc_usage.go`):
  `POST /api/v1/pvcs/{namespace}/{name}/usage` changes nothing, but it **runs a command in a pod**: the fixed `timeout 90 du -s -k -x -- <mount path>` (plain `du …` where the image has
  no usable `timeout`; owner's decision of 2026-12-24) (never a shell, nothing from the request but the claim's name) in a running pod that already mounts the claim, as the caller
  (`pods/exec`), only when a person clicks — never on a schedule or for the Overview card. System namespaces refused, two at a time, 90 s,
  audited `measure-pvc`. Closing the stream does **not** kill `du` (checked on k3s), which is why `timeout` stops it in the pod: one measurement per claim, and after one that was
  given up on the claim is held back for 10 minutes (`claimGate`). Don't add another command or run it automatically without a new decision.
- `POST /api/v1/resources`, `PUT /api/v1/resources`, and the non-mutating
  `POST /api/v1/resources/dry-run` (Roadmap Phase 25) — generic YAML
  create/update for **any kind the cluster serves** (dynamic client), used
  by the Monaco editor on every detail page's YAML tab and by the "+ Create"
  buttons. This is the deliberately broadest write in this list, approved by
  the project owner as "everything Vinaire can see" rather than an allowlist;
  what actually limits it is the caller's own Kubernetes RBAC (an
  ungranted `create`/`update` comes back as a real 403). Guard rails, all in
  `internal/api/apply.go` / `internal/k8s/apply.go`: exactly one YAML
  document, 1 MiB body cap, strict field validation (a typo'd field is
  rejected, not silently dropped), always a server-side dry-run before the
  real write, a real update must carry the `resourceVersion` the reviewed
  diff was computed against (409 if the object changed since), Secret values
  are redacted from the diff response, and every real write is audited as
  `apply-create`/`apply-update` with kind/apiVersion.
- `DELETE /api/v1/namespaces/{name}` (Roadmap Phase 27) — a plain
  `Delete()` on a Namespace, which cascades to everything inside it and
  can't be undone. Guard rails in `internal/api/namespaces.go`: the request
  body must repeat the namespace's name (`{"confirmName": ...}` — the UI
  makes the user type it), and `default`/`kube-system`/`kube-public`/
  `kube-node-lease` are refused outright. Everything else on the Namespaces
  page — creating a namespace, adding or editing its ResourceQuota/
  LimitRange — deliberately goes through Phase 25's generic YAML apply
  above rather than getting duplicate write endpoints. Audited as
  `delete-namespace`.
- Cluster management (Roadmap Phases 24 and 34, `internal/api/clusteradmin`) — Vinaire managing **its
  own** registry of clusters, not a write to any browsed cluster:
  `POST /api/v1/clusters` (server + token), `POST
  /api/v1/clusters/import-kubeconfig`, `POST /api/v1/clusters/add-discovered`,
  `POST /api/v1/clusters/import-ssh`, `POST /api/v1/clusters/create-ssh`,
  `PUT /api/v1/clusters/{name}/type` and `DELETE /api/v1/clusters/{name}`.
  Removing a cluster only removes Vinaire's registration of it — never touches
  the cluster. Rules: nothing is stored until Vinaire has actually connected
  to the cluster; the registry is sealed with AES-256-GCM before it reaches a
  Secret or a file (`internal/clusters/crypto.go`), the key coming from
  `CLUSTER_STORE_KEY`, else a separate Secret `vinaire-clusters-key`
  (in-cluster) or a 0600 `store.key` in `VINAIRE_DATA_DIR` (a home server) —
  and an in-cluster install without access to that key Secret still works but
  **warns loudly and stores unencrypted**, so check the logs after upgrading
  the Role; a kubeconfig is parsed by `ParseKubeconfig`, which keeps **only the
  chosen context**, accepts only inline certificate/token data, and **refuses
  `exec`/`auth-provider` plugins (they'd run commands on the Vinaire host),
  file references, proxy-url and non-https or link-local servers** — don't
  loosen any of that; the same cluster under two names is refused by comparing
  the `kube-system` namespace UID; adds are audited as `add_cluster` with
  server/type/origin, never a credential. The SSH modes follow the Phase 30
  rules below (HTTPS only, host-key pinning, in-memory credentials, caller
  needs RBAC `create` on `nodes`, audited as `provision-cluster*`).
  Where the registry lives: a Secret when Vinaire runs in-cluster, an encrypted
  file when `VINAIRE_DATA_DIR` is set, otherwise cluster management is
  unavailable (503) since there is nowhere to persist to.
- Helm releases (Roadmap Phase 28) — `POST /api/v1/catalog/install`,
  `POST /api/v1/catalog/releases/{namespace}/{name}/upgrade`,
  `POST .../rollback` and `DELETE /api/v1/catalog/releases/{namespace}/{name}`,
  all through the Helm SDK (`internal/helm`, `internal/api/catalog`), never
  by shelling out to `helm`. A chart can create **any** kind of object, so this
  is as broad as Phase 25's generic apply, and it is bounded the same way: Helm
  is handed the **caller's own** `*rest.Config` (`resolveRESTConfig`), so the
  cluster's RBAC decides what a chart may create — Vinaire's own ServiceAccount
  is never used for it, and it must stay that way (otherwise anyone who can open
  the Marketplace could install a ClusterRole with Vinaire's rights). Guard
  rails: the repositories come only from `catalog.json` / `CATALOG_CONFIG`
  (https, no credentials) — **a request can never name a repository or a chart
  URL**; the catalog's HTTP client refuses loopback/link-local/multicast
  addresses (checked on the connected address, so DNS can't redirect it), never
  follows a redirect out of https, and caps index (48 MiB) and chart (32 MiB)
  sizes; a chart is used only if its download matches the **sha256 in the
  repository index** (no digest, no install); library charts are refused;
  an `oci://` source (a container registry) is bound by the same rules — TLS
  only, **anonymous only**, the chart layer's size is checked from the manifest
  before a byte of it is downloaded and `oras-go` verifies the bytes against
  the manifest's sha256 — and it is read with `oras-go` directly, **not with
  Helm's registry client**, because that one falls back to the Docker
  credentials of the machine Vinaire runs on; an OCI source must list its
  charts explicitly (the catalog never enumerates a registry);
  uninstall needs `{"confirmName": ...}` repeating the release name; upgrade
  refuses to swap in a different chart; every action is audited as
  `helm-install`/`helm-upgrade`/`helm-rollback`/`helm-uninstall` (and `-failed`,
  since a failed install can leave objects behind) with repo/chart/version/
  namespace/release — **never the values**, which can hold passwords. Reading a
  release's values (`GET .../values`, needed to pre-fill an upgrade) is audited as
  `helm-reveal-values`, the same way a Secret reveal is. The release list never
  carries values or the manifest. Helm keeps a release as a Secret in its
  namespace, so the caller needs Secret access there. **Volume claims (Roadmap Phase 172,
  `internal/helm/claims.go`, `internal/scaledown`):** an upgrade or rollback that removes pods of a StatefulSet with
  `whenScaled: Delete` (now or in the same change), or drops one with `whenDeleted: Delete` from the release, and an
  uninstall of a release with such a one, is refused (`409`, audited `helm-upgrade-refused` / `helm-rollback-refused` /
  `helm-uninstall-refused`, nothing written) unless the request carries `confirmClaimDeletion`; a StatefulSet that cannot
  be read as the caller refuses the change too. The upgrade's check runs as Helm's post-renderer, on the manifest that
  is about to be applied — keep it there. An install job's rollback never confirms: it leaves such a release installed.
  **The same rule holds for the other StatefulSet writes** (`internal/api`): delete (`whenDeleted: Delete`,
  `delete-statefulset-refused`), scale (`scale-refused`) and the generic YAML update (`apply-update-refused`, fewer
  replicas or a moved `spec.ordinals.start`) each look as the caller first, refuse what they cannot check and take the
  same `confirmClaimDeletion` (a confirmed delete or scale skips the look and is decided by the caller's own RBAC, by
  design: no `get` on StatefulSets is needed for it). A new write that can delete or shrink a StatefulSet asks `internal/scaledown` too. Around the install:
  - `POST /api/v1/catalog/install/preflight` renders the chart **client-side**
    and asks the cluster, with a `SelfSubjectAccessReview` **as the caller**,
    whether they may `get`/`create` every kind it contains — nothing is written.
    Every install path (direct and background) runs it first and refuses to start
    when something is missing (audited `helm-install-refused`); a failure of the
    check itself doesn't block, the cluster's RBAC still decides.
  - `POST /api/v1/catalog/install-jobs`, `GET`/`DELETE .../install-jobs/{id}` run
    the *same* install in the background as the same caller, so the UI can show
    progress (download bytes/speed, checks, install, pods). A job is visible only
    to the identity that started it (`Session.OwnerKey`), capped per identity,
    forgotten 15 minutes after it ends; the outcome is audited exactly like a
    direct install (`helm-install`/`-failed`, `-refused`, `-cancelled`). A job can be
    cancelled at any stage (Roadmap Phase 60): before Helm starts that is all; once it is
    creating objects Helm is interrupted and — after a short settle, because Helm keeps
    applying in the background — **the job's own release is uninstalled** (`helm
    uninstall`, as the caller, audited `helm-install-rollback`/`-failed`); the same
    `DELETE` undoes an install that already failed after Helm began. Guard rails: the
    release name must have been free just before the install (otherwise the install
    fails and an existing release is never touched), and **Vinaire never deletes the
    namespace or the volume claims itself** — it reports them (`namespaceCreated`,
    `leftovers`) and the UI offers the existing, audited namespace delete (Phase 27,
    name typed). Pod rows are read as the caller.
  - **Install recipes** (Roadmap Phase 59, `internal/helm/recipes.json`, `CATALOG_RECIPES`): data that turns a
    few answers ("my own PostgreSQL", "publish via Ingress") into **values for the same chart being installed** — they
    install, create and name nothing themselves. Like the repositories they come only from Vinaire's data or the operator's
    file, **never from a request**, and are validated (a field that can reach YAML text must carry a pattern; a password is
    never a field — only the name of an existing Secret and a key). The checks around the install (what it will create,
    default StorageClass, IngressClass, Service endpoints, Secret key names) are reads as the caller; a Secret's values are
    never read for them. The volume claims left after an uninstall are listed and can be deleted one by one through
    `DELETE /api/v1/pvcs/…` (above).
  - A **deprecated** chart is hidden from search and refused on install unless the
    request carries `allowDeprecated` (the UI's explicit "install anyway").
  - `GET /api/v1/catalog/icons/{repo}/{chart}` serves a chart's icon so the browser
    never contacts the icon's host (the CSP allows images from Vinaire's own origin
    only). The URL is the one the repository's index names — a request can name a
    repository and a chart, never a URL — fetched through `netguard` (https only,
    guarded addresses), capped at 256 KiB, content-sniffed (a script-free SVG or a
    raster image, never the Content-Type header), served `nosniff` + sandboxed.
- GitOps (Roadmap Phase 29) — `PUT /api/v1/gitops/mode`, `POST
  /api/v1/gitops/sources`, `DELETE /api/v1/gitops/sources/{id}`, `POST
  /api/v1/gitops/sources/{id}/sync` and `POST
  /api/v1/gitops/argocd/applications/{namespace}/{name}/sync`
  (`internal/gitops`, `internal/api/gitops.go`). Two different things:
  - **Argo CD mode** only lists Applications and "Sync now" sets the
    Application's `operation` (a merge patch, what `argocd app sync` does) —
    **as the caller**, so the cluster's RBAC decides. Creating an Application
    goes through Phase 25's generic apply with a template; there is no endpoint
    of its own.
  - **Native mode** is the sensitive one: a background worker applies manifests
    from git with server-side apply (field manager `vinaire-gitops`) when
    **nobody is logged in**. It therefore must **never** use Vinaire's own
    identity (anyone who could create a source could then apply anything with
    Vinaire's rights) and cannot use the caller's short-lived token. Each source
    carries the token of a **ServiceAccount the user supplies**, which the
    cluster checks when the source is created (`SelfSubjectReview`; a
    cluster-admin token earns a warning on the source) — so the cluster's RBAC
    bounds what a repository can do. Rules to keep: it is **poll + apply only —
    no pruning** (an object removed from git stays in the cluster and is listed
    as "no longer in git"), no hooks, no health checks, no sync waves beyond
    "Namespaces, then CRDs, then the rest"; git is read with `go-git` **in
    memory** (shallow, one commit, only `*.yaml/*.yml/*.json` under the source's
    path, hidden directories skipped, bounded in files/size/objects) through the
    guarded HTTP client (`internal/netguard`: no loopback/link-local, https
    only; `GITOPS_ALLOW_INSECURE_GIT=true` is the dev-only opt-out, never on a
    real deployment) and a repository URL can't carry credentials, a query or a
    non-https scheme; the git token and the ServiceAccount token arrive in a POST
    body over a secure transport only (`requireSecureTransport`), live in
    `gitops.Secret` (prints `[REDACTED]`), are stored **sealed** in a document next
    to the cluster registry (`DocStore`; `AddSource` refuses to save tokens when
    the store is not encrypted) and are never returned by the API, logged or
    audited; "in sync" is decided by a server-side **dry-run** apply compared with
    the live object (not by resourceVersion — a dry-run never changes it);
    `force` ("take over fields other tools set") is off by default so a field
    changed by kubectl/another controller shows as a conflict rather than being
    overwritten; the cluster's mode must be `native` for a source to be added or
    to run. **Volume claims (Roadmap Phase 172):** a StatefulSet whose apply would delete claims (live against the
    server-side dry-run) is never applied by a scheduled sync (audited `gitops-claims-held`, once per commit and set) and
    by "Sync now" only with `confirmClaimDeletion` and the confirmed `revision`; without it the route answers `409`
    (`gitops-sync-refused`) and the worker writes nothing. `Applier.Apply` looks again right before the write, and what
    cannot be checked is not applied. Argo CD "Sync now" (same flag, `gitops-argocd-sync-refused`) asks when an
    out-of-sync StatefulSet has claim templates or cannot be read as the caller; Argo CD's automatic sync is out of
    Vinaire's hands. **Shared status (Roadmap Phase 176, `internal/gitops/shared.go`):** with several replicas each
    sync's result is written to the document `gitops-status` of Vinaire's own Secret (the existing get/update, sealed,
    version-checked, logged), so every replica shows the same. Display only: nothing is decided from it. It holds object
    names, states and fixed sentences — never a credential, a manifest's content or an error's own text — is bounded in
    size, and an old or unreadable one is shown as unknown, never as Synced. Audited as `gitops-mode`, `gitops-source-create` /
    `gitops-source-delete` (repo, revision, path, who it applies as — no
    tokens), `gitops-sync-now`, `gitops-argocd-sync`, and — from the background
    worker, as `gitops:<source>` or the person who clicked Sync now (with their
    stable identity and Kubernetes user) —
    `gitops-apply` with the commit and counts, only when something was applied
    or failed (not on every no-op poll). Creating/removing sources is, like the
    cluster registry, not gated by Kubernetes RBAC: Phase 36 should revisit it.
- Sign-in through Keycloak (Roadmap Phase 47, `internal/keycloak`, `internal/api/signin`)
  — Vinaire's **own** configuration again, plus **writes to a Keycloak** the operator
  names: `POST /api/v1/auth/keycloak/setup` takes a Keycloak administrator's
  credentials (in the POST body, over a secure transport only, wrapped in
  `keycloak.Secret`, used for **one token request** and never stored, logged, audited or
  returned) and creates — idempotently — a realm, a **confidential** OIDC client for
  Vinaire (authorization-code flow with PKCE; no password grant, no service account,
  redirect URI and web origin exactly Vinaire's own, never a wildcard; an existing
  *public* client is refused) and, optionally, a first user. The new client's secret is
  the one thing kept: sealed in the same store as the cluster registry
  (`auth-oidc` document), and **refused when the store is not encrypted**. Sign-in is
  then switched on **at run time** (`authn.Manager.ConfigureOIDC`, after OIDC discovery
  proves the realm and secret work) and again after a restart (`RestoreOIDC`); pasting a
  token stays open as the way back unless the administrator turns it off
  (`PUT .../token-login` — refused while OIDC is off, so nobody can lock everyone out);
  `DELETE /api/v1/auth/keycloak` forgets Vinaire's side only and never touches Keycloak.
  Every handler calls `requireVinaireRight` on the virtual resource `auth.vinaire.io`
  (`get`/`create`/`update`/`delete`, in the chart's `-admin` role). The Keycloak URL comes
  from the request, so it is held to the guarded HTTP client (`internal/netguard`: https,
  no loopback/link-local; `OIDC_ALLOW_INSECURE=true` is the dev-only opt-out, never on a
  real deployment) — which is also what OIDC discovery, the token exchange and key
  fetches use. **Home server without a certificate** (owner's decision of 2026-10-21, Roadmap Phase 79): the operator may set `OIDC_ALLOW_HTTP_PRIVATE_NETWORK=true` (chart value `keycloak.allowHttpPrivateNetwork`, off by default; a request can never turn it on). Then Keycloak may be reached over plain http **only if the address the connection actually goes to is private** — RFC 1918, 100.64.0.0/10 (NetBird/Tailscale) or IPv6 unique-local, checked in the dialer (`netguard.Options.AllowHTTPOnPrivate`), so an http URL that resolves to a public, loopback or link-local address is refused, and an https → http redirect is never followed — and the administrator's password may arrive over plain http **only from a client on a private network** (the peer and every `X-Forwarded-For` entry; a guard against an administrator's mistake, not against an attacker). It does not touch `OIDC_ALLOW_INSECURE` (loopback, dev only) or `PROVISION_ALLOW_INSECURE`, and every other credential-taking route still needs TLS. Not available when `AUTH_MODE` is `disabled` or `oidc` (the operator owns
  that). Audited as `keycloak-setup` / `keycloak-setup-failed` (Keycloak host, realm,
  client, steps — no credentials), `keycloak-token-login`, `keycloak-disable`. What Vinaire
  cannot do is make the **cluster's API server trust the issuer** — the wizard shows the
  `--oidc-*` flags; without them sign-in works and every cluster call is a 401.
- Shared sessions and the sessions list (Roadmap Phase 48, `internal/authn/shared.go`,
  `internal/clusters/sessions_kv.go`, `internal/leader`, `internal/api/signin/sessions.go`) — Vinaire's
  **own** state again: with `SESSION_STORE=secret` the sessions live in the Secret `vinaire-sessions`
  of Vinaire's own namespace, written with Vinaire's own identity (the narrow `-cluster-manager`
  Role: `get`/`patch` on that one name), **sealed** with the registry's key (never unsealed — the mode
  refuses to start without a key), one key per session named by the SHA-256 of the id. A
  leader-election Lease (`vinaire-leader`) keeps scheduled GitOps polling to one replica.
  `GET /api/v1/auth/sessions` and `DELETE /api/v1/auth/sessions/{ref}` (right `auth.vinaire.io`,
  audited `session-revoke`) list and end sessions; the list never carries a cookie or token. A replica that can't read the Secret keeps its last view unless
  `SESSION_STALE_LIMIT` is set, which makes it refuse every session past the limit until a read succeeds (Phase 111, fail closed; nothing is deleted).
- Key provider and credential rotation (Roadmap Phase 49, `internal/keyprovider`,
  `internal/clusters/keyring.go`): `KEY_PROVIDER=vault` keeps the store's data key only *wrapped* by a
  Vault/OpenBao Transit key (configuration from the environment, never from a request; https unless
  `VAULT_ALLOW_INSECURE=true`, dev only). Failing to obtain the key is **fatal** — never fall back to a new
  key or to an unencrypted store; a wrapped store is not opened without its provider. A raw key and a
  provider together (`CLUSTER_STORE_KEY` + `KEY_PROVIDER`) is refused. `PUT /api/v1/clusters/{name}/credentials`
  replaces the bearer token of a cluster added with a token: right `clusters.vinaire.io` `update`, secure
  transport only, verified by a real call, must be the **same** cluster (kube-system UID), audited as
  `rotate-cluster-credentials` — never the token. No endpoint ever returns a stored credential.
- "I don't have Keycloak yet" on the Sign-in tab (Roadmap Phase 69, `app/(shell)/settings/KeycloakInstall.tsx`, `lib/keycloakInstall.ts`, `lib/images/apply.ts`) adds **no write path**: it creates a namespace, a PostgreSQL and a Keycloak StatefulSet with their Secrets and Services (the "Install from an image" presets) and an Ingress through Phase 25's generic YAML create, as the caller. The passwords are generated in the browser and written only into those Secrets. It must not weaken Phase 47's rule that Vinaire talks to a Keycloak only over https.
- "This chart needs a value" on the install page (Roadmap Phase 71, `internal/helm/problems.go`, `components/marketplace/RequiredValues.tsx`) adds **no write path**: the preflight renders the chart client-side (a read) and describes what the chart asks for; the page writes the answer into the values text, and the only write it can make is a Secret through Phase 25's generic YAML create, as the caller ("Create the Secret with a generated password"). The chart author's error text is untrusted: a name counts only if it resolves in the chart's own default values (`FuzzClassifyRenderError`).
- "Dashboards follow what is installed" (Roadmap Phase 74a, `internal/apps`, `internal/api/detected_apps.go`) adds **no write path**: `GET /api/v1/apps/detected` lists pods as the caller (`k8s.ListPods`) and recognises PostgreSQL, Redis/Valkey, MinIO and Keycloak by the repository of their images — never by a label — and writes nothing. The image text is untrusted input (`FuzzRepoAndTag`).
- The exporter form on a dashboard (Roadmap Phase 74b, `components/dashboards/ExporterInstall.tsx`, `lib/dashboards/exporters.ts`) adds **no write path**: it starts the Marketplace's own install (`POST /api/v1/catalog/install-jobs`, as the caller, audited as any Helm install) of the Prometheus community exporter charts next to the database, with values built from what was found in the cluster. A password is never read or typed — the chart is given a Secret's name and key. MinIO and Keycloak get **instructions only** (`MetricsHowTo.tsx`): Vinaire does not edit a running application to switch its metrics on (owner's decision of 2026-10-16).
- Instances (Roadmap Phase 77a, `internal/instances`, `internal/api/catalog/instances.go`, `app/(shell)/instances`) add **no write path**:
  `GET /api/v1/instances` lists StatefulSets, Deployments, Services, PVCs and Secrets as the caller and groups them by
  `app.kubernetes.io/instance` + `managed-by` (`vinaire` or `Helm`), saying per object whether a delete removes it or leaves it
  (volume claims always stay). A Secret contributes its name and type only. The page's Delete is made of calls that already exist —
  Helm uninstall, `DELETE statefulsets|deployments`, `DELETE pvcs` — with the instance's name typed and each volume claim ticked by
  name; cluster namespaces are not deletable from it. The labels are untrusted (validated before they are returned).
- Pod diagnosis (Roadmap Phase 75a, `internal/diagnose`, `components/workloads/PodDiagnosis.tsx`) adds **no write path** and no route: the `diagnosis` field of the pod page's response is computed from the pod and its events, which the handler already reads as the caller. The cluster's messages are untrusted text (`FuzzPodDiagnosis`: bounded detail, never a finding without a title); titles and hints are fixed strings so they can be translated.
- Install warnings (Roadmap Phase 75b, `internal/helm/plan.go`, `internal/api/catalog/environment.go`, `components/marketplace/WizardWarnings.tsx`) add **no write path**: the chart plan's new warnings come from the client-side render the preflight already makes plus reads as the caller; `GET /api/v1/install/environment` lists StorageClasses, IngressClasses and looks for a load balancer's pods and nodes' providerID — all reads, a part the caller may not read is "not known", never "missing".
- Dashboards (Roadmap Phase 68, `frontend/src/lib/dashboards`, `app/(shell)/dashboards`) add **no write path**: the panels are reads of the cluster's Prometheus through the existing `/api/v1/metrics/query[_range]` proxy (as the caller); a person's own dashboard and "Add to Grafana" are a ConfigMap created or updated through Phase 25's generic YAML apply (as the caller, audited as `apply-create`/`apply-update`), written as JSON strings so typed text can't change the document. Don't add a delete endpoint for them without raising it.
- Projects (Roadmap Phase 53, `internal/api/projects.go`) add **no write path**: a project is the label
  `vinaire.io/project` on namespaces, `GET /api/v1/projects[/{name}]` only read (as the caller), and the UI changes
  a project exclusively through Phase 25's YAML apply (labels, namespaces, ResourceQuota) and Phase 44's
  role-binding endpoints (members) — each already audited, each decided by the caller's own RBAC.
- (Phase 24, unchanged:) cluster management via the web UI (Settings page): create/get/update on exactly
  one Secret (`vinaire-clusters`, in this backend's own namespace, via a
  dedicated narrow `Role`/`RoleBinding` — never the broad, cluster-wide
  read-only `ClusterRole` every *browsed* cluster's resources go through).
  This is a fundamentally different kind of write from the three above:
  it's Vinaire managing its **own** infrastructure config (which clusters
  it's aware of), using its **own** in-cluster identity, not a per-user
  action against a target cluster's resources with the caller's own RBAC.
  It's unavailable (503) when the backend isn't running in-cluster, since
  there's nowhere to durably persist to otherwise.

- Identity broker for Keycloak sign-in (Roadmap Phase 80, owner's decision of 2026-10-22; `internal/oidcbroker`, `internal/authn/broker.go`,
  `internal/api/signin`, chart `templates/users-namespace.yaml`) — the one place where Vinaire acts **with its own identity at
  sign-in**, because there is no caller yet. Kubernetes' API server accepts an OIDC issuer only over https (`url` and `discoveryURL` are
  both validated as https), so with a Keycloak on http it can't be made to trust the ID token. Instead, after Vinaire has verified the
  sign-in itself, `Broker.TokenFor` finds or creates **one ServiceAccount per person** (labelled `vinaire.io/oidc-sub=<sha256 of the
  OIDC issuer and subject>` and `managed-by: vinaire`, annotated with the issuer, named `oidc-<username>`) in **one dedicated namespace** (`<fullname>-users`,
  `OIDC_USER_NAMESPACE`) and asks the TokenRequest API for a short-lived token for it. When the provider gave a refresh token the token is **short** (`SESSION_TOKEN_TTL`, 30 min by default, 10 min–2 h) and the session **long** (`SESSION_MAX_TTL`), see *Renewal* below; without a refresh token the token lives as long as the session did before (`SESSION_MAX_TTL` when set — the chart sets it, 12h — otherwise 4 hours, `oidcbroker.DefaultTTL`).
  The session holds that token instead of the ID token; the cluster sees `system:serviceaccount:<ns>:oidc-<name>` and **RBAC decides
  everything**. Rules to keep: the broker creates ServiceAccounts and tokens and **never a binding or a role** — a new account has no
  rights; Vinaire's Role (`<fullname>-user-accounts`) is a namespaced Role on `serviceaccounts` get/list/create/**patch** and
  `serviceaccounts/token` create **in that namespace only** (tested against a real cluster: it can't create an account elsewhere, read a
  Secret, list bindings or mint a token in `kube-system`); an account is used only if it carries both labels for this subject — a
  same-named account that isn't ours is never taken over (`-<hash>` suffix instead), and two accounts claiming one subject are refused;
  names are derived and validated (`FuzzAccountName`); **no other ServiceAccount may live in the users' namespace**, because Vinaire can
  mint a token for any account in it. **The identity is issuer + subject** (Roadmap Phase 82): the same subject under another Keycloak or realm is another person and gets
  another account (`TestTheSameSubjectUnderTwoIssuersIsTwoPeople`). Accounts made by 1.2.0–1.2.2, keyed by the subject alone, are **claimed
  once, by relabelling** (the `patch` above — name and RoleBindings stay), and only for the issuer Vinaire had configured when it first
  started with this code (`LegacyAdoptIssuer`, pinned in the sealed settings by `RestoreOIDC`); any other issuer never touches them, and
  claiming is audited as `oidc-account-adopted`. Deleting an account ends its tokens within seconds and a recreated account of the same name does
  not revive them. The mode is chosen per setting (`identityMode`: `serviceaccount` | `apiserver`; settings saved before keep
  `apiserver`): an **http Keycloak is refused in `apiserver` mode**, and `serviceaccount` is refused where Vinaire doesn't run in a cluster or has no users' namespace.
  `GET /api/v1/auth/me` (a read) says how the session is known (`kubernetesUser`, no token). Audited as `oidc-user-provisioned` and
  `oidc-token-issued` (account, subject, expiry — never the token). After sign-in the browser is sent to `FRONTEND_URL`, which is `/` whenever this process serves the UI (`STATIC_DIR`; the chart always
  sets it) — never the `localhost:3100` development default. The wizard offers the first person **sets of the chart's roles** (reader, admin,
  rbac-admin…; `cluster-admin` only behind a warning), not `cluster-admin`. **`-viewer` is not read-only** — it reads Secrets, opens a shell in
  any pod and carries the fixed audited actions; the chart's `-reader` role (Roadmap Phase 83) is the one that only looks (no Secrets, no exec,
  no port-forward, no verb but get/list/watch) and is what "Read only" binds. **Renewal** (Roadmap Phase 84, `internal/authn/renew.go`): with less than a third of its life left, the next request of a session renews it
  — Vinaire presents the **refresh token** (kept server-side with the session: in memory, or sealed in the shared store; never sent to the browser,
  listed or logged) to the provider and, if the provider still vouches for the person, mints a new credential (`Broker.RenewToken`, audited as
  `oidc-token-renewed`). The provider saying no (`invalid_grant`: the user was **disabled**, the SSO session ended, the token was revoked) ends the
  Vinaire session at once; a provider that **cannot be reached** is tolerated for `RenewGrace` (1 h since it last said yes) and no longer; a refreshed ID
  token for another subject/issuer ends the session; **`RenewToken` never creates an account** — an administrator who deletes a person's account cuts them
  off (a recreated account of the same name would give the RoleBindings back), and the session ends at the next renewal (the old credential stops working
  within seconds anyway). Concurrent requests share one renewal (`singleflight`, per replica) and, between replicas, a **lease** (key `l-<hash>` of the shared Secret, taken with a `resourceVersion` precondition — `patch` is all the Role needs; `RenewalCoordinator`) lets only one replica present the refresh token while the others wait for its result — a rotated refresh token must not be used twice, the provider may end the whole session on a second use; a renewal is saved with `PutIfPresent` (a version-checked patch that never creates the key), so a session revoked meanwhile is not brought back and the renewed credential is dropped (Phase 100); a lease that can't be taken means no rotation; the lease's length is **computed from the worst renewal** (`renewLeaseTTL()`: both outward calls, the save's retry budget `renewSaveBudget` and its last store call, plus a margin) — change any of those and the lease follows, and `TestAReplicaCannotTakeTheLeaseWhileTheOtherIsStillTryingToSaveTheRotatedToken` fails if it ever stops covering the save (Phase 114). Exposure after a person
  is disabled in Keycloak is at most one credential lifetime. Keycloak groups become roles only as the "Groups become rights" entry below says, and
  back-channel logout is the entry after it.
- Groups become rights (Roadmap Phase 127, owner's decision of 2026-12-16 — it supersedes the 2026-10-24 "never"; `internal/oidcbroker/grouproles.go`,
  `internal/authn/groups.go`, `internal/api/signin/grouproles.go`, chart `templates/group-roles.yaml`, `groupRoles.*`): the **second place where Vinaire acts with its own
  identity**, narrowly. With `groupRoles.enabled` the broker, at every sign-in and renewal through Keycloak (ServiceAccount mode), makes the **signing-in person's
  own** RoleBindings/ClusterRoleBindings match the rules "provider group → `reader`|`viewer`, cluster-wide or in namespaces" and the groups of the ID token it
  just verified. `PUT /api/v1/auth/group-roles` (right `update`, `GET` right `get`, on `auth.vinaire.io`) saves the rules, sealed (refused when the store is not
  encrypted), validated, audited `group-roles-update`; changes are audited `group-roles-applied` (counts and names, no token). Rules to keep:
  the roles are an allow-list in code (`AllowedRoles`: reader, viewer — **never installer, admin, cluster-admin or anything an operator names**), and the chart's
  `<fullname>-group-roles` ClusterRole gives Vinaire `bind` on exactly those two names, so Kubernetes' escalation check backs the allow-list; Vinaire creates
  bindings only (**never a Role or ClusterRole**) — and because RBAC can't limit `delete` to its own objects, the chart adds a `ValidatingAdmissionPolicy`
  (`groupRoles.admissionPolicy`, Phase 128: Vinaire's ServiceAccount may create/delete only `vinaire-gr-*` bindings carrying its labels; `auto` where the API
  exists, else Settings → Security warns `inst-grouproles-no-policy`; keep the policy in step with the names/labels in `grouproles.go`) — labelled `managed-by: vinaire` + `vinaire.io/group-role-for=<hash of the account's identity>`, named from
  that hash and the role — **no provider text ever reaches a name, label or subject** (`FuzzBindingNamesAreAlwaysValid`); it keeps a binding only if
  roleRef, subject, labels and name all match what it would create, deletes its own that no longer apply or were tampered with, and **never touches one it did
  not label**; groups are applied only when the token's groups are known (`GroupsKnown`: a renewal without a fresh ID token changes nothing); any read or write
  failure refuses the sign-in/renewal (`ErrGroupRoles`); the groups claim name is validated (`OIDC_GROUPS_CLAIM`, `groupRoles.claim`) and group names are
  cleaned and bounded (`FuzzGroupsFromClaims`). The feature is off by default and unavailable in `apiserver` identity mode (there, bind a `Group` subject).
  A new role in the allow-list, a binding to anything but the account itself, or a mapping from a request is a new decision of the owner.
- Back-channel logout and shared login blocks (Roadmap Phase 124, `internal/authn/backchannel.go`, `internal/api/signin/backchannel.go`,
  `internal/authn/sharedblocks.go`): `POST /api/v1/auth/oidc/backchannel-logout` is the one state-changing route with **no session and no
  Origin check on purpose** — the identity provider calls it, and the signed logout token is the credential. Keep every check in
  `Manager.BackchannelLogout` (signature/issuer/audience/expiry, the logout event, **no `nonce`**, `sub` or `sid`, a `jti` used once, `iat`
  within 5 minutes); never log or echo the token; keep the route's own limiter. It ends sessions only by issuer + subject/`sid` as the
  verified token names them, and writes nothing else. `Session.Sid` is stored with the session. The Keycloak setup sets the client's
  `backchannel.logout.url` only when asked (`backchannelLogout`). Login blocks are shared through `b-<hash>` keys of the sessions Secret:
  hashes only, capped, never every failure (a write per failure would be a flood), and an unreachable Secret must change nothing. With Redis the failures themselves are counted by all replicas (Phase 139, `internal/authn/failures.go`): hashed names, every key with an expiry, the Secret store never counts, and a store that cannot be asked changes nothing. A new limit or counter kept in memory is added to the table in `docs/session-store.md` (and `.ru.md`) with what is shared.
- A Redis for the shared sessions (Roadmap Phase 125, `internal/redisstore`, chart `sessions.redis`) is Vinaire's **own** state again, written by Vinaire
  with its own connection, **never a browsed cluster**: `SESSION_STORE=redis` keeps the same sealed session blobs as the Secret mode, in one hash
  `<prefix>:sessions`, through the same `authn.KV` (a new KV must give `PutGuarded`/`ReplaceGuarded`/`Claim` the same version-checked meaning; here
  WATCH/MULTI/EXEC for the exact path and Lua scripts for the fast one). **Phase 129 (audit VNR-18):** logins and renewals go through `authn.BudgetedKV`
  (`TryInsert`/`TryReplace`: one script, counters `<hash>:count`/`:bytes`, version `:ver`) and Snapshot reads the hash only when `:ver` moved; the counters
  are a cache — when they say "full" the exact path (reads everything, counts live sessions only) decides and rewrites them, so **every write path must keep
  the three keys in step** (a new write goes through a script or through `guarded`, never a bare `HSET`). Rules to keep: the Redis comes **only from the operator's configuration** (`REDIS_*`, never a request); the password only from a
  Secret, wrapped in `redisstore.Secret` and scrubbed from errors; **TLS on unless `REDIS_ALLOW_INSECURE=true`, and verification is never skipped**
  (no `InsecureSkipVerify`; a private CA is `REDIS_TLS_CA_FILE`); values are sealed with the registry's key **before** they leave the process and the
  mode refuses to start without it; a Redis that can't be used at start stops Vinaire — **never a silent fall back** to memory or the Secret; the caps
  (`REDIS_MAX_SESSIONS`, default 5000, at most 50000, and a byte budget in proportion) are checked inside the guarded write. Audited as the sessions
  already are (`session-revoke`); nothing new is written to a cluster.
- Redis Sentinel (Roadmap Phase 141, `sessions.redis.sentinel`): the Sentinels are operator configuration like `REDIS_ADDR` (never both, never a request); the primary and
  the Sentinels share TLS verification and the password; a failed read must drop the cached hash (`Backend.forget`).
- "Update the look of the sign-in page" (Roadmap Phase 99, `internal/keycloak/theme.go`, `app/(shell)/settings/KeycloakLook.tsx`) adds
  one Keycloak admin call and one read, both about the **saved** realm — a request never names a Keycloak or a realm:
  `GET /api/v1/auth/keycloak/theme-check` (right `get` on `auth.vinaire.io`) loads the realm's public sign-in page through the guarded
  client and reads the theme names from its resource paths (`FuzzThemeNames`: only `[A-Za-z0-9._-]`); `POST
  /api/v1/auth/keycloak/login-theme` (right `update`, secure transport) takes the administrator's login for **one token request**, then
  does only what the setup's theme step does (`ensureLoginTheme`) — no client, user or Vinaire setting changes; audited
  `keycloak-login-theme[-failed]`. The theme reaches a Keycloak in the cluster through Phase 25's generic YAML apply, as the caller — into **one** instance only (the one the saved issuer points at, the only one found, or the one the person chose; never every Keycloak found, Phase 106, `lib/keycloakPick.ts`).
- Keycloak's sign-in page in Vinaire's look (Roadmap Phase 85b, `keycloak/theme/vinaire`, `frontend/src/lib/keycloakTheme.ts`,
  `internal/keycloak/setup.go` `ensureLoginTheme`) — the way to make the sign-in feel like Vinaire's own (a Vinaire-side username/password form was built and **withdrawn** — the password would pass through Vinaire, and the password grant is deprecated in OAuth 2.1; don't bring it back), and **no new route**: a login
  *theme* (Keycloak's own `keycloak.v2` re-coloured, English + Russian; only styles — Keycloak's forms, passkeys, 2-step codes and password
  reset stay Keycloak's). The setup (`loginTheme: true`) makes **two more Keycloak admin calls in the realm it already manages**: only if
  `GET /admin/serverinfo` lists a `vinaire` login theme it sets the realm's `loginTheme` and — only where the administrator has not turned
  internationalization on — `en`/`ru`; a Keycloak without the theme gets a "skipped" step, never an error, and a setup that doesn't ask
  never touches the realm's theme. The theme reaches a Keycloak by the operator's hand (the wizard offers a zip and a ConfigMap generated
  in the browser — nothing is uploaded) or, for the Keycloak Vinaire installs itself (Phase 69), as a ConfigMap created through Phase 25's
  generic YAML create and mounted read-only at `/opt/keycloak/themes/vinaire`, as the caller. `keycloak/theme/vinaire` is the source;
  `frontend/src/lib/keycloakThemeFiles.ts` is generated from it (`npm run gen:keycloak-theme`, `check:keycloak-theme` fails when stale).
- Backups of an application installed from an image (Roadmap Phase 77b, owner's decision of 2026-10-21; `internal/backup`,
  `internal/k8s/backup_actions.go`, `internal/api/backups/backups.go`) — all as the caller, so the cluster's RBAC decides:
  `POST /api/v1/instances/{namespace}/{name}/backups` creates a **dump** (a `Job`, or a `CronJob` with a `schedule`; one
  schedule per instance) or **VolumeSnapshots** of the instance's claims; `DELETE /api/v1/backups/{namespace}/{kind}/{name}`
  (`job`|`cronjob`|`snapshot`, body `{"confirmName": name}`) removes one backup object Vinaire made (label
  `app.kubernetes.io/managed-by: vinaire` + `vinaire.io/backup-of`; files already written to a claim or bucket stay).
  `GET /api/v1/instances/{ns}/{name}/backups` and `GET /api/v1/backups/config` are reads. Rules to keep: only PostgreSQL, MySQL,
  MariaDB, Redis and Valkey instances installed from an image are dumped, and the instance's **label and its image repository must
  agree**; the dump runs in the instance's **own image** with a **fixed script** — nothing typed is spliced into a script, values
  travel as validated environment variables; the database password is **never read by Vinaire**, the Job gets a `secretKeyRef` to
  the instance's Secret; pods run non-root, no privilege escalation, all capabilities dropped. A **PVC target** creates the claim
  `<instance>-backups` if it is missing (size validated, e.g. `5Gi`). An **S3 target** comes **only from the operator's
  configuration** (`BACKUP_TARGETS`, chart value `backup.targets`: https, no credentials, no loopback/link-local endpoint) — a
  request names a target and a Secret holding `AWS_ACCESS_KEY_ID`/`AWS_SECRET_ACCESS_KEY`, never an endpoint; the upload image is
  pinned. A backup carries no `app.kubernetes.io/instance` label, so deleting an instance never deletes its backups. Snapshots need
  the CSI snapshot CRDs and a VolumeSnapshotClass; otherwise the API says "unavailable". Audited as `backup-create` (kind, target,
  schedule — never a credential) and `backup-delete`. The chart ships the rights as the separate, unbound `<fullname>-lifecycle-admin`
  role (jobs/cronjobs get/list/create/delete, PVC get/list/create, volumesnapshots get/list/create/delete, volumesnapshotclasses
  get/list).
- Restore (Roadmap Phase 77c, `internal/backup/restore.go`, `internal/api/backups/restore.go`) — never over a running instance, as the
  caller: `POST /api/v1/instances/{namespace}/{name}/restore` loads a dump (`source`, optional `file`; empty = the newest) **into the
  instance {name}**, which must be another image-installed instance — the body must repeat its name (`confirmName`) and the source may
  not be the target. It is a `Job` in the target's own image, mounting the claim `<source>-backups` **read-only** (refused unless
  that claim carries `managed-by: vinaire` and `vinaire.io/backup-of: <source>`), signing in through a `secretKeyRef` to the target's
  Secret; the dump file name is validated (a plain name, no path). Redis/Valkey dumps are not loaded by a Job (refused: use a
  snapshot). `POST .../restore-snapshot` creates a **new** claim from a snapshot Vinaire took of that instance (`dataSource`; the
  snapshot's labels are checked) and touches no existing claim. Audited as `backup-restore` and `backup-restore-snapshot`. Restore Jobs
  carry `vinaire.io/restore-into`/`restore-of` (no instance label) and can be deleted through `DELETE /api/v1/backups/.../job/...`.
- Version upgrade of an instance installed from an image (Roadmap Phase 77d, `internal/instances/upgrade.go`,
  `internal/k8s/instance_upgrade.go`, `internal/api/catalog/upgrade.go`) — as the caller:
  `POST /api/v1/instances/{namespace}/{name}/upgrade` (`tag`, `acceptMajor`, or `revert`; the body must repeat the instance's name)
  is one strategic merge patch of the StatefulSet: the `app` container's image and the annotation `vinaire.io/previous-image`.
  **Only the tag changes** — the repository is the running image's, a request never names an image; the tag is validated by a
  pattern; a digest-pinned image is refused; a change of major version (or a tag that cannot be compared, like `latest`) needs
  `acceptMajor`, and a **lower major version is refused** outright; `revert` restores the recorded image only if it is of the same
  repository. Charts are upgraded from the Marketplace (Phase 28), not here. The UI offers a dump first and waits for it. Audited as
  `instance-upgrade` / `instance-revert` (from, to, major). The chart's `-lifecycle-admin` role grants `patch` on StatefulSets.
