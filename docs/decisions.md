# Key decisions

Short record of decisions that shape the project. What is already specified in
[AGENTS.md](../AGENTS.md) (write list, auth modes, rendering model, security checklist) is not repeated here.
The phase list and its order live only in [ROADMAP.md](../ROADMAP.md).

## Product

- Vinaire is a web UI for Kubernetes — an alternative to Rancher and Headlamp, with the emphasis on a convenient UI.
  A solo project, one monorepo: `/frontend`, `/backend`.
- Stack: Next.js (App Router) + React + TypeScript + Tailwind; Go + client-go.

## Design

- Dark theme, accent royal purple `#8B5FBF`, fonts JetBrains Mono + IBM Plex Sans (self-hosted, see AGENTS.md).
- Sidebar groups: Cluster / Workloads / Configuration / Network.
- The 8-screen concept: https://claude.ai/artifact/6XXGiELv94PGyju7g2F6M6 (if it does not open, follow the
  existing `/frontend`).

## Delivery

- One Docker image (multi-stage, non-root): Go serves the static export and the API on one port.
- In development `npm run dev` and `go run .` run separately.
- Keycloak is optional and always a separate pod; it is never embedded in the image.

## Data

- Live updates come from informers plus a stream (WebSocket/SSE).
- Metrics go through a proxy to Prometheus. The Metrics tab (Phase 32) is a step chart of CPU / Memory / Network /
  Filesystem with a period, resolution and Pause, like Headlamp's; it is added **next to** Overview, never replaces it.
  Installing the metrics stack in one button is Phase 37 (Helm SDK).
- Informer caches: data is filtered by the user's rights (SelfSubjectAccessReview) before it is returned, and Secret
  values are never held in a cache.

## GitOps

- Separate from the Phase 9 direct writes. Modes: `argocd` | `native` | `off` (Phase 29).

## Environments

- Production: k3s on a VPS; the target also includes a full Kubernetes (kubeadm).
- Local: k3d (`k3d-vinaire-dev`) or Docker Desktop Kubernetes.
- The home server sits behind NAT, on a private self-hosted NetBird network.

## Lifecycle of applications (Phase 77, decided 2026-10-21)

- All four directions at once: the "instance" and safe delete, backups, restore, version upgrade — built as sub-phases 77a–77d.
- Vinaire may create VolumeSnapshots, Jobs and CronJobs — **as the caller**, with a separate unbound chart role (like `-node-admin`).
- Where backups go is configurable and optional: a PVC in the cluster or external S3.
- Restore goes into a **new** instance, never over a running one.

## Home server without TLS (decided 2026-10-21)

- Keycloak sign-in may run over plain http, but only as an operator opt-in (`keycloak.allowHttpPrivateNetwork`) and only on a private network (RFC 1918, 100.64/10, IPv6 ULA) — not a checkbox in the UI, not for public addresses.

## Keycloak groups become reader/viewer rights (decided 2026-12-16, Roadmap Phase 127; supersedes 2026-10-24 below)

**Decision.** Vinaire may map a provider's groups to Kubernetes rights, but only for people who sign in through Keycloak with a ServiceAccount
of their own, only when the operator turns it on (`groupRoles.enabled`), and only to the chart's `-reader` and `-viewer` roles. The
owner chose this after the enterprise review asked for "this group gets that role" without the API server having to trust the provider.

**What bounds it.**
- Vinaire's own identity gets `create`/`delete` on RoleBindings and ClusterRoleBindings and `bind` on exactly the two role names
  (`<fullname>-group-roles`); Kubernetes' escalation check therefore refuses anything else, whatever a rule or a bug says. It never creates a Role.
- The rules live in Vinaire's sealed settings (changed only with the `update` right on `auth.vinaire.io`, audited), never in a request to the
  broker; the roles are an allow-list in code (`oidcbroker.AllowedRoles`); group text never reaches a name or a label.
- Only the signing-in person's own account is bound, bindings are reconciled to the groups at each sign-in and renewal (leaving a group removes
  the role within one credential lifetime), foreign bindings are never touched, and a failure refuses the sign-in.
- The residual risk is accepted knowingly: whoever administers groups at the provider can give `reader`/`viewer` in the named namespaces.

**Direct OIDC is unchanged**: with the API server trusting the provider, groups are bound with ordinary `Group` subjects by whoever creates the binding.

## Keycloak groups are not turned into rights (decided 2026-10-24, Roadmap Phase 87) — superseded on 2026-12-16

**Decision.** Vinaire does not map Keycloak groups to Kubernetes roles ("everyone in `devs` gets role X"). This is a
deliberate "no", not a missing feature, and it stays a no unless the owner decides to accept the cost below.

**Why.**
- In the ServiceAccount mode (Phase 80, the only way to use a Keycloak on http) the cluster sees a ServiceAccount token, and
  that token carries no groups. The only way to honour a group would be for Vinaire to **create RoleBindings itself** for each
  member, from what Keycloak says about them.
- That makes Vinaire the one who *grants* rights, on its own authority. Everywhere else it hands out only roles that already
  exist, **as the caller**, so Kubernetes' escalation check applies and nobody gets more than the person clicking already has
  (Phase 44). A background mapping has no caller, so it would need the right to bind roles it does not itself hold
  (`bind`/`escalate`) — a standing power to give anyone any role.
- So a compromised Vinaire, or a wrong group in Keycloak, would become cluster administration: whoever can edit group
  membership in Keycloak could grant themselves rights in the cluster without Kubernetes ever asking who approved it. Today a
  person's rights are decided in one place, the cluster's RBAC, and Keycloak only proves who they are. We keep it that way.
- It would also be a second source of truth: bindings made by Vinaire from groups would drift from what Keycloak says after
  every membership change, and cleaning up (someone leaves a group) needs the same standing power to delete.

**What to do instead.**
- **Keycloak on https:** let the Kubernetes API server trust it (`--oidc-*` flags, `identityMode: apiserver`) and put the
  groups claim in the token. Kubernetes then sees `Group` subjects natively and a RoleBinding to a group works — approved by
  whoever creates the binding, as the caller, with nothing extra for Vinaire.
- **Keycloak on http (home server):** bind roles to people one by one on the Access control page (each is audited and checked
  by Kubernetes' escalation rule), or create one RoleBinding with several ServiceAccount subjects yourself.

**When to revisit.** (Taken up on 2026-12-16, see above.) If the owner accepts a Vinaire that grants rights on its own authority — then it needs its own design
(an explicit allow-list of group → role pairs in the operator's configuration, never in a request; roles limited to the chart's
own; every grant audited; removal on leaving the group) and a new entry in AGENTS.md's list of what may write.

## Trusted proxies: nobody by default (decided 2026-10-25, Roadmap Phase 96)

- Vinaire believes `X-Forwarded-Proto: https` only from an address listed in `trustedProxies` (`TRUSTED_PROXIES`), and the list is
  **empty by default**. Not the private ranges: in a cluster they cover every pod, and any of them could forge the header and have
  a password or a token accepted over plain http. The price is that someone behind a TLS-ending proxy must name it once; the
  refusal says which address Vinaire saw, and the chart's NOTES, the README and Settings → Security say the rest.
- Entries are addresses or CIDRs; `0.0.0.0/0` and `::/0` are refused at start, ranges wider than a /24 (IPv4) or /64 (IPv6) are
  logged and reported by the "This installation" checks. An empty list is a safe state, not a finding.
- Only credentials use it. HSTS is still sent on the header alone (a browser ignores it over http).

## NetworkPolicy and a Keycloak on plain http (decided 2026-10-27, Roadmap Phase 103)

- With `networkPolicy.enabled` **and** `keycloak.allowHttpPrivateNetwork` the chart adds one egress rule: TCP port 80 to the three
  RFC 1918 ranges (10.0.0.0/8, 172.16.0.0/12, 192.168.0.0/16). Without both switches there is no such rule; a public address and
  169.254.0.0/16 are never in it; 100.64.0.0/10 (NetBird/Tailscale) is not either - name it under `extraEgress` if Keycloak is there.
- **The rule opens port 80 of every private address, not just the Keycloak** - the docs say so. `networkPolicy.httpKeycloakEgress:
  false` removes it so the operator can name the Keycloak's own address under `extraEgress` (the stricter mode).
- A Keycloak *inside* the cluster is reached through a Service, and whether an address rule matches that traffic depends on the CNI
  (and the port seen is the pod's, often 8080). That case is **not verified** here; use `extraEgress` with a namespaceSelector.
- Also: the policy with an empty `ingressFrom` lets any source in - "This installation" now says so.

## Shared sessions during an API outage (Roadmap Phase 111)

- A replica that cannot read the sessions' Secret keeps using its last view by default (`sessions.staleLimit` empty): the owner's
  choice of availability over strict revocation, since a short API outage should not sign everyone out. The cost is stated: a session
  revoked meanwhile on another replica is honoured there until the API is back, so the "at most 5 s" bound holds only while the
  API answers.
- An operator who needs the bound through an outage sets `sessions.staleLimit` (`SESSION_STALE_LIMIT`, e.g. `1m`): past it the replica
  fails closed (every session refused, none deleted) until a read succeeds. Whether to make a limit the default for an "enterprise"
  profile is left to the owner; it is not done.
- Not covered by the drill: a renewal of a Keycloak-issued token during an outage (the unit tests cover the one-hour grace and the
  lease, not two pods and a real Keycloak together).

## Enterprise hardening (Roadmap Phase 115, from the audit of 2026-11-30)

- Vinaire is meant for home k3s clusters and for enterprise Kubernetes; where the two pull apart, the default is the safe one and
  the home server gets an explicit opt-in (`CLUSTER_ALLOW_INSECURE_TLS`, `PROVISION_ALLOW_INSECURE`, `CORS_ALLOWED_ORIGINS`).
- A session's token is bound to the cluster that accepted it; another cluster answers **`403`**, not `401` (the UI signs the person out on a
  401). `SESSION_TOKEN_ALL_CLUSTERS=true` is the opt-out for an identity that is really valid everywhere.
- The chart's `-rbac-admin` may `bind` only `-reader` and `-viewer`; `-installer`/`-admin` are handed out by someone who holds them (or with
  `kubectl`). `-viewer` stays bindable although it reads Secrets and opens a shell - narrowing it to `-reader` is one line, left to the owner.
- Token sign-in now needs a secure transport like every other credential route; a deployment behind an ingress names it in `trustedProxies`.
- `sessions.staleLimit` stays empty by default (availability first, Phase 111); the enterprise example sets `1m`.
- Metrics through a fixed Prometheus URL need `metrics.vinaire.io` `get`; the right is cluster-wide because Prometheus does not know the caller.

## Audit of 2026-12-10 (v1.5.1) — Roadmap Phase 116

- **Plain-http token sign-in is an opt-in, not a default (owner to confirm).** Since 1.5.0 a pasted token needs TLS, which broke the homelab-behind-http-Ingress scenario. `auth.allowInsecureTokenLogin` (`AUTH_ALLOW_INSECURE_TOKEN_LOGIN`) lets that one request type through, nothing else; it is off by default, on in `examples/values-local.yaml`, and the installation checks report it. `PROVISION_ALLOW_INSECURE` keeps its old meaning.
- **`/readyz` calls the Kubernetes API once with Vinaire's own identity** (`GET /version`, no data returned) — a deliberate exception to "never use the process's identity" because a probe has no caller.
- **A renewal that would not fit the shared Secret fails closed.** The session keeps its old credential; if the provider had already rotated the refresh token, the session ends at the next renewal. A fallback that stores the old Kubernetes token with the new refresh token was not added — owner's call.
- **No emergency bypass of the release gate.** A fix goes to `main` first.
- **Not done, left to the owner:** a shared limiter for failed sign-ins (the budget is per replica), moving `/proxy/` to its own origin, own Prometheus metrics, a load test.

## Audit of 2026-12-11 (v1.5.2) — Roadmap Phase 117

- **A disabled token sign-in fails closed, with a break-glass (owner to confirm).** Locking people out while Keycloak is down is the intended price of "Keycloak/MFA only"; `AUTH_BREAK_GLASS_TOKEN_LOGIN` is the logged way back in.
- **The settings age limit is opt-in** (`configMaxStaleness`) for one replica and **automatic for several** (`auto`: 2 minutes or four sync intervals; `"0"` switches it off) — Roadmap Phase 118, on the 2026-12-11 audit's recommendation: with several replicas an old policy on one of them is exactly the harm the limit exists for, and a single replica has nobody to disagree with. The enterprise example sets `2m`. A single cluster entry that cannot be built does not make a replica stale (otherwise one bad entry would take every replica out of the Service). **Strict revoke bound (Roadmap Phase 118, audit VAI-07):** a cluster whose saved credentials changed elsewhere and could not be built here runs on the old ones for at most `configMaxStaleness` after the first failed attempt, then is dropped on that replica alone until the details can be applied; without the limit nothing is dropped (availability first). Readiness is not authorization: an already open stream ends with its session, not with the cluster being dropped. The bound is the same limit, not a second setting.
- **The audit trail names a person twice** (Roadmap Phase 118, audit VNR-14): the display name (a claim of the identity provider: editable, not unique) and the stable `subject` (`Session.OwnerKey`: a hash of issuer + subject, or of the token) plus the `kubernetesUser`; the viewer filters on the stable one. Older records carry neither. A RoleBinding Vinaire creates gets the annotation `vinaire.io/created-by-subject` next to `created-by`.
- **A release needs full verification on its own commit by default.** The only way around is the explicit, logged `fullVerification=false`. Nothing may be merged to `main` between the verification run and the release.
- **The image is built once; BuildKit's registry SBOM/provenance are dropped** in favour of the signed CycloneDX SBOM and GitHub's provenance attestation, so that the scanned image is the pushed one.
- **Metrics are hand-written, on their own unauthenticated port, off by default** — no Prometheus client dependency, nothing from a request in a label. Left out: `sessions_active` (the store has no cheap count) and an audit counter.
- **Still not done, left to the owner:** a shared limiter for failed sign-ins, `/proxy/` on its own origin, a load test, the rest of the frontend (files Node cannot import without `.ts` extensions are untested).

## Capacity per replica (ADR, Roadmap Phase 140)

**Status:** recorded from measurement; the two questions at the end are the owner's.

**Context.** Figures and hardware: [performance.md](./performance.md) — one 4 vCPU runner shared with the API server and the load
generator, 200 namespaces, 1000 and 5000 fake pods.

**Decision: plan by this until your own measurement says otherwise.**

- **People per replica** (figures of Roadmap Phase 144): with 1000 pods 200 active people (one request a second each) are served
  without errors and with a p95 near 1 s. Open live-update sockets with constant changes are far dearer: p95 up to 12 s.
- **With 5000 pods** 50 people have a p95 under 1 s; 200 are served with a p95 of 10–14 s (the search), and with 200 sockets and
  constant changes searches time out. Memory peaks near 1 GiB.
- **Several replicas:** with three, deleting a pod caused no errors; with one it is a short outage. Their effect on throughput is
  **not measured** (they shared one machine).
- **Clusters per replica:** **not measured.** Each registered cluster adds informers that hold its pods, workloads and nodes in
  memory, so memory grows with the sum of all clusters' objects.
- **Sessions:** 200 with `sessions.store: secret` (a Kubernetes Secret's size), 5000 by default with Redis.
- **What gives out first:** **CPU**, spent listing for the search and collecting that garbage; then **memory** — the measured
  peak was 330–440 MiB at 1000 pods and up to 1005 MiB at 5000. The chart's default is **1Gi** since the owner's decision of
  2026-12-24; give a replica more for a cluster near 5000 pods.
- **More replicas** need a balancer that spreads people. The Service asks for client-IP affinity when `replicaCount > 1`, so behind
  anything that hides the clients' addresses (a NAT, some load balancers) everyone lands on one replica. An ingress controller that
  talks to the pods directly is not affected.

**Decided by the owner on 2026-12-24.** The chart's default memory limit is 1Gi. Pod-based lists are to be served from the
shared informers within the person's own rights (a separate change).

### Pod lists from the shared informers (owner's decision of 2026-12-24)

**Context.** Under load the cost was fetching and decoding every pod for every person (see [performance.md](./performance.md)).
The owner's words: read only what is allowed by the person's rights.

**Decision.** `/pods`, the pod counts of `/namespaces` and `/capacity` come from the pod informer the live stream already
runs, after a `SelfSubjectAccessReview` as the caller says they may list pods there; otherwise, and whenever the cache
may not be the current state, the caller's own list is made as before. This is the one exception to "data is read as
the caller"; the rules are in AGENTS.md, the security checklist.

**Consequences.** A right taken away stops showing within 10 s (as in the live stream and the search). The list may lag
the cluster by the watch delay; a connection that is silently cut is noticed by client-go's health check, and until then
(tens of seconds) the old pods are served. The API server's audit log no longer has one `list pods` per request — it has
the access reviews, at most one per person, namespace and 10 s. Not done for other kinds: a new decision each.

### Search names from the shared informers (owner's decision of 2026-12-25)

**Context.** At 5000 pods the search that matched nothing had a p95 of 13.7 s: it listed the metadata of ten kinds for every
person, sixteen lists at a time over everybody.

**Decision.** Yes, but **only for the search** and **only for the kinds already watched**: pods, deployments, statefulsets,
daemonsets, jobs and nodes. The rules are those of the pod lists above: a `SelfSubjectAccessReview` as the caller for `list`
of that resource (cluster-wide), kept at most 10 s; an error refuses; "no" means the caller's own list; only the informer of
the resolved entry, only while synced and healthy. Only names leave the informer. No new informer, no new right for Vinaire's
ServiceAccount, never Secrets or ConfigMaps: those, PersistentVolumeClaims and Ingresses are still listed as the caller.

**With it, without a decision of the owner being needed:** one person can hold at most 4 of the 16 list slots
(`vinaire_search_queue_wait_seconds`), the kinds are searched side by side, and a search that is not done in 2.5 s answers
with what it has and names the other kinds in the `X-Search-Skipped` header (the body stays the same array).

**Added by audit 13 (W-2):** a search whose limit is filled by kinds earlier in the order answers at once, and the four kinds
that are listed as the caller are asked for only after the cache-served ones have answered. A kind that was not needed is not
looked at, so an error of its access review no longer refuses an answer that is already full.

**Consequences.** A right taken away stops showing within 10 s. Names of the watched kinds lag by the watch delay instead of
the search cache's 10 s. The API server's audit log shows access reviews instead of those lists.

### Node and namespace lists from the shared informers (draft ADR, Roadmap Phase 144)

**Status: not accepted. Nothing is changed in the product.** The owner asked for measurements first (2026-12-24) and decided on
2026-12-25 that the node list in `/capacity` is **not** to be moved into the cache. The measurements stay for the record.

**Context.** `/nodes`, `/namespaces` and `/capacity` read the node and namespace lists from the API server for every person, every time.
The pod lists no longer do (the decision above). The node informer already runs for the live updates; a namespace informer would be new.

**Measured** with a throwaway patch (never merged): the same access review as for pods (`list` as the caller, kept 10 s), then the
informer's copy. 200 people, 1000 pods, three alternating runs of 60 s, medians, one shared GitHub runner (4 vCPU AMD EPYC 9V45, 15 GiB),
on the code with the 60 s read deadline (CI run [51586493031](https://github.com/F1nn17/Vinaire/actions/runs/51586493031), job `nscache`).

| nodes (size of the node list) | load | p95, from the API server → from the cache | p50 | requests/s | CPU s per run |
|---|---|---|---|---|---|
| 50 (205 KB) | the two lists only | 548 → 253 ms | 9 → 2 ms | 169 → 184 | 20–23 → 11–15 |
| 50 | the full mix | 1.15 → 0.82 s | 19 → 2 ms | 156 → 158 | 32–34 → 28–30 |
| 500 (2.0 MB) | the two lists only | 650 → 107 ms | 344 → 8 ms | 141 → 186 | 59–66 → 20–21 |
| 500 | the full mix | 7.8 → 1.2 s | 226 → 8 ms | 78 → 155 | 48–49 → 39–42 |

At 50 nodes the full mix's p95 ranges overlap (0.93–1.66 s without the cache, 0.59–1.44 s with it): there the gain is in the p50 only.
The node list itself, two lists only, answered at a p50 of 2 ms from the cache against 370 ms from the API server at 500 nodes.
184–186 requests/s is what 200 people with a second's pause can ask at most, so "from the cache" is limited by the load there.
`/namespaces` still reads the quotas from the API server. An earlier run on another runner, before the read deadline
([51575333095](https://github.com/F1nn17/Vinaire/actions/runs/51575333095)), pointed the same way with other absolute figures
(500 nodes, full mix: p95 11.1 → 7.9 s): trust the direction and the order of the CPU saving, not a single p95.

**Not measured.** Real nodes are bigger than KWOK's (their status lists images), which would favour the cache more, but that is an expectation,
not a figure. More than 200 namespaces. The memory of a namespace informer on its own (expected to be small: the list here is 106 KB at most).

**If accepted**, the same rules as for pods apply (AGENTS.md, the security checklist; security.md property 60): a `yes` to `list` as the caller first,
10 s, only while the informer is healthy, the caller's own list otherwise. It would **widen Vinaire's own ClusterRole**: the chart grants its ServiceAccount
`get` on the `kube-system` namespace only, so a namespace informer needs `list`/`watch` on namespaces (nodes are already granted), and the node list's health has to be observed as the pod informer's is. A right taken away would stop
showing within 10 s, as for pods. **Secrets and ConfigMaps are not to be moved into a cache, whatever the figures** (owner, 2026-12-24).

## Volume claims and Helm/GitOps (owner's decision, Roadmap Phase 172)

A person who runs a Helm upgrade or rollback or a GitOps "Sync now" that would delete volume claims is shown it and
asked; automatic sync does not apply such a change and waits for a person. The server enforces both. Argo CD's own
automatic sync stays Argo CD's: Vinaire says so instead of pretending to guard it.

Later the same phase: ask everywhere volume claims can go (deleting a StatefulSet, Helm uninstall, a change that drops
one, `whenDeleted: Delete` as well as `whenScaled: Delete`); move the Scale button's and the YAML editor's check to the
server, so API callers confirm too; and take `automated` out of Vinaire's own Argo CD Application template, leaving
existing Applications alone.

For an `https` page on a plain-http request behind a proxy that is not in `trustedProxies`: warn, do not refuse. Refusing
would break installations that work today.

## GitOps status on several replicas (owner's decision, Roadmap Phase 176)

Every replica shows what the last sync found. It goes through a document in Vinaire's own Secret, within the rights the
ServiceAccount already has; it is for display only, and "Sync now" decides from its own check. An error's own text is not
put into it, because it can quote a manifest: the price is that several replicas show only the kind of an error.

**Phase 178 (audit № 15, VNR-30)** keeps that: the text is neither shared nor logged. What is shared is the cause built from
closed lists: for an API error the reason and up to three causes' type and field (cut before any name a person chose, never
the cause's message); for a manifest the file, the line and one of a few sentences; for git the kind of failure. The full
text is read with `kubectl apply --server-side --dry-run=server`, with the reader's own rights.

**Phase 179 (audit № 16, VNR-31):** the command the page suggests names the source's namespace (`-n`, `default` when the
source has none). Vinaire applies an object without `metadata.namespace` there, while `kubectl` would take its own current
one and could answer "applied" where Vinaire meets a conflict. `kubectl -n` refuses a file that names another namespace,
so the page says to run such a file without it.

**Phase 180 (audit № 16, VNR-32):** an unknown field or a value of the wrong type comes back from the API server as a
500 with no reason and no details, only a text. It is recognised by how it starts and put into fixed words (`a field the
schema doesn't know`, `a value of the wrong type`); the field path goes through the same closed list, an unknown field's
only up to its parent. The text is matched, never passed on. A wording that isn't recognised ends in "the manifest doesn't
match the schema", and `backend/integration/gitops_cause_test.go` fails against the real API server of the CI cluster, so
an upgrade that changes the wording is noticed. A kind the cluster doesn't serve is told apart from API discovery that
failed.

## Working with agents

- Work through phases one after another in a session until the context fills, then continue in a new one. Each phase ends with a commit, a CHANGELOG.md entry and a short summary (done / checked / left).
- ROADMAP.md is large: find a phase with `grep -n "^## Phase" ROADMAP.md` and read only that section.
- Push feature branches (never `main`); the owner merges the PR, then refresh local `main` and branch the next task from it.
- A phase marked "discuss first" (e.g. Phase 77) needs the owner's decision before any code.
- **2026-12-24:** measuring a volume claim may run `timeout 90 du …` in the pod (plain `du` where the image has no `timeout`), so that a long measurement really stops (audit № 10, VNR-23): closing an exec stream does not kill the command.

## History moved out of AGENTS.md (Roadmap Phase 139)

The rules stay in [AGENTS.md](../AGENTS.md); what follows is how some of them came about.

### Writes are direct client-go calls, not GitOps pull requests

The first version of the core rule required every write to go through a pull request against a GitOps manifests repository.
That requirement was dropped for Phase 9's actual scope, as an explicit decision by the project owner (the history is in
Phase 9 of [ROADMAP-archive.md](../ROADMAP-archive.md)).

### An http Keycloak and `--oidc-*` flags

Before `apiserver` mode refused an http Keycloak, the setup wizard printed `--oidc-*` flags that Kubernetes would refuse, and
every call came back 401.

### Keycloak groups and back-channel logout

Groups were not mapped to roles until the owner's decision of 2026-12-16 (Phase 127, above), which supersedes the decision of
2026-10-24. Back-channel logout exists since Phase 124.

### Why documentation is part of every phase

The audit of 2026-10-24 found the README still describing three roles when there were seven, the in-app help telling people
the API server must trust Keycloak (untrue since the ServiceAccount mode), a "no unit tests yet" line in AGENTS.md and
numbers (fuzz targets, gated handlers) that had long been wrong: each was true when written and was not revisited when the
code moved.

### Proxifier and Node on the development machine

Resolved by the architecture, formerly a known local issue: Proxifier (a background app unrelated to this project) intercepts
`node.exe`'s outbound TCP connections and breaks them even to `localhost`, confirmed with `tasklist` and by testing plain Node
`fetch`/`http`/raw `net.Socket` against several local targets (Docker-published ports and native Windows processes alike). It
first surfaced when Phase 10's OIDC flow briefly ran through next-auth (a Node-side OIDC client in the Next.js server), and
cost real time to diagnose as a Windows issue rather than a Keycloak or Docker-networking bug. Phase 10's design does the whole
OIDC exchange in the Go backend and ships the frontend as a static export, so no Node process makes outbound calls at run
time. Kept in case a change reintroduces server-side Node code on that machine.

## Audit № 10, operations (Roadmap Phase 141)

- **Redis Sentinel is supported rather than refused.** The other way (a Service that points at the primary) needs something else to move it — an
  operator or a proxy in front of the Sentinels, itself to be made highly available. The client library already follows Sentinel, and nothing is
  weakened: the Sentinels are operator configuration, TLS verification and the password apply to them and to the primary. The price is stated, not hidden:
  asynchronous replication can lose a revocation at a failover.
- **The HA profile does not switch `sessions.staleLimit` off**: `examples/values-ha.yaml` sets 5 minutes (fail closed after a long outage); remove it to
  prefer availability. The owner decided on 2026-12-24 to keep 5 minutes: [ADR](./adr/session-stale-limit.md).

## Revoking waits for the store's replicas (owner's decision of 2026-12-25, Roadmap Phase 149)

- **After a revocation or a sign-out Vinaire waits with Redis `WAIT` for the replicas, when there are any, and says "ended, but
  not confirmed by a replica" instead of "done" when they do not all answer.** Why: a failover loses what the replica never got,
  and an administrator who reads "done" does not look again. The session is ended either way (refusing the removal would keep a
  session somebody wants gone). Without replicas nothing changes.
- All connected replicas are waited for, not one: which of them Sentinel promotes is not Vinaire's to know.
- A back-channel logout answers `200` when unconfirmed: the specification has no other word, and a `503` would be retried
  against a session that is already gone. The audit record says it.

## The merge with a red CI and the Kubernetes libraries (owner, 2026-12-25)

- PR #201 was merged with CI red, knowingly (the owner expected the update to work); `main` did not build until #205 put the
  0.37 libraries back. The owner keeps the administrator's right to bypass the `protect-main` rules.
- A weekly check for a Helm release that supports a newer client-go is deferred until the update is possible.

## Forwarded apps get hosts of their own (owner's decision of 2026-12-26, Roadmap Phase 170)

- **A separate address rather than relaxing the sandbox**, one name per forwarded target, off unless the operator sets a wildcard
  domain. Why: `allow-same-origin` would let a pod act as the person. [ADR](./adr/port-forward-hosts.md).

## A right taken away closes what is already open (owner's decision of 2026-12-26, Roadmap Phase 171)

- A terminal, node terminal, log follow or forwarded connection asks the cluster again every 10 seconds, as the caller.
- An explicit "no" closes it at once. A cluster that does not answer is tolerated: the third failed check in a row closes it.
- The check uses the session as it is now, so it renews a sign-in that is due, as a request would: an open stream counts as use.
  Without that a terminal would be closed when the token it was opened with runs out.
- No answer is cached: the cost is one review per open stream and right every 10 seconds, and a cache would delay the closing.
- Watching a provisioning run asks nothing: opening it needed no Kubernetes right.
