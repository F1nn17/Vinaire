# Vinaire roadmap — archive: Phases 0–100

The finished phases 0–100, moved here unchanged from [ROADMAP.md](./ROADMAP.md) (which keeps the notes on the repo, the current phases and the index). A reference to "ROADMAP.md Phase N" with N ≤ 100 means the section of this file.

## Phase 0 — Dev infrastructure ✅ done

**Goal:** both apps boot cleanly, talk to each other, and prove it in the UI.

**Backend**
- New `internal/config` package: load `PORT` (default `8080`), `KUBECONFIG`
  (already read ad hoc in `internal/k8s/client.go` — centralize it here),
  and `CORS_ALLOWED_ORIGINS` (default `http://localhost:3100`) from env with
  sane defaults, so nothing *requires* env vars to run locally.
- Replace `log` with `log/slog` (stdlib since Go 1.21 — **zero new
  dependency**) for structured logging; log every request's method/path/
  status/duration and the CORS origin on startup.
- CORS middleware restricted to the configured origin(s) — needed the
  moment the frontend makes a real cross-origin fetch in Phase 1.
- Graceful shutdown: `http.Server` combined with `signal.NotifyContext`
  (`SIGINT`, `SIGTERM`) and `Shutdown(ctx)`. Doesn't matter much yet, but
  Phase 2's informers need clean teardown and it's cheaper to build the
  habit now than retrofit it.

**Frontend**
- `lib/api/config.ts` already exports `API_BASE` from
  `NEXT_PUBLIC_API_BASE` — add a small `apiFetch<T>(path): Promise<T>`
  wrapper next to it (JSON parsing, non-2xx → thrown `ApiError`) that every
  real `lib/api/*.ts` function will call starting Phase 1. No behavior
  change yet — the mock functions keep returning mock data.
- Add a minimal connection-status indicator (a small dot + label is enough
  — reuse the `StatusDot` component) somewhere in the shell, e.g. next to
  the alerts bell in `Topbar`, backed by a new `useHealthz()` SWR hook
  polling `GET /healthz` every few seconds.

**New dependencies**
- `go.mod`: `github.com/go-chi/cors`
- `package.json`: none (SWR already installed)

**Complexity:** S

**Risks to check early**
- None operationally — this phase is plumbing. The one thing worth
  double-checking: the CORS origin literally has to match `http://localhost:3100`
  exactly (scheme + host + port), or the browser silently blocks the
  Phase 1 fetch with an opaque CORS error that's annoying to debug blind.

**Definition of done**
```
npm run dev   # from repo root — starts backend :8080 and frontend :3100
```
Open the frontend: the status indicator shows "backend: connected" once
`/healthz` resolves. Stop the backend process (Ctrl+C on it alone, or kill
`:8080`): within one poll interval the indicator flips to "unreachable" and
the rest of the UI keeps working (no crash, no white screen).

---

## Phase 1 — Pods & Deployments (read-only, `List()`, no live updates) ✅ done

**Goal:** Workloads' Deployments and Pods tabs show your real cluster.

**Backend**
- `internal/k8s`: `ListPods(ctx, namespace string) ([]corev1.Pod, error)` and
  `ListDeployments(ctx, namespace string) ([]appsv1.Deployment, error)` via
  `clientset.CoreV1().Pods(ns).List()` / `clientset.AppsV1().Deployments(ns).List()`.
  Empty `namespace` = all namespaces (`""` in the K8s API already means
  cluster-wide list).
- New `internal/api` package (handlers), wired up in `main.go`:
  `GET /api/v1/pods?namespace=`, `GET /api/v1/deployments?namespace=`.
  Response shape matches the frontend's existing `WorkloadRow` type exactly
  (`name`, `namespace`, `ready`, `status`, `statusColor`, `restarts`, `age`,
  `href`) — the mapping/status-derivation logic (pod phase → color,
  ready-replicas-vs-desired → Healthy/Degraded) is the actual business logic
  in this phase, not the HTTP plumbing around it.
- **Do the same for StatefulSets/DaemonSets/Jobs in this phase too** — not
  in the original phase text, but it's the identical `List()` + map pattern
  with zero extra design cost once Pods/Deployments are done, and it avoids
  the Workloads page having 2 real tabs and 3 permanently-mock tabs.
- **Apply the namespace-in-route fix from the notes above**: `href` values
  the backend generates for each row are `/workloads/pods/{namespace}/{name}`
  and `/workloads/deployments/{namespace}/{name}`.

**Frontend**
- Update the pod/deployment detail routes to
  `[namespace]/[name]` (currently `[name]` only).
- `lib/api/workloads.ts`: `getWorkloads(kind)` calls
  `apiFetch(`/api/v1/${kind}?namespace=${ns}`)` instead of returning
  `workloadsMock[kind]`. `lib/hooks/useWorkloads.ts` and every component
  consuming it (`WorkloadsPage`, `DataTable`) need **zero changes** — this
  is exactly the seam the mock-data layer was built for.
- Namespace filter: reuse the existing (currently decorative) namespace
  affordance, or add a simple `<select>` for now — full namespace-context
  plumbing isn't needed until Phase 7.

**New dependencies**
- `go.mod`: none (client-go already present)
- `package.json`: none

**Complexity:** M

**Risks to check early**
- RBAC: listing pods/deployments cluster-wide needs `list`/`get` on
  `pods` and `deployments` across all namespaces. Fine with a local k3d
  admin kubeconfig; note it explicitly since Phase 10 will need to narrow
  this per-user later.
- Decide the "no namespace selected" default now (all-namespaces vs. a
  fixed default like `default`) — it affects the UI's namespace filter
  design, not just the API.

**Definition of done**
```
kubectl apply -f test-pod.yaml   # any pod manifest, any namespace
```
Refresh Workloads → Pods tab (no live updates yet, per this phase's scope):
the new pod is there, with its real name/namespace/status — not from
`lib/mock/workloads.ts`.

---

## Phase 2 — Live updates via informers + WebSocket ✅ done

**Goal:** Workloads updates itself when the cluster changes, no refresh.

**Backend**
- Swap `List()` for `k8s.io/client-go/informers` (`SharedInformerFactory`)
  for Pods and Deployments — already part of the `client-go` module already
  required, no new dependency for this half.
- New `internal/stream` package: informer `AddFunc`/`UpdateFunc`/`DeleteFunc`
  handlers convert to typed `{type: added|modified|deleted, resource}`
  events and fan them out to connected clients.
- Streaming transport: **WebSocket**, not SSE — Phase 4 (logs) and Phase 5
  (exec) both need a bidirectional or at least well-understood WS pipeline
  anyway; building one transport pattern now and reusing it in 2/4/5 beats
  maintaining SSE-for-lists and WS-for-exec side by side. New endpoint:
  `GET /api/v1/stream/workloads` (upgrades to WS).
- Frontend WS client feeds diffs into the existing SWR cache via `mutate()`
  with the merged list, rather than replacing SWR's fetch — keeps the "SWR
  is the source of truth for components" model from Phase 0/1 intact.

**Frontend**
- New `useWorkloadsStream` (or extend `useWorkloads`) opening the WS
  connection alongside the existing SWR hook, applying incoming diffs via
  `mutate()`. `WorkloadsPage` itself shouldn't need to change.

**New dependencies**
- `go.mod`: `github.com/gorilla/websocket` (widely used, most examples/docs
  to lean on; `nhooyr.io/websocket` is a more modern alternative if you'd
  rather have a context-first API — either works, gorilla is the safer
  default choice)
- `package.json`: none (native browser `WebSocket`); optionally
  `reconnecting-websocket` for auto-reconnect/backoff instead of hand-rolling it

**Complexity:** L — the biggest jump in the whole plan. Informer lifecycle,
per-connection fan-out, client disconnect handling, and making sure the
informer factory's context is cancelled on the Phase 0 graceful shutdown
path all land here at once.

**Risks to check early**
- Confirm the informer factory actually stops on `SIGINT` locally (leaked
  goroutines are easy to miss until the second `go run .` in a session).
- None from cluster load at k3d scale, but worth a one-line comment in code
  that resync intervals / watch cache size become a real concern only at
  much larger cluster sizes than this dev setup.

**Definition of done**
```
kubectl scale deployment/keycloak --replicas=3 -n auth
```
The Workloads table's Ready column for `keycloak` updates on its own within
1–2 seconds — no manual refresh, no polling interval visible in the network
tab (just the one open WS connection).

---

## Phase 3 — Pod detail: Overview + Events ✅ done

**Goal:** clicking a real pod shows its real metadata and real events.

> **Outcome note:** `kubectl top pods` worked out of the box on this k3d
> cluster (metrics-server was already installed) — wired the real
> `k8s.io/metrics` client directly instead of shipping the
> always-unavailable stub first. `Handler.MetricsClientset` can still be
> `nil` (no metrics-server) and every usage call degrades to `"—"` rather
> than failing the request, so the graceful-degradation path described below
> is implemented, just not the default on this particular cluster. YAML also
> turned out to be effectively free once the real `corev1.Pod` was already
> in hand (via `sigs.k8s.io/yaml`, already an indirect dependency), so the
> YAML tab is real too, ahead of schedule — Logs/Terminal stay mock-only
> until Phases 4/5.

**Backend**
- `GET /api/v1/pods/{namespace}/{name}` — `clientset.CoreV1().Pods(ns).Get()`,
  mapped to the existing `PodDetail` shape (metadata, labels, containers).
  CPU/Memory usage requires `metrics-server`
  (`k8s.io/metrics` client) — **ship with a hard-coded
  `"metricsAvailable": false"` fallback first**; only wire the real
  `metrics.k8s.io` client once you've confirmed `kubectl top pods` works
  against the target cluster (see risk below). Don't let metrics-server
  availability block the rest of this phase.
- `GET /api/v1/events?involvedObject=<namespace>/<name>` —
  `clientset.CoreV1().Events(ns).List()` with a field selector on
  `involvedObject.name`/`involvedObject.namespace`. Core client-go, no new
  dependency.

**Frontend**
- `getPod(namespace, name)` in `lib/api/workloads.ts` — signature changes
  from name-only (see notes above); `usePod` hook and the dynamic route
  already moved to `[namespace]/[name]` in Phase 1, so this is just filling
  in the real fetch.
- Overview and Events tabs read from the real response; Logs/Terminal/YAML
  tabs stay on mock data until their own phases.

**New dependencies**
- `go.mod`: `k8s.io/metrics` (only once metrics-server is confirmed
  available — see risk below; otherwise defer and ship the
  always-unavailable stub with zero new dependency)
- `package.json`: none

**Complexity:** M

**Risks to check early**
- **Check now, before writing code:** does the target k3d cluster have
  metrics-server installed? Stock k3d does **not** include it by default.
  Run `kubectl top pods` — if it errors, either install metrics-server
  (`kubectl apply -f https://github.com/kubernetes-sigs/metrics-server/releases/latest/download/components.yaml`,
  with `--kubelet-insecure-tls` for a local cluster) or ship this phase with
  the stub permanently for now and revisit later.

**Definition of done**
Click a real pod row in Workloads → Pod detail's Overview tab shows its
actual namespace/node/pod IP/labels (not `keycloak-6f9d-abc12` from mock
data unless that happens to be the real pod you clicked). Trigger a real
event (e.g. `kubectl delete pod <name>` and let it reschedule, or exceed a
resource limit) and confirm it shows up in the Events tab within a normal
K8s event-propagation delay.

---

## Phase 4 — Logs ✅ done

**Goal:** the Logs tab is a real live tail, not a static mock.

> **Outcome note:** shipped as a dedicated point-to-point WebSocket
> (`GET /api/v1/pods/{namespace}/{name}/logs`), not multiplexed through
> Phase 2's `Hub` — that pub/sub broadcasts the same event to every
> subscriber, which doesn't fit "one client tailing one container." Real
> per-line timestamps came for free by requesting `PodLogOptions.Timestamps`
> and parsing kubelet's prepended RFC3339 prefix; log *level* has no
> equivalent structure in arbitrary container output, so it's a best-effort
> keyword heuristic (`error`/`warn`/default-info) called out in code as such.

**Backend**
- `GET /api/v1/pods/{namespace}/{name}/logs?container=&follow=true` —
  `clientset.CoreV1().Pods(ns).GetLogs(name, &corev1.PodLogOptions{Follow: true, Container: c}).Stream(ctx)`,
  piped over the **same WebSocket pattern from Phase 2** for infra
  consistency (one streaming code path instead of WS-for-lists,
  SSE-for-logs, WS-again-for-exec in Phase 5).
- `container` param matters now: real pods can have sidecars, unlike every
  pod in the mock data (which has exactly one container) — surface a
  container picker if `pod.containers.length > 1`.

**Frontend**
- Logs tab connects to the WS endpoint via the same hook pattern as
  Phase 2's stream, live-appends lines, autoscrolls unless the user has
  scrolled up manually, and the "Follow" toggle actually opens/closes the
  connection (today it's decorative — see `TerminalPane`'s live-tail label,
  though that specific text lives on the Logs tab in `PodDetailPage`).
- Cap the rendered line buffer (e.g. last 1000 lines) so a chatty container
  doesn't grow the DOM unbounded.

**New dependencies**
- `go.mod`: none (reuses Phase 2's WS library)
- `package.json`: optionally `strip-ansi` if container logs carry ANSI
  color codes you don't want rendered raw — nice-to-have, not required to
  ship this phase

**Complexity:** M

**Risks to check early**
- None cluster-side; the real risk is scope creep into a full log-search/
  filter UI — keep this phase to "live tail + follow toggle + container
  picker," nothing more.

**Definition of done**
```
kubectl logs -f <pod> -n <namespace>
```
running in one terminal and the Logs tab open on the same pod show the same
new lines within a second or two of each other.

---

## Phase 5 — Terminal (exec) ✅ done

⚠ Shipped unauthenticated, as flagged — accepted deliberately for this
local-only dev cluster rather than gated behind a feature flag. Revisit
before this ever runs anywhere reachable by anyone but the developer, and
close the gap for real in Phase 10.

**Goal:** the Terminal tab is a real shell into the pod, not a scripted demo.

> **Outcome note:** `remotecommand.NewSPDYExecutor` worked against this k3s
> v1.35.5 cluster without any protocol surprises. The WS↔exec bridge needed
> three small adapters (`wsStdin` as `io.Reader`, `wsWriter` as `io.Writer`
> for both stdout/stderr, `wsTerminalSizeQueue` as
> `remotecommand.TerminalSizeQueue`) — not much code, but exactly as fiddly
> as flagged. Verified the distroless/no-shell failure mode explicitly
> (`registry.k8s.io/pause:3.9` has no `/bin/sh`): the session ends with a
> clear in-terminal error instead of hanging.

**Backend**
- New WebSocket endpoint, e.g.
  `GET /api/v1/pods/{namespace}/{name}/exec?container=&command=`, using
  `k8s.io/client-go/tools/remotecommand` (`NewSPDYExecutor`) against the
  pod's `exec` subresource — ships with `client-go`, no new dependency.
  Translate WS frames ↔ the exec `Streams` (stdin/stdout/stderr), plus a
  `remotecommand.TerminalSizeQueue` for resize events coming from the
  frontend.

**Frontend**
- Replace `TerminalPane`'s scripted local-echo (`src/components/ui/TerminalPane.tsx`)
  with a real terminal component backed by `xterm.js`, connected to the exec
  WebSocket. Resize events from `xterm-addon-fit` forward to the backend's
  size queue.

**New dependencies**
- `go.mod`: none (`remotecommand` ships with `client-go`)
- `package.json`: `@xterm/xterm`, `@xterm/addon-fit`

**Complexity:** L — WS framing for stdin/stdout/stderr/resize, PTY
allocation, and `xterm.js` wiring are all genuinely fiddly.

**Risks to check early**
- Containers built from distroless/scratch images have no shell at all —
  design an explicit "no shell available" error state rather than a hung
  connection.
- Confirm the target k3s version's kubelet still serves SPDY exec (the
  WebSocket-based exec subprotocol is the newer alternative in recent K8s
  releases) — check before committing to `remotecommand`'s SPDY executor
  specifically.
- The unauthenticated-exec exposure window called out at the top of this
  file — decide the mitigation (feature flag vs. accept for local-only use)
  before this phase ships, not after.

**Definition of done**
Open the Terminal tab on a real pod, run `ls /` and `whoami` — output
matches `kubectl exec -it <pod> -n <namespace> -- sh -c 'ls / && whoami'`.

---

## Phase 6 — ConfigMaps & Secrets ✅ done

**Goal:** real ConfigMaps/Secrets, with secret values gated behind an
explicit, audited reveal action — never sent to the frontend by default.

> **Outcome note:** returns the *decoded* plaintext on reveal (not the
> base64 wire form Kubernetes stores it as) — that's what "reveal the
> secret" actually means to a user, matching how other K8s UIs behave.
> Genuinely binary secret values (not text/PEM) would render oddly through
> a JSON string; not handled specially, since real-world secrets people
> want to *read* are virtually always text. Also added a namespace filter
> input to both pages (same pattern as Workloads' Phase 1 filter) — not
> explicitly asked for here, but a real cluster's unfiltered secret/
> configmap list includes every namespace's `kube-root-ca.crt` and Helm's
> internals, which gets noisy fast.

**Backend**
- `GET /api/v1/configmaps?namespace=`, `GET /api/v1/secrets?namespace=` —
  metadata + key names only; secret values are never included here, not
  even masked-but-present (don't send `"••••"` as a stand-in for real
  base64 — send nothing, so there's nothing to accidentally leak client-side).
- `POST /api/v1/secrets/{namespace}/{name}/reveal` — body specifies which
  key(s); decodes and returns the value(s) for **that request only**, and
  writes an audit log line via the Phase 0 `slog` logger on every call
  (who — best-effort as source IP until Phase 10 gives you a real identity;
  when; which secret/key). Response gets `Cache-Control: no-store` so
  neither the browser nor any intermediary caches a decoded secret.

**Frontend**
- `ConfigMapsPage`/`SecretsPage` swap `lib/mock/configmaps.ts` /
  `lib/mock/secrets.ts` for real fetches through `ListDetailSplit`
  (component itself needs no changes).
- Secrets' "Show" button now calls the reveal endpoint (loading state per
  key while in flight) instead of just flipping a local `revealed` boolean
  over an already-present mock value. Keep the decoded value in local
  component state only — don't let it land in the SWR cache, so navigating
  away and back re-masks it and doesn't silently keep the plaintext around.

**New dependencies**
- `go.mod`: none
- `package.json`: none

**Complexity:** M

**Risks to check early**
- Audit log lines must never include the decoded value itself — log the
  key name and requester, never the secret content, or the audit log
  becomes exactly the leak it's meant to catch.
- "Who" in the audit log is genuinely incomplete until Phase 10 — note
  that explicitly in the log line format (e.g. `identity=anonymous(ip=...)`)
  rather than implying more attribution than you actually have.

**Definition of done**
Click "Show" on a real secret key in the UI → the backend's stdout shows an
audit line for that exact reveal, immediately. Open the Network tab in
browser devtools during the initial ConfigMaps/Secrets page load: the
`GET /api/v1/secrets` response contains no decoded values anywhere, only
after the explicit reveal call does the value appear in a response body.

---

## Phase 7 — Topology graph ✅ done

**Goal:** the topology graph is computed from the real cluster graph, for
any namespace, not hard-coded to one `auth`/`keycloak` shape.

> **Outcome note:** the manual layered-column layout held up fine — never
> needed `dagre`/`elkjs`. Implemented Service→Pod and Deployment→Pod as
> separate edges exactly as specced (not collapsed into a single
> Service→Deployment edge), so a pod targeted by both shows two incoming
> lines; this reads fine visually. ConfigMap/Secret "in use" status is
> computed as a post-pass over collected edges once every Deployment's pod
> template has been scanned. One real limitation surfaced testing against
> `kube-system`: a rank with a dozen-plus nodes (ConfigMaps/Secrets, mostly
> Helm-internal) gets visually cramped — still fully functional (click/
> select all work), just not pretty at that density. Left as-is rather than
> reaching for a layout library over a cosmetic-only issue.

**Backend**
- `GET /api/v1/topology?namespace=X` assembles the graph server-side (the
  frontend should never have to guess relationships):
  - Ingress → Service: match `Ingress.spec.rules[].http.paths[].backend.service.name`.
  - Service → Pods: match `Service.spec.selector` labels against Pod labels.
  - Deployment → Pods: match `Deployment.spec.selector` labels directly
    against Pod labels (skip the ReplicaSet hop for simplicity — the more
    "correct" traversal via owner references matters mainly if multiple
    Deployments have overlapping selectors, which is a rare misconfiguration
    worth a code comment rather than upfront complexity).
  - Deployment → ConfigMap/Secret: scan the pod template's
    `envFrom`/`env[].valueFrom`/`volumes` for `ConfigMapRef`/`SecretRef`
    names.
- No new dependency — this is assembly logic over data you already fetch
  elsewhere, not a new K8s API surface.

**Frontend**
- Replace the hard-coded 7-node fixed-position layout in
  `src/app/(shell)/topology/page.tsx` with a real layout, since node count
  and shape now vary per namespace. Start with a **manual layered-column
  layout** (Ingress column → Service column → Deployment column → Pods
  column, with ConfigMap/Secret hanging off the Deployment column) — the
  graph shapes here are constrained enough that this likely covers it
  without a full graph-layout library. Reach for `dagre` or `elkjs` only if
  that turns out insufficient in practice.
- The Topbar's namespace context (currently the decorative "namespace: auth"
  button on this page) becomes real here, at least for Topology.

**New dependencies**
- `go.mod`: none
- `package.json`: none initially; `dagre` or `elkjs` only if the manual
  layout doesn't hold up

**Complexity:** L — mostly on the backend graph-assembly side; the frontend
layout work is medium once the manual-columns approach is chosen.

**Risks to check early**
- None cluster-side. The real risk is scope creep into a generic graph
  library before confirming the simple layered layout is actually
  insufficient — validate with 2–3 real namespaces of varying shape first.

**Definition of done**
Open Topology for the real `auth` namespace: same overall shape as today's
mock (Ingress → Service → Deployment → 2 Pods, Secret/ConfigMap alongside),
but with live pod names and status. Switch to a differently-shaped namespace
(e.g. `default`, with a different Ingress/Service/Deployment count) and
confirm the graph actually reflects that different shape, not a resized
copy of the `auth` layout.

---

## Phase 8 — Ingress / Gateway API ✅ done

**Goal:** Network page on real data, with an honest "not installed" state
for Gateway API rather than an empty table or a crash.

> **Outcome note:** the risk flagged below turned out backwards for this
> specific cluster — `k3d-vinaire-dev` already has the Gateway API CRDs
> installed (not stock k3d behavior; something installed them at some
> point). Verified the "not installed" path for real anyway by spinning up
> a second, genuinely vanilla throwaway k3d cluster
> (`k3d cluster create vinaire-gwtest`), pointing the backend at it via
> kubectl's current-context, confirming `apierrors.IsNotFound(err)` on the
> `List()` call correctly detects CRD absence, then tearing that cluster
> down — never touched the main dev cluster to fake this. TLS status went
> further than "a tls block exists": it fetches the referenced Secret,
> parses the actual certificate, and reports real days-until-expiry —
> tested with two self-signed certs (365-day and 5-day) and got "Valid" and
> "Expiring in 4d" respectively.

**Backend**
- `GET /api/v1/ingresses?namespace=` —
  `clientset.NetworkingV1().Ingresses(ns).List()`.
- `GET /api/v1/gateway-routes?namespace=` — via the Gateway API typed
  client. Detect CRD absence (a `List()` call against an unregistered CRD
  returns a clear "the server could not find the requested resource" /
  discovery error) and respond with
  `{"available": false, "reason": "Gateway API CRDs not installed"}`
  instead of a 500.

**Frontend**
- `NetworkPage` swaps `lib/mock/network.ts` for real fetches; the Gateway
  API tab renders a friendly empty-state message when the backend reports
  `available: false`, instead of an empty `DataTable`.

**New dependencies**
- `go.mod`: `sigs.k8s.io/gateway-api` (typed client for `Gateway`/`HTTPRoute`)
- `package.json`: none

**Complexity:** S/M

**Risks to check early**
- **Check now:** stock k3s/k3d does **not** ship Gateway API CRDs by
  default (Traefik's Gateway API support is opt-in). Confirm this against
  your actual target cluster before assuming the "not installed" path is
  even reachable to test — if it's genuinely never installed anywhere you
  test against, you're validating the happy path only. Either install the
  CRDs on a test cluster or explicitly accept that this path stays
  code-reviewed-but-not-manually-verified for now.

**Definition of done**
Ingress tab matches `kubectl get ingress -A` for real hosts/backends. On a
vanilla k3d cluster with no Gateway API CRDs, the Gateway API tab shows the
"not installed" message — confirming the not-installed path works without
crashing the page.

---

## Phase 9 — Write actions (Restart / Delete / Rollback) ✅ done

**Goal:** Restart/Delete/Rollback buttons are real and hit the Kubernetes
API directly via client-go — no git/PR layer.

> ⚠ **This deliberately supersedes the GitOps-PR approach this phase
> originally had, and the read-only-UI rule AGENTS.md previously stated
> without exception.** This was an explicit decision by the project owner,
> not an oversight. AGENTS.md's core rule has since been updated to match:
> it now names these exact three endpoints as the deliberate, narrow,
> audited exception to `internal/k8s`'s read-only default, instead of
> forbidding all writes outright. Anyone adding a fourth write endpoint
> should raise it first, per that rule.
>
> **Outcome note:** verified end-to-end against `k3d-vinaire-dev` with a
> real `Deployment` (3 revisions, distinct images per revision). Clicking
> Restart in the UI produced a real strategic-merge-patch rollout —
> confirmed via the backend's structured audit log
> (`action=restart namespace=... name=...`) and the pods being recreated.
> Rollback to revision 1 patched `spec.template` back to that revision's
> image, logged with the target revision number. Delete removed the
> `Deployment` object outright (`kubectl get deployments` showed nothing
> afterward) and the UI redirected to `/workloads`. All three went through
> the confirm-modal → toast UX exactly as specced, with zero browser
> console errors. No RBAC widening was needed in this dev setup (the
> backend already runs with a permissive kubeconfig locally) — the risk
> below still applies verbatim to any less-privileged deployment of this
> backend.

**Backend**
- Endpoints via client-go directly, no git/PR layer:
  - `POST /api/v1/deployments/{namespace}/{name}/restart` — a strategic
    merge patch of the `kubectl.kubernetes.io/restartedAt` annotation on
    the pod template (the same mechanism `kubectl rollout restart` uses).
  - `DELETE /api/v1/deployments/{namespace}/{name}` — a plain `Delete()`.
  - `POST /api/v1/deployments/{namespace}/{name}/rollback` (body:
    revision) — find the ReplicaSet carrying the matching
    `deployment.kubernetes.io/revision` annotation via `List()` on owner
    labels, take its `spec.template`, and patch the Deployment's own
    `spec.template` with it.
  - Every action is logged in structured form (who called it — for now
    just IP/timestamp, the action, the target object) — a habit that
    becomes real authentication in Phase 10 without needing to touch this
    code again, only the identity source.

**Frontend**
- Restart/Delete/Rollback buttons become real and clickable — a
  confirmation modal before sending ("Really restart keycloak?"), and a
  success/error toast after the backend responds.

**New dependencies**
- `go.mod`: none — the same `k8s.io/client-go` already in use since
  Phase 1.
- `package.json`: none.

**Complexity:** S — all three actions fit into client-go without anything
exotic; rollback is the least trivial of the three, but still just a
couple dozen lines.

**Risks to check early**
- At this point the backend's service account needs `patch`/`delete`
  permissions on deployments (the read-only phases only needed
  `list`/`get`/`watch`) — the Role/ClusterRoleBinding the backend
  authenticates with needs to be widened ahead of time, or these actions
  will fail with a 403 Forbidden from the Kubernetes API itself, not from
  your own code.

**Definition of done**
Click "Restart" on a real Deployment in k3d → `kubectl get pods -w` shows
the pods being recreated. Rollback brings back the previous image tag,
visible in `kubectl describe deployment`. Delete removes the object,
visible in `kubectl get deployments`.

---

## Phase 10 — Authorization (token-first, with optional Keycloak) + a single image ✅ done

> **Outcome note:** this phase's design changed mid-implementation — an
> earlier version used a Keycloak-only OIDC bearer-token flow with an
> app-level group→namespace/action policy (`internal/authz`,
> `backend/policy.yaml`) and `next-auth` on the frontend. The project owner
> replaced that with what's described below: token-first login, a real
> Kubernetes RBAC pass-through (no app-level policy at all), and OIDC moved
> entirely server-side into the Go backend. That switch also happened to
> eliminate a local environment problem (a Proxifier install on this dev
> machine breaking Node's outbound connections — see AGENTS.md's frontend
> notes) simply by removing the only code path that needed Node to make an
> outbound call at all — the frontend is a static export now, doing
> nothing but `fetch`/WebSocket calls from the browser.
>
> Implemented and verified in full:
> - **Token mode** (`internal/authn`): verified end-to-end with a real,
>   RBAC-scoped ServiceAccount (`list`/`get`/`watch` only, bound to one
>   namespace via a plain `RoleBinding`, not cluster-admin) against
>   `k3d-vinaire-dev`. Login sets the session cookie; a request for that
>   namespace succeeds, a cluster-wide (no-namespace) list or a write
>   action both come back as a real `403` from the Kubernetes API itself
>   (`internal/api.respondK8sError` maps `apierrors.IsForbidden`/
>   `IsUnauthorized`/`IsNotFound` to the right HTTP status — this needed
>   fixing along the way, since every K8s error was originally flattened to
>   `502`). Session TTL syncs exactly to the pasted token's own JWT `exp`
>   claim (verified both with a 1-hour and a 10-minute token). Logout
>   invalidates the session immediately (`401` afterward).
> - **OIDC mode**: a real Authorization Code + PKCE exchange against the
>   dev Keycloak in `/keycloak`, entirely in the Go backend
>   (`internal/authn/oidc.go`) — verified with a real browser login (`curl`
>   for the code-exchange mechanics, then a real Chromium session for the
>   full redirect chain). The resulting session correctly gets a real `401`
>   from the Kubernetes API, since `k3d-vinaire-dev`'s API server isn't
>   itself configured with `--oidc-issuer-url` to trust this realm — that
>   cluster-side RBAC wiring is the "basic scaffold" this phase's spec
>   asked for, not a full production OIDC-to-RBAC setup.
> - **Cross-origin session cookie**: the frontend (a static export, no
>   server of its own) always calls this backend cross-origin, including in
>   local dev. `SameSite=None; Secure=true` is required for a cross-origin
>   `fetch(..., {credentials:"include"})` to carry the cookie at all —
>   confirmed working in a real Chromium browser even over plain
>   `http://localhost` (browsers treat `localhost` as a secure context, so
>   `Secure` doesn't require real TLS there). `COOKIE_SAMESITE=strict` is
>   available for a same-origin deployment instead.
> - **Single combined image**: `docker build .` at the repo root produces
>   one ~50 MB image (multi-stage: `node:22-alpine` builds the frontend,
>   `golang:1.27-alpine` builds the backend, the final layer is
>   `gcr.io/distroless/static-debian12:nonroot` — no shell, no Node/npm, a
>   non-root user by default). `docker run` of that image serves the API
>   and the static frontend from the same port (`STATIC_DIR`, see
>   `backend/static.go`) — verified directly: `/`, `/workloads`, a clean
>   extension-less route, a `/_next/static/...` asset, and
>   `/api/v1/auth/config` all resolved correctly from one running
>   container, and `docker exec ... sh` failed with "no such file" —
>   confirming no shell (let alone Node/npm) exists in the final layer.
> - **Static export routing**: `[namespace]/[name]` dynamic route segments
>   don't work with `output: "export"` (pod/deployment names aren't known
>   at build time), so the two detail pages moved to
>   `/workloads/{pods,deployments}/detail?namespace=&name=` — every `Href`
>   the backend generates (`internal/api.detailHref`) and the one
>   frontend-side link (the deployment detail page's pod-rows table)
>   updated to match. `next dev` still runs as a normal dev server with hot
>   reload — `output: "export"`'s constraints only bind at `next build`.
> - Also removed as part of this rework: `next-auth`, the old
>   `internal/authz` package, `backend/policy.yaml`, and the
>   `frontend/docker-compose.dev.yml` container-workaround this phase
>   briefly needed before OIDC moved server-side — see AGENTS.md's
>   "Authentication (Phase 10)" and "Rendering model" sections for the
>   current design.

**Backend**
- An `AuthProvider` interface with implementations switched via `AUTH_MODE`:
  - `"token"` (default) — login via a pasted Kubernetes ServiceAccount
    token.
  - `"oidc"` — login via Keycloak (or any OIDC provider), available as an
    option once Keycloak is deployed in the cluster.
  - `"disabled"` — for local k3d development, no login at all.
- **Token mode:**
  - `POST /api/v1/auth/login` accepts a pasted K8s token, stores it in a
    server-side session store (an in-memory map to start — swappable for
    Redis later without changing the interface), and generates a random
    session ID.
  - The session ID is handed to the browser as a cookie with
    `HttpOnly` + `Secure` + `SameSite=Strict` — the browser never receives
    or can read the raw K8s token via `document.cookie`.
  - Middleware on every protected route pulls the K8s token out of the
    server-side session by cookie and attaches it to the Kubernetes API
    request's `Authorization` header itself.
  - Session TTL is synced to the K8s token's own TTL (the token is created
    via `kubectl create token --duration=...`) — the session is invalidated
    once it expires, requiring a fresh login.
  - `POST /api/v1/auth/logout` — removes the session from the store and
    clears the cookie.
- **OIDC mode** (active when `AUTH_MODE=oidc`):
  - Authorization Code flow with PKCE via `go-oidc/v3` + `oauth2`.
  - Issuer URL/client ID/secret come from env
    (`OIDC_ISSUER_URL`, `OIDC_CLIENT_ID`, `OIDC_CLIENT_SECRET`), pointing at
    a Keycloak pod in the same cluster (e.g.
    `http://keycloak.auth.svc.cluster.local/realms/vinaire`).
  - After a successful Keycloak login, the same session layer as token
    mode is used — only the identity source differs; the frontend and the
    rest of the backend see no difference.
  - Mapping Keycloak groups to Kubernetes RBAC (`ClusterRoleBinding`) — a
    basic scaffold for now, detailed rules to be refined as it goes.
- `GET /api/v1/auth/config` — tells the frontend which `AUTH_MODE` is
  active, so the UI shows the right login screen.
- README/AGENTS.md gets an example `ClusterRole` manifest with the minimal
  permission set Vinaire needs (**not** cluster-admin), plus the command
  for creating a ServiceAccount + a token with a bounded `--duration`.

**Frontend**
- A login screen: a token-paste field (token mode) + a "Sign in with
  Keycloak" button (shown only when `/api/v1/auth/config` reports `oidc`).
- Every request goes out with `credentials: 'include'` — the cookie rides
  along automatically; no token is ever stored or read from JS.
- A `401` from any protected route → redirect to `/login`.

**Also in this phase: a single backend+frontend image**
- A multi-stage `Dockerfile`: a `node` stage builds the frontend
  (`npm run build`), a `golang` stage builds the backend, and the final
  minimal layer (alpine or distroless, **must** run as a non-root user)
  holds only the Go binary and the frontend's static output next to it.
- In production, the Go backend serves that static output itself
  (`http.FileServer` or `go:embed`) from the same port as the API — one
  process, one pod, one image, the same shape as Headlamp.
- Day-to-day development still runs `npm run dev` and `go run .`
  separately with hot reload — the single image is only built for a
  prod/test deploy into k3d; the local dev loop doesn't change.

**Complexity:** M — the session layer and token login are simple on their
own, but the OIDC branch and folding the build into one Dockerfile add
real volume.

**New dependencies**
- `go.mod`: `github.com/coreos/go-oidc/v3`, `golang.org/x/oauth2` (needed
  for OIDC mode, but added now alongside the interface so it doesn't need
  revisiting later), `github.com/google/uuid` (or equivalent) for
  session-ID generation. Token mode and the combined build need no new
  dependencies.
- `package.json`: none.

**Risks to check early**
- The K8s token itself must never end up in logs — not access logs, not
  error traces; treat it like a password.
- If Keycloak isn't deployed in the cluster yet but `AUTH_MODE=oidc` is set
  anyway, the backend must fail fast at startup with a clear message
  (`"OIDC_ISSUER_URL unreachable"`), not silently break the whole service.
- Folding everything into one image makes it easy to drop basic practices
  (non-root user, a minimal base image) — this is a common mistake when
  moving from separate images to a combined one; check for it explicitly
  in code review.

**Definition of done**
Logging in with a pasted ServiceAccount token works; the browser's DevTools
show the session cookie marked `HttpOnly` and unreachable from the console
via `document.cookie`. Once the token's TTL expires, requests start getting
`401` and the frontend redirects to `/login`. With `AUTH_MODE=oidc` and
Keycloak deployed in the cluster, the "Sign in with Keycloak" button really
logs in through a real realm. `docker build .` at the repo root builds one
image; `docker run` of that image serves both the API and the frontend on
one port, with no node/npm inside the final layer.

---

## Phase 11 — Multi-cluster ✅ done

**Goal:** the Topbar's cluster picker (currently a static "prod-msk-01"
label) is real.

> **Outcome note:** `internal/clusters.Registry` builds one `Entry`
> (clientset + REST config + metrics/Gateway clients) per configured
> kubeconfig context (`CLUSTER_CONTEXTS` env var); every handler resolves
> its target from the `X-Cluster` header via `Handler.resolveCluster`,
> defaulting to the first configured cluster when absent — chose "start an
> informer hub eagerly per configured cluster" over lazy startup, per this
> phase's own risk note, since the dev setup only ever has 2 clusters
> configured. New `GET /api/v1/clusters` lists them with a `default` flag.
> Frontend: `lib/clusterStore.ts` (localStorage-backed selection, read
> synchronously by `apiFetch`/`buildStreamURL` outside of React) + a real
> Topbar dropdown sourced from that endpoint; every SWR hook's key and every
> WebSocket URL (`stream/workloads`, pod logs, exec) includes the selected
> cluster so switching it refetches/reconnects instead of showing stale
> data. Verified end-to-end over curl against two real clusters
> (`k3d-vinaire-dev` and a second `k3d-vinaire-dev-2` created for this):
> `bob`'s all-namespaces pod list differs correctly between the default
> cluster and `X-Cluster: k3d-vinaire-dev-2`, with each cluster's own,
> distinct real data (no cross-cluster leakage). Also confirmed live in a
> real browser after Phase 10's rework: the Topbar dropdown correctly shows
> both configured clusters, and switching from `k3d-vinaire-dev` to
> `k3d-vinaire-dev-2` swaps the Workloads table over to that cluster's own
> real data with no stale rows lingering from the previous one.

**Backend**
- Config: a named list of kubeconfig contexts (or separate kubeconfig
  files). Per-request cluster selection via an `X-Cluster` header or
  `?cluster=` query param, backed by a small registry
  (`map[string]*kubernetes.Clientset`, and post-Phase-2, per-cluster
  informer factories too — meaningfully more resource-heavy, see risk
  below). New `GET /api/v1/clusters` endpoint listing available contexts.
- No new dependency — `client-go`'s `clientcmd` already supports building
  configs from multiple contexts.

**Frontend**
- Topbar's cluster button becomes a real dropdown sourced from
  `GET /api/v1/clusters`; selection persisted (cookie or `localStorage`)
  and sent as a header on every API call — likely needs a small
  provider/context wrapping `apiFetch` to inject the selected cluster.

**New dependencies**
- `go.mod`: none
- `package.json`: none

**Complexity:** L

**Risks to check early**
- Phase 2's informers multiply per cluster (N clusters × informer
  factories running simultaneously) — decide whether to start informers
  eagerly for every configured cluster or lazily only for the
  currently-selected one(s) before this phase's implementation, since it
  changes the `internal/stream` package's lifecycle model from Phase 2.

**Definition of done**
Configure two kubeconfig contexts (e.g. two local k3d clusters). Switching
the Topbar dropdown reloads Workloads/Dashboard with the other cluster's
real data — no page reload required, no data from the previous cluster
lingering in the tables.

---

## Phase 12 — StatefulSet / DaemonSet / Job detail pages ✅ done

**Goal:** clicking a StatefulSet, DaemonSet, or Job row in Workloads opens a
real detail page, instead of the dead-end self-link back to the list these
three kinds currently have.

> **Outcome note:** shipped with a smaller Overview shape than Pod detail —
> metadata + labels, Events, and YAML tabs only, no CPU/Memory gauges or a
> Containers list, since those don't naturally attach to a controller object
> the way they do to a single Pod (per this phase's own scope note). Jobs
> are scoped to plain `batch/v1` `Job` objects only, not `CronJob`, matching
> `internal/k8s.ListJobs`'s existing behavior — the open question this
> phase's risk note raised. Verified end-to-end against `k3d-vinaire-dev`:
> a real `StatefulSet` (created in a throwaway namespace, deleted after)
> showed its real ready count, service name, update strategy, image, age,
> and a real "Create Pod" event; the cluster's existing
> `daemonset.apps/svclb-traefik-...` and `job.batch/helm-install-traefik`
> (both present by default in k3d/k3s) showed real desired/current counts
> and real completions/start/completion times respectively, each with a
> full real YAML tab. Clicking a real StatefulSet row in the Workloads list
> navigated to the new `/workloads/statefulsets/detail?namespace=&name=`
> route with the real data rendered — confirmed live in a real Chromium
> browser via Playwright, not just over curl. No changes were needed in
> `internal/stream` — the existing Phase 2 informers already broadcast
> `StatefulSetRow`/`DaemonSetRow`/`JobRow` diffs, which now carry real
> `Href` values instead of the `"/workloads"` placeholder.

**Backend**
- `GET /api/v1/statefulsets/{namespace}/{name}`,
  `GET /api/v1/daemonsets/{namespace}/{name}`,
  `GET /api/v1/jobs/{namespace}/{name}` — the same `Get()` + build-detail
  pattern already used for Pods (Phase 3) and, implicitly, Deployments.
  Live status updates reuse Phase 2's existing informers for these kinds;
  the detail fetch itself is a one-shot `Get()`, same as pod detail.
- Update `StatefulSetRow`/`DaemonSetRow`/`JobRow` (`internal/api/workloads.go`)
  to point `Href` at these new detail routes instead of the hardcoded
  `"/workloads"` placeholder.

**Frontend**
- Three new detail pages, one per kind, following the query-param routing
  Phase 10 established (`?namespace=&name=`, not a `[namespace]/[name]`
  dynamic segment — see AGENTS.md's "Rendering model").

**Complexity:** S — the list+detail shape is already proven twice over
(Pods, Deployments); this is repeating it, not designing something new.

**New dependencies**
- `go.mod`: none
- `package.json`: none

**Risks to check early**
- Decide whether the "Jobs" kind's detail page covers one-shot `Job`
  objects only, or also `CronJob` (a distinct resource with a different
  status shape) — don't conflate the two into one detail page design.

**Definition of done**
Click a real StatefulSet/DaemonSet/Job row in Workloads → its detail page
shows real metadata/status, not a bounce back to `/workloads`. Verified the
same way as Phase 3's pod detail (real cluster, real resource).

---

## Phase 13 — Storage (PVC / PV / StorageClass) ✅ done

**Goal:** a Storage section shows real PersistentVolumeClaims,
PersistentVolumes, and StorageClasses, including which pods actually mount
a given PVC.

> **Outcome note:** resolved this phase's own risk note by picking
> requested/provisioned capacity (`status.capacity`, falling back to
> `spec.resources.requests` for an unbound claim) over real bytes-used —
> zero new dependencies, and real bytes-used stays Phase 16's territory
> (metrics-server has no per-volume stat, only kubelet/Prometheus do). PVC
> is the only namespaced kind of the three; PV/StorageClass list pages
> correctly omit the namespace filter entirely — this was also the first
> phase to introduce a cluster-scoped Kubernetes resource, so
> `internal/k8s.ListPersistentVolumes`/`ListStorageClasses` are the first
> `List*` helpers with no `namespace` parameter. The pod-mount scan reuses
> Phase 7's topology "scan the pod spec for references" style, simplified
> to a single field read (`spec.volumes[].persistentVolumeClaim.claimName`)
> since a PVC — unlike a ConfigMap/Secret — never attaches via
> `envFrom`/`env[].valueFrom`. Verified end-to-end against `k3d-vinaire-dev`
> with a throwaway namespace, PVC, and mounting pod: the PVC list, its
> detail page (capacity, access modes, storage class, real provisioning
> events, and the mounting pod listed and linked to its own real Pod detail
> page), the cluster's real PV (`Bound`, correct claim ref), and its real
> default `StorageClass` (`local-path`, `WaitForFirstConsumer`) all matched
> `kubectl get pvc/pv/sc` — confirmed both over curl and via a live
> Chromium click-through (list → PVC detail → linked pod's own detail
> page). New sidebar "Storage" section added with a new `StorageIcon`.

**Backend**
- `GET /api/v1/pvcs?namespace=`, `GET /api/v1/pvs`,
  `GET /api/v1/storageclasses` — plain `List()` calls, same shape as every
  other list endpoint so far.
- `GET /api/v1/pvcs/{namespace}/{name}` — detail, plus a scan of every pod
  in the namespace for `volumes[].persistentVolumeClaim.claimName`
  matching this PVC, to report which pods mount it (the same
  "scan the pod spec" pattern Phase 7's topology graph already uses for
  ConfigMap/Secret references).
- This is also what backs the Dashboard's "PVC near capacity" card
  (Phase 18) — see this phase's risk note below before assuming that's a
  simple field read.

**Frontend**
- A new Storage section in the sidebar, list views for all three kinds,
  and a PVC detail page listing the pods that mount it.

**Complexity:** M — the list/detail pages themselves are easy; the
pod-mount scan and the "near capacity" data-source decision (see risk
below) are the real work.

**New dependencies**
- `go.mod`: none (core `v1` objects, already-imported client-go)
- `package.json`: none

**Risks to check early**
- A `PersistentVolumeClaim`'s own object has a requested/provisioned
  capacity, not actual bytes-used — there's no byte-level usage number
  available without a metrics source (kubelet's volume stats, or
  Prometheus, which is Phase 16's territory). Decide now whether "near
  capacity" means requested-vs-StorageClass-limit (available with zero new
  dependencies) or real bytes-used (needs a metrics source, and arguably
  belongs in Phase 16 instead) — don't discover this mid-implementation.
- `PersistentVolume`/`StorageClass` are cluster-scoped while `PVC` is
  namespaced — the namespace filter UX needs to handle this correctly, not
  offer a namespace dropdown on a cluster-scoped list.

**Definition of done**
Storage's PVC/PV/StorageClass lists match `kubectl get pvc/pv/sc -A`. A real
PVC's detail page lists exactly the pods that mount it, verified against
`kubectl describe pod` for each.

---

## Phase 14 — RBAC viewer (read-only) ✅ done

**Goal:** an Access control section shows real Roles, ClusterRoles,
RoleBindings, ClusterRoleBindings, and ServiceAccounts, with a simple
"who can do what" summary for a selected namespace.

> **Outcome note:** the summary endpoint (`GET /api/v1/rbac/summary`)
> correlates every RoleBinding in scope against a pre-fetched map of
> Roles (by `namespace/name`) and ClusterRoles (by `name`, since a
> RoleBinding can reference either kind via `roleRef.kind`) — one List()
> call per kind, not a Get() per binding, matching this codebase's existing
> "list once, correlate in memory" style (Phase 7's topology graph,
> Phase 13's PVC-mount scan). ClusterRoleBindings deliberately aren't
> folded into the per-namespace summary — they already have their own tab,
> and duplicating every cluster-wide binding into each namespace's summary
> would bury the namespace-specific bindings the summary exists to
> highlight; the UI says so explicitly. Resolved this phase's own
> scope-mixing risk the same way Phase 13 did: ClusterRole/
> ClusterRoleBinding tabs simply have no namespace filter. Verified
> end-to-end against `k3d-vinaire-dev` with a throwaway Role/RoleBinding/
> ServiceAccount (a `pods: get/list/watch` Role bound to a ServiceAccount)
> plus the real `vinaire-viewer`/`vinaire-viewer-binding` ClusterRole/
> ClusterRoleBinding created for Phase 10 — all six tabs (five list tabs
> plus the summary) showed correct real data over curl and in a live
> Chromium click-through, and the summary correctly resolved the test
> RoleBinding down to its Role's exact rule
> (`core pods → get, list, watch`).

**Backend**
- `GET /api/v1/roles?namespace=`, `GET /api/v1/clusterroles`,
  `GET /api/v1/rolebindings?namespace=`, `GET /api/v1/clusterrolebindings`,
  `GET /api/v1/serviceaccounts?namespace=` — plain `List()` calls via
  `clientset.RbacV1()`, already part of the existing client-go module.
- A per-namespace summary correlates bindings → roles → rules into a
  readable rollup — this is a static assembly over already-fetched
  objects, **not** a live `SubjectAccessReview` / "can I do X" check;
  keep the scope to "what's configured," matching this file's
  not-over-engineered spirit for policy/permission features.

**Frontend**
- A new Access control sidebar section: tables for each resource kind,
  plus the per-namespace summary view.

**Complexity:** M — the raw list/detail tables are trivial; the
bindings→roles→rules correlation for the summary view is the actual work.

**New dependencies**
- `go.mod`: none (`rbac.authorization.k8s.io` ships with client-go)
- `package.json`: none

**Risks to check early**
- `ClusterRole`/`ClusterRoleBinding` are cluster-scoped while
  `Role`/`RoleBinding` are namespaced — same scope-mixing UX question as
  Phase 13's PV/PVC; decide the sidebar/filter layout before writing the
  list pages.
- Be explicit in the UI that this shows *configured* bindings, not a live
  permission check — don't let the summary view imply a
  `SubjectAccessReview` result it doesn't actually perform.

**Definition of done**
Access control's Roles/RoleBindings/ServiceAccounts lists match
`kubectl get roles/rolebindings/serviceaccounts -n <namespace>` for a real
namespace. The per-namespace summary correctly lists which subjects are
bound to which roles.

---

## Phase 15 — Custom Resources (generic CRD viewer) ✅ done

**Goal:** a Custom Resources section lists whatever CRDs are actually
installed on the connected cluster and can list/view any of their
instances — no hardcoded per-type Go code for each new CRD.

> **Outcome note:** `go get k8s.io/apiextensions-apiserver` initially pulled
> in the full apiserver dependency tree (etcd, otel, grpc, prometheus —
> dozens of transitive modules) since that's what the *module* declares,
> but `go mod tidy` afterward reduced `go.mod`/`go.sum` to almost nothing
> extra (net +1 direct dependency line): this backend only imports the
> lightweight generated typed clientset
> (`.../client/clientset/clientset`) and API types package, never the
> actual apiserver code, so none of that heavy tree gets compiled in. The
> existing `resolveCluster` helper (Phase 10/11) was refactored into a
> shared `resolveRESTConfig` plus two thin builders —`resolveCluster`
> (typed clientset, unchanged behavior) and the new `resolveDynamic`
> (dynamic + apiextensions clients) — so the per-request, caller's-own-
> identity auth model applies to the generic CRD path exactly the same way
> it does everywhere else, with zero duplicated auth logic. Picked each
> CRD's *storage* version (always exactly one) for the dynamic client's
> GVR, sidestepping any "which served version" ambiguity. Verified
> end-to-end against `k3d-vinaire-dev`'s real installed CRDs (33 of them —
> Traefik Hub, Gateway API, k3s/Helm-controller CRDs, no throwaway test
> CRD needed): the dynamic sidebar section correctly listed every one by
> its real `Kind`; a namespaced CRD with real instances
> (`helmcharts.helm.cattle.io`, 2 real `HelmChart` objects in
> `kube-system`) showed a real list with a namespace column and its YAML
> matched `kubectl get helmchart traefik -n kube-system -o yaml` exactly;
> a cluster-scoped CRD with zero instances
> (`gatewayclasses.gateway.networking.k8s.io`) correctly returned an empty
> list with no namespace filter shown, rather than erroring — confirmed
> both over curl and in a live Chromium click-through from the dynamic
> sidebar through to a real YAML view.

**Backend**
- Discovery: enumerate installed CRDs via the `apiextensions-apiserver`
  clientset.
- Generic list/get via `k8s.io/client-go/dynamic` (`dynamic.Interface`)
  against any GVR the discovery step found — there's no typed Go struct
  for an arbitrary CRD, so this is unstructured (`map[string]any`) data
  all the way through, unlike every other phase so far.

**Frontend**
- A dynamic sidebar section built from the discovered CRD list, a generic
  table (falling back to name/namespace/age columns when a CRD's own
  printer-columns aren't used), and a YAML view for any single instance
  (reusing the existing `CodeBlock`/YAML-tab pattern from Pod/Deployment
  detail).

**Complexity:** L — the dynamic-client, discovery-driven UI is a genuinely
different shape from every previous phase (no fixed Go type ↔ fixed
frontend shape mapping); closer to Phase 2's complexity than Phase 12's.

**New dependencies**
- `go.mod`: `k8s.io/apiextensions-apiserver` (CRD discovery client — a new
  module, unlike `dynamic`, which is already a sub-package of the existing
  `client-go` dependency)
- `package.json`: none

**Risks to check early**
- Printer-columns and status shapes vary wildly per CRD — decide the
  fallback table shape (name/namespace/age, ignoring CRD-specific columns
  at first) before trying to render every CRD generically. Don't let one
  exotic CRD's shape block the others from working.

**Definition of done**
On a cluster with a real CRD installed (e.g. Gateway API's own CRDs,
already present per Phase 8's outcome note), the Custom Resources section
lists it and shows its real instances' YAML, matching
`kubectl get <crd> -o yaml`.

---

## Phase 16 — Prometheus / Loki / Alertmanager integration ✅ done

**Goal:** Pod detail and Dashboard's CPU/Memory show real historical
metrics (not just metrics-server's point-in-time numbers from Phase 3),
the Logs tab gains historical search, and the Topbar's alert bell shows
real firing alerts.

> **Outcome note:** scoped Dashboard CPU/Memory/Pods-down wiring out of
> this phase, deliberately — Phase 18's own section already claims that
> exact wiring ("Phase 13 and Phase 16 ... back them; this phase [18] only
> builds the Dashboard card shell") and Pods-down doesn't need Prometheus
> at all (it's a plain aggregation over the pod list Phase 1 already
> fetches). Phase 16 instead delivers the three backend proxies in full,
> plus the two frontend pieces its own Goal statement names concretely: the
> Logs tab's historical search and the Topbar alert bell — Phase 18 is
> what will consume the metrics proxy for the Dashboard later. All three
> proxies share one `available: false` discriminated-response shape (same
> pattern as Phase 3's metrics-server and Phase 8's Gateway API) rather
> than three different ad-hoc shapes. `guessLogLevel` (the log-level
> heuristic) is intentionally duplicated from `internal/stream/logs.go`
> rather than shared — `internal/stream` already imports `internal/api`
> for its Row-mapper functions, so the reverse import would cycle; a
> shared package felt like premature abstraction for five lines of code.
> The Loki proxy assumes a `namespace`/`pod` label scheme (the common
> Promtail/Grafana Agent convention) — a differently-labeled Loki simply
> won't find a pod's logs, a real but accepted limitation of proxying
> rather than reimplementing label discovery. Verified end-to-end: with no
> `PROMETHEUS_URL`/`LOKI_URL`/`ALERTMANAGER_URL` configured, all three
> endpoints correctly returned `available: false` with a clear reason
> (never a 500, never fabricated data). With all three pointed at minimal
> mock HTTP servers replaying real Prometheus/Loki/Alertmanager response
> shapes (no real observability stack needed to validate the proxy/parsing
> logic itself): `/api/v1/alerts` correctly mapped severity to
> statusColor and fell back to `annotations.description` when `summary`
> was absent; `/api/v1/metrics/query` correctly forwarded Prometheus's raw
> response under `result`; the Logs tab's History mode against a real pod
> (`coredns` in `k3d-vinaire-dev`'s `kube-system`) correctly parsed Loki's
> nanosecond timestamps and applied the ERROR/WARN/INFO heuristic — all
> confirmed live in a real Chromium browser, including the Topbar bell
> showing both a critical and a warning alert with correct colors.

**Backend**
- Proxy endpoints for Prometheus instant/range queries
  (`GET /api/v1/metrics/query?...`) — this backend forwards to a
  configured Prometheus URL, it doesn't evaluate PromQL itself.
- A Loki query proxy extending Phase 4's live-tail with historical search
  (`GET /api/v1/pods/{namespace}/{name}/logs/search?query=&since=`).
- An Alertmanager active-alerts proxy (`GET /api/v1/alerts`).
- This is also what backs the Dashboard's real CPU/Memory sparklines
  (Phase 18) — see this phase's risk note below.

**Frontend**
- Dashboard's CPU/Memory bars, sparklines, and the Pods-down card wire to
  real data; the Topbar bell shows a real feed from Alertmanager instead
  of the static red dot.

**Complexity:** L — three separate external systems to integrate
(Prometheus, Loki, Alertmanager), each with its own query language/API
shape, and any of them may simply not be installed on a given cluster.

**New dependencies**
- `go.mod`: none required strictly — Prometheus/Loki/Alertmanager all
  speak plain HTTP+JSON, proxyable via `net/http` alone; a typed client
  (`github.com/prometheus/client_golang/api`) could simplify query
  building and is worth evaluating when this phase starts rather than
  committing to hand-rolled query strings now.
- `package.json`: a charting library (e.g. `recharts`) if the existing
  hand-rolled `Sparkline` component doesn't scale to real range-query data.

**Risks to check early**
- **Check now:** none of Prometheus/Loki/Alertmanager may be installed on
  the target cluster — same pattern as Phase 3's metrics-server and
  Phase 8's Gateway API, but three independent systems this time. Design
  an explicit "unavailable" state per integration (a cluster might have
  Prometheus but not Loki) rather than one all-or-nothing observability
  flag.

**Definition of done**
On a cluster with Prometheus/Loki/Alertmanager installed and reachable:
Dashboard's CPU/Memory and Pods-down cards match what those systems report,
the Logs tab's historical search returns real matching lines from Loki, and
a real firing Alertmanager alert shows up in the Topbar bell. On a cluster
without them, each integration shows its own explicit "unavailable" state —
never zeros, never a crash.

---

## Phase 17 — Production hardening ✅ done

**Goal:** the app behaves safely and legibly outside a single trusted
developer's local machine — rate-limited writes, a durable audit trail,
and clear error/empty/loading states throughout.

> **Outcome note:** the rate limiter and audit log both key/tag on the
> caller's session identity (`internal/authn.Session.Username`, falling
> back to the session ID in token mode where there's no human username) —
> resolving this phase's own risk note about not keying on source IP alone.
> Chose a 1/sec-sustained, burst-5 token bucket per identity, applied via a
> `chi` sub-router group wrapping just the three Phase 9 write routes, so
> every other endpoint is untouched. The durable audit sink
> (`internal/audit`, `gopkg.in/natefinch/lumberjack.v2`) sits alongside the
> existing stdout `slog` line rather than replacing it — both
> `deployment_actions.go`'s three actions and `secrets.go`'s reveal now go
> through one shared `Handler.auditLog` (previously two separate ad hoc
> implementations). Retention is explicit per the risk note: 10MB/file, 5
> rotated+compressed backups, 30-day max age. The clearer-403 fix turned
> out to need no per-handler changes at all: Kubernetes' own Forbidden
> message already names the verb/resource/namespace
> (`cannot patch resource "deployments" in API group "apps" in the
> namespace "x"`) — the actual problem was this backend's own
> `fmt.Errorf("restart deployment: %w", err)`-style wrapping prefix
> appearing in front of it, so `respondK8sError` now unwraps to the
> underlying `*apierrors.StatusError` and returns its clean message
> directly, a single-place fix with no call-site churn. On the frontend,
> `Toast`/`ConfirmModal` turned out to already be properly extracted,
> generic shared components (`components/ui/`) with a single consumer
> (Deployment detail) rather than page-inline code — nothing to
> generalize there. The real gap was loading/empty states: a new
> `TableSkeleton`/`ListSkeleton` (`components/ui/Skeleton.tsx`) replaced
> every list page's bare "Loading…" text — wired directly into `DataTable`
> itself (one change covering Workloads, Storage, Access control, Custom
> Resources, Network) plus the two `ListDetailSplit` pages (ConfigMaps,
> Secrets) — and every list's `emptyLabel` was made specific
> (`No deployments found in namespace "x".`, not a generic "Nothing here
> yet."). Detail pages and Dashboard/Topology were left out of this pass —
> the Definition of done below scopes to list pages specifically.
> Verified end-to-end against `k3d-vinaire-dev`: hammering the restart
> endpoint got 5 real `200`s then real `429`s, refilling at 1/sec exactly
> as configured; the audit log recorded exactly the successful actions
> (none of the rate-limited ones) and every entry survived killing and
> restarting the backend process; a real RBAC-restricted ServiceAccount's
> forbidden restart attempt came back with the clean Kubernetes message,
> no internal wrapping prefix; and a real browser confirmed both the
> skeleton (via an artificially delayed API response) and a specific
> empty-state message for a nonexistent namespace on Workloads.

**Backend**
- Rate limiting on the three write endpoints (Phase 9) — a simple
  per-identity token bucket, not a general API gateway.
- A persistent audit log: Phase 9/10's structured
  `slog.Warn("write action", ...)` lines currently only go to stdout; this
  phase gives them a durable sink (a rotated log file, or a small
  append-only store) so they survive a pod restart.
- Explicit 403 handling: `internal/api.respondK8sError` (Phase 10) already
  maps `apierrors.IsForbidden` to a `403` status — this phase makes the
  response *body* clearer too (a specific "you don't have permission to X
  in namespace Y" message derived from the request, not the raw
  Kubernetes error string forwarded as-is).

**Frontend**
- A shared toast/error-handling system generalized from the Deployment
  detail page's existing `Toast`/`ConfirmModal` pattern (Phase 9) across
  the whole app, loading skeletons instead of bare "Loading…" text, and
  explicit empty states ("No pods in this namespace") everywhere a list
  can legitimately be empty.

**Complexity:** M — no individual piece is hard, but "consistently
everywhere" is real surface area across every existing page.

**New dependencies**
- `go.mod`: a rate-limiting helper (`golang.org/x/time/rate` — already an
  indirect dependency per `go.mod`, just needs promoting to direct) or
  hand-rolled; a log-rotation library (e.g.
  `gopkg.in/natefinch/lumberjack.v2`) only if going the rotated-log-file
  route rather than an append-only store.
- `package.json`: none, assuming the existing `Toast`/`ConfirmModal`
  components generalize rather than needing a new UI library.

**Risks to check early**
- Rate limiting needs a real identity to key on — Phase 10's session
  (`internal/authn.Session`) gives exactly that. Don't key on source IP
  alone once real auth exists, or multiple users behind the same NAT/proxy
  would throttle each other.
- Decide the audit log's retention/rotation policy explicitly before
  shipping — unbounded growth on a long-running pod is a real risk.

**Definition of done**
Hammering a write endpoint past its rate limit gets a clear `429`, not a
silently-dropped or slow request. The audit log survives a pod restart
(`kubectl delete pod` on the backend, confirm prior entries are still
there). Every existing list page shows a real loading skeleton and a real
empty state against an empty namespace, not a blank white area.

---

## Phase 18 — Dashboard / Overview (finishing with real data) ✅ done

**Goal:** the Dashboard's cards (Pods down, Healthy pods, Namespaces, PVC
near capacity, CPU/Memory, Drifted from Git) all show real data or an
explicit, honest "unavailable" state — never a fabricated zero.

> **Outcome note:** "pods down" is defined as any pod whose computed
> status color (the same `podStatus` helper every workload list already
> uses) isn't `ok` — Pending/CrashLoopBackOff/Failed/etc. all count,
> matching what a human scanning the Workloads table would call "down."
> ArgoCD detection reused Phase 15's exact generic-CRD machinery
> (`k8s.GetCRD` for discovery, the dynamic client for listing) applied to
> one specific, well-known CRD (`applications.argoproj.io`) instead of a
> user-selected one — no new capability needed, just a new caller. A
> `discardResponseWriter` (a `http.ResponseWriter` that no-ops) lets the
> ArgoCD check reuse the existing `resolveDynamic` unchanged: if it fails,
> the drift fields just stay zero/unavailable instead of failing the whole
> dashboard summary. Hit and fixed a real bug during testing: `sample`
> slices built with a bare `var x []string` marshal to JSON `null` when
> never appended to, not `[]` — crashed the frontend's `.length` check;
> fixed by initializing with `make([]string, 0, n)` instead, the same
> pattern already used everywhere else in this codebase for exactly this
> reason. PVC-near-capacity and CPU/Memory are hardcoded frontend stubs (no
> backend field at all) rather than a `null`-valued API field, since Phase
> 13/16 already made clear there's no real "near capacity" or historical
> CPU/Memory number to fetch yet regardless of what the Dashboard asks for.
> `StatCardData.value` became `number | null`, rendered as a visibly muted
> "—" (distinct styling, not just a dash character) instead of a bold
> number — resolving this phase's own risk note about not looking like a
> real zero. Verified end-to-end against `k3d-vinaire-dev`, including
> during a real cluster restart (the dev machine had gone to sleep
> overnight): Pods down/Healthy pods correctly reflected the cluster's
> actual transient recovery state (6 down while pods were
> `ContainerCreating`, settling to 0 once stable) before settling to
> matching `kubectl get pods -A` exactly; the events feed showed real
> recent cluster events; and ArgoCD detection was verified both ways with a
> throwaway CRD + two Application instances (one `Synced`, one
> `OutOfSync`) — the card appeared with the correct drifted count and
> sample name when "installed," and disappeared entirely (confirmed via
> DOM text, not just a screenshot) once the CRD was removed again, all
> confirmed in a live browser.

**Backend**
- `GET /api/v1/dashboard/summary` — aggregates pods-down/healthy-pods
  counts and per-namespace pod counts from the same pod list Phase 1
  already fetches; no new Kubernetes API surface, just a new aggregation
  endpoint over existing data.
- `GET /api/v1/events?namespace=&limit=20` — a general recent-events feed
  (cluster-wide or namespace-scoped), distinct from Phase 3's per-object
  event filter; sorted by timestamp.
- ArgoCD detection: a discovery check for the `applications.argoproj.io`
  CRD (the same `apierrors.IsNotFound`/`meta.IsNoMatchError` pattern
  Phase 8 already uses for Gateway API) — if absent, the Drifted-from-Git
  card reports itself unavailable rather than a fabricated zero.
- PVC-near-capacity and CPU/Memory stay explicitly "unavailable" at this
  stage — Phase 13 and Phase 16 respectively are what actually back them;
  this phase only builds the Dashboard card shell and its
  honest-unavailable state.

**Frontend**
- Dashboard wires to `/api/v1/dashboard/summary` and `/api/v1/events`
  instead of mock data. Pods down / Healthy pods / Namespaces show real,
  updating numbers. PVC near capacity shows "Not available yet" instead of
  a number until Phase 13 ships. Drifted from Git hides entirely (not a
  zero) when ArgoCD isn't detected. CPU/Memory sparklines show a
  "Metrics coming in a later phase" placeholder instead of a drawn line
  until Phase 16 ships.

**Complexity:** S — almost entirely aggregation over data other phases
already fetch, plus one new discovery check; the main work is the
frontend's honest-unavailable-state handling for the two cards that stay
stubbed.

**New dependencies**
- `go.mod`: none
- `package.json`: none

**Risks to check early**
- This phase deliberately ships two cards (PVC, CPU/Memory) still stubbed —
  make sure "unavailable" is visually distinct from a real zero (a
  genuinely healthy cluster legitimately has zero pods-down, and that must
  not look identical to "we don't have this data yet"), or this phase
  quietly reintroduces the exact fabricated-zero problem it's meant to
  close.

**Definition of done**
On a real cluster, Pods down/Healthy pods/Namespaces match
`kubectl get pods -A` and `kubectl get ns`; the events feed matches
`kubectl get events --sort-by=.lastTimestamp`; on a cluster without ArgoCD,
the Drifted-from-Git card doesn't render at all, and the PVC/CPU-Memory
cards show explicit stubs, not zeros.

---

## Phase 19 — Nodes (cluster machine list + detail) ✅ done

**Goal:** a Nodes section shows the real machines in the cluster, with a
detail view for each covering capacity, conditions, taints, and which pods
are actually scheduled there.

> **Outcome note:** shipped alongside a batch of seven other fixes/polish
> items the project owner asked for together, all verified end-to-end
> against `k3d-vinaire-dev` before this single combined build+deploy+commit:
>
> 1. **Custom Resources decluttered from the sidebar.** Phase 15's dynamic
>    per-CRD sidebar section (33 entries on this cluster) moved into
>    Settings as its own "Custom Resources" tab instead — same list, same
>    links into `/custom-resources?crd=`, just out of the main nav.
> 2. **Dashboard/Node/Pod metrics were silently all "—".** Root cause
>    wasn't Phase 16 (Prometheus) at all — it was RBAC: `vinaire-viewer`
>    never granted the `metrics.k8s.io` API group, so every metrics-server
>    call (Pod detail's gauges, this phase's Node usage, the Dashboard) was
>    getting a 403 that the existing "degrade to unavailable" handling
>    quietly swallowed. Fixed by granting `get`/`list` on
>    `metrics.k8s.io`'s `pods`/`nodes` (see AGENTS.md's updated example
>    ClusterRole) — applied to the live cluster's `vinaire-viewer` role.
>    Once that was fixed, the Dashboard's Cluster CPU/Memory cards were
>    wired to real data too: `GET /api/v1/dashboard/summary` now computes
>    cluster-wide usage from Node allocatable capacity + `NodeMetricses`
>    (the same metrics-server source Pod detail already used, not the
>    Prometheus proxy the original Phase 18 draft assumed — no historical
>    time series exists to draw a real Sparkline, so the card switched from
>    a Sparkline to the same used/limit percentage bar Pod detail already
>    uses, rather than fabricating a flat line to fill one).
> 3. **Dashboard's Namespaces card no longer stretches.** Removed a leftover
>    `flex-1` that made it match the Recent Events column's height even
>    when its own content was short.
> 4. **Dashboard stat card order:** Healthy pods now precedes Pods down.
> 5. **Settings gained a "Справка" (help) tab**, in Russian per the
>    project owner's request, walking through the exact
>    ServiceAccount/ClusterRole/token/form steps this file's own
>    ClusterRole example above documents — so a first-time user adding a
>    cluster via Phase 24's UI doesn't have to go find AGENTS.md.
> 6. **Deployment detail was still 100% mock data** (`getDeployment()`
>    looked up a name-only, five-entry hardcoded table) despite Phase 9's
>    restart/delete/rollback actions already being real — the exact bug
>    the project owner hit as `Deployment "default/other" not found in
>    mock data`. Fixed with a real `GET /api/v1/deployments/{namespace}/
>    {name}`: pods matched via the Deployment's own label selector (same
>    approach Phase 9's rollback already uses to find ReplicaSets),
>    revisions from ReplicaSets carrying the
>    `deployment.kubernetes.io/revision` annotation (same mechanism
>    `kubectl rollout history` reads).
> 7. **Gateway API tab crashed the whole page** ("This page couldn't load")
>    whenever a cluster had zero Gateways/HTTPRoutes. Root cause: Go's
>    `omitempty` on a slice field drops the JSON key entirely when the
>    slice is empty (regardless of nil vs. non-nil) — `rows` disappeared
>    from the response, and the frontend crashed calling `.length` on
>    `undefined`. Same bug existed (not yet triggered) on the Alertmanager
>    and Loki search responses' `alerts`/`lines` fields — fixed all three
>    by dropping `omitempty` from response-only slice fields (they're
>    always initialized via `make([]T, 0, n)`, never actually nil), plus
>    added defensive `?? []` on the frontend read sites as a second layer.
>
> For Phase 19 itself: the roadmap draft above assumed Node CPU/Memory
> would come from Phase 16's Prometheus proxy, but `PROMETHEUS_URL` isn't
> configured on this dev cluster (only metrics-server is) — used
> metrics-server's `NodeMetricses` instead, consistent with the fix for
> item 2 above. Since informer callbacks don't carry a metrics-server
> snapshot, the live-streamed row (`stream.Event` for `kind: "nodes"`)
> never includes CPU/Memory — `internal/stream`'s `Event.Row`/
> `registerInformer` were generalized from a hardcoded `api.WorkloadRow` to
> a generic type parameter so Nodes' differently-shaped row could reuse the
> exact same informer/hub/WebSocket plumbing without a parallel pipeline;
> the frontend's `useNodesStream` does a partial-field merge (keeping
> whatever CPU/Memory the last REST fetch found) rather than
> `useWorkloadsStream`'s full-row replace, so a live status-only diff
> (e.g. a cordon) doesn't blank out the usage bars. Verified against
> `k3d-vinaire-dev`'s single node: real Capacity/Allocatable/Conditions/
> Taints/scheduled-pods in the detail view, and — per this phase's own
> definition of done — `kubectl cordon`/`uncordon` flipped the list's
> Status between "Ready" and "Ready,SchedulingDisabled" live, no refresh.

**Backend**
- `GET /api/v1/nodes` (list) and `GET /api/v1/nodes/{name}` (detail) — the
  same informer pattern already used for every other resource.
- The detail response includes Capacity/Allocatable (CPU, memory, pods),
  Conditions (Ready, DiskPressure, MemoryPressure, etc.), Taints, and the
  list of pods actually scheduled on that node (via `spec.nodeName`).

**Frontend**
- A new "Nodes" entry in the sidebar's Cluster group (next to Overview/
  Topology).
- A nodes table: Name, Status, Roles, CPU/Memory used (from the
  already-wired Prometheus proxy — Phase 16), Age.
- A detail page following the Pod/Deployment detail pattern, with an
  Overview tab (capacity, taints, conditions) and a Pods tab (what's
  running on it).

**Complexity:** S

**New dependencies**
- `go.mod`: none
- `package.json`: none

**Risks to check early**
- On clusters with autoscaling, the node list can change frequently — make
  sure the informer correctly handles node additions/removals, not just
  updates.

**Definition of done**
`kubectl cordon <node>` — the node's status in Vinaire flips to
Unschedulable without a manual page refresh.

---

## Phase 20 — Global search (⌘K) ✅ done

**Goal:** the topbar's search field (currently decorative) becomes a real,
live, cross-resource command palette.

> **Outcome note:** shipped alongside a rewrite of Settings' "Справка" help
> tab, per the project owner's feedback that its first version read like
> internal dev notes rather than something a real end user (or a colleague,
> in production) could actually follow:
>
> - It referenced "Roadmap Phase 15" by name with no explanation — replaced
>   throughout with plain descriptions of what a feature actually does, no
>   internal phase numbers anywhere in user-facing copy (confirmed via a
>   repo-wide search — the remaining "Phase N" mentions are all in code
>   comments, never rendered text).
> - It never explained *what a Custom Resource even is* or why the tab
>   exists — added a real explanation (CRDs let tools like Traefik/
>   cert-manager/ArgoCD/Helm define their own object types; this tab lists
>   whatever's actually installed and lets you browse it read-only), plus
>   what an empty list means (the type exists, no objects of it right now)
>   versus a genuine access error (the connected identity's RBAC role needs
>   that CRD's API group added).
> - It gave a single flat set of steps with no way to jump between "add a
>   cluster" and "custom resources" — restructured into a two-item side
>   nav within the tab itself (matching the request for "a side menu, one
>   item for adding a cluster, one for custom resources").
> - It silently assumed one cluster/one context and gave a "minimal"
>   ClusterRole framed as an example to customize — in practice unusable
>   without already knowing what Phase 15 was. Rewritten to: call out
>   explicitly that `kubectl` commands run against whatever context is
>   currently selected (`kubectl config get-contexts` /
>   `use-context`), which matters specifically because the project owner
>   runs multiple local k3d clusters; explain choosing/creating a
>   namespace (`kubectl get namespaces` / `create namespace`) instead of
>   silently expecting one to already exist; give the *complete*,
>   ready-to-apply ClusterRole YAML (not a "minimal example" requiring
>   customization) as the recommended path, with a clearly-labeled
>   `cluster-admin` binding offered as a fast alternative for a disposable
>   local-only cluster; and explain finding the API server address
>   (`kubectl cluster-info`) and repeating the whole flow per additional
>   cluster, switching between connected ones via the topbar picker.
>
> For search itself: `GET /api/v1/search?q=` lists each already-browsable
> resource kind live (the same `List()` call its own list endpoint already
> makes — no shared informer cache plumbed into the `api` package, since
> every other list endpoint in this codebase already does a live per-request
> list and this stays consistent with that, at the cost of the roadmap
> draft's suggested in-memory-cache optimization) and substring-matches on
> name: Pods/Deployments/StatefulSets/DaemonSets/Jobs/Nodes/PVCs (deep-link
> to their real detail page) plus ConfigMaps/Secrets/Ingresses (deep-link to
> their list page — these don't have a per-object detail route in this app
> at all yet, unrelated to this phase). Capped at 50 total results. The
> frontend's command palette (`CommandPalette.tsx`) is only mounted by
> Topbar while open, so every open is a fresh component instance — avoids
> a whole class of "reset state when a prop flips to true" effect, which
> `eslint-plugin-react-hooks`'s `set-state-in-effect` rule flags for good
> reason (cascading renders). Verified end-to-end against `k3d-vinaire-dev`:
> Ctrl+K opens from the Dashboard, typing a real pod's name returns it
> live, arrow keys move the selection, Enter opens the exact matching
> Pod/Deployment detail page and closes the palette.

**Backend**
- `GET /api/v1/search?q=...` — aggregates across every already-implemented
  resource type (pods, deployments, services, configmaps, secrets, nodes,
  etc.); a simple substring match on name for a first pass, no full-text
  index needed since the data already lives in memory via the informers.

**Frontend**
- Wire up the existing topbar search field (currently decorative,
  placeholder-only) — opens via ⌘K/Ctrl+K from anywhere in the app, live
  results as you type, arrow-key navigation through results, Enter
  navigates to the matching detail screen.

**Complexity:** M — the search mechanics themselves are simple, but
pulling different resource kinds into one unified result list with
per-type icons takes real work.

**New dependencies**
- `go.mod`: none
- `package.json`: none required on the frontend; a command-palette library
  (e.g. `cmdk`) is optional — doable without one too.

**Risks to check early**
- The result list needs to stay as live/real-time as everything else (the
  same informers) — otherwise search will surface already-deleted
  resources.

**Definition of done**
From the Dashboard, press ⌘K, start typing a real pod's name — it shows up
in results, Enter opens its Pod detail.

---

## Phase 21 — Packaging Vinaire for installation (Helm chart) ✅ done

**Goal:** Vinaire can be installed on any cluster via a standard Helm
chart, not just this dev-cluster-specific manual setup.

> **Outcome note:** the chart itself (`/charts/vinaire`) matches the plan —
> `Deployment`/`Service`/`ServiceAccount`/`ClusterRole`/`ClusterRoleBinding`
> templates, plus a `Role`/`RoleBinding` scoped to exactly the one Secret
> Phase 24's "add a cluster via the web UI" needs (this repo had *no*
> checked-in manifest at all for the live `vinaire` Deployment before this
> phase — it had only ever been applied ad hoc via `kubectl` across earlier
> phases). `values.yaml`'s `rbac.extraRules` replaces AGENTS.md's
> hardcoded Traefik/Gateway/k3s CRD groups with a generic escape hatch,
> since a chart meant for "any cluster" can't know another cluster's CRDs
> in advance. `helm` itself wasn't installed on this dev machine — added it
> (`winget install Helm.Helm`) specifically to actually run the chart
> rather than eyeball the templates, per this project's standing practice
> of verifying end-to-end rather than trusting written-but-untested YAML.
>
> Building this chart's ClusterRole from scratch (rather than copying
> AGENTS.md's existing example) surfaced two real, previously-undiscovered
> bugs that were also fixed here and backported into AGENTS.md's own
> example and the live `k3d-vinaire-dev` cluster's `vinaire-viewer` role,
> since both had been silently broken the whole time:
>
> 1. **Every WebSocket endpoint 403'd on the real deployed instance** —
>    Pod logs, the Pod terminal, and Phase 2's live table updates were all
>    quietly broken on the actual in-cluster deployment (reachable at
>    `vinaire.localtest.me`), not just theoretically: `originChecker`
>    (`internal/stream/origin.go`) only ever allowed origins in
>    `CORS_ALLOWED_ORIGINS`, which defaults to the local dev frontend's
>    `http://localhost:3100` and was never overridden on the live
>    Deployment. Plain `fetch()` calls worked regardless (browsers don't
>    apply CORS to same-origin requests, and the single combined image is
>    same-origin by design — see "Rendering model"), which is exactly why
>    this went unnoticed: the app looked like it worked. A WebSocket
>    handshake's `Origin` header gets checked unconditionally though, with
>    no same-origin exemption. Fixed by having `originChecker` allow a
>    same-origin request (`Origin`'s host matches the request's own `Host`)
>    unconditionally, in addition to the existing explicit allowlist for
>    genuinely cross-origin dev setups — confirmed via three raw WS
>    handshakes (same-origin, unlisted cross-origin, listed cross-origin)
>    hitting exactly the right outcome each time before touching the
>    browser at all.
> 2. **`pods/log`/`pods/exec` were never granted at all.** These are
>    separate RBAC subresources from `pods` itself — granting `get/list/
>    watch` on `pods` (which every phase's ClusterRole always had) never
>    implied read access to a pod's logs or exec access into it. Once (1)
>    was fixed, Logs and Terminal both progressed from "never connects" to
>    a WebSocket that opened fine and then got an explicit 403 straight
>    from the Kubernetes API — which is what actually pointed at the exact
>    missing grant. Fixed by adding `pods/log` (get) and `pods/exec`
>    (create) as their own rules.
>
> Verified end-to-end against `k3d-vinaire-dev`: `helm install
> vinaire-chart-test ./charts/vinaire -n vinaire-chart-test
> --create-namespace` brought up a working pod from a clean namespace,
> `kubectl create token` + the login screen authenticated successfully, and
> the chart's own ClusterRole correctly allowed listing real pods — all
> with zero manual manifest edits (this phase's Definition of done, word
> for word), then torn down (`helm uninstall` + delete namespace). Rebuilt
> the main image with both RBAC/origin fixes, redeployed to the live
> `vinaire` Deployment, and confirmed live in a real browser: the Logs tab
> streamed real nginx log lines, and the Terminal tab opened a real,
> working `/ #` shell prompt inside the pod.
>
> Also added, in the same batch: two more sections in Settings' "Справка"
> tab (extending Phase 20's rewrite) — "Вход по логину и паролю" (how to
> point `AUTH_MODE=oidc` at Keycloak or another OIDC provider, including
> the honest caveat that the target cluster's own API server must
> separately trust that issuer) and "Метрики, логи, алерты" (connecting
> `PROMETHEUS_URL`/`LOKI_URL`/`ALERTMANAGER_URL`, plus an explicit note
> that Grafana isn't something this app integrates with at all, and that
> Prometheus's proxy endpoint isn't wired into any visible chart yet —
> only Alertmanager and Loki currently show up in the UI).

**Backend/Infra**
- An official Helm chart under `/charts/vinaire` — Deployment (the single
  combined image from Phase 10), Service, ServiceAccount + ClusterRole
  templates with a minimal permission set (not cluster-admin), a
  `values.yaml` with an `AUTH_MODE` switch (token/oidc/disabled) and
  optional fields for `OIDC_ISSUER_URL`/`CLIENT_ID`/`SECRET` when
  `AUTH_MODE=oidc`.

**Documentation**
- An "Installation" section in README, modeled on how Headlamp documents
  it: `helm repo add` → `helm install` → `kubectl create token` → paste
  into the login screen.

**Complexity:** S

**New dependencies**
- Helm (packaging tooling only, not a project code dependency)

**Risks to check early**
- Forgetting the RBAC templates in the chart — the pod comes up fine, but
  every API request fails with 403, and that's not immediately obvious
  from the pod's own logs.

**Definition of done**
`helm install vinaire ./charts/vinaire -n vinaire --create-namespace` on a
clean k3d cluster brings up a working pod, reachable via port-forward,
with a working token login and no manual manifest edits.

---

## Phase 22 — Capacity planning (Nodes overview) ✅ done

**Goal:** Vinaire shows, per node, how much room is actually left — not
just a list of green numbers.

> **Outcome note:** `GET /api/v1/capacity` sums Requests (CPU/memory, plus
> a pod count) across every non-terminated pod per node — the same
> "Non-terminated Pods" scope `kubectl describe node` uses, since a
> Succeeded/Failed pod no longer holds any real allocation — against each
> node's Allocatable, plus a cluster-wide total. `CapacityUsage` is its own
> type (`used`/`total`/`pct`/`color`), deliberately not a reuse of the
> existing metrics-server-backed `ResourceUsage` type: this phase's own
> risk note warns against conflating "what's requested" with "what's
> actually running," and giving them different Go/TS types makes that
> mistake harder to make by accident later. Landed on the "dedicated
> sub-tab on the Nodes page" option from the two the roadmap draft offered,
> labeled explicitly as requests-based right in the UI, specifically so it
> doesn't read as a duplicate of the Nodes tab's already-existing
> metrics-server CPU/Memory columns. Hit and fixed a real bug while
> building it: `resource.NewQuantity(200, ...).MilliValue()` returns
> `200000`, not `200` — constructing a Quantity from an already-milli value
> needs `NewMilliQuantity` instead, or CPU numbers come out 1000x too high;
> memory/pod-count aren't affected since their formatters read `.Value()`,
> not `.MilliValue()`. Thresholds match the roadmap's own text — warn at
> 80%, err at 95% (deliberately short of 100, so a node gets flagged before
> it's already full). Verified end-to-end against `k3d-vinaire-dev`,
> including this phase's own Definition of done: scheduled a real
> throwaway pod requesting 10Gi memory (this node's allocatable is
> ~11.9Gi), watched the memory bar for that specific node turn from green
> to yellow at 86% in a live browser, then deleted it.
>
> Also fixed three issues raised alongside this phase:
> - **Recent events on Overview dragged the whole page down when there
>   were enough of them.** Its `overflow-auto` never had a bounded height
>   to actually clip against — a flex child's height only comes from its
>   own content unless something constrains it. Fixed with a fixed
>   `max-h-110` (440px) on the card, so it gets its own internal scrollbar
>   instead of growing forever (confirmed via `main`'s own scroll metrics
>   before/after, not just eyeballing it).
> - **The cluster picker showed the literal word "Default"** — traced to
>   `main.go`'s `buildClusterRegistry` hardcoding that exact string
>   whenever `CLUSTER_CONTEXTS` is unset. Added a `CLUSTER_NAME` env var
>   (the Helm chart now defaults it to the release name) plus, when that's
>   unset, auto-derived the resolved kubeconfig's current-context name
>   (`k8s.CurrentContextName`) — meaningless when running in-cluster (no
>   kubeconfig file exists there at all, which is exactly the live
>   deployment's actual situation), but genuinely useful for local
>   `go run .` dev, confirmed showing "k3d-vinaire-dev" instead of
>   "default" against the real kubeconfig. Set `CLUSTER_NAME=k3d-vinaire-dev`
>   on the live Deployment to match.
> - **Topology and the four "Create" buttons were investigated, not
>   changed.** Topology turned out to already be fully real (Phase 7) —
>   confirmed via a live pod/deployment/service/configmap graph with real
>   Cluster IPs in the detail panel — the "still mock" impression came from
>   the dev cluster having very little deployed, not from fake data. The
>   four "Create" buttons (Workloads/ConfigMaps/Secrets/Network) are inert
>   leftovers from the original mockup with no `onClick` at all; wiring
>   real object creation would be a new write path this file's core rule
>   says to raise first, not implement quietly — left exactly as-is
>   pending that decision.

**Backend**
- `GET /api/v1/capacity` — a cluster-wide summary: total Allocatable vs.
  total Requests/Limits across all pods (CPU, memory, and pod count vs.
  each node's max pods), broken down per node.

**Frontend**
- A new card/section on the Dashboard, or a dedicated sub-tab on the Nodes
  page — visually showing "how much is actually left" per node, with
  color coding (`--warn` above 80% usage, `--err` when close to the
  pod-count or memory ceiling).

**Complexity:** S — the data already exists from Phase 19 (nodes) and
Phase 1 (pods + their requests/limits); this is aggregation, not a new
data source.

**New dependencies**
- `go.mod`: none
- `package.json`: none

**Risks to check early**
- Requests and actual usage are different things — the UI must explicitly
  label this as requests-based capacity, not live usage (live usage needs
  Prometheus, a different metric entirely).

**Definition of done**
On a cluster where one node is nearly exhausted on memory (as happened on
a 2GB VPS), Vinaire clearly flags that specific node yellow/red — not just
a list of green numbers.

---

## Phase 23 — Automated tests against a real k3d cluster in CI ✅ done

**Goal:** CI actually catches regressions against a real Kubernetes API,
not just compiles/lints.

> **Outcome note:** `backend/integration/integration_test.go` (behind
> `//go:build integration`, so it's invisible to every normal `go build`/
> `go test ./...`) makes real HTTP requests against a real, already-running
> Vinaire backend pointed at a real cluster with
> `backend/integration/testdata/manifests.yaml` applied — one of each major
> workload kind (Deployment/StatefulSet/DaemonSet/Job) plus a Service/
> ConfigMap/Secret/PVC/Ingress, all named and namespaced predictably so
> every test asserts against a *specific* expected value, not just "some
> array is non-empty." Covers pods/deployments/statefulsets/daemonsets/
> jobs/configmaps/nodes/storage/ingresses/search/capacity/dashboard-
> summary/topology, pod and deployment detail, and — the one write path
> this suite exercises end-to-end, since this is a disposable CI-only
> cluster — a real Deployment restart. Frontend e2e
> (`frontend/e2e/smoke.spec.ts`, `@playwright/test`) does a real token
> login and clicks through every sidebar section, skipping itself
> entirely when `E2E_TOKEN` isn't set so a plain local `npx playwright
> test` doesn't fail for an unrelated reason.
>
> Verified this suite for real, not just by reading it: ran the full
> backend suite against `k3d-vinaire-dev` with its fixtures applied (all
> 17 pass), then deliberately broke the namespace filter in `Pods` (made
> it ignore the query param) to confirm this phase's own Definition of
> done — `TestPodsListAndNamespaceFilter` failed immediately and
> specifically, naming every leaked pod — then reverted. Caught two real
> bugs *in the test suite itself* this way (an exact-name match against a
> pod whose real name has a generated suffix; an uppercase `"Deployment"`
> where the topology handler actually emits lowercase `"deployment"`) —
> exactly the kind of mistake this suite is supposed to make impossible to
> ship silently, this time in the tests rather than the app. Also ran the
> e2e suite against a live `next dev` + token-mode backend with a real
> `vinaire` ServiceAccount token — full login-to-Settings walk passes.
> Additionally dry-ran the CI job's own cluster setup end to end on a
> throwaway `k3d cluster create --agents 0 --wait --timeout 120s` (the
> exact command in the workflow) to make sure a genuinely fresh cluster —
> not the long-lived dev one — behaves the same way, including confirming
> the fixture PVC's `Pending` status (k3d's `local-path` StorageClass is
> `WaitForFirstConsumer`, and nothing in the fixtures actually mounts it)
> is expected and not something the test suite needed to work around.
> The GitHub Actions workflow YAML itself (k3d install, background
> backend/frontend processes across steps, artifact upload) could not be
> executed from this environment — validated its structure (parsed with
> PyYAML, step ordering printed and checked) but a real Actions run is
> the one thing still unverified end-to-end.

**Backend**
- Integration tests (`go test` behind an `integration` build tag) that
  spin up a temporary k3d cluster in a GitHub Actions job and run real
  requests against every major endpoint — a real API server, not mocked
  client-go.

**Frontend**
- Basic e2e tests (Playwright) — token login, navigating through the
  sidebar's main sections, confirming tables actually render data.

**CI**
- Extend `.github/workflows/ci.yml` (from Phase 0) with a job that stands
  up k3d, applies test manifests, and runs both test suites.

**Complexity:** M — the real difficulty isn't the tests themselves, it's
standing up k3d inside the CI runner and managing its lifecycle (start/
stop/logs on failure).

**New dependencies**
- `go.mod`: none (stdlib `testing`)
- `package.json`: `@playwright/test`
- CI: an action for installing k3d on the runner

**Risks to check early**
- Integration tests in CI are noticeably slower than unit tests — run
  them on PRs into main / before a release, not on every push, to avoid
  bloating iteration time.

**Definition of done**
A push with a deliberately broken endpoint (e.g. a wrong namespace in a
request) fails CI, instead of going green.

---

## Phase 24 — Cluster management via the web UI ✅ done

**Goal:** connect a second (or third, ...) cluster entirely through
Vinaire's own Settings page — no editing Deployment env vars, no mounting
a kubeconfig Secret by hand, no redeploy. Added not from this roadmap's
original planning but from direct need: the project owner asked "how do I
even connect a second cluster in prod?" after multi-cluster (Phase 11) was
found to only support a static, env-var-configured list.

> ⚠ **This adds a genuinely new write path — the app writing its own
> Secret — flagged and confirmed explicitly with the project owner before
> implementing, per AGENTS.md's core rule.** It's a different *kind* of
> write from Phase 9's three (which act on a user-browsed resource, with
> the caller's own identity): this is Vinaire managing its own
> infrastructure config, with its own in-cluster identity, never exposed
> through any browse/list endpoint. See AGENTS.md's core rule for the
> full description and the narrow, namespace-scoped `Role`/`RoleBinding`
> this needed (create-only on `secrets`, get/update scoped to exactly one
> `resourceName`) — deliberately *not* an addition to the broad, cluster-
> wide read-only `ClusterRole` every browsed cluster's resources go
> through.
>
> **Outcome note:** `internal/clusters.Registry` stopped being "populated
> once at startup, read-only forever" — it now has a mutex (previously
> none at all, safe only because nothing mutated it after boot) plus
> `AddDynamic`/`Remove`, and a lifecycle hook (`SetLifecycleHook`) that
> `main.go` wires to start/stop a cluster's live-update informers. The
> hook exists specifically because `internal/stream` already imports
> `internal/clusters` (for `clientsetFor`/`restConfigFor`) — `clusters`
> importing `stream` back to start informers directly would cycle, so
> `clusters` stays dependency-free and holds only an opaque
> `func(e *Entry) (stop func())` value supplied once from `main.go`, which
> is free to import both. The same fix needed for `stream.ServeWS`'s
> `hubs` map, previously a plain `map[string]*Hub` built once and never
> touched again — now a small mutex-guarded `HubRegistry` type. Persistence
> (`internal/clusters.Store`) is one Secret (`vinaire-clusters`) in this
> backend's own namespace (detected via the standard
> `/var/run/secrets/kubernetes.io/serviceaccount/namespace` file — nothing
> in this codebase read that before), written with a fresh
> `rest.InClusterConfig()` client, deliberately not the possibly-
> `CLUSTER_CONTEXTS`-overridden `Default()` entry — `NewStore` reports
> unavailable (not an error) when the backend isn't running in-cluster at
> all, the same explicit-unavailable pattern as metrics-server/Gateway
> API/Prometheus. `POST /api/v1/clusters` verifies the submitted
> `{name, server, token, caData}` against a real `Discovery().
> ServerVersion()` call *before* persisting anything, so a bad token fails
> loudly immediately. Verified end-to-end against `k3d-vinaire-dev` (in-
> cluster deployment) and a real second cluster, `k3d-vinaire-dev-2`,
> reached from inside the first cluster's pod network via
> `host.docker.internal` (confirmed reachable — DNS resolves through
> CoreDNS's forwarder, TCP connects — with a disposable `busybox` pod
> before trusting the design): added live through the Settings page,
> immediately showed real, distinct data (5 pods/1 namespace vs. the
> default cluster's 7 pods/3 namespaces) in a live Chromium browser after
> switching the Topbar picker, survived a full pod restart
> (`kubectl delete pod`) with zero reconfiguration, and was removed
> cleanly through the same UI (confirm modal → toast), verified gone both
> in the UI and via `GET /api/v1/clusters`.
>
> Also fixed, discovered while building this: `frontend/src/lib/api/http.ts`
> was surfacing raw `{"error":"..."}` JSON response bodies verbatim as
> error messages across the whole app (reported directly by the project
> owner, seeing it on Storage/Network/Access-control after those phases'
> real RBAC gaps surfaced 403s) — `apiFetch` now extracts just the `error`
> field, and a new shared `friendlyErrorMessage` helper
> (`frontend/src/lib/api/errors.ts`) maps status codes to short, human
> copy (403 → permission explanation, 404 → "Not found.", 502/503 →
> "backend unavailable"), wired into all sixteen list/detail pages that
> render a fetch error. Separately, the actual RBAC gap itself was fixed
> too: `vinaire-viewer`'s `ClusterRole` (AGENTS.md's example, and the real
> one bound in `k3d-vinaire-dev`) never got the `persistentvolumeclaims`/
> `persistentvolumes`/`storageclasses`/`gateway.networking.k8s.io`/
> `rbac.authorization.k8s.io`/`apiextensions.k8s.io` rules Phases 8/13/14/15
> actually need — it was still exactly Phase 10's original list. Both
> AGENTS.md's documented example and the live cluster's ClusterRole were
> updated together.

**Backend**
- `internal/clusters.Registry` gains `AddDynamic`/`Remove` (mutex-guarded,
  safe to call while the app is serving traffic) and a lifecycle hook
  `main.go` uses to start/stop a cluster's informers via
  `internal/stream.HubRegistry` (also newly mutex-guarded).
- `internal/clusters.Store` persists dynamically-added clusters as a
  Secret (`vinaire-clusters`) in this backend's own namespace, using its
  own in-cluster identity — available only when actually running
  in-cluster (`NewStore` reports this explicitly).
- `internal/clusters.EntryFromStored`/`VerifyConnection` build a real
  `*rest.Config`/clientset directly from a submitted
  `{server, token, caData}` triple (bypassing kubeconfig entirely) and
  confirm it actually works before anything is persisted.
- `POST /api/v1/clusters` / `DELETE /api/v1/clusters/{name}` — add/remove,
  both audited via the existing `Handler.auditLog` (Phase 17).
  `GET /api/v1/clusters` (Phase 11) now also reports `removable` per
  cluster.

**Frontend**
- A real "Clusters" section on the Settings page (previously a static
  placeholder): the configured-clusters list (with a Remove button only
  where `removable` is true), and a form to add one (name, server URL,
  ServiceAccount token, optional PEM CA certificate — an explicit warning
  when CA is omitted, since that means skipping TLS verification for that
  cluster). Uses the existing `Toast`/`ConfirmModal` components.

**Complexity:** L — the registry/hub concurrency-safety work and the
import-cycle-driven lifecycle-hook design were the bulk of it; the
Secret-backed persistence and the HTTP handlers themselves are simple by
comparison.

**New dependencies**
- `go.mod`: none
- `package.json`: none

**Risks to check early**
- Any authenticated Vinaire session can add/remove clusters — there's no
  separate "admin vs. viewer" tier inside Vinaire itself (by design, per
  AGENTS.md: no app-level policy layer, only the target cluster's own
  RBAC). Fine for a single-trusted-operator instance; revisit before
  exposing cluster management to multiple less-trusted users of the same
  Vinaire instance.
- An added cluster's credentials are only as safe as the Secret they're
  stored in — same trust level as any other Kubernetes Secret in that
  namespace, not an extra layer of encryption.

**Definition of done**
From Settings, paste a real cluster's server URL + a ServiceAccount token
and submit — it appears in the Topbar picker immediately, no restart.
Switching to it shows that cluster's own real data. Restarting the backend
pod doesn't lose it. Removing it via Settings makes it disappear from both
the UI and `GET /api/v1/clusters`.

---

## Phase 25 — Full YAML editor (create + edit) ✅ done

> **Outcome note:** Implemented with two deliberate deviations from the
> spec above. (1) Endpoints are generic rather than per-resource:
> `POST /api/v1/resources/dry-run`, `POST /api/v1/resources` and
> `PUT /api/v1/resources` take one YAML document and resolve its Kind via
> discovery + the dynamic client, so they work for any kind the cluster
> serves — the project owner chose that over an allowlist, and AGENTS.md's
> write section was rewritten to say so (the caller's own RBAC is still the
> real limit; an ungranted verb is a real 403, verified in-cluster as the
> `vinaire` ServiceAccount). (2) Updates are pinned to a `resourceVersion`
> returned by the dry-run (the diff is computed against exactly that live
> version) instead of trusting the editor's own copy: status churn bumps
> resourceVersion constantly, which made editing a busy Deployment fail with
> a spurious 409 in the first version. Also: strict field validation
> (`FieldValidation: Strict`) is what makes a typo'd field an error — the
> dynamic client otherwise silently drops unknown fields; Secret values are
> redacted from diff responses; dry-run is outside the write rate limiter;
> Monaco is bundled (no CDN) and lazy-loaded; the diff collapses unchanged
> regions. Verified in a real browser against k3d-vinaire-dev: a typo'd
> field gave `unknown field "spec.replicaz"` with the cluster untouched;
> editing a Deployment image through the diff modal changed
> `kubectl get deployment`; "+ Create" created a ConfigMap; the Helm chart
> ClusterRole also gained the Phase 33 scale/pod-delete grants it had missed.

**Goal:** every resource's YAML tab goes from a read-only `<pre>` block to
a real create/edit surface, validated by the cluster itself before
anything is applied.

**Backend**
- `POST /api/v1/{resource}/dry-run` — accepts YAML, runs it through a
  server-side dry-run (client-go, `DryRun: []string{"All"}`) — uses the
  Kubernetes API server itself as the schema/admission-webhook validator,
  no need to bundle or maintain a separate copy of the OpenAPI schema.
- `POST /api/v1/{resource}` (create) and
  `PUT /api/v1/{resource}/{namespace}/{name}` (update) — the real apply,
  only after a successful dry-run.
- Extend the existing YAML tabs (Pod detail, Deployment detail, and every
  other detail page with one) from read-only to edit mode.

**Frontend**
- Replace the static `<pre>` blocks with Monaco Editor
  (`@monaco-editor/react`), YAML syntax highlighting, on every detail page
  that currently shows read-only YAML.
- An "Apply" button — first hits the dry-run endpoint and shows a diff
  (before/after) in a modal; a second click confirms the real apply.
- The existing decorative "+ Create" buttons (Workloads, ConfigMaps,
  Secrets, Network — currently go nowhere) open an empty Monaco Editor
  pre-filled with a template YAML for that resource kind, through the same
  dry-run → apply flow.

**Complexity:** M

**New dependencies**
- `go.mod`: none — dry-run is a standard client-go capability
- `package.json`: `@monaco-editor/react`

**Risks to check early**
- Dry-run validates the schema but doesn't replace a full code review —
  always show the diff before apply, so a change can't accidentally go out
  wider than intended.

**Definition of done**
Editing a Deployment's image via YAML in the UI and clicking Apply —
`kubectl get deployment -o yaml` shows the applied change. A deliberately
invalid YAML (a typo'd field) gives a clear error from dry-run, without
breaking anything in the cluster.

---

## Phase 26 — Browser-based port-forward ✅ done

> **Outcome note:** Four deliberate deviations from the spec above. (1) Not a
> WebSocket endpoint: the frontend opens `/proxy/…` as a plain browser
> navigation in a new tab, which can't speak WebSocket, so the byte pipe is
> the SPDY port-forward stream used directly as the HTTP transport's
> `net.Conn` (an `httputil.ReverseProxy`; WebSocket upgrades *inside* the
> proxied app go through it too, though that wasn't exercised). No OS port is
> opened — and `k8s.io/client-go/tools/portforward` is used only for its
> protocol constant, since its `PortForwarder` always binds a local listener.
> (2) The URL carries the cluster — `/proxy/{cluster}/{ns}/{pod}/{port}/` —
> because a navigation can't send the `X-Cluster` header and every
> sub-request must stay on the same cluster. (3) `https:8443` in the port
> segment selects TLS (kubectl-proxy's convention). (4) "Forward port" ships
> on Pod detail only: there is no Service detail page to put it on yet.
> **Security:** the proxied page is served from Vinaire's own origin, so a
> hostile pod UI could otherwise act with the user's Vinaire session. It is
> therefore sandboxed (`CSP: sandbox` — verified in a real browser: origin
> `null`, `document.cookie` throws, `fetch('/api/…')` is blocked), the
> session cookie/Authorization are not forwarded, and Set-Cookie is dropped.
> The cost: pod UIs that need cookies/localStorage or use root-relative asset
> paths won't fully work. **Verified against k3d-vinaire-dev:** an nginx pod's
> welcome page opened in a new tab from the button; an HTTPS pod
> (`https:8443`, self-signed) answered; a custom port worked; "nothing
> listening" returns a clear 502 (the kubelet's reason arrives on the error
> stream a millisecond after the data stream's EOF, so reads wait briefly for
> it); and the spec's own risk — forgotten connections — is closed: a
> streaming response aborted by the client or by closing the tab closes its
> pod connection (opened 8 / closed 8, gauge back to 0).

**Goal:** open a port-forward to a pod straight from the browser, the same
convenience `kubectl port-forward` gives on the command line.

**Backend**
- WebSocket endpoint `/api/v1/portforward/{namespace}/pod/{name}?port=N`
  — via client-go (`tools/portforward` + the SPDY dialer) opens a stream
  directly to the pod's port and proxies bytes between that stream and the
  browser's WebSocket connection, without opening a local OS port on the
  server itself.
- Scope for this first iteration is HTTP(S) traffic (a reverse HTTP proxy
  on an authenticated path), not general TCP — covers the large majority
  of real use cases and is significantly simpler to implement.

**Frontend**
- A "Forward port" button on Pod/Service detail — pick a port (from the
  spec's `containerPorts`), opens a new tab at a proxied address like
  `/proxy/{namespace}/{pod}/{port}/`.

**Complexity:** M

**New dependencies**
- `go.mod`: `k8s.io/client-go/tools/portforward`
- `package.json`: none

**Risks to check early**
- The proxy session must close when the tab closes or the WebSocket
  disconnects — otherwise forgotten connections to pods pile up.

**Definition of done**
A pod running any HTTP service inside it — the Forward port button opens
its web UI in a new tab without a single terminal command.

---

## Phase 27 — Namespace as a managed resource ✅ done

> **Outcome note:** Built with one deliberate narrowing of the backend spec:
> instead of `POST /api/v1/namespaces` and `PUT` endpoints for
> ResourceQuota/LimitRange, creating a namespace and adding/editing its
> quota and limit range go through Phase 25's generic YAML apply (the Phase
> 31 form for the namespace itself) — duplicate write endpoints would only
> widen the audited write surface for no gain. `DELETE /api/v1/namespaces/
> {name}` is the single new write, added to AGENTS.md's list with its
> guard rails (typed-name confirmation re-checked server-side, system
> namespaces refused). The namespace Resources tab reports `null` ("—") for
> any kind the caller's RBAC can't list rather than 0. Verified in a real
> browser against k3d-vinaire-dev: a namespace created through the UI shows
> in `kubectl get ns`; a quota (pods: 2) and LimitRange added through the UI
> really blocked a 3-replica Deployment at 2 pods (ReplicaSet event
> "exceeded quota: compute-quota"); the delete button stays disabled until
> the exact name is typed and for system namespaces. Testing also caught
> `quota` coming back as `null` (not `[]`) for quota-less namespaces, which
> would have crashed the list page.

**Goal:** Namespaces (and the quotas inside them) become a real,
browsable, editable resource in Vinaire, not something only visible as a
filter dropdown.

**Backend**
- `GET`/`POST`/`DELETE /api/v1/namespaces`, plus `GET`/`PUT` for the
  `ResourceQuota` and `LimitRange` nested inside a namespace.

**Frontend**
- A new Namespaces page (Cluster group in the sidebar) — a list with
  usage/quotas, creation via Phase 25's YAML editor, a detail screen with
  an Overview tab (editable ResourceQuota/LimitRange) and a Resources tab
  (what's actually inside it).

**Complexity:** S

**New dependencies**
- `go.mod`: none
- `package.json`: none

**Risks to check early**
- Deleting a namespace is an irreversible, cascading operation — require
  double confirmation with typing the namespace's name into the modal, not
  just a Yes/No.

**Definition of done**
Creating a namespace via the UI shows up in `kubectl get ns`; a
ResourceQuota set through the UI actually blocks exceeding the limit.

---

## Phase 28 — Helm application catalog (App Marketplace) ✅ done

> **Outcome note:** Shipped: catalog search and chart pages (README, default
> values), install, upgrade, rollback and uninstall through the Helm SDK
> (`helm.sh/helm/v3` 3.22, which needs the same client-go 0.37 line the project
> already used), a Marketplace section with Catalog and Installed tabs, and a
> Settings help page. Decisions: **(1) Identity** — Helm gets the *caller's own*
> `rest.Config`, never Vinaire's ServiceAccount, so a chart can't do more than the
> user could; the ROADMAP's risk note about "Vinaire's own ServiceAccount needs
> Secret rights" therefore became "the *caller* needs Secret rights in the target
> namespace". **(2) Repositories only from configuration** (`catalog.json` /
> `CATALOG_CONFIG`, https, no credentials): a request can't name a repository or
> URL. The HTTP client refuses loopback/link-local/multicast on the connected
> address, doesn't follow a redirect out of https, caps index/chart sizes, and a
> chart is used only if its download matches the **sha256 in the index** (no
> digest, no install). **(3) Audit** — `helm-install|upgrade|rollback|uninstall`
> plus `-failed` (a failed install can leave objects), never the values;
> reading a release's values (needed to pre-fill an upgrade) is audited as
> `helm-reveal-values`. **(4) Node pinning** works only for charts with a
> top-level `nodeSelector` value; any other layout gets an explicit error rather
> than a guessed path. **(5) The release's source repository** is stored as a
> release label (`vinaire.io/catalog-repo`), since Helm doesn't remember it; for
> releases installed elsewhere the Upgrade dialog asks. **(6) Deviations:** no
> schema-driven form (`react-jsonschema-form` was optional) — the YAML editor sits
> beside the read-only defaults and Helm validates against `values.schema.json` on
> install; the first default list was only six repositories — **widened afterwards
> to about fifty sources by category** (see CHANGELOG), because a catalog without
> PostgreSQL or Kafka is not much of a catalog; **OCI registries are supported**
> (anonymous, TLS-only, size checked from the manifest, content verified by digest,
> read through `oras-go` rather than Helm's registry client, which would use the
> host's Docker credentials) and bring Bitnami's PostgreSQL/MySQL/Redis/Kafka/
> RabbitMQ — Bitnami's old HTTP repository is closed (403 via Broadcom), but its OCI
> charts are alive and point at `bitnami/*:latest` images that exist; `:latest` is
> the only tag Bitnami's free images have, which the catalog says openly. An OCI
> install was verified end to end (Bitnami memcached: pod running, then uninstalled).
> Hashicorp's repository answered 403 from this network (a CloudFront region block)
> and was left out; Artifact Hub as a search source was **deliberately not** added (it
> would let a third party's listing choose what Vinaire installs). **Verified** against the real dev cluster and real repositories:
> pushgateway installed on a chosen node (`helm list` shows it, the pod runs on that
> node, the nodeSelector is on the Deployment); a duplicate name returned 409; a
> chart without a top-level nodeSelector plus a node returned 400; an unknown
> repository 404; upgrade to an older version with new values changed replicas;
> upgrading to a different chart was refused; rollback restored the old state;
> uninstall without the typed name was refused and with it removed everything.
> With a read-only ServiceAccount the cluster answered real 403s for list,
> install and uninstalling Traefik, and Traefik was untouched. The audit lines
> were all present and neither the token nor any values appeared in the log. Not
> exercised live: a chart whose CRDs are missing (the hint is unit-tested), and
> the browser UI itself (type-checked, linted and built, but not clicked through).

**Goal:** install real Helm charts onto the cluster from a browsable
catalog inside Vinaire, without touching a terminal.

**Backend**
- Helm as a Go library (`helm.sh/helm/v3/pkg/action`, `pkg/repo`), **not**
  shelling out to the `helm` binary.
- `GET /api/v1/catalog/charts?search=...` — search across configured Helm
  repositories (the repo list comes from config).
- `GET /api/v1/catalog/charts/{repo}/{chart}` — description, versions, the
  chart's default `values.yaml`, and `values.schema.json` if the chart
  ships one.
- `POST /api/v1/catalog/install` — repo+chart+version, namespace, release
  name, values, including a `nodeSelector` when a specific node is chosen.
- `GET /api/v1/catalog/releases`, `POST .../upgrade`, `POST .../rollback`,
  `DELETE .../uninstall` — all via the Helm SDK.

**Frontend**
- A "Marketplace" section in the sidebar — chart cards, search.
- An install page: a form generated from `values.schema.json` when
  present, otherwise the YAML editor (Phase 25); a namespace picker,
  release name field, and a node dropdown (Phase 19) for `nodeSelector`.
- An "Installed releases" section — Upgrade/Rollback/Uninstall.

**Complexity:** L

**New dependencies**
- `go.mod`: `helm.sh/helm/v3`
- `package.json`: `react-jsonschema-form` (optional — only needed for the
  schema-driven install form)

**Risks to check early**
- Vinaire's own ServiceAccount needs rights on Secrets in the target
  namespace (Helm stores releases as a Secret).
- Some charts require CRDs that Helm doesn't always install ahead of the
  main chart — surface that failure explicitly rather than a generic
  "install failed."
- Keep the repository list configurable, not hardcoded.

**Definition of done**
Pick `postgres` from the catalog via the UI, specify a namespace and a
specific node, click Install — `helm list` shows the release, and
`kubectl get pods -o wide` shows the pod scheduled on exactly the chosen
node.

---

## Phase 29 — GitOps sync with a choice of backend (ArgoCD or native) ✅ done

> **Outcome note:** Shipped to the spec, with decisions made with the project
> owner before coding (this phase adds write paths): **(1) Identity** — native
> mode runs with nobody logged in, so it applies as a *ServiceAccount token the
> user supplies per source* (checked against the cluster when the source is
> created; a cluster-admin token is flagged), not as Vinaire's own identity. **(2)
> Git** — HTTPS plus an optional read-only token, via `go-git` in memory (no git
> binary, nothing on disk, no argument injection), through a new shared guarded
> HTTP client (`internal/netguard`, which the Helm catalog now uses too); SSH was
> left out. **(3) No pruning** — poll + apply only; removed objects are listed as
> "no longer in git" (kept in memory for the process's life). **(4) Argo CD mode**
> lists Applications, creates one through Phase 25's generic apply (a template, no
> endpoint of its own) and "Sync now" sets the Application's `operation`. Other
> decisions: the mode and the sources are a sealed document next to the cluster
> registry (new `DocStore`; the Secret store now preserves its other keys on save —
> it used to overwrite the whole Secret), and it refuses to store tokens when the
> store isn't encrypted; "in sync" is a server-side dry-run compared with the live
> object — **found by testing**: a dry-run keeps the live resourceVersion, so the
> first version (comparing resourceVersions) called every change "Synced"; `force`
> ("take over fields") is an opt-in per source because without it a field changed by
> kubectl is a conflict, which is what keeps Vinaire from fighting another
> controller. Ordering is Namespaces → CRDs → the rest, with one retry after the
> cluster's API discovery is refreshed (so a custom resource can follow its CRD in one
> sync). **Verified** against the real dev cluster with a real `git http-backend`
> server: a manifest pushed to the repository appeared in the cluster as the limited
> ServiceAccount with no `kubectl apply` (field manager `vinaire-gitops`, labelled with
> its source); a new commit updated it; no-op polls left the resourceVersion alone; a
> Namespace the account may not create came back as the cluster's real 403 on that
> object while the rest synced; a hand edit was reported as a conflict (naming
> `kubectl-patch` and the field) and, with take-over on, reverted within one poll;
> with auto-sync off a poll only reported and Sync now applied; an object removed from
> git was listed as an orphan and **not** deleted; the source and its tokens survived
> a restart; the tokens were not in the backend log, the API responses or the audit
> lines, and the data file was sealed. Argo CD mode was exercised against the
> `applications.argoproj.io` CRD with a stand-in Application (list, detection, the
> native-mode warning, Sync now, a second sync refused as already pending, 404) — **not
> against a real Argo CD controller**, so the sync operation being picked up is
> unverified. Not clicked through in a browser (type-checked, linted, built).

**Goal:** every registered cluster (Phase 11) can have its own GitOps
story — a real ArgoCD it already runs, a minimal built-in poller for
clusters that don't, or nothing at all.

**Backend**
- `GITOPS_MODE` as a setting on each individual registered cluster (not a
  single global env var — different clusters in Phase 11's multi-cluster
  setup may be in different situations): `"argocd"` | `"native"` |
  `"off"`.
- `"argocd"` — extends the existing ArgoCD-detection logic (`isArgoManaged`
  from Phase 9): view/create `Application` resources via the dynamic
  client.
- `"native"` — a minimal in-house poller for clusters without ArgoCD: a
  config of `{repoURL, path, targetRevision, cluster}`, a backend worker
  periodically does a `git pull`, applies manifests via server-side apply
  (Phase 25) to the target cluster, and stores the last-applied commit
  hash plus a Synced/OutOfSync status.
- `"off"` — the GitOps section isn't shown for that cluster at all.

**Frontend**
- A GitOps section in the sidebar (Cluster group) — a list of sync sources
  per cluster, their status, and a "Sync now" button.

**Complexity:** L

**New dependencies**
- `go.mod`: `go-git`, or alternatively an `os/exec` call to the `git`
  binary
- `package.json`: none

**Risks to check early**
- `"native"` mode is essentially a stripped-down ArgoCD of our own — stay
  disciplined about not growing past simple poll+apply (no health checks,
  sync waves, hooks).
- Explicitly warn in the UI if a real ArgoCD is detected on a cluster at
  the same time `"native"` mode is selected for it — that's an apply
  conflict waiting to happen.

**Definition of done**
On a cluster without ArgoCD, configure a native source pointed at a test
git repo, push a manifest there, and wait for sync (or click Sync now) —
the resource appears with no manual `kubectl apply`.

---

## Phase 30 — Adding worker nodes via SSH ✅ done

> **Outcome note:** Built to the spec, with these decisions. **Token source:**
> the spec says the token is read from the master node, which means SSH access
> to the control plane too (the token isn't in the Kubernetes API) — the form
> supports both pasting the token and a second, optional SSH login to the
> control plane. **Flow:** `POST /nodes/provision/hostkey` (no credentials) →
> the UI shows the fingerprint → `POST /nodes/provision` returns a job id →
> `GET /nodes/provision/{id}/stream` (WebSocket) replays and streams the log.
> The job keeps running if the tab closes (a half-installed node is worse), the
> log is replayable, and the UI falls back to polling if the socket drops.
> Credentials are only in the POST body, never a URL. **Authorization:** the
> caller needs RBAC `create` on `nodes` (a SelfSubjectAccessReview) — SSH
> targets aren't covered by Kubernetes RBAC, so this reuses the cluster's own
> rule for "may this person grow the cluster". **Extra guard rails the spec
> didn't list:** HTTPS-only transport (refused over plain HTTP unless
> `PROVISION_ALLOW_INSECURE`), a target blocklist (loopback, link-local/cloud
> metadata), strict validation + quoting of everything that reaches the remote
> shell, the worker pinned to the control plane's k3s version, and a
> download-to-file installer (a failed `curl | sh` would otherwise exit 0).
> **Verified end to end** against disposable systemd+sshd containers joined to
> k3d-vinaire-dev (real k3s agents, real joins, driven through the real UI):
> a clean server became `Ready` in `kubectl get nodes` with zero commands run
> on it, using (a) root + password with a pasted token and (b) a non-root user
> with password-sudo plus the token read from a control plane over an SSH key;
> a wrong fingerprint aborts with "host key mismatch" before any login. After
> every run the backend log, the job log and the disk were grepped for the
> password, key material and token — nothing. The security-critical parts have
> unit tests (secret formatting never leaks; the validator refuses
> 127.0.0.1/169.254.169.254/injection; a wrong host key sends **zero**
> password attempts to an in-process SSH server). Not covered: a real
> multi-machine network, kubeadm (Phase 35), and removing a node again.

**Goal:** grow a cluster by pointing Vinaire at a bare server's IP and
credentials, instead of running the k3s install script by hand.

**Backend**
- `POST /api/v1/nodes/provision` — host, port (default 22), username,
  auth (password **or** private key — support both, explicitly recommend
  the key in the UI).
- Installation and join are done through a `ClusterProvisioner` interface
  (`Preflight`, `PrepareNode`, `InstallControlPlane`, `JoinWorker`,
  `FetchKubeconfig`). The k3s implementation is described here (via
  `get.k3s.io`); a kubeadm implementation is Phase 35 (joining via
  `kubeadm join`, with the join command obtained on the control-plane
  through `kubeadm token create --print-join-command`).
- The k3s provider's `JoinWorker` uses `golang.org/x/crypto/ssh` to
  remotely run the k3s agent install
  (`curl -sfL https://get.k3s.io | K3S_URL=... K3S_TOKEN=... sh -`); the
  token is pulled from the master node
  (`/var/lib/rancher/k3s/server/node-token`), never hardcoded and never
  logged.
- The install output streams to the client over WebSocket in real time
  (reuses the Phase 5/`TerminalPane` pattern).
- The password/key are used once, for the duration of the request, and
  never persisted to the backend's disk in any form.
- Server host key verification: on first connection, the backend returns
  the fingerprint, the UI shows it to the user for confirmation, and the
  SSH session only continues once confirmed. Use `ssh.FixedHostKey` / a
  custom `HostKeyCallback`, **not** `ssh.InsecureIgnoreHostKey`.

**Frontend**
- An "Add node" button on the Nodes page (Phase 19) — an IP/port/login
  form with a password/SSH-key toggle, and a live install log.

**Complexity:** M

**New dependencies**
- `go.mod`: `golang.org/x/crypto/ssh`
- `package.json`: none

**Risks to check early**
- This is the single most security-sensitive phase in the entire roadmap.
  Credentials must travel only over HTTPS and never end up in access logs
  or error traces, same standard as the Phase 10 Kubernetes token.
- Remotely running a root-level install script with entered credentials is
  a large attack surface if Vinaire itself is ever compromised.
- Unlike Rancher (which just hands you a command to copy and run yourself,
  never touching SSH credentials at all), this approach is more convenient
  but a fundamentally riskier pattern — taken on deliberately, with eyes
  open.

**Definition of done**
Enter a clean server's IP and credentials, click "Add node" — within a
minute or two a new Node shows up in Vinaire's list and in
`kubectl get nodes`, with zero manual commands run on the target server.

---

## Phase 31 — Create via a form, with a YAML toggle ✅ done

> **Outcome note:** Built as specced, with three deviations. (1) The
> optional ResourceQuota on the Namespace form was left out: it's a second
> object, and Phase 25's apply path is deliberately one document at a time
> (a quota can't even be dry-run before its namespace exists) — it belongs
> with Phase 27's namespace/quota management. (2) `package.json` gained the
> small `yaml` package: reading YAML back into the form needs a real parser.
> (3) The Namespace form is reachable from the Workloads "Create" template
> picker until Phase 27 adds a Namespaces page. "Too complex for the form"
> is detected by a round trip (YAML -> form state -> manifest must equal the
> original), not a field allowlist, so any extra field, sidecar container or
> `valueFrom` env correctly blocks the switch. Verified in a real browser:
> a Deployment created without typing YAML (image, 2 replicas, port, env,
> requests/limits, node) matches the expected `kubectl get`; the generated
> YAML round-trips back into the form; adding `x-extra: 1` blocks the switch
> with the form state intact; ConfigMap, Secret (value stored, input masked)
> and Namespace forms create correctly.

**Goal:** creating the most common resource kinds doesn't require knowing
YAML at all, while staying on the exact same dry-run → apply path Phase 25
already built.

**Backend**
- `GET /api/v1/forms/{resourceType}` — returns a simplified field schema
  for the most common resource kinds (Deployment, ConfigMap, Secret,
  Namespace) — not the full Kubernetes OpenAPI schema (overkill for a
  form), just a small, hand-written set of fields per kind: for
  Deployment — name, namespace, image, replicas, container port, env
  variables (a key/value list), resource requests/limits; for
  ConfigMap/Secret — name, namespace, a key/value list; for Namespace —
  name, optionally a ResourceQuota.
- The form's state is serialized to YAML on the frontend (see below); the
  backend, exactly as in Phase 25, just receives the resulting YAML for
  dry-run/apply — no new backend apply logic needed, the form is only a
  friendlier way to assemble the same YAML.

**Frontend**
- The Create screen gets a "Form / YAML" toggle (a segmented control, the
  same pattern already used on Workloads/Network).
- Form mode: fields driven by `/api/v1/forms/{resourceType}`'s schema —
  for Deployment, reuse the node dropdown from Phase 19 as an optional
  `nodeSelector` (the same logic Phase 28's catalog install form uses).
- Switching Form → YAML serializes the current form state into YAML and
  shows it in Monaco Editor (Phase 25). Switching YAML → Form only works
  if the YAML still matches the simple form's schema — if the resource is
  more complex (custom fields the form doesn't cover), switching back is
  blocked with a clear message ("this YAML is too complex to edit as a
  form"), and the form itself never breaks or loses data on that attempt.
- Past that point, the flow is unchanged: dry-run → diff preview → Apply,
  exactly as Phase 25 already built it.

**Complexity:** M — the form itself is simple, but keeping Form↔YAML in
sync both ways (especially detecting "too complex for the form") needs
careful implementation.

**New dependencies**
- `go.mod`: none
- `package.json`: none beyond the Monaco Editor already added in Phase 25

**Risks to check early**
- The `/api/v1/forms` field schemas are hand-written for these 4 specific
  kinds, not auto-generated from the Kubernetes OpenAPI schema — adding a
  new resource kind's form later means writing its schema by hand again
  each time. A deliberate simplicity-over-completeness tradeoff.

**Definition of done**
Creating a Deployment through the form (without typing a single line of
YAML by hand) — switching to YAML shows a correctly assembled manifest;
the created resource looks identical in `kubectl get` to one applied
through the plain YAML path.

---

## Phase 32 — A Metrics tab (live charts, separate from Overview) ✅ done

> **Outcome note:** All four metric types shipped (Network/Filesystem were
> allowed to be placeholders but cAdvisor has them). The generic
> `/api/v1/metrics/query_range` proxy the spec says to "extend" already
> existed from Phase 16, so the new work is only the purpose-built
> per-resource endpoints, which respond with `available: false` (+reason) when
> Prometheus can't be asked and `noData: true` when it answers with nothing.
> Node queries rely on a `node` label on the cAdvisor series (present in
> kube-prometheus-stack; documented in Settings). Verified against a real
> Prometheus scraping k3d's kubelet cAdvisor (a throwaway local container, the
> cluster itself untouched): 1h -> 6h redraws the chart with a different step
> (24s -> 144s; resolution high gives 15s), hovering shows
> "Date: …, cpu (cores): …", Pause produced 0 requests over 25s and Resume
> brought polling back. The real cluster exposed exactly the case the spec
> warns about — cAdvisor exports no `container_fs_usage_bytes` for pods on
> containerd — and the tab shows "No filesystem data for this pod" instead of
> an empty chart, while a Node's Filesystem shows one line per device. Testing
> also caught that a series with a single point draws no line at all (a 24h
> range over a few minutes of history), so small series now draw dots.

**Goal:** a detailed, historical metrics view — added as an *additional*
tab on Pod detail, Deployment detail, and Node detail (Phase 19), not a
replacement for Overview's current-value cards (Phase 16/18). These serve
different needs: Overview is a quick snapshot of right-now, Metrics is
the detailed history.

**Backend**
- Extend Phase 16's Prometheus proxy: `GET /api/v1/metrics/range` with
  `query`/`start`/`end`/`step` parameters — a wrapper over Prometheus's
  `query_range` (not just the instant query the proxy only supported
  before).
- Purpose-built endpoints per metric type, so the frontend never has to
  assemble PromQL itself:
  `GET /api/v1/{resourceType}/{namespace}/{name}/metrics?type=cpu|memory|network|filesystem&range=1h|6h|24h|7d&resolution=low|medium|high`
  (`resourceType`: `pods` | `deployments` | `nodes`).
- `resolution` translates to Prometheus's own `step` parameter (`low` = a
  coarser step/fewer points, `high` = a finer step/more points).
- When Prometheus is unavailable, respond with an explicit `unavailable`
  status (the same pattern used everywhere else in this app) — the
  frontend must never see an empty `200` with an empty array and mistake
  that for "no data yet."

**Frontend**
- A new "Metrics" tab alongside the existing ones (Overview/Logs/
  Terminal/Events/YAML on Pod detail; Overview/Pods/Revisions/YAML on
  Deployment detail).
- A toolbar above the chart: Pause/Resume (actually freezes polling, not
  just hides the chart), a segmented CPU / Memory / Network / Filesystem
  switch, a time-range dropdown (1h/6h/24h/7d), and a resolution dropdown
  (Low/Medium/High res.).
- The chart itself is a step-line chart (recharts with `type="stepAfter"`,
  or uPlot with equivalent interpolation), not a smoothed curve — visually
  closer to how real metrics actually jump between scrape points.
- A hover tooltip on the cursor: the exact date/time and metric value at
  the hovered point (e.g. "Date: …, cpu (cores): …").
- While the tab is active, poll for new points every 5–10 seconds; points
  older than the selected range fall off the chart (a sliding window),
  unless Pause is active.
- The Network/Filesystem tabs can ship as a "coming soon" placeholder in
  this first iteration if those metrics aren't in Prometheus yet
  (cAdvisor's network/filesystem metrics sometimes need extra scrape
  config) — don't block the whole phase on two tabs out of four.

**Complexity:** M

**New dependencies**
- `go.mod`: none — extends the existing Phase 16 Prometheus client
- `package.json`: `recharts` (or `uPlot`)

**Risks to check early**
- Network/Filesystem metrics depend on exactly what cAdvisor/
  kube-state-metrics exports on a given cluster — some clusters may not
  have this data at all. Show an explicit "metrics not available for this
  resource" instead of an empty chart.

**Definition of done**
Open the Metrics tab on a real Deployment, switch the range from 1h to
24h — the chart redraws with a different data step. Hover over a point —
the exact value and time pop up. Click Pause — the chart stops updating
and no new points arrive until Resume is clicked.

---

## Phase 33 — Scale and a consolidated resource action bar ✅ done

**Goal:** scaling, pausing a rollout, and deleting a pod are all real,
audited actions — and every action on a detail page lives in one compact
toolbar instead of scattered, oversized buttons.

> **Outcome note:** this is a genuinely new extension to AGENTS.md's core
> rule — four new write actions (Scale ×2, Pause/Resume, pod-level
> Delete) beyond Phase 9's original three and Phase 24's cluster
> management — flagged and updated in AGENTS.md's "What's actually
> allowed to write" list and its example ClusterRole (new subresource
> grants: `deployments/scale`+`statefulsets/scale` get/update, and
> `pods` delete — separate from the existing `pods/log`/`pods/exec`
> grants, the same way those are separate from plain `pods` read access)
> as part of implementing this phase, the same way Phase 9 and Phase 24
> themselves were explicit, discussed changes rather than quiet additions.
> Scale uses `GetScale` then `UpdateScale` (not a direct `spec.replicas`
> patch) specifically so the update carries the current
> `ResourceVersion` — the same optimistic-concurrency guard `kubectl
> scale` itself relies on. Pod-level delete is a single `Delete()` call
> either way; `PodDetailResponse.HasController` (from
> `len(pod.OwnerReferences) > 0`) is what lets the frontend show "Restart"
> (owned — the controller recreates it) vs. "Delete" (bare — gone for
> good) without any different backend logic. The action-bar icons
> (Scale/Restart/Pause/Resume/History/Delete) are new additions to
> `components/icons.tsx`; tooltips use the native `title` attribute
> rather than a bespoke Tooltip component. `ScaleModal` mirrors
> `CommandPalette`'s reset-on-mount pattern from Phase 20 (rendered only
> while `open`, so `useState(currentReplicas)` always starts fresh — no
> reset-on-prop-change effect, which `eslint-plugin-react-hooks`'s
> `set-state-in-effect` rule flags) — the caller refetches
> (`await mutate()`) *before* mounting it, not after, so the seeded value
> is never one refetch behind.
>
> Verified end-to-end against `k3d-vinaire-dev` with throwaway
> Deployment/StatefulSet/bare-pod fixtures, in a real browser via
> Playwright: Scale from 1→3 replicas showed `3/3 ready` within seconds
> and matched `kubectl get deployment`; the Pause/Resume DoD specifically
> — paused, then a real `kubectl set image` while paused left all pods on
> the old image, and only after clicking Resume did a new ReplicaSet's pod
> appear with the new image, confirmed via `kubectl get pods -o
> jsonpath`; StatefulSet Scale showed the ordinal-order warning in the
> modal and scaled correctly; an owned pod's action bar showed only
> "Restart" (deleting it correctly triggered a same-named-prefix
> replacement pod) and a bare pod's showed only "Delete" with the
> "won't be recreated" warning (confirmed gone via
> `kubectl get pod` returning NotFound); every one of the 6 write calls
> (scale ×2, pause, resume, delete-pod ×2) appeared correctly in the
> structured audit log. Also confirmed the updated `vinaire-viewer`
> ClusterRole actually grants the new subresource permissions against the
> real in-cluster ServiceAccount (`kubectl auth can-i update deployments
> --subresource=scale`, `... statefulsets --subresource=scale`, `delete
> pods`, all `--as=system:serviceaccount:vinaire:vinaire`) — the bare
> `resource/subresource` string form of `can-i` gives a false "no" for a
> real subresource grant in this kubectl version (the same quirk hit
> earlier for `pods/exec`); `--subresource=` is the form that actually
> reflects the real permission.

**Backend**
- `POST /api/v1/deployments/{namespace}/{name}/scale` (body:
  `{replicas: int}`) — via the Scale subresource
  (`clientset.AppsV1().Deployments(ns).UpdateScale`), not a direct patch
  of `spec.replicas` — this is the native Kubernetes mechanism, and it
  works identically for Deployment/StatefulSet/ReplicaSet.
- `POST /api/v1/statefulsets/{namespace}/{name}/scale` — the same thing,
  extending Phase 12's StatefulSet support.
- `POST /api/v1/deployments/{namespace}/{name}/pause` and `.../resume` —
  the equivalent of `kubectl rollout pause`/`resume` (patching
  `spec.paused: true`/`false`) — useful before a series of edits, so they
  don't each trigger their own intermediate rollout.
- `DELETE /api/v1/pods/{namespace}/{name}` — there was previously no
  explicit pod-level delete anywhere (Phase 9 only ever covered
  Deployments); add it now, with a backend-side check: if the pod is
  controller-owned (has an `OwnerReference`), this is effectively a
  "restart" (the pod gets recreated); if the pod is bare, with no owner,
  this is a real, non-recoverable delete.

**Frontend**
- On Deployment detail and StatefulSet detail — a Scale control: the
  current replica count shown as a number with +/- buttons and a manual
  input field, confirmed through a small modal (Apply/Cancel); `0` is a
  valid value (a way to temporarily "switch off" without deleting).
- Before sending a Scale request, re-check the current replica count
  against the server (a refetch), so a stale number doesn't overwrite
  someone else's concurrent change made via `kubectl`.
- Consolidate every action on a resource (Scale, Restart, Pause/Resume
  rollout, Rollback — a quick jump to the Revisions tab, Delete) into a
  compact icon toolbar in the detail page's header — modeled on Headlamp's
  dense toolbar, replacing the stretched text buttons the mockups
  currently have; every icon carries a tooltip label.
- On Pod detail: the "Restart" button only shows when the pod has an
  owner (a controller) — otherwise only "Delete" is shown, with an
  explicit warning ("this pod has no controller, it will not be
  recreated").
- Pause/Resume rollout — a status indicator right on Deployment detail (a
  "Rollout paused" badge), so it's never forgotten that auto-rollout is
  currently disabled.

**Complexity:** S

**New dependencies**
- `go.mod`: none — the Scale subresource is already part of client-go,
  in use since Phase 1
- `package.json`: none

**Risks to check early**
- A StatefulSet's scale-down kills pods one at a time, in descending
  ordinal order (unlike a Deployment, where order isn't guaranteed) —
  doesn't block the implementation, but call this out explicitly in the
  Scale control's tooltip for StatefulSets, so the order isn't a surprise.

**Definition of done**
Move the Scale control from 2 to 4 replicas — `kubectl get deployment`
shows `4/4` within a few seconds. Click "Pause rollout," then apply a new
image via the YAML editor (Phase 25) — no new pods get created until
"Resume" is clicked. Delete a bare pod with no owner — it's gone for good,
confirmed via `kubectl get pods`.

---

## Phase 34 — Adding a cluster via SSH (create new / connect existing) ✅ done

> **Outcome note:** All four modes shipped: import (SSH), create (SSH), import
> via kubeconfig, and local discovery, plus cluster types, an encrypted
> registry and the Clusters page. Decisions beyond the spec: **(1) Persistence
> outside a cluster.** Phase 24's registry only worked in-cluster (a Secret),
> but local discovery is for a Vinaire running *outside* one, so the registry
> now has two sealed backends — a Secret, or an encrypted file under a new
> `VINAIRE_DATA_DIR` — behind one `Store` interface. **(2) Encryption key**
> comes from `CLUSTER_STORE_KEY`, else a separate Secret / a 0600 key file; an
> in-cluster install whose Role predates the key Secret keeps working but warns
> and stores unencrypted rather than losing its clusters on upgrade (the chart's
> Role now allows the key Secret). **(3) Kubeconfig safety** was the riskiest
> part: a kubeconfig can name a program to run (`exec`) or files to read, so
> only inline data is accepted, plugins/file references/proxy-url are refused,
> and exactly one context is kept — covered by unit tests. **(4)** The same
> cluster under another name is refused by comparing the `kube-system` UID.
> **(5) Gate** for the SSH modes is the caller's RBAC `create` on `nodes`
> (as Phase 30); the kubeconfig/discovery/token adds keep Phase 24's model (no
> extra gate) — worth revisiting in Phase 36's audit. **Verified** against the
> real thing: a clean systemd+sshd server became a working, TLS-verified k3s
> cluster in about a minute with zero commands run on it and registered under a
> certificate address; running create again refused cleanly ("k3s is already
> installed… use Import existing"); import against an address the certificate
> doesn't cover failed with the x509/`--tls-san` explanation and stored
> nothing; removing a registration left the cluster running; local discovery
> found the machine's second k3d cluster, skipped the one already in use and
> added it with its type; an exec-plugin kubeconfig and a file-reference one were
> refused; a duplicate was refused; the on-disk registry contains no plaintext;
> the type override survives a restart; and none of the passwords, keys,
> kubeconfig or token appeared in the backend log. Testing also caught
> relative certificate paths in a local kubeconfig not resolving (fixed), and a
> cluster whose type was detected during a brief outage staying `unknown`
> forever (now retried). Not covered: multi-control-plane HA, kubeadm
> (Phase 35), and a real multi-machine network.

**Goal:** onboard a cluster the same way Phase 30 onboards a node — point
Vinaire at a server's SSH credentials, either to import an existing k3s
install or to turn a clean server into a brand-new one.

The modes below split by *where the cluster lives*. A cluster on **another
server** is reached over SSH or by kubeconfig (the three modes below). A
cluster on **the same machine Vinaire runs on** — the typical home server or
home lab, running k3s (or k3d/kind) rather than a full Kubernetes — is
*discovered locally*, with no SSH at all (the "Local discovery" mode below).
Every registered cluster also gets a detected **type** (k3s, k3d, kind, ...).

**Backend**
- Provisioning is done through the `ClusterProvisioner` interface from
  Phase 30; this phase implements the k3s provider — the kubeadm provider
  is Phase 35. The wizard includes a distribution choice (only k3s is
  available for now).
- Reuses Phase 30's SSH layer (credentials held in memory only for the
  duration of the request, never persisted to disk; the same WebSocket
  log stream; the same mandatory host key verification).
- **Import mode:** `POST /api/v1/clusters/import-ssh` — host, port, user,
  auth (password or key), an optional explicit server URL. The backend
  reads `/etc/rancher/k3s/k3s.yaml` (as root, or via sudo — the sudo
  password comes from what was already entered and is passed over stdin,
  never persisted), substitutes the real address in place of `127.0.0.1`,
  and checks connectivity (`GET /version` against the resulting
  kubeconfig) **before** registering it.
- **Create mode:** `POST /api/v1/clusters/create-ssh` — on a clean server,
  installs k3s server with `--tls-san <public IP or domain>` (required,
  otherwise TLS verification against the external address will fail),
  waits for the API to be ready (`/readyz`), then runs the same steps as
  import mode. A pre-check refuses (with a clear message, without
  overwriting anything) if `/etc/rancher/k3s` already exists on the server
  or port 6443 is already in use.
- A dynamic cluster registry (extends Phase 11's static config): each
  kubeconfig is stored encrypted (AES-GCM, key from an env var or a Secret
  in Vinaire's own namespace) — never in plaintext, never in logs. The
  confirmed host key fingerprint is stored alongside it.
- `DELETE /api/v1/clusters/{name}` — removes only Vinaire's own
  registration, never touches the actual cluster.
- Single-server k3s only for this phase; multi-control-plane HA is out of
  scope.
- **Import-kubeconfig mode:** `POST /api/v1/clusters/import-kubeconfig`
  accepts a kubeconfig (pasted as text or uploaded as a file) with **no**
  SSH involved. Works with any distribution and with managed clusters.
  Checks connectivity (`GET /version`) before saving, same as the SSH
  modes above. The UI shows a recommendation next to it: use a dedicated
  ServiceAccount with only the needed permissions instead of an
  admin-level kubeconfig.
- **Local discovery mode:** for when Vinaire runs directly on a home
  machine or home server (as a binary or a container), *outside* the
  cluster, next to a lightweight distribution such as k3s — and a second
  cluster may exist beside the one it was configured with.
  `GET /api/v1/clusters/discover` is a read-only scan of what the backend
  process can **already see**, nothing more:
  - kubeconfig files: `$KUBECONFIG`, `~/.kube/config`,
    `/etc/rancher/k3s/k3s.yaml`, plus any extra paths from a
    `DISCOVERY_KUBECONFIG_PATHS` env var. Every context that isn't
    registered yet is a candidate. k3d and kind write their own contexts
    (`k3d-<name>`, `kind-<name>`) into the user's kubeconfig, so they are
    found this way — **without ever touching the Docker socket** (mounting
    it into Vinaire is root on the host; deliberately not done).
  - a short, fixed list of well-known local API ports on loopback
    (`6443`, MicroK8s's `16443`, ...) probed for a kube-apiserver — only to
    report "a cluster is listening here but no credentials were found,
    add it via kubeconfig". The probe list is fixed, never user-supplied.
  - each candidate with credentials is probed with a short timeout
    (`GET /version`) for reachability and a type hint.
  - the cluster Vinaire is already using is recognized and left out, by
    comparing the `kube-system` namespace UID (a stable cluster identity),
    not the URL — the same cluster is often reachable as `127.0.0.1`, a LAN
    IP and a hostname at once.
  - read-only and strictly non-escalating: if `/etc/rancher/k3s/k3s.yaml` is
    root-only and Vinaire doesn't run as root, it is reported as "found but
    not readable, here's how to grant access" — Vinaire never invokes
    `sudo` or changes file permissions on its own.
  - unavailable (with an explanatory message, not an empty list) when
    Vinaire runs inside a cluster as a pod — it can't see the host's files.
  Adding a discovered cluster goes through the same path as
  import-kubeconfig: the user confirms *which* candidate (name, server,
  detected type, and whether it carries an admin credential), only **that
  one context's** credentials are extracted and stored encrypted — never the
  whole kubeconfig — and nothing is ever added automatically.
- **Cluster type:** every registry entry carries a `type`:
  `k3s | k3d | kind | minikube | microk8s | kubeadm | managed | unknown`.
  It is detected at registration (all modes, including SSH create, which
  knows it by construction) from cheap, read-only signals: the `+k3s`
  suffix in the server's `gitVersion`, node `providerID` prefixes
  (`k3s://`, `kind://`), node/cluster labels, the `kubeadm-config`
  ConfigMap in `kube-system`, and cloud-provider markers for `managed`.
  Detection is a heuristic, so the user can override it from a dropdown,
  and `unknown` never blocks adding a cluster. The type is persisted with
  the registration (extending Phase 24's `Store`) and exposed on
  `GET /api/v1/clusters`.

**Frontend**
- The cluster picker in the Topbar (Phase 11) gets an "Add cluster" entry
  — a step-by-step wizard: mode (Import existing / Create new / Import via
  kubeconfig) → SSH details (host/port/user + a password/key toggle, or,
  for the kubeconfig mode, a paste-or-upload field instead) → fingerprint
  confirmation (SSH modes only) → a live log (SSH modes only) → success.
  For Create new, an optional final "Add worker nodes" step leads into
  Phase 30.
- A Clusters page (Cluster group in the sidebar): the list of registered
  clusters, their connectivity status, and a Remove button explicitly
  labeled "only removes the connection in Vinaire — the cluster itself is
  untouched."
- A fourth wizard entry, **"Found on this machine"**, shown first when
  discovery is available: a list of discovered candidates with a type
  badge, reachability, and whether it's already added (greyed out), a
  "Rescan" button, and a one-confirmation add. When nothing is readable the
  panel explains exactly what to do (e.g. how to make `k3s.yaml` readable
  to Vinaire's user, or how to mount a kubeconfig read-only into the
  container) instead of showing an empty list.
- The detected **type** appears as a badge in the Topbar cluster picker and
  as a column on the Clusters page, with an edit control to override it.
  The type also tailors the UI: Phase 30's "Add node" is offered only for
  types where adding a machine over SSH makes sense (k3s, and kubeadm once
  Phase 35 lands) and is hidden, with a one-line reason, for k3d/kind
  (their "nodes" are containers), minikube, and managed clusters.

**Complexity:** M — the foundation (SSH, log streaming) already exists
from Phase 30 and Phase 11.
Local discovery plus cluster-type detection add roughly an S on top: no
new dependencies, mostly kubeconfig parsing and read-only probes.

**New dependencies**
- `go.mod`: `golang.org/x/crypto/ssh` (already added in Phase 30);
  `crypto/aes`/`crypto/cipher` from the stdlib for encryption
- `package.json`: none

**Risks to check early**
- TLS SAN: k3s issues its certificate without the public IP by default —
  importing by the external address will fail with an x509 error. Show a
  clear explanation in the UI, plus a "server URL" field to work around
  it.
- SSH might work while port 6443 is unreachable from wherever Vinaire
  itself runs (a VPS firewall, NetBird-style routing) — this is exactly
  why connectivity is checked before anything is saved.
- All connected clusters' admin kubeconfigs living in one place is the
  single most valuable object in the whole system — if Vinaire itself is
  compromised, an attacker gets full access to every connected cluster.
  Consider issuing a dedicated, narrowly-scoped ServiceAccount right after
  import and storing its token instead of the admin certificate (tradeoff:
  a long-lived token).
- Local discovery reads credential files, so it must stay read-only and
  non-escalating, must never log or return a credential (the discover
  response carries names, server URLs, types and "has admin credential:
  yes/no" — never the credential itself), and must only ever extract the
  single context the user chose.
- k3s's `k3s.yaml` is a cluster-admin certificate. Importing it is
  convenient and exactly as powerful as it sounds — show the same
  "use a scoped ServiceAccount instead" recommendation as the kubeconfig
  mode, and offer the narrowly-scoped ServiceAccount flow right after
  adding.
- When Vinaire runs in a container on the home server it can't see the
  host's kubeconfig or loopback ports unless they're deliberately mounted
  or the container uses host networking — discovery will honestly report
  nothing, and the docs must say how to opt in rather than reaching for the
  Docker socket.
- Type detection is a heuristic and will sometimes be wrong (a custom
  distribution, a renamed context). That is why it's editable and why
  nothing hard-depends on it except hiding Phase 30's "Add node".

**Definition of done**
Import: enter a working k3s server's credentials — the cluster appears in
the picker, and switching to it shows its real pods. Create: a clean
server becomes a working cluster in a couple of minutes with zero manual
commands run on it. Running create again against a server that already has
k3s installed refuses cleanly, without breaking anything. Swapping the
host key mid-connection aborts the session.
Local discovery: on a home server running Vinaire next to a k3s cluster
(Vinaire outside the cluster) and a second cluster (a k3d/kind/second k3s
context), "Found on this machine" lists the second one with its detected
type; one confirmation adds it and switching to it shows its real pods; the
cluster Vinaire already uses doesn't show up as a duplicate even if
reachable under several addresses; a `k3s.yaml` Vinaire can't read produces
an actionable message, not an empty list or a silent `sudo`; the type badge
shows in the picker and can be corrected; and the Docker socket is never
touched.

---

## Phase 35 — A kubeadm provider (full upstream Kubernetes) ✅ done

> **Outcome note:** Shipped behind the same `ClusterProvisioner` interface as
> k3s: preflight, prepare, `kubeadm init` + pinned CNI, worker join, Reset, the
> wizard options, the "what to install next" checklist and Settings help.
> Decisions and deviations: **(1) Pinned versions live in config** —
> `kubeadm.json` (embedded default, or the file named by `KUBEADM_CONFIG`),
> validated at startup: https manifests that carry their pinned tag, exactly one
> default Kubernetes minor and one default CNI. **(2) Cilium is not offered**: it
> installs via `cilium-cli`/Helm, not a plain manifest, so it doesn't fit "apply a
> pinned manifest"; Flannel and Calico are. **(3) Join command hardening** — a
> worker accepts only the exact `kubeadm join host:port --token … --discovery-
> token-ca-cert-hash sha256:…` shape (no control-plane flags) and the command is
> rebuilt from its parsed, single-quoted parts instead of being run as pasted.
> **(4) kubeadm's own output is scrubbed** of the bootstrap token, CA hash and
> certificate key before it reaches the job log — found by testing: kubeadm
> prints them itself. **(5) New-node checks**: hostname and `product_uuid` must
> not collide with an existing node, and the clock must be within 90 s (a skewed
> clock breaks join tokens and certificates). MAC uniqueness is **not** checked —
> the cluster API doesn't expose MACs. **(6) Reset** needs the SSH login again, a
> fresh host-key confirmation and the server's address typed out (re-checked on
> the server), and is audited. **(7)** The wait for a new node to be Ready now
> survives a few transient API errors (permission errors still fail at once) —
> found when one dropped request failed an install that had in fact succeeded.
> Out of scope as planned: RHEL-family OSes, multi-control-plane HA.
> **Verified** on a real Ubuntu 22.04 systemd server (disposable container): a
> clean machine became a working Kubernetes v1.37 cluster with Flannel and CoreDNS,
> registered as type `kubeadm` with its pods visible in Vinaire; the bootstrap
> token and CA hash were masked in the log; a worker joined via the join command
> read off the control plane and registered; Reset returned the machine to clean
> (a wrong confirmation address was refused with a 400), and a fresh create after
> it succeeded. **Test-environment caveats, not product bugs:** inside a nested
> container kube-proxy can't write `nf_conntrack_max` (read-only `/proc/sys`) and
> the control plane eventually became unstable on a 4 GB WSL VM, so the CoreDNS
> wait needed `conntrack.maxPerCore: 0` applied by hand; on a real machine or VM
> this doesn't arise. Not exercised end-to-end: the Ready-wait fix itself after
> a successful join, and Calico.

**Goal:** the same create/join experience as Phase 30/34, but for a real
upstream Kubernetes install via kubeadm, not just k3s.

**Backend**
- A `ClusterProvisioner` implementation for kubeadm. Debian/Ubuntu only —
  OS detection via `/etc/os-release`, refusing with a clear message on
  anything unsupported (an RHEL-family implementation is separate, later
  work). Uses the same SSH layer, log streaming, and host key verification
  as Phase 30/34.
  - **Preflight:** root/sudo access; at least 2 CPUs and 2 GB RAM; swap
    status; the required ports are free (6443, 2379-2380, 10250-10259);
    `pkgs.k8s.io` and `registry.k8s.io` are reachable; hostname/MAC/
    `product_uuid` are unique among the cluster's existing nodes.
  - **PrepareNode:** `swapoff` plus removing swap from `fstab`; the
    `overlay` and `br_netfilter` kernel modules (made persistent via
    `/etc/modules-load.d`); `sysctl`
    `net.bridge.bridge-nf-call-iptables=1` and `net.ipv4.ip_forward=1`
    (via `/etc/sysctl.d`); installing containerd with
    `SystemdCgroup=true`; adding the `pkgs.k8s.io` repository for the
    chosen minor version; installing `kubelet`/`kubeadm`/`kubectl`; and
    pinning those packages (`apt-mark hold`).
  - **InstallControlPlane:** `kubeadm init` with `--pod-network-cidr`
    matching the chosen CNI, `--apiserver-cert-extra-sans <public IP or
    domain>`, and optional `--control-plane-endpoint`/
    `--kubernetes-version`; installs the chosen CNI (Flannel by default,
    or Calico, or Cilium) from manifests at **pinned versions in the
    backend's own config**, never "latest"; waits for the node to be
    Ready and for CoreDNS to be Running.
  - A "single-node" option: removes the
    `node-role.kubernetes.io/control-plane` taint, so workloads can be
    scheduled on the control-plane node too.
  - **FetchKubeconfig:** reads `/etc/kubernetes/admin.conf`, then
    registers the cluster the same way Phase 34 does.
  - **JoinWorker:** `kubeadm token create --print-join-command` on the
    control-plane, then runs that join command on the worker after its
    own Preflight+PrepareNode.
  - **Reset:** a `kubeadm reset -f` action, clearing CNI config and
    iptables rules, for a node whose install failed partway through or
    that's being removed from the cluster — gated behind double
    confirmation.
  - The list of supported Kubernetes minor versions lives in the backend's
    own config, not hardcoded — defaulting to the latest stable at release
    time.

**Frontend**
- In Phase 34's wizard, a "Kubernetes (kubeadm)" distribution option,
  version and CNI dropdowns, a "single-node" checkbox, and an optional
  control-plane endpoint field (a VIP or DNS name) with the hint "set this
  now if you're planning HA — adding it later is hard." A final checklist
  of "what to install next" (an Ingress controller, a StorageClass,
  metrics-server), linking to the Marketplace (Phase 28).

**Complexity:** L — the heaviest provisioning phase in terms of step count
and OS-specific detail.

**New dependencies**
- `go.mod`: none
- `package.json`: none

**Risks to check early**
- The pod CIDR must match what the chosen CNI expects, or pods won't get
  networking — and the failure doesn't show up immediately.
- Not setting a control-plane endpoint at `init` time makes turning the
  cluster into an HA one later practically impossible.
- A partially-failed install leaves the node in an undefined state, which
  is exactly why Reset is mandatory.
- A kubeadm cluster has no Ingress, StorageClass, or metrics-server out of
  the box — without them, Phase 3 (metrics) and Phase 32 (charts) will
  show "unavailable" until they're installed.
- Clock drift between nodes breaks join and certificates — add an NTP/
  chrony check to Preflight.

**Definition of done**
A clean Ubuntu server becomes a working cluster through the wizard with
zero manual commands — `kubectl get nodes` shows Ready. Adding a worker
through Phase 30 with kubeadm selected ends with a Ready node. A
deliberately interrupted install recovers via Reset and can be retried
from scratch.

---

## Phase 36 — Security audit and hardening ✅ done

> **Outcome note:** The audit's write-up is `docs/security.md` (threat model, the verified
> properties and how to re-verify each, the residual risks). The audit found **real problems**,
> all fixed: **(1) the live-update WebSocket leaked the whole cluster** — informers run as
> Vinaire, and the stream sent every pod/deployment/node event to any logged-in user; each event
> is now checked against the user's own RBAC (a `SelfSubjectAccessReview`, cached 10 s, failing
> closed); **(1b)** the Gateway API list and the metrics gauges used Vinaire's own credentials;
> **(10) exec was not audited at all**, and a pasted login token created a session unchecked
> and unthrottled (now validated against the cluster first, throttled per token and per address
> with backoff, sessions capped, purged and limited to 12 h); a cluster added by server URL
> accepted `http://` and link-local addresses; the Helm chart gave Vinaire's own ServiceAccount
> Secrets read and a set of write verbs it never uses in token/OIDC mode and ran the pod with no
> securityContext at all; development log files were committed to git. **Decision made with the
> project owner:** actions on Vinaire itself (registry, cluster type, GitOps mode and sources)
> are gated by a permission on the virtual resources `clusters.vinaire.io` / `gitops.vinaire.io`,
> asked of the cluster as the caller — it keeps "the cluster's RBAC decides" instead of adding an
> app-level policy layer, and AGENTS.md now records that single exception. Other deviations from
> the plan: the CSP keeps `style-src 'unsafe-inline'` (the UI sets style attributes, Monaco
> injects styles) but scripts are restricted by the hash of each page's inline scripts rather
> than `unsafe-inline`; the key rotation is "new key + `CLUSTER_STORE_KEY_PREVIOUS`, re-encrypted
> on first load" rather than a separate command; the NetworkPolicy is off by default (the right
> egress is cluster-specific); `readOnlyRootFilesystem` needed the audit log moved to a mounted
> `/audit`. **Verified live** against the dev cluster: a ServiceAccount scoped to one namespace
> got `403` from every REST endpoint tried for other namespaces and only that namespace's
> events on the stream while a cluster-admin token got all of them; the permission gate refused
> an ordinary user, passed once `vinaire-admin` was bound to that one ServiceAccount, and
> refused again after the binding was removed; the 6th bad login got `429`; the session cookie
> read back `HttpOnly`/`Secure`/`SameSite=Strict`; in Chromium every page and the Monaco editor
> (Web Workers included) load with no CSP violation and an injected inline script and handler are
> blocked; the Linux binary ran in a container with `--read-only --user 65532 --cap-drop ALL`
> and served, synced its informers and audited an action; `kubectl auth can-i --list` for the
> minimal ServiceAccount shows only get/list/watch on six kinds and every write and Secret read
> `no`; the chart renders and is accepted by the API server in token, disabled and OIDC
> configurations. Scanners run: govulncheck 0 reachable vulnerabilities, gosec clean at
> medium+ (justified findings annotated `#nosec <rule> -- <why>`), gitleaks 4 test-fixture
> findings (one a real, expired kubeadm token — replaced), `npm audit` 2 low advisories on
> Monaco's bundled DOMPurify (accepted, documented). **Not run locally:** Trivy, the OWASP ZAP
> baseline and NetworkPolicy enforcement — they are in the new `Security` workflow (also
> weekly) — and an independent manual review, which `docs/security.md` recommends before
> exposing Vinaire outside a trusted network. **Note for upgrades:** chart 0.2.0 changes the
> default RBAC — log in as a ServiceAccount bound to the new `<fullname>-viewer` role, not as
> Vinaire's own (see the chart notes); and `SameSite` now defaults to `Strict`.

**Goal:** verify specific security properties across the whole project
(Phases 1–35) and lock them in with automated CI checks. This is not a
guarantee of "no vulnerabilities" — it's a set of checkable claims. The
audit's outcome is written up in `docs/security.md` (a short threat model
+ the list of verified properties + known residual risks).

**Backend**
1. **Authorization on informer-cache reads.** Informers run under the
   backend's own ServiceAccount, so cached data is **not** naturally
   scoped to a calling user's RBAC. Before serving anything out of the
   cache, check the caller's own permissions via `SelfSubjectAccessReview`
   (using their own token — verb, resource, namespace), caching that
   result briefly (seconds). A resource the caller can't `list`/`get`
   must never be served or surfaced — including in search (Phase 20),
   topology (Phase 7), or the Dashboard. This applies per cluster in the
   registry (Phase 11, 34) independently.
2. **Secrets:** never hold decoded Secret values in the informer cache
   (metadata only, or the `data` field stripped) — a value is only ever
   returned through the explicit reveal endpoint (Phase 6), audit-logged,
   and permission-checked.
3. **Cluster registry (Phase 34):** kubeconfigs are stored encrypted only
   (AES-GCM, key from an env var or a Secret — never from the repo or the
   image); the decrypted value lives in memory only for the duration of a
   request; a kubeconfig never appears in the API or in logs, including
   error responses; the encryption key can be rotated without losing the
   registry (re-encrypt in place).
4. **SSH provisioning (Phase 30, 34, 35):** host key verification is
   mandatory everywhere (`FixedHostKey`, never
   `InsecureIgnoreHostKey` — enforced via a codebase grep and a linter
   rule); passwords, keys, and sudo passwords are never written to disk
   and never end up in logs, error traces, or the log stream sent to the
   client; commands run on the remote server are built from fixed
   templates, with user input (host, username, versions, CIDR, endpoint)
   validated against strict formats and never interpolated into a shell
   string unescaped; Kubernetes/CNI versions only ever come from the
   backend's own config list; join tokens and k3s tokens are never logged.
5. **Logs:** a middleware that strips the `Authorization` header,
   `Cookie`/`Set-Cookie`, Kubernetes tokens, Secret values, SSH
   credentials, kubeconfigs, and request bodies on login/reveal/
   provision/import from every log line. A canary-value test: a token, an
   SSH password, and a recognizably-tagged kubeconfig fragment, run
   through the main flows, then confirm the tag appears in no log output
   at all.
6. **Sessions:** `HttpOnly` + `Secure` + `SameSite=Strict`, random session
   IDs of sufficient length (`crypto/rand`), full invalidation on logout
   and at TTL expiry, a fresh session ID issued after login (session
   fixation protection), and a login-attempt rate limit (per IP and per
   account, with backoff).
7. **CSRF and WebSocket:** check `Origin`/`Sec-Fetch-Site` on every
   mutating request and on every WebSocket endpoint's handshake (logs,
   exec, port-forward, the event stream, the provisioning log stream) as
   defense in depth on top of `SameSite`.
8. **Headers and CORS:** `Content-Security-Policy` (no `unsafe-inline`
   where avoidable), HSTS, `X-Content-Type-Options: nosniff`,
   `frame-ancestors 'none'`, `Referrer-Policy`. CORS only via an explicit
   origin allowlist — never `*` together with credentials.
9. **SSRF and path traversal:** the port-forward proxy (Phase 26) only
   ever reaches pods through the Kubernetes API, never an arbitrary
   user-supplied host/URL; the Helm repository list (Phase 28) is
   validated (HTTPS only, internal addresses blocked unless explicitly
   allowed); a cluster-import server URL (Phase 34) is validated the same
   way; path checks everywhere a path is built from user input (Phase
   29's git paths, chart extraction).
10. **Dangerous actions:** exec (Phase 5), YAML apply (Phase 25), Helm
    install (Phase 28), SSH provisioning (Phase 30, 34, 35), adding/
    removing clusters (Phase 34), Scale/Delete (Phase 9, 33) — for each
    one, confirm the request either runs under the caller's own token or
    goes through an explicit permission check (actions on Vinaire itself,
    like adding a cluster or SSH provisioning, need their own role/
    permission, not available to ordinary users), and that the action
    lands in the audit log (who, when, what, result).
11. **Vinaire's own permissions:** verify its ServiceAccount's RBAC with
    `kubectl auth can-i --list --as=system:serviceaccount:<ns>:<name>` —
    no wildcard rules (`"*"`), no cluster-admin; rights on Secrets only
    where actually needed (Helm, Phase 28).
12. **Dependencies and repo secrets:** `govulncheck`, `gosec` for Go;
    `npm audit` for the frontend; `gitleaks` across the full git history;
    Dependabot.

**Frontend**
1. Data coming from the cluster is untrusted input (pod names,
   annotations, labels, event messages, log lines, provisioning output).
   Forbid `dangerouslySetInnerHTML` for this data (an ESLint rule), render
   it as text only; for ANSI-colored logs, use a safe parser that never
   inserts HTML.
2. Tokens, kubeconfigs, and SSH credentials are never stored in
   `localStorage`/`sessionStorage` and never end up in a URL, a query
   parameter, analytics, or an error message; password and kubeconfig
   fields in the Phase 34 wizard are cleared from state immediately after
   submission.
3. Secret values shown via "Show" are cleared from state when leaving the
   page and after a short timeout (auto-hide).

**Infrastructure**
1. The image (Phase 10): non-root, `readOnlyRootFilesystem`, drop `ALL`
   capabilities, `seccompProfile: RuntimeDefault`,
   `allowPrivilegeEscalation: false`, explicit requests/limits — reflected
   as defaults in the Helm chart (Phase 21).
2. A `NetworkPolicy` in the chart: inbound only from the Ingress
   controller; outbound only to the Kubernetes API (including external
   clusters in the registry), provisioning servers' SSH port, DNS, and the
   configured Prometheus/Loki/Alertmanager/Helm repositories.
3. A deployment recommendation in the README: don't expose Vinaire
   directly to the internet — access it over a VPN/NetBird; if it must be
   exposed, only behind HTTPS with cert-manager-issued TLS. Separately
   flag that Vinaire, once it holds a cluster registry, is a single point
   with access to every connected cluster.
4. A "security" CI job (extending `ci.yml` from Phase 0/23):
   `govulncheck`, `gosec`, `npm audit`, `gitleaks`, and `trivy` against the
   built image (failing on fixable HIGH/CRITICAL findings). Runs on a
   schedule too, not only on PRs.
5. A dynamic check: an OWASP ZAP baseline scan against an instance running
   on k3d.

**Process**
- Add a "Security checklist for every phase" section to AGENTS.md: never
  log tokens, secrets, kubeconfigs, or SSH credentials; check the caller's
  permissions before returning data; validate any input that ends up in a
  path/URL/command; audit-log every mutating action. Applies to every
  future phase.

**Complexity:** M — most of the real work is in the cache-authorization
and SSH/cluster-registry items; the rest is largely configuration and CI.

**New dependencies**
- `go.mod`: none — the audit tooling (`govulncheck`, `gosec`, `gitleaks`,
  `trivy`, ZAP) runs in CI and isn't a project code dependency
- `package.json`: none

**Risks to check early**
- Automated scanners don't catch logical flaws (an RBAC bypass via the
  cache, an incorrect permission check, an injection into an SSH command)
  — verify these by hand and with real tests, not by trusting a green CI
  run. Before exposing Vinaire outside a trusted network, an independent
  manual review of the critical paths is recommended: login/sessions,
  exec, secret reveal, YAML apply, SSH provisioning, and kubeconfig
  storage.

**Definition of done**
A token scoped to read-only access on one namespace sees only that
namespace through both the UI and the API, even though the informer
cache holds the whole cluster (verified with direct API requests,
including search, topology, and the Dashboard). The canary-value test
finds the tagged values in no log output. The registry's stored
kubeconfigs can't be read in the clear from a storage dump; with the
wrong encryption key, the registry fails to decrypt rather than returning
garbage. Swapping a server's host key aborts the SSH connection; a
codebase grep finds no `InsecureIgnoreHostKey`. Passing shell
metacharacters in a host or version field is rejected by validation. A
WebSocket connection from a foreign Origin is rejected. CI fails if a
dependency with a known vulnerability is added, or a test key is
committed. `kubectl auth can-i --list` for Vinaire's ServiceAccount
contains no `"*"`. The image runs as non-root with
`readOnlyRootFilesystem`. The ZAP baseline scan finds nothing High.
`docs/security.md` exists: threat model, verified properties, known
risks.

---

## Phase 37 — Установка и подключение стека метрик одной кнопкой ✅ done

> **Сделано (в объёме, описанном ниже, по образцу Phase 45).** Страница **Metrics stack** (`/metrics-stack`,
> раздел Apps): состояние — «Not installed», «metrics-server only», «Prometheus found, exporters missing»,
> «Ready» (с отметкой «metrics are arriving», проверяется запросом `container_cpu_usage_seconds_total`),
> «Using PROMETHEUS_URL»; кто где стоит (Prometheus, metrics-server, kube-state-metrics, node-exporter, CRD
> prometheus-operator). Если ничего нет — форма (namespace, срок хранения, размер тома, storage class или «без
> тома») и кнопка **Install**: чарт `prometheus-community/prometheus` **29.36.0** (версия закреплена в
> `internal/metricsstack`) — Prometheus server со стандартными job'ами kubelet/cAdvisor, kube-state-metrics,
> node-exporter, без Alertmanager и Pushgateway; requests/limits заданы. Установка идёт тем же путём, что
> Marketplace: **от имени пользователя**, с preflight прав и живым прогрессом; есть **Remove**. Перед установкой —
> план с предупреждениями (уже есть Prometheus; CRD оператора; нет default storage class; нет тома).
> **Prometheus находится сам и читается через service proxy API-сервера от имени вызывающего**
> (`GET /api/v1/metrics/status`, `/metrics/plan`; `/metrics/query`, `/metrics/query_range` и вкладки Metrics
> подов/deployment/нод теперь ходят этим путём, если не задан `PROMETHEUS_URL`, который по-прежнему главнее).
> Роль `-viewer` получила `get services/proxy` только для имён Prometheus. Это закрывает и прежнюю особенность:
> метрики через `PROMETHEUS_URL` не проверялись по правам вызывающего, а через service proxy проверяются.
> **Профили и настройки (доработка).** Три профиля: **Standard** (по умолчанию), **Full** (`kube-prometheus-stack`
> 92.1.0: оператор, Prometheus, Alertmanager, экспортёры, стандартные правила; Grafana выключена — у её чарта
> известный пароль админа по умолчанию, а Vinaire Grafana не использует; мониторы etcd/scheduler/
> controller-manager/kube-proxy выключены — на k3s и managed они недоступны и дают вечные ложные алерты) и
> **Lite** (только `metrics-server` 3.14.0; предлагается, лишь если metrics-server ещё нет, и без отключения
> проверки TLS). Для Standard — галочка **Alertmanager**. У всех — **выбор ноды** (`key=value`, строго проверяется;
> план предупреждает, если такой метки ни у одной ноды нет), для экспортёров, которые должны быть на каждой ноде,
> селектор не ставится. Alertmanager теперь **находится сам** и читается через service proxy от имени вызывающего
> (колокольчик работает без `ALERTMANAGER_URL`). **Смена настроек установленного стека** (срок хранения, нода,
> Alertmanager) — панель Settings на странице: читает значения релиза (аудируется как `helm-reveal-values`),
> правит их на месте (прежние ручные настройки и том сохраняются) и делает обычный Helm **upgrade** от имени
> пользователя — тот же путь Phase 28, новых записей нет; чарт и версия берутся из плана бэкенда.
> **Размер тома** установленного стека (Standard и Full) можно увеличить в той же панели: поле видно, только если у
> тома есть claim, и активно, только если его storage class разрешает расширение (`allowVolumeExpansion`);
> уменьшить нельзя (данные потеряются), значение проверяется на клиенте и сервер повторно (Helm upgrade).
> Не вошло: установка Grafana (её ставят отдельно из Marketplace — внутренние дашборды владельца проекта).

**Зависимости:** Phase 28 (Helm SDK); расширяет Phase 16, 18 и 32.

Сейчас без Prometheus карточки и графики метрик показывают "unavailable" и
дальше идти некуда. Фаза добавляет определение того, что есть в кластере,
установку недостающего через Helm (Phase 28) и подключение найденного.

**Backend**
- `GET /api/v1/clusters/{cluster}/metrics/status` — определяет:
  (а) metrics-server (APIService `v1beta1.metrics.k8s.io` в состоянии
  Available), (б) Prometheus-совместимый сервер (Service/Pod с меткой
  `app.kubernetes.io/name=prometheus`, а также VictoriaMetrics
  vmsingle/vmselect), (в) kube-state-metrics и node-exporter по меткам,
  (г) адрес, заданный вручную в настройках кластера.
  Ответ: `none` | `metrics-server-only` | `prometheus-ready` | `partial`,
  плюс найденный адрес и список того, чего не хватает для графиков по
  CPU/Memory/Network/Filesystem.
- Доступ к Prometheus из Phase 16 переключить на service proxy Kubernetes
  API (`/api/v1/namespaces/{ns}/services/{name}:{port}/proxy/`): работает
  одинаково для любого кластера из реестра (Phase 11, 34), и Prometheus не
  нужно публиковать наружу. Права на `services/proxy` ограничить через
  `resourceNames` конкретного сервиса Prometheus.
- `POST /api/v1/clusters/{cluster}/metrics/install` (body: `profile`,
  `namespace`, `retention`, `storageSize`, `storageClass`, `nodeSelector`) —
  установка через Helm SDK из Phase 28. Профили:
  - `lite`: только metrics-server (если его ещё нет); текущие значения
    CPU/Memory, без истории;
  - `standard` (по умолчанию): Prometheus server + kube-state-metrics +
    node-exporter из chart `prometheus-community/prometheus`, без Grafana и
    Alertmanager; скрейп kubelet/cAdvisor включён; retention 7d, PVC 10Gi по
    умолчанию; requests/limits заданы;
  - `full`: kube-prometheus-stack, только по явному выбору и с
    предупреждением о потреблении ресурсов.

  Версии чартов фиксируются в конфиге бэкенда, не "latest".
- Установка выполняется под токеном **текущего пользователя**, а не под
  ServiceAccount Vinaire (чарты создают ClusterRole'ы и DaemonSet'ы, давать
  такие права самому Vinaire нельзя — см. Phase 36). Перед показом кнопки и
  перед запуском проверять права через SelfSubjectAccessReview; без прав
  кнопка недоступна с понятным объяснением.
- Preflight перед установкой: свободные ресурсы по нодам (Phase 22), наличие
  default StorageClass (если нет — предложить выбрать класс либо `emptyDir`
  с явным предупреждением "метрики пропадут при перезапуске пода"),
  уже установленный prometheus-operator или его CRD (в этом случае
  предложить "Connect existing", а не ставить второй), ограничения Pod
  Security (node-exporter требует hostNetwork/hostPID).
- На k3s metrics-server уже встроен — не ставить второй.
- Прогресс установки стримится клиенту (статус Helm release и готовность
  подов); uninstall — через тот же Helm release (Phase 28), данные метрик
  при удалении не стираются без отдельного подтверждения.
- После готовности адрес автоматически сохраняется в настройках кластера;
  через 1–2 минуты после первого скрейпа проверяется, что запрос
  `container_cpu_usage_seconds_total` возвращает данные, иначе показать
  диагностику "установлено, данных пока нет" с причиной.

**Frontend**
- Везде, где сейчас плейсхолдер "Metrics unavailable" / "Metrics coming in a
  later phase" (Pod/Deployment/Node detail, Dashboard, вкладка Metrics из
  Phase 32) — вместо тупика кнопка "Install metrics", либо "Connect existing
  Prometheus", если стек найден, но адрес не задан.
- Диалог установки: выбор профиля с пояснением примерного потребления RAM и
  диска, namespace, retention, storage class, необязательный выбор ноды
  (переиспользовать выпадающий список из Phase 19/28), результат preflight,
  живой прогресс, в конце сообщение "графики появятся после первого
  скрейпа".
- Settings → Metrics для каждого кластера: что найдено, адрес, кнопки
  Re-detect, Test connection, Uninstall.
- После установки графики Phase 32 и карточки Dashboard (Phase 18)
  подхватывают данные без перезагрузки страницы.

**Complexity:** M — сама установка идёт через уже готовый Helm SDK
(Phase 28), основная работа в определении состояния кластера и preflight.

**New dependencies**
- `go.mod`: новых пакетов нет
- `package.json`: новых пакетов нет

**Risks to check early**
- Prometheus потребляет память и диск: на нодах с 2 ГБ RAM использовать lite
  либо выбирать более крупную ноду через nodeSelector, обязательно задавать
  limits и retention.
- Без PVC история теряется при перезапуске пода, поэтому в preflight это
  показывается явно.
- Network/Filesystem-метрики зависят от cAdvisor и kubelet; на разных
  дистрибутивах (k3s, kubeadm) настройки скрейпа различаются, поэтому нужна
  проверка наличия данных, а не только факта установки.
- Второй Prometheus Operator в соседнем namespace может конфликтовать с уже
  установленными CRD, детект до установки обязателен.
- Права на `services/proxy` дают доступ к любому HTTP-эндпоинту сервиса,
  ограничивать `resourceNames`.

**Definition of done**
На чистом k3d без Prometheus на Dashboard и Pod detail виден статус "none" с
кнопкой "Install metrics"; выбрать профиль standard, дождаться установки —
через пару минут на Pod detail, Deployment detail и Node detail появляются
живые графики CPU/Memory (Phase 32) без ручных команд; на кластере с уже
стоящим Prometheus кнопка предлагает "Connect existing" и не создаёт
дубликатов; пользователь без прав на создание ClusterRole видит недоступную
кнопку с объяснением, а не ошибку 403.

> **Заметка при реализации (из Phase 36):** `POST .../metrics/install` — новый
> путь записи: его нужно добавить в список разрешённых записей в `AGENTS.md`
> (как Helm-релизы из Phase 28: от токена вызывающего, с аудитом без values), а
> изменение сохранённого адреса Prometheus в настройках кластера — это
> изменение конфигурации самого Vinaire, то есть оно проходит через
> `requireVinaireRight`.

---

## Phase 38 — Простая и понятная установка Vinaire в Kubernetes/K3s ✅ done

> **Итог:** сделано всё, кроме публикации образов в GHCR (см. ниже). Chart стал **0.3.0**:
> `templates/ingress.yaml` + блок `ingress` (по умолчанию выключен; ошибка рендера, если
> включён без хостов), `values.schema.json` (`authMode` — только `token`/`oidc`/`disabled`;
> `image.pullPolicy`, `service.port`, `cookie.sameSite`, `pathType`; для `oidc` обязательны
> issuer/clientID/redirectURL и секрет — `authMode: tokens` останавливается понятным
> сообщением), `examples/values-local.yaml` и `examples/values-production.yaml`, переписанный
> `NOTES.txt` (вычисленные имена, URL Ingress или `port-forward`, предупреждение про
> `cookie.secure` без TLS, команды для ServiceAccount/viewer/installer/admin/токена). README:
> три сценария, K3s (kubeconfig, Helm не входит в комплект), локальный образ
> (`k3d image import` / `docker save` → `scp` → `k3s ctr images import`), `cookie.secure`, два
> ServiceAccount, проверки `kubectl auth can-i`, таблица `authMode`, troubleshooting.
> **Проверено на живом `k3d-vinaire-dev`** отдельным релизом (рабочий `vinaire` не трогался):
> установка с `values-local.yaml`; вход токеном ServiceAccount, привязанного к `-viewer`, через
> Ingress; воспроизведён цикл «вернуло на логин» (cookie `Secure` по HTTP не сохраняется) и
> предупреждение NOTES; `authMode=disabled` без Ingress; отказ схемы на реальном
> `helm upgrade`; ImagePullBackOff из-за пустого `image.tag` (→ `appVersion`, образа `0.1.0`
> нет) — это отражено в troubleshooting. В CI добавлен job `chart` (lint, шаблоны вариантов,
> отрицательные проверки схемы).
>
> **Что отличается от первоначального текста фазы.** (1) Пример RBAC-проверки `list secrets →
> no` из промпта **не сделан**: `<fullname>-viewer` по модели Phase 36 читает Secret'ы (UI
> показывает только метаданные до явного аудируемого reveal; Helm-релизы — тоже Secret'ы), и
> README говорит это прямо; аккаунту без чтения Secret'ов нужна своя роль. (2) Появилась роль
> `<fullname>-installer` (установка из Marketplace) — её не было в промпте; и `-admin`
> теперь везде подписана как **не** «администратор кластера». (3) **GHCR не реализован**: владелец
> реестра не определён (в `go.mod` — `shiraku`, в промпте — другое имя), а в CI нет сборки/подписи
> образа; основной путь — локальный импорт, в `examples/values-production.yaml` — плейсхолдер
> `<registry>/<owner>/vinaire`. **Ломающих изменений нет:** имена ролей не менялись, все новые
> значения имеют прежнее поведение по умолчанию; единственное, что может отвергнуть
> схема — неверные значения, которые и раньше не работали.


**Зависимости:** Phase 21 (Helm chart), Phase 10 (режимы входа), Phase 36
(RBAC chart'а, `<fullname>-viewer`/`-admin`). Ничего из уже работающей модели
RBAC и безопасности не переписывается — фаза добавляет то, чего не хватает
вокруг неё: Ingress, схему значений, готовые примеры, внятную документацию и
NOTES.

Сейчас chart установится, но дальше человек остаётся один: непонятно, как
доставить локальный образ в K3s, почему после ввода токена его возвращает на
экран входа, чем ServiceAccount самого Vinaire отличается от
ServiceAccount пользователя и откуда брать роль `vinaire-viewer`. Цель —
чтобы путь "собрал образ → импортировал в K3s → `helm upgrade --install` →
открыл браузер → вошёл по токену" проходил по README без догадок.

**Что уже есть (сверено с кодом, не делать заново)**
- Readiness/liveness-пробы на `/healthz` в `templates/deployment.yaml`.
- Имена `<fullname>-viewer` и `<fullname>-admin` строятся через helper
  (`vinaire.fullname`), а не зашиты строкой; `NOTES.txt` уже печатает шаги для
  режима `token`.
- `cookie.secure` по умолчанию `true`, `cookie.sameSite` по умолчанию `strict`.
- Chart создаёт собственный ServiceAccount Vinaire (в Deployment не подставляется
  `default`).

**Чего нет:** `templates/ingress.yaml` и блока `ingress` в `values.yaml`,
`values.schema.json`, каталога `charts/vinaire/examples/`, раздела про K3s и
локальный образ в README, публикации образов (в CI нет GHCR).

**Chart**
- `values.yaml`: блок `ingress` (`enabled: false`, `className: ""`,
  `annotations: {}`, `hosts: [{host: vinaire.example.com, paths: [{path: /,
  pathType: Prefix}]}]`, `tls: []`) и `templates/ingress.yaml`, который смотрит
  на уже существующие Service и порт (имя сервиса — через helper, порт — из
  `service.port`). Включается только по флагу; поведение по умолчанию не
  меняется.
- `values.schema.json` (JSON Schema draft-07, как понимает Helm):
  `authMode` — enum `token` | `oidc` | `disabled`; `image.repository`
  (непустая строка), `image.pullPolicy` — enum `Always` | `IfNotPresent` |
  `Never`; `service.port` — integer 1–65535; `cookie.secure` — boolean,
  `cookie.sameSite` — enum `strict` | `lax` | `none`; поля `ingress.*`
  (типы, `pathType` — enum `Prefix` | `Exact` | `ImplementationSpecific`);
  поля `oidc.*` (issuer/clientId/redirectUrl — строки; обязательность — только
  когда `authMode: oidc`, через `if/then`). `additionalProperties` не
  запрещать на верхнем уровне, чтобы не ломать чужие `-f` с лишними ключами.
  `authMode: tokens` должен падать на `helm lint`/`install` с понятным
  сообщением.
- `examples/values-local.yaml`: образ `vinaire:latest` с `pullPolicy:
  IfNotPresent`, `clusterName: home_cluster`, `authMode: token`,
  `cookie.secure: false`, ingress включён, `className: traefik`, хост
  `vinaire.k3s.home`. В шапке файла — предупреждение, что это **только для
  локального HTTP**.
- `examples/values-production.yaml`: образ из реестра с зафиксированным
  тегом, `authMode: oidc`, `cookie.secure: true`, TLS-Ingress, `networkPolicy`
  включена, `existingSecret` для OIDC-секрета.
- `templates/NOTES.txt` переписать на вычисленные имена (никаких жёстко
  прописанных `vinaire`): namespace, имя Service, текущий `authMode`, имя
  viewer-ClusterRole, команды `create serviceaccount` /
  `create clusterrolebinding` / `create token`, URL Ingress (если включён и
  есть host, с `https` при наличии `tls`), иначе `kubectl port-forward -n
  <ns> svc/<fullname> 8080:<port>`. Предупреждение, если `cookie.secure: true`
  и Ingress без `tls` ("вход по HTTP не сработает, см. README → Troubleshooting").
- RBAC-имена не менять — проверка только подтвердила, что они уже строятся от
  fullname; если по ходу найдутся жёстко прописанные места, правка идёт вместе
  с миграцией (старое имя остаётся рабочим на один релиз), чтобы не ломать
  существующие привязки.
- Публикация образа в GHCR (`ghcr.io/<owner>/vinaire:<version>`, пустой
  `image.tag` → `.Chart.AppVersion`) — **отдельным шагом и только если CI к
  этому готов**: workflow на тег `v*`, сборка тем же Dockerfile, пуш с `GITHUB_TOKEN`,
  проверка Trivy перед пушем, подпись — по возможности. Владельца (`<owner>`)
  уточнить: в go.mod и AGENTS.md это `shiraku`, в черновике промпта — другое имя;
  до уточнения в README стоит плейсхолдер, а основной путь описывает локальный
  импорт образа.

**README (раздел "Installation (Helm)" переписать, не дублируя Docker-раздел)**
1. Установка: `helm upgrade --install vinaire ./charts/vinaire --namespace
   vinaire --create-namespace`, затем `kubectl rollout status
   deployment/vinaire -n vinaire`, `kubectl get pods -n vinaire`, `kubectl get
   svc -n vinaire`. Пояснить: Deployment, Service, ServiceAccount и RBAC руками
   создавать не нужно — это делает chart (заодно заменить `helm install` на
   `upgrade --install` везде в README).
2. **K3s:** kubeconfig лежит в `/etc/rancher/k3s/k3s.yaml`; для root —
   `export KUBECONFIG=/etc/rancher/k3s/k3s.yaml`, либо `sudo k3s kubectl ...`;
   Helm CLI в K3s не входит, его нужно поставить отдельно.
3. **Локальный образ:** для k3d — `k3d image import vinaire:latest -c <cluster>`;
   для K3s на сервере — `docker save vinaire:latest -o vinaire.tar`, `scp` на
   сервер, `sudo k3s ctr images import /tmp/vinaire.tar`, проверка `sudo k3s ctr
   images list | grep vinaire`. Явно написать, что `k3d image import` на
   удалённый K3s не действует, и объяснить `imagePullPolicy`: для локального
   образа — `IfNotPresent` (или `Never`), иначе кластер полезет за ним в реестр
   и получит `ImagePullBackOff`.
4. **Ingress:** пример для Traefik (`--set ingress.enabled=true --set
   ingress.className=traefik --set ingress.hosts[0].host=vinaire.k3s.home`) —
   перед вставкой в README прогнать через `helm template`.
5. **`cookie.secure`:** по умолчанию `true` — это правильно для HTTPS. По
   обычному HTTP браузер отбрасывает Secure-cookie, и пользователя возвращает
   на экран входа сразу после ввода токена. Для локального HTTP —
   `--set cookie.secure=false`, с заметным предупреждением, что на реальном
   развёртывании так делать нельзя. Дефолт не менять.
6. **Два разных ServiceAccount:** (а) собственный ServiceAccount Vinaire —
   создаётся chart'ом, его трогать и заменять на `default` не нужно; (б)
   ServiceAccount **пользователя**, чей токен вставляется на экране входа:
   `kubectl create serviceaccount me -n vinaire`, `kubectl create
   clusterrolebinding me-vinaire-viewer --clusterrole=vinaire-viewer
   --serviceaccount=vinaire:me`, `kubectl create token me -n vinaire
   --duration=1h`. Имя роли в примерах — `<fullname>-viewer`; для релиза
   `vinaire` это `vinaire-viewer`.
7. **Проверка прав:** `kubectl auth can-i list pods
   --as=system:serviceaccount:vinaire:me --all-namespaces` → `yes`. **Не копировать
   из черновика пример "`list secrets` → `no`"**: сейчас `vinaire-viewer`
   (`vinaire.broadRules`) *включает* `get/list/watch` на `secrets` — так
   устроена Phase 36 (метаданные Secret'ов и аудируемый `reveal`; Helm-релизы
   из Phase 28 тоже лежат в Secret'ах). Поэтому в README пример должен
   показывать реальное поведение (`yes`) и честно говорить, что для
   пользователя, которому Secret'ы видеть нельзя, нужна своя роль без них
   (пример YAML). Если позже решено вывести `secrets` из viewer — это
   отдельное решение с миграцией, а не побочная правка этой фазы.
8. **Таблица `authMode`:** `token` — по умолчанию, вход вставкой токена
   ServiceAccount; `oidc` — рекомендуемый для production (Keycloak и др.);
   `disabled` — только для временной локальной разработки, и это **не** "дать
   всем права default ServiceAccount": Vinaire в этом режиме работает со своими
   правами. Cluster-admin для обычной работы нигде не рекомендовать.
9. **Три сценария**, каждый отдельным блоком, а не одним длинным набором команд:
   (1) быстрый локальный K3s/homelab — сборка, импорт образа, `-f
   examples/values-local.yaml`; (2) обычный Kubernetes — образ из реестра,
   Ingress, вход по токену; (3) production — образ из реестра, HTTPS,
   `cookie.secure=true`, OIDC, TLS-Ingress, `-f examples/values-production.yaml`.
10. **Troubleshooting:** `ImagePullBackOff` (проверить образ на ноде `sudo k3s ctr
    images list | grep vinaire`, `pullPolicy`, тег); `clusterrole "vinaire-viewer"
    not found` (Deployment ставили без chart'а — ролей нет, ставить через
    `helm upgrade --install`); цикл возврата на логин после ввода токена
    (проверить `authMode`, `cookie.secure` при HTTP, HTTP vs HTTPS в
    Ingress/`port-forward`, не истёк ли токен); `pods is forbidden` (`kubectl auth
    can-i ...`, перепутаны два ServiceAccount, нет `ClusterRoleBinding`).

**Complexity:** S–M — чарт и документация, без изменений Go-кода и без новых
записей в списке разрешённых операций в `AGENTS.md`.

**New dependencies**
- `go.mod`: новых пакетов нет
- `package.json`: новых пакетов нет

**Risks to check early**
- `values.schema.json` проверяет *все* значения, в том числе пришедшие из чужих
  `-f`: слишком строгая схема сломает существующие установки. Проверить на
  значениях Phase 36 (`rbac.*`, `networkPolicy`, `oidc.existingSecret`,
  `sessionMaxTTL`) и не запрещать неизвестные ключи.
- Ingress с `cookie.secure: true` без TLS даёт именно тот "вход по кругу", из-за
  которого фаза и затевается — NOTES и README должны ловить это явно.
- Смена `helm install` → `upgrade --install` меняет поведение для тех, кто
  ставил chart повторно: проверить `helm upgrade` с chart 0.2.0 поверх 0.1.x
  (RBAC по умолчанию уже изменился в Phase 36).
- Публикация в GHCR выдаёт образ наружу: без Trivy-проверки и закреплённого тега
  не включать, а владелец реестра — решение владельца проекта.
- Хост `vinaire.k3s.home` в примерах — не реальный; в README пояснить, как его
  прописать в `/etc/hosts`/DNS, иначе пример "не открывается".

**Definition of done**
Проверка на чистом K3s/k3d с нуля, каждый пункт — реальным запуском, а не
чтением:
- `helm lint charts/vinaire` и `helm template` проходят для значений по
  умолчанию, `examples/values-local.yaml` и `examples/values-production.yaml`;
  `authMode: tokens` отклоняется схемой с понятным сообщением; невалидный
  `service.port`/`image.pullPolicy`/`ingress.hosts[].paths[].pathType` — тоже.
- Реальный `helm upgrade --install` в чистый namespace; `rollout status`, поды
  `Ready`, Service отвечает, ClusterRole'ы `<fullname>-viewer`/`-admin`
  существуют.
- Матрица вариантов: `authMode` `token` и `disabled`; Ingress включён и
  выключен; `cookie.secure` `true` и `false`; локальный образ с `IfNotPresent`;
  вход токеном viewer-ServiceAccount; Secret'ы для viewer'а — проверено и
  описано как есть (см. п. 7); OIDC-конфигурация (`oidc.*`, `existingSecret`)
  не сломана схемой.
- По README от первой до последней команды сценарий 1 проходит у человека,
  который не видел проект, и заканчивается рабочим входом в UI.
- Итоговый отчёт по фазе: список изменённых файлов, что и зачем изменено,
  команды для K3s/homelab и для production, результаты `helm lint` /
  `helm template`, и **отдельным списком** ломающие изменения (если есть) с
  путём миграции.

---

## Phase 39 — Все ресурсы (универсальный просмотр) ✅ done

**Источник:** `docs/gap-analysis.md`, пункт A (P1). Сравнение с Headlamp и Rancher показало главный
разрыв: у Vinaire нет страниц для CronJob, ReplicaSet, HPA, PodDisruptionBudget, NetworkPolicy,
ServiceAccount, Endpoints и **Events**, и нет аналога «More Resources» — доступа к любому виду из
API discovery.

**Сделано.** Страница **All resources** (`/resources`): слева виды, которые отдаёт discovery *этому
пользователю* (91 в dev-кластере), с поиском по имени, kind, short names и группе; сверху ярлыки
на Events, CronJobs, ReplicaSets, HPA, PDB, NetworkPolicies, ServiceAccounts, Endpoints (только те,
что есть в кластере). Справа — таблица вида с **теми же колонками, что печатает `kubectl get`**:
бэкенд просит у API-сервера Table-представление (`Accept: …as=Table`), поэтому у каждого вида
свои осмысленные колонки (включая CRD), без ручных страниц. Фильтр по namespace и по строкам,
колонка Namespace при просмотре по всем, лимит 500 строк с пометкой «обрезано». Объект открывается
на `/resources/detail` с вкладками Overview и YAML; правка YAML идёт через уже существующий
generic apply (Phase 25: dry-run → diff → apply) — новых записей эта фаза **не добавляет**.

**Бэкенд:** `GET /api/v1/api-resources`, `…/{group}/{version}/{resource}/objects[?namespace=]`,
`…/objects/{name}` (`internal/api/allresources.go`). Всё читается **от имени вызывающего**; перед
запросом group/version/resource/namespace/name проверяются строгими шаблонами, вид сверяется с
discovery (неизвестный — 404), путь собирается только из проверенных частей. Ошибка 403 несёт
настоящую фразу API-сервера (`cronjobs.batch is forbidden: …`).

**Secrets.** В списке — только то, что показывает kubectl (имя, тип, число ключей, возраст); у
отдельного Secret значения в YAML заменены на `<redacted>`, вкладка YAML только для чтения, а
apply **отвергает** манифест Secret с такими заглушками — иначе сохранение затёрло бы настоящие
значения. Расшифровка — по-прежнему только через аудируемый `reveal`.

**Проверено вживую** (`k3d-vinaire-dev`): виды и их таблицы, CronJob (таблица и YAML), Events по
namespace, YAML Secret со скрытыми значениями, плохие входы (`;`, `../`, неверная версия,
неизвестный kind → 400/404), отсутствие сессии → 401, 403 с читаемым текстом для токена без прав.

**Не вошло.** Метки-фильтры и сортировка по колонкам (это фаза «Таблицы», следующая по плану);
отдельные «красивые» страницы для каждого вида; просмотр связанных событий на странице объекта.

---

## Phase 40 — Жизненный цикл нод (cordon, drain, labels, taints, удаление) ✅ done

**Источник:** `docs/gap-analysis.md`, пункт B (P1). Новые **записи**, поэтому решение принято с
владельцем проекта (согласован минимальный набор) и внесено в список разрешённых записей в
`AGENTS.md`.

**Сделано.** На странице ноды — панель действий: **Cordon / Uncordon**, **Drain**, **Edit labels**,
**Edit taints**, **Delete node**; у ноды виден значок «Cordoned». Всё выполняется **от имени
вызывающего** (права решает кластер), каждое действие пишется в аудит (`cordon-node`,
`uncordon-node`, `drain-node` со счётчиками, `label-node`, `taint-node`, `delete-node`).
- **Drain** — как `kubectl drain`, но осторожнее: сначала показывается **план** (что будет с каждым
  подом), нода cordon-ится, поды вытесняются через **Eviction API**, поэтому
  PodDisruptionBudget соблюдаются: защищённый под повторяется до ~75 с и затем остаётся в списке
  «pending», а не удаляется принудительно. DaemonSet- и mirror-поды пропускаются. Поды без
  контроллера и с emptyDir блокируют drain, пока пользователь явно не согласится (аналоги
  `--force` / `--delete-emptydir-data`); имя ноды нужно ввести.
- **Labels / taints** — валидация ключей, значений и эффектов; `kubernetes.io/hostname` менять
  нельзя; taints заменяются целым списком под `resourceVersion`, прочитанным в момент запроса
  (чужое изменение — 409, не затирается).
- **Delete node** — удаляет только объект Node (машина и kubelet не трогаются — работающий kubelet
  зарегистрирует ноду снова); нужно ввести имя.
- **Chart:** отдельная неприкреплённая роль `<fullname>-node-admin` (nodes get/list/watch/patch/delete,
  pods get/list, `pods/eviction` create) — не добавлена в viewer, чтобы право выводить ноду из
  работы было отдельным решением; в NOTES, README и справке.

**Проверено вживую** на `k3d-vinaire-dev` с временной агент-нодой (`k3d node create`, затем
удалена): токен без прав → 403 с настоящей фразой Kubernetes; labels set/remove и taints set/clear;
отказ на `kubernetes.io/hostname`; drain без согласия → 409 и нода не тронута; drain с согласием
— 3 пода вытеснены, 1 DaemonSet-под пропущен, **под под PDB остался pending**, нода cordoned;
uncordon; delete node с неверным и верным именем; аудит записан. Юнит-тесты на fake-clientset:
классификация подов, eviction с 429, согласия, patch'и.

**Не вошло.** Drain как фоновая задача с прогрессом (сейчас один запрос ≤ ~105 с); «replace node» /
обновление версии кластера; массовые действия над несколькими нодами.

---

## Phase 41 — Таблицы: сортировка, фильтры, колонки, вид в URL ✅ done

**Источник:** `docs/gap-analysis.md`, пункт C (P1/P2).

**Сделано в одном месте — `DataTable`**, поэтому все 20 списков получили это сразу, без правок
страниц: **сортировка** по клику на заголовок (вверх → вниз → исходный порядок; числа и возраст
`3d4h` сравниваются по значению, пустое и «—» всегда в конце; `aria-sort`), **фильтр** по любой
колонке с счётчиком «n из m», меню **Columns** (скрыть лишнее; первая колонка, называющая строку,
остаётся). **Вид хранится в URL** (`s_<id>`, `q_<id>`, `h_<id>`; `<id>` — короткий хэш заголовков
таблицы), поэтому перезагрузка и ссылка показывают ту же таблицу; в web storage ничего не
пишется (это правило линтера проекта). URL — единственный источник правды
(`useSyncExternalStore`, на сервере снимок пустой — предрендер и первый клиентский рендер
совпадают).

**«Все ресурсы»:** фильтр по **меткам** (`labelSelector`: `app=web,tier!=db`, `app in (a,b)`) — на
стороне API-сервера, синтаксис проверяется до отправки; сортировка по колонкам; namespace и
селектор — в URL.

**Не вошло.** Фильтр по меткам на остальных списках: их строки не несут метки (потребовалось бы
расширить ответы бэкенда) — пока он есть там, где данные идут из универсальной таблицы; серверная
пагинация/сортировка (списки целиком в памяти, как и раньше); сохранение вида «по умолчанию» для
пользователя (нужно хранилище — это отдельное решение).

**Проверено в браузере** (16 проверок): сортировка в обе стороны, фильтр и сообщение «нет
совпадений», скрытие колонки, сохранение всего этого после перезагрузки, селектор меток (7 → 0 строк)
и сообщение об ошибке для неверного селектора.

---

## Phase 42 — Просмотр журнала аудита в интерфейсе ✅ done

**Источник:** `docs/gap-analysis.md`, пункт D (P2).

**Сделано.** Страница **Audit log** (`/audit`, раздел Access control): записи, которые Vinaire уже
пишет для каждого изменяющего действия (кто, что, какой объект, когда, откуда), с фильтрами по
действию (список берётся из самих записей), пользователю, namespace, имени объекта, свободному
тексту (в том числе по деталям записи) и периоду (час / сутки / 7 / 30 дней / всё), поиск и
сортировка таблицы, автообновление. Действия `*-failed` и `*-refused` подсвечены.

**Бэкенд:** `GET /api/v1/audit` (`internal/api/audit_view.go`, `internal/audit/query.go`). Читает
живой файл и его ротированные копии (в том числе `.gz`) **только из каталога настроенного
`AUDIT_LOG_PATH`**, ничего из запроса в путь не попадает; ограничения на число файлов (8), объём
чтения (80 МиБ) и число записей в памяти; битые строки пропускаются; ответ — новейшие записи
первыми, не больше 1000.

**Права.** Журнал показывает действия всех пользователей, поэтому доступ — как к настройкам самого
Vinaire: право `get` на виртуальный ресурс `audit.vinaire.io`, проверяется у кластера
`SelfSubjectAccessReview`-ом от имени вызывающего (`requireVinaireRight`; тест списка защищённых
обработчиков расширен). Право входит в роль `<fullname>-admin` чарта; без него страница объясняет,
что нужно, а не показывает ошибку.

**Честно про долговечность.** В чарте журнал лежит на `emptyDir`, то есть пропадает при
перезапуске пода (хранение: 10 МиБ × 5 копий, 30 дней). Страница говорит это явно, если файла нет;
для долговременного следа нужно собирать вывод Vinaire в систему логов.

**Проверено** на живом кластере и в браузере: записи, созданные реальными изменениями меток ноды;
токен без права → 403 и понятное объяснение на странице; в файле нет токенов; фильтры; пустой
результат (поймали и исправили `entries: null`, ронявший страницу).

**Не вошло.** Экспорт в CSV/JSON; запись аудита во внешнее хранилище; подписанный/неизменяемый
журнал.

---

## Phase 43 — Формы значений Helm по `values.schema.json` ✅ done

**Источник:** `docs/gap-analysis.md`, пункт F (P2).

**Сделано.** На странице установки из Marketplace, если у чарта есть `values.schema.json`,
появляется вкладка **Settings form** рядом с YAML-режимом: настройки сгруппированы по верхним
ключам, есть поиск («Find among 515 settings»), у каждого поля — путь, описание из схемы, значение
чарта по умолчанию как подсказка, ссылка «reset to default». Типы: строка (поля с `password`/`token`
в имени маскируются), целое/число с границами `minimum`/`maximum`, булево и enum (выпадающие списки
с пунктом «по умолчанию»), списки скаляров (через запятую); то, что форма нарисовать не может
(карты, массивы объектов, `oneOf`/`anyOf`), — текстовое поле с YAML-фрагментом. Локальные `$ref`
разрешаются.

**Форма и YAML — один и тот же текст.** Правки идут через Document API библиотеки `yaml`, поэтому
комментарии и ключи, которых форма не знает, сохраняются; в значения пишется **только изменённое**
(как и раньше: «только то, что вы хотите изменить»); очистка поля убирает опустевшие вложенные
ключи; неверный ввод показывает сообщение и не применяется; сломанный YAML — форма объясняет, что
читать нечего, пока его не поправят. Преднастройки (права, предпроверка, прогресс) работают как
раньше. Схема приходит в `GET /api/v1/catalog/charts/…` (`schema`, не больше 512 КиБ, только
валидный JSON).

**Проверено** на реальных схемах: traefik (515 настроек, 190 КиБ), cert-manager (239), CloudNativePG
(70) — разбор за миллисекунды; 24 проверки логики (`$ref`, вложенность, enum, списки, комментарии,
границы, очистка) и в браузере — вкладка есть у чарта со схемой и нет у чарта без неё (grafana),
правка в форме появляется в YAML и обратно, сброс работает.

**Не вошло.** Форма в окне обновления релиза (Upgrade) — пока только на установке; схемы с
`patternProperties`, `if/then/else` и `oneOf` рисуются как YAML-фрагмент; серверная проверка
значений схемой по-прежнему делается Helm'ом при установке.

---

## Phase 44 — Управление доступом: привязки ролей и «что может X» ✅ done

**Источник:** `docs/gap-analysis.md`, пункт E (P2). Новые **записи** с повышенным риском (можно
выдать права), поэтому объём согласован с владельцем проекта: **только привязки + проверка прав**
(вариант «роли тоже» отвергнут) — это внесено в список разрешённых записей `AGENTS.md`.

**Сделано.** На странице Access control: кнопка **Bind a role** (вкладки RoleBindings и
ClusterRoleBindings) — выбрать область (namespace или весь кластер), существующую роль (подсказки из
кластера), одного или нескольких субъектов (ServiceAccount / User / Group); кнопка **Remove** у
каждой привязки (кроме `system:*` и `cluster-admin`); новая вкладка **Can they…?** — настоящий ответ
кластера (SubjectAccessReview) «может ли X сделать Y в namespace Z» с объяснением, какая привязка
это разрешила, плюс список всех привязок субъекта (прямых и через группы вроде
`system:serviceaccounts:<ns>`) с их правилами.

**Что Vinaire не делает:** не создаёт и не меняет **Role/ClusterRole** — выдаёт только существующие
права, новых изобрести нельзя. **Эскалация исключена самим Kubernetes**: все вызовы идут с токеном
вызывающего, поэтому выдать роль с правами, которых у вас нет, нельзя (если кластер не дал вам
`bind` на эту роль). Дополнительно: привязка на **весь кластер** требует ввести имя роли;
ClusterRoleBinding — только на ClusterRole; удаление — ввести имя привязки; имена, субъекты и
namespace проверяются строгими шаблонами; созданные привязки получают метку
`app.kubernetes.io/managed-by: vinaire` и аннотацию `vinaire.io/created-by`. Аудит: `rbac-bind`,
`rbac-bind-failed`, `rbac-unbind`. Длинный отказ Kubernetes (десятки строк прав) превращается в одну
понятную фразу.

**Chart:** отдельная неприкреплённая роль `<fullname>-rbac-admin` (create/delete привязок, чтение
ролей, `subjectaccessreviews`, и `bind` **только** на роли самого чарта — viewer, installer,
node-admin, rbac-admin, admin): администратор может раздавать роли Vinaire, не будучи
cluster-admin.

**Проверено вживую** на `k3d-vinaire-dev`: привязка `view` через право `bind` — 201, привязка
`cluster-admin` и `edit` без права — **403 от самого Kubernetes** («attempting to grant RBAC
permissions not currently held»), cluster-wide без подтверждения — 400, ответ «может ли»
(разрешено в своём namespace, нет — в чужом), привязки субъекта с правилами, защита `cluster-admin`,
аудит. Плюс прогон в браузере (привязка, отказ при эскалации, подтверждение, удаление, «Can they…?»).

**Не вошло.** Создание и правка Role/ClusterRole (сознательно); привязка ко всем группам сразу;
массовые операции; визуальная матрица «все права всех субъектов».

---

## Phase 45 — Стек логов одной кнопкой (Loki + Alloy) ✅ done

**Источник:** `docs/gap-analysis.md`, пункт G (P2); по образцу Phase 37 (метрики) — Phase 37 сам пока не
реализован, но тот же каркас (определить состояние → план → установка от имени пользователя →
проверка, что данные идут) теперь есть и для логов.

**Сделано.** Страница **Logs stack** (`/logging`, раздел Apps): состояние кластера — «Not installed»,
«Loki found, nothing ships logs to it», «Ready» (с отметкой «logs are arriving»), «Using LOKI_URL»; где
стоит Loki и какие коллекторы найдены. Если ничего нет — форма (namespace, срок хранения в днях, размер
тома, storage class или «без тома») и кнопка **Install**: ставится **Loki** (чарт `grafana/loki` 7.3.0,
режим SingleBinary — один под, файловое хранилище, без шлюза, кэшей и canary) и затем **Grafana Alloy**
(`grafana/alloy` 1.13.0, DaemonSet, читает логи подов своей ноды через API Kubernetes и шлёт в Loki с
метками `namespace`/`pod`/`container`/`app`). Версии **закреплены** в коде (Promtail не используется —
его чарт deprecated). Перед установкой — план с предупреждениями (уже есть Loki → не ставить второй; нет
default storage class → том останется Pending; нет тома → логи пропадут при перезапуске пода) и оценкой
ресурсов. Установка идёт тем же путём, что Marketplace: **от имени пользователя**, с предпроверкой прав и
живым прогрессом; два шага идут один за другим сами. Есть **Remove the logs stack** (ввести
`remove logs`).

**Новых записей нет.** Бэкенд только описывает установку (`GET /api/v1/logging/status`,
`/logging/plan`; чарты и values — из `internal/logging`, значения опций проверяются строгими шаблонами),
а сама установка и удаление — существующие Helm-пути Phase 28 (аудит `helm-install` / `helm-uninstall`).

**Loki находится сам и читается через API-сервер.** Бэкенд ищет Service Loki по меткам и обращается к нему
через **service proxy API Kubernetes от имени вызывающего** — работает откуда угодно (без ingress и без
DNS внутри кластера), а доступ решает RBAC: роль `-viewer` чарта получила `get` на `services/proxy` только
для имён `loki`, `loki-gateway`, `loki-read`, `loki-query-frontend`. `LOKI_URL`, если задан оператором,
по-прежнему главнее.

**Найдена и закрыта дыра в старом поиске по истории (Phase 16).** `GET /pods/{ns}/{pod}/logs/search`
**не проверял права вызывающего**: Loki хранит логи всех подов и не знает, кто спрашивает, так что любой
вошедший мог читать логи любого namespace через поиск, даже без права `pods/log`. Теперь перед запросом
делается `SelfSubjectAccessReview` на `get pods/log` для этого пода; namespace и имя пода проверяются
шаблонами до попадания в LogQL; период ограничен 31 днём. Есть тест, который падает, если проверка
исчезнет (запрос без права не доходит до Loki).

**Проверено вживую** на `k3d-vinaire-dev`: установка Loki и Alloy (под Loki 2/2, статус «ready/flowing»
через ~2 мин), поиск по реальному поду (284 строки, фильтр по тексту), отказ аккаунту без права читать
логи, понятная причина, когда нет права на `services/proxy`; плюс прогон в браузере: поиск по истории,
удаление и **повторная установка через интерфейс** (оба шага идут сами, статус доходит до «logs are
arriving»). Прогон нашёл и исправил ошибку интерфейса: установщик исчезал с экрана, как только в
кластере появлялся Service Loki; и страница не обновляла статус, пока коллектор ещё не начал слать
логи.

**Не вошло.** Распределённый Loki и объектное хранилище (S3); Grafana и дашборды; алерты по логам;
метрики-аналог (Phase 37); установка коллектора отдельно, когда Loki уже есть; смена срока хранения у
установленного стека (сейчас — переустановка).


## Phase 46 — Единый язык интерфейса (переключатель RU/EN) ✅ done

**Источник:** `docs/gap-analysis.md`, пункт H (P2): интерфейс был смесью английского и русского.

**Сделано.** В верхней панели — переключатель **RU / EN**. Язык по умолчанию — язык браузера
(русский браузер получает русский), выбор запоминается в cookie `vinaire_lang` (не в web storage — оно
запрещено линтером; в cookie лежит только `en` или `ru`). Английский текст в коде остаётся «ключом»:
разработчик по-прежнему пишет обычный английский, а словарь `src/lib/i18n/dict/ru.json` (824 записи)
даёт русский. Справка в Settings написана по-русски, для английского режима у неё есть
`dict/en.json` (372 записи). Строка, которой нет в словаре (имя пода, сообщение сервера), проходит как есть.

**Как устроено.** Переводится не DOM, а сами React-элементы при создании: `tsconfig.json` задаёт
`jsxImportSource` на `src/lib/i18n/runtime`, чья обёртка `jsx/jsxs/jsxDEV` прогоняет текстовые
дети и атрибуты `placeholder`/`title`/`aria-label`/`alt` **хост-элементов** через `tr()` (точное
совпадение, пробелы по краям сохраняются). Так переведены и константы уровня модуля (вкладки,
заголовки колонок), а React остаётся хозяином страницы — без MutationObserver. Для слов, которые
надо переставлять, есть `t("{n} of {m}", {n, m})`. Смена языка пересоздаёт поддерево по ключу
(`I18nProvider`). Статический HTML всегда английский, первый клиентский рендер совпадает с ним
(`getServerLang()`), сохранённый язык применяется сразу после гидратации — ошибок гидратации нет.

**Проверка.** `npm run check:i18n` (в CI, job фронтенда): падает, если в коде появился русский
фрагмент без записи в `en.json` или в словарях есть пустое значение; английские строки без перевода
только перечисляются (много текста приходит с сервера). Проверено в браузере: RU — боковое меню, вход,
страницы; EN — вся справка Settings без кириллицы; клик по переключателю меняет язык на лету.

**Не вошло.** Блоки кода с русскими комментариями в справке остаются как есть (перевод склеил бы
строки); сообщения об ошибках бэкенда не переводятся; другие языки — добавить словарь и значение `Lang`.

## Phase 47 — Вход через Keycloak в один клик ✅ done

**Источник:** `docs/ui-backlog.md` («Вход по логину и паролю через Keycloak — описать и добавить возможность»);
решение владельца проекта: **горячее переключение** без перезапуска, вход по токену остаётся запасным
и может быть отключён.

**Сделано.** Settings → **Sign-in**: мастер берёт у администратора Keycloak URL, логин и пароль, и
через Admin REST API (`internal/keycloak`) создаёт — идемпотентно — **realm**, **confidential-клиента**
для Vinaire (только authorization code + PKCE; без password grant и service account; redirect URI и web
origin — ровно адрес Vinaire, без подстановок; существующий *public*-клиент отвергается) и, по желанию,
первого пользователя. После этого OIDC discovery проверяет, что realm и секрет рабочие, и вход через
Keycloak **включается на лету** (`authn.Manager.ConfigureOIDC`), а при перезапуске восстанавливается
(`RestoreOIDC`, с повторами, пока Keycloak не ответит). Экран входа показывает кнопку «Sign in with
Keycloak» и, пока не отключено, форму токена; выключатель «разрешить вход по токену» нельзя перевести в
положение «выключено», пока OIDC не включён — так нельзя запереть всех. «Turn Keycloak sign-in off»
забывает только сторону Vinaire (Keycloak не трогается).

**Безопасность (см. AGENTS.md).** Пароль администратора — в теле POST, только по защищённому
соединению, в `keycloak.Secret`, один запрос токена, нигде не хранится, не логируется и не возвращается.
Хранится только секрет нового клиента — запечатанным в хранилище реестра кластеров (`auth-oidc`);
**незашифрованное хранилище отказывает**. URL Keycloak приходит из запроса, поэтому все обращения (мастер,
discovery, обмен кода, ключи) идут через `netguard` (https, без loopback/link-local;
`OIDC_ALLOW_INSECURE=true` — только для разработки). Все ручки закрыты `requireVinaireRight` на
виртуальном ресурсе `auth.vinaire.io` (роль `-admin` чарта), аудит `keycloak-setup` / `-failed` /
`keycloak-token-login` / `keycloak-disable` без учётных данных. Недоступно при `AUTH_MODE=disabled` и
`AUTH_MODE=oidc` (там настройка у оператора).

**Что мастер сделать не может.** Сделать так, чтобы **API-сервер кластера доверял** этому издателю
(`--oidc-issuer-url` и др.) — это настройка самого кластера. Мастер показывает готовые флаги и пример
привязки роли; без них вход проходит, а обращения к кластеру получают 401.

**Проверено вживую** на Keycloak из `keycloak/docker-compose.yml`: настройка из UI, перенаправление на
Keycloak и возврат с сессией, восстановление после перезапуска, переключатель токена, отключение; в
логах нет паролей и секретов. Тесты: `internal/keycloak`, `internal/authn/runtime_oidc_test.go`,
`internal/api/keycloak_test.go`, тест «закрытых» ручек.

**Не вошло.** Ротация секрета клиента, привязка групп Keycloak к ролям Kubernetes, настройка API-сервера
из Vinaire (для k3s — отдельная фаза, см. Phase 51), другие OIDC-провайдеры мастером (работают через
`AUTH_MODE=oidc`).

---

# Запланированные фазы (по запросу владельца проекта, 2026-10-07)

Ниже — фазы для того, что раньше было «P3 по запросу» и «остаточные риски» из `docs/security.md`.
Они **не реализованы**; перед началом каждой — обсуждение объёма и, где сказано, решение по
AGENTS.md (новые записи в кластер/внешние системы).

## Phase 48 — Сессии вне памяти и несколько реплик (безопасность) ✅ done

**Риск из `docs/security.md`:** сессии живут в памяти одного процесса — перезапуск разлогинивает всех,
больше одной реплики запускать нельзя, а в сессии лежит настоящий токен Kubernetes до 12 ч.

**План.**
- `authn.Store` уже интерфейс: добавить реализацию в запечатанном общем хранилище — Secret/ConfigMap
  кластера (через `vinaire-clusters-key`) либо Redis/etcd-совместимое, выбор — отдельное решение. Токен
  Kubernetes в хранилище — **только запечатанным** (AES-GCM тем же ключом), id сессии — хэш (SHA-256), а не
  открытое значение, чтобы дамп хранилища не давал входа.
- Лимитер входа и ограничитель записей — общие между репликами (счётчики в том же хранилище).
- Живые подписки (informers/WebSocket) остаются на реплику; проверить, что они не зависят от «липкости».
- Чарт: `replicaCount > 1` разрешается, только если выбрано общее хранилище сессий; `PodDisruptionBudget`.
- Сокращение срока: «скользящий» таймаут простоя (idle) и отзыв сессии администратором (список активных
  сессий в Audit/Settings).

**Сделано.** Выбрано хранилище **Secret `vinaire-sessions` в собственном namespace Vinaire** (без новой
инфраструктуры; решение принято по умолчанию как самое узкое по правам — отдельный Redis можно добавить позже
за тем же интерфейсом `authn.Store`). `SESSION_STORE=secret` (чарт: `sessions.store: auto|memory|secret`,
`auto` = secret при `replicaCount > 1`): каждая сессия — **один ключ** Secret, меняется merge-патчем только
этого ключа (две реплики не затирают друг друга), значение **запечатано** тем же ключом, что реестр кластеров;
имя ключа — SHA-256 от id сессии, а не сам id (дамп Secret не даёт cookie). Без ключа шифрования режим отказывается
запускаться (токен Kubernetes открытым не хранится). Реплика держит снимок общего состояния (обновляется раз в
3 с; неизвестный cookie вызывает одну внеочередную проверку не чаще раза в 0,5 с), отзыв и выход доходят до
других реплик за секунды; при недоступном хранилище действует последний снимок, а **новый вход честно
отказывает**. Предел — 200 сессий (Secret ≤ 1 МиБ). Janitor убирает просроченные и нечитаемые записи.
**Список сеансов** (Settings → Sign-in): кто вошёл и до когда, «Завершить сеанс» (`GET /api/v1/auth/sessions`,
`DELETE .../{ref}`, право `auth.vinaire.io`, аудит `session-revoke`; ref — короткий отпечаток, не cookie и не
токен). **Лидер**: при нескольких репликах планируемые опросы GitOps выполняет только реплика, державшая Lease
`vinaire-leader` (`LEADER_ELECTION=true`, ставится чартом); «Sync now» выполняется там, где нажат. Чарт: при
`replicaCount > 1` — `sessionAffinity: ClientIP` у Service (запущенная установка/провижининг живёт на своей
реплике), `PodDisruptionBudget`, Role получила `get/patch` на `vinaire-sessions` и права на Lease; значения вроде
`replicaCount: 2` + `sessions.store: memory` отвергаются при установке.

**Проверено вживую** (две реплики в k3d): вход на реплике A принимается репликой B; Secret не содержит токена в
открытом виде; убийство реплики A и перезапуск обеих не разлогинивают; отзыв на одной реплике действует на
другой; ровно одна реплика — лидер. Тесты: `authn/shared_test.go` (две реплики, срок, предел, отказ
хранилища, список/отзыв), `clusters/sessions_kv_test.go`, `leader/leader_test.go`, `api/sessions_test.go`.

**Осталось на реплике (не общим):** ограничитель попыток входа (эффективный предел — N× на N реплик), реестр
фоновых установок Helm и запусков провижининга (поэтому affinity), живые подписки (informers). Скользящий
таймаут простоя не сделан — срок сессии по-прежнему ограничен 12 ч.

**Complexity:** M–L. **Зависимости:** Phase 36 (аудит), Phase 47.

## Phase 49 — Изоляция учётных данных кластеров (безопасность) ✅ done

**Риск:** один реестр хранит учётные данные всех подключённых кластеров под одним ключом; компрометация
Vinaire или `CLUSTER_STORE_KEY` раскрывает все.

**План.**
- Ключ из внешнего источника: KMS/Vault/облачный KMS (envelope encryption: ключ данных на каждый кластер,
  главный ключ — снаружи), `CLUSTER_STORE_KEY` остаётся как простой режим.
- Учётные данные **на кластер** запечатаны отдельным ключом; расшифровка — только в момент использования, в
  памяти не держатся дольше запроса (кроме информеров).
- Короткоживущие токены вместо бессрочных: подключение через ServiceAccount с `TokenRequest` (срок
  ~1 ч, автообновление) вместо вставленного вечного токена, где кластер это позволяет.
- Раздельные права: кто может добавлять кластер (`clusters.vinaire.io`) и кто может читать его учётные
  данные (никто — только Vinaire); аудит каждого использования учётных данных фоновой задачей.
- Ротация и отзыв: «перевыпустить токен кластера» одной кнопкой; предупреждение о токенах без срока.

**Решение владельца проекта:** «если у людей есть KMS/Vault — ключ там, если нет — ключ в Secret».

**Сделано.**
- **Ключ вне кластера.** `KEY_PROVIDER=vault` (чарт: `keyProvider.type: vault`; работает с HashiCorp Vault и
  OpenBao — Transit engine). Ключ данных хранилища (32 байта, которым запечатаны реестр кластеров, GitOps,
  вход через Keycloak и общие сеансы) хранится **только обёрнутым** ключом Transit; в Secret `vinaire-clusters-key`
  (или в файле `store.key.wrapped` на домашнем сервере) лежит `vault:v1:…`, а сырого ключа нет нигде, кроме памяти
  Vinaire. Тот, кто прочитал все Secret'ы namespace, получает бесполезный блоб: нужен доступ к Vault со своим
  контролем и журналом аудита. Вход — токен (`VAULT_TOKEN`/файл) или **Kubernetes auth** сервис-аккаунтом пода;
  токен Vault кэшируется до истечения аренды. Адрес и параметры — только из конфигурации оператора, `http://` — лишь
  с `VAULT_ALLOW_INSECURE=true` (разработка). Без провайдера всё работает как раньше (`CLUSTER_STORE_KEY` или
  управляемый Secret); `CLUSTER_STORE_KEY` вместе с провайдером отвергается как неоднозначность.
- **Миграция без перешифровки.** Существующее хранилище с сырым ключом при первом старте с провайдером получает **тот
  же** ключ, обёрнутый Vault'ом, а сырая копия удаляется; данные читаются без изменений.
- **Отказ вместо подмены.** Недоступный Vault при старте — повторы, затем выход (никакого «нового ключа» и
  незашифрованного хранилища); хранилище, обёрнутое провайдером, не открывается без `KEY_PROVIDER` или с другим
  провайдером (`ErrKeyUnavailable`, выход).
- **Ротация ключа в Vault.** Повернули ключ Transit → один раз `KEY_REWRAP_ON_START=true` (чарт
  `keyProvider.rewrapOnStart`): обёрнутый ключ переезжает на новую версию (`rewrap`), сам ключ через Vinaire не
  проходит.
- **Состояние учётных данных кластеров.** У добавленных кластеров с токеном в списке видно: «токен бессрочный»,
  «скоро истечёт» (< 7 дней), «истёк» (по `exp` токена; сам токен не показывается). **«Заменить токен»**
  (`PUT /api/v1/clusters/{name}/credentials`, право `clusters.vinaire.io`, только по защищённому соединению):
  новый токен проверяется живым вызовом, должен принадлежать **тому же кластеру** (UID namespace `kube-system`),
  затем заменяет старый в реестре и в работающем процессе; аудит `rotate-cluster-credentials` без токена. Кластеры из
  kubeconfig (там может быть сертификат) так не меняются — импортируйте kubeconfig заново.

**Проверено вживую** с настоящим Vault 1.18 (dev, Transit): запуск без провайдера → с провайдером (сырой
`store.key` исчез, появился `store.key.wrapped` с `vault:v1:`), кластер на месте после перезапуска; замена токена
кластера (плохой токен отвергнут); поворот ключа Transit и `rewrap` до `vault:v2:`; Vault остановлен — Vinaire не
стартует; хранилище без `KEY_PROVIDER` не открывается; в `clusters.enc` и в логах нет токенов.

**Рассмотрено и не сделано — и почему.**
- *Отдельный ключ на каждый кластер* (HKDF от общего ключа или привязка шифртекста к имени кластера через AAD): не
  даёт защиты, которой нет сейчас, — кто владеет общим ключом, получает и производные, а кто им не владеет, подменить
  запечатанный блоб не может. Настоящая развязка — отдельные ключи Transit на кластер с вызовом Vault при каждом
  использовании; это добавило бы Vault в горячий путь и приносит мало, пока учётные данные всё равно живут в памяти
  процесса. Если понадобится — отдельная фаза.
- *Автоматические короткоживущие токены (TokenRequest)*: для этого у Vinaire должно быть право выпускать токены для
  сервис-аккаунта целевого кластера — то есть ещё одна, более широкая запись. Вместо этого сделаны предупреждения и
  простая замена токена (выпустить `kubectl create token … --duration=…` и вставить).
- *Облачные KMS (AWS/GCP/Azure) напрямую*: интерфейс `keyprovider.Provider` готов, но без тестового аккаунта
  реализация была бы непроверенной; для облаков Vault/OpenBao в роли посредника работает уже сейчас. Добавляется как
  отдельный провайдер.
- *Журнал каждого использования учётных данных*: у кластера в аудите самого Kubernetes и так видны действия под
  токеном; у ключа — аудит Vault.

**Complexity:** L. **Зависимости:** Phase 24, 34, 36.

## Phase 50 — Независимый разбор безопасности и подготовка к открытой сети (безопасность) ✅ done (внешний этап — за владельцем)

**Риск:** сканеры не находят логических ошибок; критичные пути нужно разобрать вручную до выхода за
доверенную сеть.

**План.**
- Подготовить пакет для разбора: модель угроз, схема потоков данных, список критичных путей
  (вход и сессии `internal/authn`, exec `internal/stream/exec.go`, reveal Secret, применение YAML,
  SSH-установка `internal/provision`, хранилище реестра `internal/clusters`, мастер Keycloak, Helm-путь) с
  чек-листом вопросов по каждому.
- Автоматизируемое сделать автоматически: фаззинг парсеров (kubeconfig, YAML-apply, значения Helm,
  `kubeadm join`, имена и селекторы), property-тесты валидаторов, тест «ни один маршрут не обходит
  Middleware» (обход роутера), регрессия CSP/заголовков, проверка зависимостей на лицензии и SBOM
  (CycloneDX) в CI, подпись образа (cosign) и проверенные provenance-аттестации.
- Внешний этап: пентест/ревью сторонним специалистом по подготовленному пакету; результаты — в
  `docs/security.md`, найденное — отдельными задачами.
- Ужесточение по итогам: `readOnlyRootFilesystem`/seccomp уже есть; добавить `NetworkPolicy` по умолчанию
  (включённой), запрет `automountServiceAccountToken` где не нужен, лимиты размера тела и частоты для всех
  изменяющих ручек, отчёт «что открыто наружу».

**Сделано (всё, что можно сделать самим).**
- **Пакет для ревью:** `docs/security-review.md` (+ `.ru.md`) — что такое Vinaire, границы доверия (схема), таблица
  критичных путей (код, что пытаться сломать, что уже доказано тестами), что проверяется автоматически, что **не**
  покрыто, как запустить всё самому, формат отчёта. `docs/api-routes.md` — все HTTP-маршруты, **генерируются из
  роутера** (`UPDATE_ROUTES=1 go test . -run TestRouteInventory`), тест падает при устаревании.
- **Роутер стал проверяемым** (`backend/router.go`, `newRouter`): `TestEveryRouteNeedsASessionExceptTheSignInFlow`
  обходит все маршруты и проверяет и цепочку middleware, и живой ответ 401 без/с мусорной cookie; открытых маршрутов
  шесть, каждый назван с причиной. `TestEveryStateChangingRouteIsRateLimited` требует, чтобы каждый изменяющий маршрут
  стоял за ограничителем записи или был назван с причиной. **Тест сразу нашёл шесть пробелов** — вход/выключение
  Keycloak, переключатель токена, завершение сеанса, добавление и удаление кластера не были под ограничителем; они
  перенесены в ограниченную группу.
- **Правило «тело запроса ограничено»** (`TestEveryRequestBodyIsSizeLimited`) нашло **пять обработчиков без
  `MaxBytesReader`** — среди них вход по токену (до аутентификации), показ Secret, откат Deployment, удаление
  namespace, масштабирование; везде добавлен предел.
- **Фаззинг** (11 целей, `go test -fuzz`): разбор kubeconfig (инвариант: принятое — одна context, без exec/auth-provider/
  файлов/proxy, https, идемпотентно), URL сервера кластера, токены и ключи, YAML из одного документа, цель проброса
  порта, валидация меток/taints нод и привязок RBAC, shell-кавычки (round-trip через разбор POSIX), валидаторы
  SSH-установки и `kubeadm join`, опции стека метрик (опция не может добавить ключ YAML), параметры Keycloak.
  Локально прогнаны по 20–25 с каждая: **падений не найдено**. В CI — отдельная job `fuzz` (по 30 с на цель) в Security;
  затравки идут обычными тестами в каждой сборке.
- **Цепочка поставок:** job `sbom` (CycloneDX репозитория: Go-модули и npm) в Security; новый workflow
  `.github/workflows/release.yml` по тегу `v*`: сборка и push в ghcr.io, **подпись cosign (keyless)** по digest, SBOM
  образа как подписанная аттестация, аттестация происхождения сборки (GitHub) и провенанс BuildKit; действия закреплены
  по коммиту. (Сам workflow не запускался — он сработает на первом теге; команда проверки подписи в его шапке.)

**Не сделано / решено оставить.**
- *NetworkPolicy включённой по умолчанию*: политика уже есть (`networkPolicy.enabled`), но правила зависят от CNI и
  ingress-контроллера оператора, и включение «вслепую» сломало бы доступ в типичных установках; она остаётся
  опциональной и описана в `docs/security.md` («Как эксплуатировать безопасно»).
- *`automountServiceAccountToken: false`*: Vinaire использует токен пода для информеров, Secret реестра и Lease —
  отключить нельзя.
- *Внешний пентест и ревью* — **за владельцем проекта**: пакет готов; результаты вносить в `docs/security.md`.
- *Нагрузочные проверки* чтения, числа WebSocket и веера информеров — не делались (указано в пакете как непокрытое).

**Complexity:** M (подготовка) + внешний этап. **Зависимости:** Phase 36, 48, 49.

## Phase 51 — Обновление версии кластера (P3) ❌ отменена (решение владельца, 2026-10-08)

> Обновление версии кластера будет делаться напрямую через консоль (`kubectl`, `k3s`, `kubeadm`), а не из Vinaire:
> это хрупкая операция, которую не предлагают в интерфейсе ни Headlamp, ни Rancher для чужих кластеров, а выполнять её
> по SSH от root из веб-интерфейса — лишний риск. Vinaire и дальше показывает версии нод на странице Nodes. Описание
> ниже сохранено как справка о том, что обсуждалось.

**Идея.** Показать версию кластера и нод, доступные обновления и выполнить обновление для поддержанных типов.

**План.** Только для типов, которыми Vinaire уже умеет управлять по SSH: **k3s** (канал/версия из
закреплённого в бэкенде списка; control-plane, затем агенты по одному с `cordon`/`drain` из Phase 40 и
проверкой Ready между шагами) и **kubeadm** (`kubeadm upgrade plan/apply`, затем `upgrade node`, затем
kubelet). Предпроверки: разрыв версий не больше одной минорной, PodDisruptionBudget, свободные ресурсы,
резервная копия etcd/снимок (k3s `etcd-snapshot`), пользовательские API (deprecated APIs: проверка
манифестов на удалённые версии API). Учётные данные SSH — по правилам Phase 30 (в памяти, пин ключа хоста,
HTTPS). Возможность отката только для k3s с снимком. Для managed-кластеров — только показ версии и ссылка
на обновление у провайдера.

**Решение до начала (AGENTS.md):** новые записи (обновление ноды по SSH, drain) — отдельное обсуждение.
**Complexity:** L. **Зависимости:** Phase 30, 34, 35, 40.

## Phase 52 — Облачные провайдеры (EKS, GKE, AKS) (P3) 💤 отложена (решение владельца, 2026-10-08)

> Отложена «в долгий ящик»: не планируется, пока владелец проекта не вернётся к ней. Описание сохранено.

**Идея.** Подключать managed-кластеры, учётные данные которых получаются через плагин провайдера
(`exec`/`auth-provider`), который Vinaire сейчас осознанно отвергает.

**План.** Не запускать произвольные команды на сервере Vinaire. Вместо этого — нативные SDK по узкому
списку: AWS (`eks:GetToken` через STS presign, IRSA/роль на под), GCP (workload identity, `container.clusters.get`),
Azure (AAD token через workload identity). Импорт кластера по облачному аккаунту с перечислением
кластеров; токены — короткоживущие, обновляются автоматически; учётные данные облака — через роль/identity
пода, а не вставленный ключ; если ключ неизбежен — запечатанным по Phase 49. Тип кластера «managed»
получает собственные возможности (список нод-групп, версия, ссылка в консоль провайдера), без управления
через SSH.

**Решение до начала:** это новая поверхность доверия (облачные права); граница прав и модель идентичности
согласуются отдельно. **Complexity:** L. **Зависимости:** Phase 34, 49.

## Phase 53 — Проекты (P3) ✅ done

**Идея.** Группировка namespace в «проекты» (как в Rancher) с общими квотами, членами и фильтром по
проекту в интерфейсе.

**План.** Проект = метка `vinaire.io/project=<имя>` на namespace + ConfigMap/CRD-подобная запись в
собственной конфигурации Vinaire? — по принципу AGENTS.md права решает Kubernetes, поэтому: проект
хранится **в самих namespace** (метка и аннотации), а не в закрытой базе Vinaire; «члены» — это обычные
RoleBinding'и, создаваемые через Phase 44; квоты — ResourceQuota/LimitRange через Phase 25. Интерфейс:
переключатель проекта в верхней панели (фильтр всех списков), страница проекта (namespace, квоты, использование,
участники), создание namespace «в проекте» с квотой по шаблону.

**Решение (без новых записей).** Проект хранится **в самом кластере** — это метка `vinaire.io/project=<имя>` на
namespace, поэтому права решает RBAC кластера, а `kubectl get ns -l vinaire.io/project` показывает ту же группировку.
Бэкенд проектов **только читает** (`GET /api/v1/projects`, `GET /api/v1/projects/{name}`, от имени вызывающего).
Все изменения идут по путям, которые уже есть и уже аудируются, — новых глаголов записи в `internal/k8s` нет:
метка, namespace и ResourceQuota — через общий YAML-apply Phase 25 (с dry-run и проверкой resourceVersion;
аудит `apply-create`/`apply-update`), участники — через привязки Phase 44 (`rbac-bind`/`rbac-unbind`, включая
проверку эскалации Kubernetes).

**Сделано.** Страница **Projects** (раздел Cluster): список проектов с namespace, числом подов, участников и
суммарным использованием квот; мастер **Create project** — имя, новые namespace (создаются сразу с меткой) и/или
существующие (метка добавляется обновлением с просмотром diff), квота-шаблон Small/Medium/Large на каждый namespace
(`project-quota`), результат по шагам с повтором при частичной неудаче (например, нет права создавать namespace).
**Страница проекта:** namespace с квотами и ссылками, **Add a namespace**, **Remove from project** (снимается только
метка), **Участники** — пользователь/группа/ServiceAccount получает роль Viewer/Editor/Admin (встроенные
ClusterRole `view`/`edit`/`admin`) **во всех namespace проекта** одним действием, и «Remove access» снимает эти
привязки; **Delete project** снимает метку со всех namespace (сами namespace, нагрузки, квоты и роли не
трогаются; подтверждение вводом имени). На странице **Namespaces** — колонка Project, на **Workloads** — фильтр по
проекту. Имя проекта строго `^[a-z0-9]([-a-z0-9]{0,40}[a-z0-9])?$`; значение метки, не похожее на имя, игнорируется.

**Проверено вживую:** создание проекта с двумя новыми namespace и квотой, участник с ролью Editor (по привязке в каждом
namespace), фильтр на Workloads, колонка на Namespaces, снятие доступа, вывод namespace из проекта и удаление проекта;
аудит показывает только существующие действия. Тесты: `internal/api/projects_test.go`.

**Не вошло:** глобальный переключатель проекта в верхней панели для *всех* списков (фильтр сделан на Workloads и в
Namespaces — остальные страницы по-прежнему фильтруются по namespace); создание проекта с квотой «на проект целиком»
(в Kubernetes квота живёт на namespace — шаблон ставится на каждый); наследование ролей между проектами.

**Complexity:** M. **Зависимости:** Phase 25, 27, 41, 44.

## Phase 54 — Проверки безопасности (облегчённая версия CIS) (P3) ✅ done (light)

**Идея.** Проверка кластера по CIS Kubernetes Benchmark и показ результатов.

**План.** Запуск `kube-bench` как Job от имени пользователя (закреплённый образ, закреплённая версия,
шаблон Job из бэкенда; на каждой ноде нужен `hostPID` и монтирование каталогов хоста — привилегированный
Job, поэтому только по явному подтверждению и только для `cluster-admin`-подобных прав, проверяемых
SelfSubjectAccessReview). Результаты — страница «Security scans»: проверки по разделам, статус
PASS/WARN/FAIL, текст исправления, история запусков (в ConfigMap namespace запуска или в собственном
хранилище), экспорт. Для managed-кластеров — профиль провайдера (eks/gke/aks). Дополнительно: быстрые
проверки Vinaire без Job (RBAC с `*`, Secret без шифрования в etcd — по признакам, Pod Security, открытые
NodePort, образы `latest`).

**Решение владельца (2026-10-08): делаем облегчённую версию** — без привилегированного Job и без kube-bench.

**Сделано.** Страница **«Проверки безопасности»** (`/security`, `GET /api/v1/security/checks`): 16 проверок только по
тому, что вошедший пользователь **и так может читать** (его собственные права, как везде), сгруппированных по разделам
**Доступ** (кто имеет cluster-admin, роли с `*`, права анонимам, роли для ServiceAccount `default`), **Нагрузки**
(privileged, hostNetwork/hostPID/hostIPC/hostPath, опасные capabilities, возможный запуск от root, образы без версии/`latest`,
нет лимита памяти), **Пространства имён** (нет Pod Security, нет NetworkPolicy, нет квоты), **Доступность снаружи**
(NodePort/LoadBalancer, Ingress без TLS). У каждой проверки — серьёзность, описание, «как исправить» и список найденных
объектов (с отдельной пометкой системных пространств — они не засчитываются как провал). Если пользователю нельзя
что-то читать, затронутые проверки получают статус **UNKNOWN** с причиной, а не ложный PASS. Движок — чистая функция
над снимком (`internal/securitychecks`), покрыта тестами. **Новых записей нет**: ни Job, ни новых глаголов записи.

**Не вошло (и честно сказано на странице):** то, что API Kubernetes не показывает, — флаги kubelet и API-сервера, права
на файлы узла, шифрование etcd; для этого нужен полноценный kube-bench (привилегированный Job на каждом узле) — отложено,
вернуться можно отдельным решением. История запусков и экспорт тоже не делались. **Complexity:** S–M.
**Зависимости:** Phase 25, 28.

## Phase 55 — Плагины (P3) ❌ отменена (решение владельца, 2026-10-08)

> Не нужна сейчас: встраивать собственные инструменты пока нечего, а плагины — новая граница доверия и поверхность
> атаки. Вернуться можно, когда появится конкретная задача. Описание ниже сохранено как справка.

**Идея.** Расширения интерфейса и бэкенда без форка проекта — но без права выполнять произвольный JS в
оригине Vinaire (CSP, Phase 36).

**План.** Модель «плагин = отдельный контейнер/сервис + манифест». Манифест (YAML) объявляет страницы
(встраиваемые в `iframe` с `sandbox` и отдельным origin), пункты меню и **запрашиваемые права**; бэкенд
проксирует запросы плагина **от имени пользователя** по уже существующим API (никаких собственных
учётных данных у плагина), через ограниченный набор ручек и с лимитами. Установка плагина — Helm-путь из
Phase 28 из каталога оператора (подписанные чарты), включение — через `requireVinaireRight`. Без
загрузки кода плагина в страницу Vinaire; общение с хост-страницей — только `postMessage` по
узкому протоколу (тема, язык, выбранный кластер/namespace).

**Решение до начала:** граница доверия и список возможностей. **Complexity:** L. **Зависимости:** Phase 28, 36,
48.

## Phase 56 — Светлая тема (P3) ✅ done

**Идея.** Светлая тема и переключатель «авто/тёмная/светлая». Сейчас AGENTS.md запрещает светлую тему без
запроса — этот запрос и есть разрешение; правило в AGENTS.md обновить при реализации.

**План.** Токены цвета в `globals.css` уже единые (background, surface, border, foreground, muted,
accent) — добавить второй набор значений под `[data-theme="light"]` и `prefers-color-scheme`; проверить
контраст (WCAG AA) для статусных цветов, графиков (recharts), терминала (xterm) и редактора (Monaco
`vs`/`vs-dark`); тема хранится в cookie (как язык, не в web storage), применяется до первой отрисовки
без вспышки. Тесты: скриншоты ключевых страниц в обеих темах (Playwright), линтер на жёстко заданные
цвета вне токенов.

**Сделано.** Переключатель **☀ | Auto | ☾** в верхней панели (рядом с языком): светлая, тёмная или «как в системе»;
выбор хранится в cookie `vinaire_theme` (web storage запрещён линтером; значение не секретное). Тема ставится на
`<html data-theme>` **до первой отрисовки** крошечным одноимённым файлом `public/theme-init.js` (внешний, поэтому CSP не
нужен хеш; блокирующий — намеренно, с пояснением в линтере), так что вспышки неверной темы нет; в режиме Auto смена
системной темы применяется сразу. Цвета — те же токены (`--bg`, `--surface`, `--text`, `--ok`, …) с вторым набором значений
под `:root[data-theme="light"]`; Monaco переключается между `vs` и `vs-dark`, терминал xterm перекрашивается без
переподключения (его цвета в `lib/theme.ts`, потому что canvas не читает CSS-переменные), графики (recharts) и полосы
используют токены и меняются сами.

**Проверка читаемости.** `npm run check:theme` (в CI): считает контраст WCAG для всех текстовых цветов на всех
поверхностях в обеих темах (21 пара на тему: основной и приглушённый текст, ok/warn/err, accent-текст, белый на
accent, текст на фоне кода) и требует **AA — 4,5:1**; и ищет **жёстко заданные цвета** в исходниках — всё, кроме
`globals.css` и `lib/theme.ts`, обязано брать цвета из токенов. Проверка сразу нашла, что приглушённый серый тёмной темы
чуть не дотягивал (4,44:1) — `--text-faint` слегка осветлён. Проверено в браузере: auto следует системе
(`prefers-color-scheme`) к моменту DOMContentLoaded, выбор переживает перезагрузку, Monaco и терминал в светлой теме,
нет нарушений CSP и ошибок страницы; скриншоты ключевых страниц просмотрены.

**Не вошло:** отдельные «высококонтрастные» темы; тема на странице входа выбирается по системной настройке или
сохранённому cookie (переключателя на самой странице входа нет).

**Complexity:** S–M. **Зависимости:** Phase 46 (механика cookie-настройки).

# Заметки владельца после Phase 56 (записаны 2026-10-08, выполнять позже)

Это список правок и идей от владельца перед открытием репозитория. Всё ниже — **только записано, ничего не сделано**.
Порядок — как в заметках; идеи «что ещё можно» отмечены словом **Идея**.

## Phase 58 — Множественный выбор и удаление в списках (P2) ✅ done (Deployments, Pods)

**Проблема.** Поставил не то (например, несколько Deployment по ошибке) — удалять приходится по одному.

**План.** В списке Deployments (и дальше в Workloads: StatefulSets, DaemonSets, Jobs, CronJobs, Pods) — чекбоксы в строках,
«выбрать всё на странице», панель действий над таблицей: **Delete**, для Deployments ещё **Restart**. Подтверждение — окно со
списком имён и количеством; для удаления нужно ввести число или слово, чтобы нельзя было нажать случайно. Выполняется **теми же
эндпоинтами, что и одиночные действия** (по одному запросу на объект, каждый со своим аудитом), с прогрессом и итогом
«удалено 5, не удалось 1 — причина» (частичный отказ — это нормально, RBAC решает по каждому объекту).

**Решение до начала (AGENTS.md).** Для Deployments и Pods удаление уже есть. Для остальных видов (Service, Ingress, ConfigMap…)
отдельных DELETE-эндпоинтов нет — а это **новый глагол записи**. Либо ограничиться Deployments/Pods, либо явно разрешить
общий `DELETE /api/v1/resources` для видов, которые Vinaire уже умеет показывать (как Phase 25 для create/update).
**Идея:** «Удалить вместе с зависимыми» (Service/Ingress/PVC, созданные тем же релизом или тем же label) — подсказкой, не молча.
**Сделано.** В списках **Deployments** и **Pods** у каждой строки чекбокс, в заголовке — «выбрать всё» (только строки, прошедшие
фильтр); над таблицей панель «Выбрано: N» с **Restart** (только Deployments), **Delete** и «Снять выделение». Удаление — окно со
списком имён, где нужно **ввести число** выбранных объектов; перезапуск — окно без ввода. Выполняется теми же эндпоинтами, что и
одиночные действия (один запрос на объект, каждый со своим аудитом, решает RBAC вызывающего): прогресс «3 / 12», итог «выполнено /
с ошибками» с причиной по каждому, кнопка «Остановить после текущего». Лимит записи (5 сразу, затем 1/с) **не ослаблен**: ответ 429
выжидается и запрос повторяется. За раз — не больше 50. Чекбокс — кнопка (строка списка — ссылка, клик по чекбоксу не открывает объект).
**Новых путей записи нет.** Решение по остальным видам (Service, Ingress…) оставлено открытым: для них нет DELETE-эндпоинтов, а это
новый глагол записи — нужно отдельное решение владельца.
**Complexity:** S–M. **Зависимости:** Phase 9, 33.

**Дополнение (2026-10-09): выбор и удаление — на всех вкладках.** Владелец решил, что множественный выбор должен быть не только у Deployments и Pods.
Добавлены `DELETE /api/v1/statefulsets|daemonsets|jobs/{ns}/{name}` — обычный `Delete()` правами вызывающего с **фоновым** удалением подов
(у Job это нужно указывать явно, иначе client-go оставляет поды-сироты); тома StatefulSet остаются; аудит `delete-statefulset|daemonset|job`.
Панель «Выбрано: N» и окно «введите число» теперь есть на вкладках **Deployments, Pods, StatefulSets, DaemonSets, Jobs** (Restart — только у
Deployments); на страницах StatefulSet, DaemonSet и Job появилась кнопка **Delete**. Право `delete` на эти виды даёт роль `-installer`.

## Phase 59 — Гибкая установка из Marketplace: свои значения, внешние зависимости, доступ (P1) ✅ done

**Проблема.** Например, Keycloak тянет свою базу PostgreSQL, а у пользователя Postgres уже стоит — хочется подключиться к нему.
Нужна более гибкая установка вообще, а не только для Keycloak.

**План.**
1. **Свои значения.** Редактор values.yaml (Monaco) с **комментированным шаблоном** по умолчанию: каждый важный параметр —
   со строкой «что это, зачем, что будет, если поменять». Подсветка и проверка по `values.schema.json` чарта, если она есть;
   diff «значения по умолчанию ↔ мои». Загрузка файла values.
2. **Внешние зависимости («использовать уже существующее»).** Для чартов с подчартами (Keycloak → PostgreSQL, и подобные)
   отдельный шаг: *«Встроенная база / Своя база»*. Для своей — форма: хост, порт, имя базы, пользователь, пароль (или
   **ссылка на существующий Secret**, предпочтительно) → Vinaire сам собирает нужные values (`postgresql.enabled=false`,
   `externalDatabase.*`). Соответствие «чарт → какие values» берётся из каталога (`catalog.json`, секция `recipes`), а не из запроса:
   запрос по-прежнему не может назвать репозиторий или URL чарта.
3. **Как достучаться до сервиса.** Шаг «Доступ»: **Ingress / Gateway API (HTTPRoute) / NodePort / LoadBalancer / только внутри
   кластера** + хост, TLS (cert-manager Issuer, если он есть, или существующий Secret). Подсказка, какие классы/Gateway есть в
   кластере. После установки — готовая ссылка и кнопка «Открыть».
4. **Рядом с каждым выбором — инструкция:** что, зачем, почему, что произойдёт; ссылка на документацию чарта.

**Идеи (подумать).**
- **Проверка перед установкой:** есть ли StorageClass по умолчанию, ingress-контроллер / Gateway, достижим ли внешний Postgres
  (проверка из пода, не с сервера Vinaire — иначе это SSRF), нет ли конфликта имён и портов. Расширение существующего preflight (Phase 28).
- **Показать, что будет создано:** отрисованные манифесты (уже рендерятся client-side для preflight) списком видов и объёмов
  дисков, до нажатия «Установить».
- **Пресеты:** «минимум для теста» / «production-подобный» (реплики, PDB, ресурсы, PVC) на чарт, сохраняемые наборы значений
  (в самом кластере, не в Vinaire).
- **После установки:** текст NOTES.txt чарта, где взять пароль администратора (имя Secret и ключ — **не значение**; значение
  только через существующий аудируемый reveal), ссылка, статус подов.
- **Удаление с выбором:** оставить ли PVC/данные и namespace, который создала установка.
- **Зависимости между приложениями:** «Keycloak нужен Postgres — найден в namespace `db`, использовать?» (поиск Service по
  известным label'ам `app.kubernetes.io/name=postgresql`).
- **Секреты в values:** поля-пароли не уходят в аудит и логи (правило Phase 28 сохраняется), заранее предлагать «взять из Secret».

**Границы (AGENTS.md).** Установка по-прежнему идёт правами вызывающего; значения — никогда в аудит; Vinaire не создаёт Role/ClusterRole.
Создание Secret с паролем БД — через существующий YAML apply (Phase 25), не новым эндпоинтом.
**Complexity:** L. **Зависимости:** Phase 28, 25.

**Сделано (первый этап).** На странице установки у chart'ов, которые каталог знает, появился блок **«Пошаговая настройка»** — «рецепты»
(`backend/internal/helm/recipes.json`, вшиты в Vinaire, проверяются тестами; запрос не может их задать): для **Keycloak (keycloakx и
старый keycloak), Gitea и Nextcloud**.
- **База данных:** «встроенная» или **«Своя PostgreSQL»** — поля хост, порт, база, пользователь и **Secret с паролем** (пароль **не вводится**:
  имя существующего Secret и ключ в нём; Secret'ы пространства имён подсказываются списком). Выбор «своей» выключает встроенную базу и
  вписывает нужные значения chart'а (например, для keycloakx `database.*`, для Gitea `postgresql-ha.enabled=false` + `gitea.config.database.*`
  + пароль через `additionalConfigFromEnvs`, для Nextcloud `externalDatabase.*` с `existingSecret`). У Gitea есть ещё «встроенная одиночная
  PostgreSQL» вместо тяжёлого HA-кластера. Над полями — **«Найдено в этом кластере»**: Service'ы, похожие на PostgreSQL (метки
  `app.kubernetes.io/name=postgresql` и CloudNativePG), читаются правами пользователя; выбор подставляет хост и порт.
- **Как до него достучаться:** только внутри кластера / **Ingress** (хост, класс из `IngressClass` кластера, TLS Secret) / NodePort / LoadBalancer.
  Пустые поля ничего не пишут (пустой класс не превращается в `ingressClassName: ""`).
- Каждый ответ становится правками **«Ваших значений» (YAML)** через Document API — комментарии и ручные правки сохраняются; смена выбора
  **забирает назад** то, что записал прежний вариант раздела. Рядом — **инструкция** («Как устроена эта установка»: что, зачем, почему).
- **Свои значения:** кнопки **«Начать с описанных значений по умолчанию»** (весь `values.yaml` chart'а с его комментариями как шаблон) и
  **«Загрузить файл значений…»** (до 1 MiB).
- Безопасность: рецепт даёт только значения для **того же chart'а**, который ставится, тем же аудируемым путём (права вызывающего, значения
  не в аудит); каждое поле, попадающее в YAML-текст, ограничено шаблоном (`pattern`), число — только цифры 1–65535; тест отклоняет
  рецепт с неописанным полем, без варианта по умолчанию, с «паролем» не в Secret и т. п. Новых путей записи нет.
- Проверено: тесты рецептов; вживую в браузере (поиск базы в кластере, обязательные поля, запись значений, откат при смене варианта,
  пароль нигде не попадает в значения); и **настоящим `helm template`** — значения всех вариантов рецептов (внешняя БД, Ingress с TLS,
  NodePort) для четырёх chart'ов **рендерятся** и содержат нужный хост БД, Secret и Ingress.

**Доделано (второй этап).**
- **Что будет создано и чего не хватает.** Перед кнопкой «Установить» — блок «Эта установка создаст»: виды и число объектов
  (`3 × Deployment…`), запрошенное **хранилище** (PVC и `volumeClaimTemplates` с размерами и классами) и **предупреждения** по кластеру
  (читается правами пользователя, ничего не пишется): нет StorageClass по умолчанию (тома останутся Pending), названного
  StorageClass нет, нет IngressClass/ingress-контроллера при Ingress в chart'е, Ingress просит несуществующий класс. Если читать
  классы нельзя — предупреждения нет («неизвестно» не равно «нет»).
- **Достижима ли база / есть ли Secret.** Под полями «своей PostgreSQL»: Service с этим именем существует и **за ним есть готовые поды**
  (для адресов `имя.ns.svc`), Secret существует и **в нём есть нужные ключи** (читаются имена ключей; значения Secret'а в этом API
  скрыты). Из пода проверку не делаем — для этого пришлось бы создавать под (новая запись).
- **Новые разделы рецептов:** *Администратор* (Gitea — `gitea.admin.existingSecret`; Nextcloud — `nextcloud.existingSecret.*`; Grafana —
  `admin.existingSecret`), *Хранилище* (размер тома: Gitea, Nextcloud, Grafana), *Ресурсы* (Keycloak: запросы и лимит памяти) и способ
  доступа **Gateway API (HTTPRoute)** у keycloakx (`httpRoute.*`: Gateway, namespace, listener, хост). Необязательное поле в шаблоне
  записывается как `{?поле}` — пустое просто не попадает в значения.
- **Рецепты для Metabase и Grafana** (всего шесть chart'ов: keycloakx, keycloak, gitea, nextcloud, metabase, grafana). Значения **всех** вариантов
  всех рецептов прогнаны через настоящий `helm template` — рендерятся, и нужные значения доходят до манифестов (хост БД, Secret,
  Ingress/HTTPRoute, размер тома; у Metabase — `MB_DB_*`).
- **После установки** — подсказки «куда дальше» из рецепта (адрес, где взять пароль администратора: имя Secret'а и страница Secrets, чтение
  значения аудируется).
- **Рецепты от оператора:** переменная `CATALOG_RECIPES` — JSON-файл той же формы; проходит те же проверки (неизвестное поле, нет варианта по
  умолчанию, поле без шаблона в YAML-тексте), **один плохой рецепт отклоняет весь файл**; рецепт того же chart'а заменяет встроенный.
- **Удаление:** после uninstall показываются **оставшиеся тома** (Helm не удаляет PVC у StatefulSet и помеченные «keep») и ссылка на пространство
  имён, где его можно удалить (имя вводится). **Удаление отдельных PVC** — по решению владельца (2026-10-09) добавлено: `DELETE
  /api/v1/pvcs/{ns}/{name}` — обычный `Delete()` правами вызывающего, **имя нужно ввести**, системные пространства отказ, **claim, который
  ещё монтирует под, отказ (409) с именами подов**; аудит `delete-pvc`. Кнопка «Удалить» — на странице PVC, у каждого оставшегося тома
  после удаления релиза и после отката установки. Право `delete` на PVC даёт роль `-installer`, не `-viewer`.

**Доделано позже (2026-10-09).**
- **Секреты — кнопкой, не руками.** После выбора существующей PostgreSQL страница находит рядом Secret с её учётными данными (CloudNativePG `-app`,
  Bitnami) и предлагает «Скопировать их в <namespace> как <имя> и использовать»: пароль читается через **аудируемый reveal**, новый Secret
  создаётся в пространстве имён установки (и само пространство, если его ещё нет) обычным **созданием через общий YAML-apply**, форма заполняется
  (хост, порт, пользователь, база, Secret, ключ). Если это учётные данные администратора базы, страница так и говорит. Для **администратора
  приложения** (Keycloak/Bitnami, Gitea, Nextcloud, Grafana) — «Создать этот Secret со сгенерированным паролем» (24 символа, криптослучайные). **Новых
  путей записи нет**, пароль не показывается и не сохраняется.
- **Рецепты Bitnami Keycloak и WordPress** (раньше был только Keycloak от codecentric) и для всех остальных chart'ов с «встроенной БД +
  `externalDatabase`» — подсказка и кнопка «Своя база данных: добавить настройки».
- **Показ манифестов до установки:** «Показать манифесты» в блоке «Эта установка создаст» — YAML, который будет применён (отрисован локально,
  `POST /catalog/install/manifest`, чтение правами пользователя; **значения Secret заменены на `<redacted>`**, предел 512 КиБ).
- Рецепты от оператора, удаление PVC и проверки перед установкой — как описано выше.

**Осталось (идеи):** проверка достижимости базы **из пода** (потребовала бы создавать под — новая запись); пресеты «минимум/production» шире, чем
«ресурсы»; рецепты для остальных chart'ов (Harbor, GitLab…).

## Phase 60 — Кнопка «Отмена» установки с откатом (P1) ✅ done

**Проблема.** Установка пошла не по плану — нужна кнопка, которая **всё остановит и откатит**. Сейчас фоновую установку
можно отменить только до того, как Helm начал создавать объекты.

**План.** «Отмена» доступна на любом этапе. До создания объектов — как сейчас. После — **«Остановить и откатить»**: прервать
ожидание (wait), затем `helm uninstall` для новой установки (или `helm rollback` на прошлую ревизию для обновления), удалить то,
что установка создала сама (namespace, если его создала она; PVC — по явному выбору «удалить данные»). В интерфейсе —
состояния «останавливаем → откатываем → готово / откат не удался: вот что осталось». Аудит: `helm-install-cancelled`,
`helm-rollback-after-cancel` (без values). Установка с таймаутом по умолчанию откатывается сама (аналог `--atomic`), настраиваемо.
**Идея:** показ «что уже создано» в реальном времени, чтобы решение «откатить» было осознанным; кнопка «Повторить» с теми же значениями.
**Сделано.** Кнопка «Отмена» есть на любом этапе (на этапе установки — «Остановить и откатить»). До начала Helm — как раньше. Во
время установки Helm прерывается и **удаляется релиз, который создала эта установка** (`helm uninstall` правами вызывающего;
аудит `helm-install-rollback` / `-failed`, без values). Перед откатом пауза ≈5 с: Helm после прерывания продолжает применять чарт
в фоне, и мгновенное удаление гонялось бы с ним. Тем же `DELETE` откатывается **уже упавшая** установка («Откатить созданное»).
Защита: имя релиза проверяется как свободное перед установкой — иначе установка просто падает, а чужой релиз не трогается;
**пространство имён и тома Vinaire сам не удаляет**: если установка создала namespace, интерфейс предлагает существующее
аудируемое удаление namespace (имя вводится), а оставшиеся PVC перечислены. В интерфейсе: шаг «Roll back what was created»,
итог «релиз откатан» или причина, почему не вышло. Тесты: правила отмены, откат не трогает чужой релиз, откат упавшей
установки только для своего релиза.
**Не вошло:** автоматический откат по таймауту (аналог `--atomic`); объекты, которые Helm успел создать уже после паузы, Vinaire
не ищет (выбор по label'у `app.kubernetes.io/instance` не универсален) — только PVC перечисляются.

**Complexity:** M. **Зависимости:** Phase 28.

## Phase 61 — Ноды: метрики на Overview и починить метрики с установленным Prometheus (P1) ✅ done

**Проблема.** (1) В карточке ноды метрики вынесены в отдельную вкладку, хотя были запрошены **на Overview**. (2) После установки
Prometheus метрики не появляются: *«No cpu data for this node — Prometheus has no samples for this resource…»*.

**План.** Сначала **воспроизвести на k3d** и найти причину. Вероятные: запросы по ноде строятся по `instance`/имени ноды, а у
node-exporter `instance` — это `IP:9100`, не имя ноды (нужна привязка через `kube_node_info`/`node_uname_info`/label'ы ноды);
node-exporter не стоит или не скрейпится в выбранном профиле (lite); у запроса не тот `job`; service-proxy не находит нужный
Service. Решение: единая функция «имя ноды → селектор серии» с запасными вариантами, а если данных нет — сообщение, **чего именно
не хватает** (нет node-exporter / нет kube-state-metrics / нет скрейпа) и кнопка «Исправить» ведёт на страницу Metrics stack.
Графики CPU/память/диск/сеть переносятся на **Overview** ноды; вкладка «Metrics» убирается (или остаётся ссылкой).
**Идея:** тот же разбор — для страницы пода и Dashboard; тест на разных Prometheus (наш стек, kube-prometheus-stack, чужой).
**Сделано.** Причина воспроизведена на k3d (Prometheus из Metrics stack, профиль standard — community-чарт `prometheus`): запросы по
ноде искали метку `node`, а этот чарт собирает cAdvisor через API-сервер и пишет имя ноды в `instance` и `kubernetes_io_hostname`
(метка `node` есть только в kube-prometheus-stack) — отсюда «No cpu data» при живом Prometheus. Теперь запрос по ноде пробует по
очереди `node`, `instance` (с необязательным `:порт`, имя экранируется), `kubernetes_io_hostname` и `nodename`, соединяя варианты
через `or` — срабатывает первый, у которого есть данные. Если данных всё равно нет, причина названа точно: «Prometheus не опрашивает
cAdvisor у kubelet вообще» (контейнерных метрик в нём нет) или «метрики есть, но ни одной, привязанной к этой ноде» — вместо общей
фразы; рядом ссылка на Metrics stack. Графики **CPU / память / сеть / диск** перенесены на **Overview ноды** (карточка «Usage
history»), вкладка Metrics убрана. Проверено вживую: все четыре графика отдают данные, страница рисует диаграмму, ошибок нет; тесты на
запросы (четыре варианта метки; точки в имени ноды; запросы подов и Deployment не изменились) и на объяснение причины.
**Не вошло:** страницы пода и Deployment по-прежнему держат метрики в отдельной вкладке (просили только ноду); данные из node-exporter
(`node_*`) как запасной источник не используются.
**Complexity:** M. **Зависимости:** Phase 37.

## Phase 62 — Overview: блоки в два ряда, а не в один (P3) ✅ done

**Проблема.** На Overview блоки идут подряд в одну колонку, а должны — в две.

**План.** Сетка `grid-cols-1 xl:grid-cols-2` (с учётом боковой панели и узких экранов), широкие блоки (графики, таблицы) на всю
строку, остальные парами; проверить светлую и тёмную тему и скриншоты 1280/1440/1920. Применить то же к Overview ноды и пода.
**Сделано.** Дашборд, Overview пода и Deployment уже были в две колонки; в один столбец шли **Overview ноды** и **Overview
пространства имён**. Теперь обе страницы — две колонки на широком экране (метаданные и ёмкость слева; условия, taints и labels
справа; история нагрузки ноды — на всю ширину ниже) и один столбец на узком. Сняты и скриншоты до/после.
**Complexity:** S.

## Phase 63 — Создание Service / Ingress / Gateway API: выбор приложения и автоподстановка (P2) ✅ done

**Проблема.** В формах создания Services, Ingress и Gateway API есть только имя и namespace; нельзя выбрать **приложение, для
которого это делается**, и данные не подставляются.

**План.** Первое поле — **«Для какого приложения»** (Deployment / StatefulSet / DaemonSet / под из списка namespace). После выбора:
- **Service:** имя, namespace, `selector` (из `spec.selector.matchLabels` или labels шаблона), порты (из `containerPort`), тип.
- **Ingress:** выбор Service и порта из namespace, хост, путь, TLS (+ класс из `IngressClass`, который есть в кластере).
- **Gateway API:** выбор Gateway (и listener), HTTPRoute с backendRef на выбранный Service.
Всё остаётся YAML — пользователь видит и может править результат в редакторе; запись идёт через существующий apply (Phase 25),
нового эндпоинта нет.
**Идея:** кнопка «Открыть доступ» прямо на странице Deployment: одним мастером Service → Ingress/HTTPRoute; проверка, что
selector действительно находит поды, и что порт у контейнера есть.
**Сделано.** В окне «Create» у Service, Ingress и HTTPRoute сверху — блок **«Заполнить по …»**. Для **Service** выбирается приложение
(Deployment, StatefulSet или DaemonSet со всех пространств имён): подставляются имя, пространство имён, **селектор** (из
`spec.selector.matchLabels`, а если его нет — из меток шаблона пода) и **порты** (из `containerPort` всех контейнеров; если порта нет,
оставляется то, что в форме, и показывается предупреждение). Для **Ingress** выбирается существующий Service: имя, пространство
имён, backend и порт (у Service с несколькими портами появляется выбор порта), плюс выпадающий список **IngressClass** кластера.
Для **HTTPRoute (Gateway API)** — новая форма (один Gateway, один hostname, один путь, один backend; остальное — YAML) с выбором
Service и Gateway из кластера; если Gateway API не установлен, подсказка и ручной ввод. Всё чтение — **правами пользователя** через
общий API «All resources»; результат — обычное состояние формы, которое можно править, затем привычный просмотр (dry-run) и
запись через Phase 25. **Нового эндпоинта записи нет.** Проверено вживую: Service по Deployment с портом 8080 получает имя, namespace,
`app: web` и порт 8080/8080; Ingress по Service с двумя портами предлагает выбор порта и подставляет выбранный.
**Не вошло:** мастер «Открыть доступ» прямо на странице Deployment; проверка, что селектор находит поды. Форма HTTPRoute
проверена только на уровне YAML и типов: в k3d нет CRD Gateway API.
**Complexity:** M. **Зависимости:** Phase 25.

## Phase 64 — Выпуск версий: автоматизация тегов в GitHub (P3) ✅ done

**Вопрос владельца.** Можно ли автоматизировать создание тегов и релизов в самом GitHub? **Да.**

**Варианты.**
1. **release-please** (GitHub Action от Google): по сообщениям коммитов (`feat:`, `fix:`) сам ведёт «release PR» с новой версией и
   CHANGELOG; при слиянии этого PR создаёт тег и GitHub Release — а тег запускает уже настроенный `release.yml`. Хорошо сочетается
   с защищённой `main` (всё идёт через PR). Нужно: единая версия (сейчас `Chart.yaml` version = appVersion — настроить обновление
   обоих полей) и привычка писать conventional-commits (в репозитории они уже в этом стиле).
2. **Ручной workflow «Release»** с полем «версия»: проверяет, что она совпадает с `Chart.yaml`, ставит тег и запускает релиз.
   Проще, полностью под контролем, без обязательной формы коммитов.
3. **Тег автоматически**, когда в `main` изменилась `version` в `Chart.yaml` (workflow сравнивает с последним тегом).
**Рекомендация:** вариант 1 (release-please), если готовы к conventional-commits; иначе вариант 2.
**Решение (2026-10-12): вариант 2, с тегом внутри самого workflow.** `release-prepare.sh <версия>` в pull request'е меняет `version`/`appVersion`
chart'а и режет `CHANGELOG.md` (`[Unreleased]` → `[версия] - дата`); после слияния запускается workflow **Release** с `main` и этой версией:
он проверяет (ветка `main`, версия = версии chart'а, есть раздел в changelog'е, тега ещё нет), собирает, подписывает, публикует образ и
chart и **сам создаёт тег и GitHub Release** с описанием из changelog'а — поэтому проблемы «тег от `GITHUB_TOKEN` не запускает workflow» нет.
Ручной `git push` тега `v*` по-прежнему работает. Описано в `docs/releasing.md` / `releasing.ru.md`; `scripts/verify-release.sh` проверяет выпуск.
**(Исходный вопрос ниже — для истории.)** **Нужно решить:** защита `main` и `GITHUB_TOKEN` — тег, созданный `GITHUB_TOKEN`, **не запускает** другой workflow; для этого
нужен отдельный токен/GitHub App или объединить тег и релиз в одном workflow.

## Phase 65 — Открытие репозитория и первый релиз 1.0.0 (после Phase 58–64) 🟡 репозиторий готов, шаги на GitHub — за владельцем

**Сделано в репозитории (2026-10-12):** путь Go-модуля = `github.com/f1nn17/vinaire/backend`; вся история (137 коммитов) просканирована gitleaks — находок нет;
в индексе нет логов, ключей и kubeconfig'ов; changelog разрезан на `[1.0.0] - 2026-10-12`; README (EN/RU) переписан для читателей снаружи (бейджи, что умеет,
быстрый старт из `oci://ghcr.io/f1nn17/charts/vinaire`, проверка подписи); `SECURITY.md`, `CONTRIBUTING.md`, `scripts/verify-release.sh`, `.gitattributes` (LF для `.sh`).
**За владельцем (на GitHub, по порядку — `docs/releasing.md`, раздел про первый релиз):** ruleset для `main` → разрешить workflow писать пакеты → сделать репозиторий
публичным и включить private vulnerability reporting → запустить Release с версией `1.0.0` → сделать пакеты `vinaire` и `charts/vinaire` публичными в ghcr →
`scripts/verify-release.sh 1.0.0 --install`.
Исходный чек-лист: правки выше → защита `main` (ruleset: PR + обязательные проверки, без прямых пушей) → репозиторий публичный →
тег `v1.0.0` (или через Phase 64) → пакеты образа и чарта в ghcr сделать публичными → проверить `cosign verify` и
`helm install oci://…` на чистом кластере → README: бейджи, установка в одну команду.

## Phase 66 — Страницы StatefulSet, DaemonSet, Job: поды и метрики, как у Deployment (P2) ✅ done

**Проблема (владелец, 2026-10-09).** На странице Deployment в Overview есть таблица подов и метрики; на страницах **StatefulSet,
DaemonSet, Job** (и CronJob) при открытии нет ни метрик, ни подов — «маловато».

**План.** Привести их к виду Deployment: Overview с таблицей подов объекта (по selector/ownerReferences, со статусом, рестартами,
нодой, возрастом, ссылкой на под), метрики CPU/память (суммарно и по подам; Prometheus или metrics-server — как у Deployment и
после Phase 61), условия/ревизии и события. Для StatefulSet — ещё PVC по подам; для DaemonSet — «на скольких нодах из скольких»;
для Job/CronJob — прогоны, успехи/неудачи, время. Общий компонент «WorkloadOverview», чтобы страницы не расходились снова.
**Complexity:** M. **Зависимости:** Phase 61 (метрики), существующая страница Deployment.

**Сделано.** Overview у **StatefulSet, DaemonSet и Job** теперь устроен как у Deployment: слева метаданные, справа таблица **подов**
объекта (имя, нода, ready, статус, возраст, ссылка на под), ниже **метрики** CPU / память / сеть / диск. Все четыре страницы (вместе
с Deployment) используют один компонент `WorkloadOverview`, чтобы не разойтись снова. Бэкенд: ответы `GET /statefulsets|daemonsets|jobs/{ns}/{name}`
получили `pods` (поды выбираются **селектором самого объекта, правами вызывающего**; пустой селектор не показывает «все поды
пространства»), и добавлены `GET .../{ns}/{name}/metrics` для трёх видов (имена подов: `<имя>-<порядковый номер>` у StatefulSet,
`<имя>-<5 символов>` у DaemonSet и Job). Проверено вживую на тестовых StatefulSet (2 пода), DaemonSet и Job: таблица подов и
эндпоинт метрик отвечают, страница Deployment работает на общем компоненте; тесты на правила имён подов и на пустой селектор.
Заодно исправлена мелочь: в сообщении «нет данных» пропадал пробел перед ссылкой на Metrics stack.
**Не вошло:** PVC по подам у StatefulSet и «на скольких нодах из скольких» у DaemonSet отдельным блоком (счётчик Ready уже есть),
CronJob (отдельного вида в интерфейсе нет).

## Phase 67 — «Свой образ»: установка одного экземпляра из Docker-образа с подсказками (P2) ✅ done

**Идея владельца (2026-10-09):** когда нужен не кластер и не оператор, а один экземпляр (Redis, Postgres, Keycloak…), и у проекта нет
живого chart'а, брать **образ автора с Docker Hub** и собирать описание самим, с подсказками по каждому значению.
**Замысел.** Мастер: образ и тег (проверка, что тег существует) → готовый набор по типу приложения (Postgres, MySQL, Redis/Valkey,
RabbitMQ, MongoDB, Keycloak…; для остального «любой образ»): StatefulSet или Deployment, Service, PVC, Secret с созданным паролем,
порты, переменные окружения, пробы, requests/limits — каждое поле с пояснением. Результат — YAML, который виден, правится и
применяется через **Phase 25 (generic apply с dry-run и diff)**; **нового пути записи нет**, права решает RBAC вызывающего.
Образы берутся только издательские (`library/*`, `postgres`, `redis`, `valkey/valkey`, `rabbitmq`, `mongo`, `quay.io/keycloak/keycloak`…)
из списка в данных Vinaire, а не из запроса; свободный образ вводится явно с предупреждением.
**Сделано.** Страница `/marketplace/image` (кнопка «Установить из образа» в Marketplace): PostgreSQL, MySQL, MariaDB, Redis, Valkey,
RabbitMQ, MongoDB и «любой образ». Для каждого — поля с пояснением (имя, namespace, тег, пользователь/база, том, requests/limits),
проверка каждого значения, предпросмотр YAML трёх объектов (пароль в нём скрыт). Установка: Namespace (если нет) → StatefulSet → Secret
со сгенерированным паролем и Service — **через generic apply Phase 25, правами вызывающего; нового пути записи нет**. Secret и Service
создаются с `ownerReferences` на StatefulSet, поэтому удаление StatefulSet убирает и их (Service иначе удалить было бы нечем); том остаётся
и удаляется на странице «Хранилище». Повторное нажатие после сбоя продолжает с того шага, где остановились; 429 от ограничителя записи
ждётся, как в массовых действиях. Проверено вживую: Redis (вход по паролю) и PostgreSQL (psql) поднялись из мастера, owner-ссылки работают,
после удаления StatefulSet Secret и Service собраны.
**Позже добавлено (2026-10-10):** список тегов из реестра (`GET /api/v1/images/tags`, Docker Hub и quay.io через netguard, кэш 10 мин),
подсказка о теге вне списка; пресеты Keycloak (к существующему PostgreSQL через его Secret), nginx, Memcached, NATS, Grafana, Adminer,
Uptime Kuma; вкладка «Нагрузки» на странице namespace; история нагрузки всего кластера на Overview (`GET /api/v1/cluster/metrics`).
**Не вошло:** бэкапы и реплики (для них — операторы), реестры кроме Docker Hub и quay.io (теги вводятся вручную).

## Порядок выполнения (решение владельца, 2026-10-09)

**60 → 61 → 62 → 63 → 66 → 59 → 64 → 65.** (58 сделана.)

## Phase 68 — Дашборды мониторинга: готовые группы, конструктор и «Добавить в Grafana» (P2) ✅ done

**Цель:** заметки владельца 4 и 8 одной веткой — страница с группами дашбордов реального времени и возможность
собирать свои / отдавать их в Grafana, без установки самой Grafana.

- Страница «Дашборды» (`frontend/src/app/(shell)/dashboards`), панели рисует Vinaire из Prometheus кластера через тот же
  прокси `GET /api/v1/metrics/query[_range]`, что и вкладка Metrics, — **от имени вошедшего пользователя**, ничего нового
  на бэкенде. Опрос раз в 10 с, окно 15 мин – 24 ч, пауза.
- Встроенные (`frontend/src/lib/dashboards/catalog.ts`): «Обзор кластера», «Ноды» (переменная — нода), «Нагрузка по
  namespace» (переменная — namespace); PostgreSQL, Redis/Valkey, MinIO, Keycloak — по метрикам экспортёров (если серий нет,
  страница пишет, что поставить). Имена метрик взяты из документации экспортёров и **не проверялись на настоящих экспортёрах**;
  панель без данных просто показывает «Нет данных».
- Конструктор: панели (график / число, единица, запросы PromQL, легенда `{label}`), поиск метрик по части имени, живой
  предпросмотр, копия встроенного. Хранение — ConfigMap `vinaire-dashboard-<имя>` (ключ `vinaire-dashboard.json`), запись через
  общий YAML-apply Phase 25 как пользователь; значения в YAML пишутся как JSON-строки, так что набранное не меняет структуру.
- «Добавить в Grafana»: ConfigMap с меткой `grafana_dashboard=1` (sidecar Grafana), переменные становятся переменными Grafana;
  «Скачать JSON» — тот же дашборд файлом.
- **Нет** нового пути записи (см. AGENTS.md). Удаление своего дашборда отдельной кнопкой не делалось: удаление ConfigMap —
  новая запись вне списка, это решение владельца (сейчас — `kubectl delete cm` или страница ConfigMaps).

## Phase 69 — Keycloak для входа в Vinaire: установка в один клик (P2) ✅ done

**Источник:** заметка владельца 7 («установка Keycloak для входа в Vinaire одним кликом, как с метриками и логами»).
Phase 47 уже настраивает вход через *существующий* Keycloak; здесь — недостающая половина: поставить сам Keycloak.

- Вкладка Settings → Sign-in: карточка «У меня ещё нет Keycloak» (`app/(shell)/settings/KeycloakInstall.tsx`): namespace, адрес,
  класс Ingress, https (нет / сертификат контроллера / свой Secret), версия (из списка тегов quay.io), размер тома БД.
- Создаются (общий YAML-apply Phase 25, от имени пользователя): namespace, PostgreSQL `keycloak-db` и Keycloak `keycloak` (пресеты
  мастера «из образа», `lib/images/apply.ts`, `lib/keycloakInstall.ts`), Ingress на адрес (ownerReference на StatefulSet Keycloak).
  Затем Vinaire ждёт готовности и **заполняет форму Phase 47** адресом и сгенерированным администратором — остаётся нажать кнопку.
- Пароли генерируются в браузере и лежат только в Secret'ах экземпляров и в памяти страницы до отправки формы.
- **Нового пути записи нет** (см. AGENTS.md). Защиту Phase 47 не ослабляли: Vinaire по-прежнему общается с Keycloak только по https
  (`netguard`), поэтому для входа нужен адрес с https; вариант «без https» установит Keycloak, но предупреждает об этом.
- **Не вошло / ограничения:** выдача сертификата (cert-manager и т. п.) — снаружи; доступность адреса из пода Vinaire (DNS) — на
  операторе; настройка API-сервера на доверие издателю — как и раньше, снаружи (Phase 47). Проверено вживую на dev-кластере: установка,
  запуск, ответ Keycloak по адресу через Ingress, заполнение формы; сам вход через Keycloak по https не проверялся (в dev нет https-адреса,
  доступного из пода).

---

# План по заметкам владельца от 2026-10-14 (Phase 70–78)

**Источник:** `Заметки.md`, пункты 13–18 и «Комментарии от независимых экспертов». Порядок — от дешёвого и очевидного к
крупному; каждая фаза закрывается отдельной веткой (правило владельца: одна заметка — одна ветка, после мержа PR сначала
обновляется `main`). **Как отмечаем:** по готовности фаза здесь получает `✅ done` и краткий итог, а соответствующий пункт в
`Заметки.md` — `[x] ✅ DONE (дата, ветка)`; недоделанное пишется явно («не сделано: …»).

Оценка: **S** — до пары часов, понятная причина; **M** — полдня, есть неизвестные; **L** — несколько веток или нужна проверка на
настоящих приложениях; **XL** — отдельная большая подсистема, перед началом нужно обсудить объём.

| Фаза | Что | Заметка | Размер | Заметки по риску |
|---|---|---|---|---|
| 70 | Быстрые правки интерфейса: легенда графиков, вкладки Настроек, Keycloak в Sign-in | 15, 16, 18 | S + S + S–M | чистый фронтенд, проверяется скриншотом |
| 71 | Рецепт `prometheus-postgres-exporter` (+ `redis-exporter`) в Маркетплейсе | 13 | S–M | пароль только ссылкой на Secret |
| 72 | «No filesystem data» на k3s: метрики диска из node-exporter | 17 | M | причина известна, воспроизвести на k3s-подобном наборе метрик |
| 73 | Redis ACL: постоянный `aclfile`, переживающий пересоздание пода | эксперт 1 (высокий) | M | нужен тест «убили под — пользователи на месте» |
| 74 | Дашборды по установленным приложениям + exporter в один клик | 14 | L (3 ветки) | **решение владельца** по 74c (правка уже работающих приложений) |
| 75 | Диагностика зависших подов и «умные» мастера установки | эксперт, направления 2–3 | M | только чтение событий/состояния + подсказки |
| 76 | Долговременный аудит и объяснение зависимостей (оператор/CRD) | эксперт 1 (средний) | M | чарт: опциональный том для аудита |
| 77 | Lifecycle: обновление, резервные копии, восстановление, безопасное удаление приложений | эксперт 1 (высокий), направление 1 | XL | новые записи (снимки томов, Job'ы) — **только после обсуждения** |
| 78 | Проверка реальных установок в CI и независимый аудит авторизации/сессий | эксперт 1 (высокий, средний) | L | аудит — внешняя работа, в CI — сценарии на k3d |

**Рекомендуемый порядок:** 70 → 71 → 72 → 73 → *(релиз 1.1.1 — исправления)* → 74 → 75 → 76 → *(релиз 1.2.0)* → 78 → 77.
Мелкие правки идут первыми: они снимают раздражающие баги и после них проще работать над большим. 71 — основа для 74 (там тот же
exporter, но «в один клик»). 77 откладываем последним: самая большая и самая рискованная фаза, ей нужен отдельный разговор об объёме.

## Phase 70 — Быстрые правки интерфейса (P1) ✅ done (70a, 70b, 70c)

- **70a ✅ done (2026-10-15, ветка fix/dashboard-legend-overflow; заметка 15) — легенда графиков.** Скриншот: длинные имена подов в легенде («kube-prometheus-stack-kube-state-metrics-687686d88b-j8d6v»)
  вылезают за карточку панели и обрезаются; то же на других дашбордах. Правка в `components/dashboards/PanelView.tsx`: карточка
  растёт под легенду, имя обрезается с многоточием и полное — в `title`, число элементов легенды ограничено (остальное — «+N»).
  Проверка: скриншот Workloads by namespace с длинными именами.
  **Итог.** Причина оказалась проще: легенда лежала *внутри* блока фиксированной высоты (210 px) вместе с графиком, поэтому всё, что
  не помещалось, выходило за карточку. Теперь легенда ниже графика (карточка растёт), имя обрезается с многоточием (полное — в
  подсказке), а серия без нужной метки (`{pod}` у серии без пода) называется «(без метки)», а не показывает сырой `{pod}`. Проверено
  на dev-кластере: 45 пунктов легенды на странице, ни один не выходит за карточку, сырых `{...}` нет.
- **70b ✅ done (2026-10-15, ветка fix/settings-tools-stay-in-settings; заметка 16) — «Все ресурсы» и «Проверки безопасности» внутри Настроек.** Сейчас это отдельные маршруты `/resources` и `/security`,
  с них приходится возвращаться в Настройки. Правка: на этих страницах (и на странице ресурса, открытой оттуда) остаётся полоса
  вкладок Настроек, вкладка подсвечена; адреса прежние (ссылки не ломаются). Проверка: кликом из Настроек туда и обратно.
  **Итог.** Шапка Настроек (заголовок + полоса вкладок) вынесена в общий компонент `components/settings/SettingsTabs.tsx`
  и стоит на `/settings`, `/resources`, `/resources/detail` и `/security`; текущая страница отмечена (`aria-current`), вкладка
  Настроек с другой страницы запоминает выбор и ведёт на `/settings`. Адреса не менялись. Проверено на dev-кластере кликами в обе
  стороны (в т.ч. со страницы объекта и при прямом открытии `/security`).
- **70c ✅ done (2026-10-15, ветка fix/signin-keycloak-ux; заметка 18) — Sign-in / Keycloak.** Версия Keycloak в карточке установки — выпадающий список из тегов (список уже
  загружается, `getImageTags`), а не ручной ввод; в мастере входа каждое поле с подсказкой «откуда взять» и значением по умолчанию из
  только что установленного Keycloak (realm, клиент, администратор); текст справки (`HelpGuides.tsx`) обновить под Phase 47 и 69.
  **Итог.** Версия — выпадающий список полных версий `x.y.z` из реестра (первая — последняя, помечена; «Другая версия…» превращает
  его в поле ввода; без списка — поле ввода с пояснением). У каждого поля мастера входа — подсказка «откуда взять» и значение по
  умолчанию, после установки адрес и администратор подставлены и подписаны. Справка «Вход по логину и паролю» (на самом деле
  в `settings/page.tsx`, `KeycloakHelp`) переписана под вкладку Sign-in и карточку установки (было: «заведите realm и клиента в
  админ-консоли и задайте переменные окружения»); переменные оставлены как путь для оператора; русский и английский тексты.
  Проверено на dev-кластере: список, переключение, подсказки, справка в английской локали без остатков кириллицы.

## Phase 71 — Чарт просит значение: общий разбор + рецепты экспортёров (P1) ✅ done

**Заметка 13.** `prometheus-postgres-exporter` из Маркетплейса падает: `config.datasource.password is required when not using
config.datasource.passwordSecret…` — у чарта нет рецепта, и пароль некуда ввести. Рецепт (`internal/helm/recipes.json`):
раздел «База данных» — адрес/порт/имя БД/пользователь + **имя существующего Secret и ключ** с паролем (пароль в форму не вводится,
как и у остальных рецептов), значения идут в `config.datasource.host/user/database/passwordSecret.{name,key}`; кнопка «найти PostgreSQL в
кластере» (discover, как у Keycloak). Аналогично для `prometheus-redis-exporter` (адрес Redis + Secret с паролем). Включить
сбор метрик Prometheus'ом (`serviceMonitor`/аннотации — по типу установленного стека). Тесты рецептов + живая установка рядом с
PostgreSQL из мастера «из образа».

**Итог (2026-10-15, ветка feat/chart-required-values; владелец расширил задачу: «чтобы таких проблем не было в принципе»).**
Сделано не только для одного exporter'а, а общим механизмом:
- **Бэкенд** (`internal/helm/problems.go`): ошибка рендера чарта (`required`, `fail`) разбирается в `RenderProblem` — сообщение
  самого чарта, где оно возникло и **какие значения** чарта оно называет (`needs`: путь, тип по умолчанию, «похоже на пароль», «ссылка
  на Secret», дочерние ключи). Пути берутся из текста тремя способами (точечный путь, YAML-пример `cluster:` / `  name: …`, новый ключ
  внутри известной карты — как `loki.storage.bucketNames.chunks`) и принимаются, только если разрешаются в значениях самого чарта.
  `fail` после `lookup` («Secret … not found») **не** считается требованием: клиентский рендер не видит кластер, и настоящая установка
  может пройти. `POST /api/v1/catalog/install/preflight` теперь отвечает `200` с полем `problem` вместо ошибки `400`. Тесты на
  реальных текстах, `FuzzClassifyRenderError` (текст пишет автор чарта: никогда не паникует и не предлагает значение, которого нет в
  значениях чарта).
- **Интерфейс** (`components/marketplace/RequiredValues.tsx`): панель «Этому чарту нужно значение…» — слова чарта, способы задать (радио;
  ссылка на Secret выбрана заранее, чтобы пароль не попал в запись релиза Helm), поля под тип значения, «Создать Secret со
  сгенерированным паролем и использовать» (общий YAML-create от имени пользователя), «Использовать существующий Secret», сгенерированный или
  введённый пароль; ответ пишется в значения, проверка идёт заново, показывается следующее недостающее значение. Кнопка Install выключена,
  пока чарт не рендерится.
- **Рецепты** `prometheus-community/prometheus-postgres-exporter` и `…/prometheus-redis-exporter`: какой PostgreSQL/Redis, пароль ссылкой на
  Secret (или готовая строка подключения в Secret), как Prometheus его находит (аннотации Service — по умолчанию и автоматически, либо
  ServiceMonitor). **Проверено вживую:** общая панель (4 способа, предвыбор ссылки на Secret, отключённая Install, запись в значения),
  рецепт → установка → `pg_up = 1` в Prometheus от настоящего PostgreSQL; для Redis проверен рендер чарта с значениями рецепта.
- **Находка при проверке:** прогон 177 чартов каталога с их значениями по умолчанию показал, что реальные сообщения бывают именно
  такими тремя видами — отсюда три способа чтения путей.
- **Не сделано / ограничения:** сообщение, которое не называет значение ни одним из этих способов (например, «Namespace cannot be set
  to anything other than everest-system»), показывается словами чарта с подсказкой, но без поля; рецепт Redis не проверялся установкой
  на настоящем Redis; exporter для MinIO/Keycloak не нужен (метрики внутри приложения) — это Phase 74.

## Phase 72 — Файловая система кластера на k3s (P1) ✅ done

**Заметка 17.** На домашнем k3s вкладка Metrics → Filesystem у кластера: «No filesystem data for this cluster». Причина (по коду):
`planFor("filesystem")` берёт только `container_fs_usage_bytes` из cAdvisor, а на k3s/containerd этих серий часто нет. Правка: для
кластера и ноды — запасной запрос по `node_filesystem_size_bytes − node_filesystem_avail_bytes` (корень, без tmpfs/overlay; та же
логика, что в карточке «Диск кластера» Phase 67/68); для пода/контейнера — как сейчас, с понятным пояснением, если серий нет.
Тест на PromQL и сообщение; проверить на наборе метрик без `container_fs_*`.

**Итог (2026-10-15, ветка fix/filesystem-metrics-without-cadvisor).** Запрос для ноды и кластера теперь трёхступенчатый: корневой
cgroup cAdvisor → поды cAdvisor → **node-exporter** (`node_filesystem_size_bytes − node_filesystem_avail_bytes`, корень без
tmpfs/overlay/squashfs/ramfs, каждое блочное устройство один раз на ноду, линия на устройство); следующая ступень берётся только если
предыдущие пусты совсем (`and on() absent(...)`), смешивания нет. Ноду node-exporter находит через `node_uname_info` (его серии помечены
адресом `instance`, а имя ноды — в `nodename`). Для пода и рабочих нагрузок источник один (cAdvisor), поэтому пустой график теперь
объясняется: «среда запуска контейнеров не отдаёт диск контейнеров (containerd), диск ноды — на её странице и на Overview»; без
node-exporter у ноды/кластера сообщение ведёт на страницу Metrics stack. Тесты: `TestDiskOfNodesAndClusterFallsBackToTheNodeExporter`,
`TestExplainNoDiskSaysWhichSourceIsMissing`.
**Проверено на dev-кластере:** запрос из плана выполнен в Prometheus — в штатном режиме отвечает cAdvisor (без смешивания), при
«отсутствующем» cAdvisor — node-exporter, и для ноды, и для кластера; страница пода показывает новое объяснение (на dev-k3s
`container_fs_usage_bytes{pod!=""}` действительно пуст — тот самый симптом). **Не проверено** на самом домашнем кластере с
kube-prometheus-stack (на dev стоит обычный Prometheus с корневым cgroup, а точки монтирования `/` у контейнера k3d нет, поэтому
ступень node-exporter проверена запросом с подменой точки монтирования).

## Phase 73 — Redis: постоянный ACL-файл (P1) ✅ done (мастер «из образа»; рецепт оператора — с оговоркой)

**Эксперт 1 (высокий).** Замечание верное: пресет Redis/Valkey «из образа» создаёт пользователя аргументами запуска, а рецепт
Marketplace (Phase 69/«redis-acl-helm») монтирует `user.acl` из Secret только на чтение — пользователь, созданный потом через
`ACL SETUSER`, не переживёт перезапуск пода. Правка: `--aclfile` на **томе с данными** (файл создаётся при первом старте из
заданного пользователя; `ACL SAVE` потом пишет в него), для обоих путей установки; предупреждение в мастере, если том отключён.
**Тест, которого не хватало:** создать пользователя, убить под, убедиться, что пользователь и пароль на месте.

**Итог (2026-10-15, ветка feat/redis-persistent-acl).**
- **Мастер «из образа» (Redis и Valkey).** При включённом ACL контейнер запускается коротким скриптом (`lib/images/redisAcl.ts`): если файла
  `/data/users.acl` нет, он создаётся из сгенерированного пароля (**SHA-256-хэш**, пароль на томе не остаётся), затем штатный
  `docker-entrypoint.sh redis-server --aclfile /data/users.acl` (сервер по-прежнему стартует от пользователя `redis`). Файл — источник
  истины: после первого запуска он только читается; смена пароля в Secret его не перезапишет. **`ACL SETUSER` по-прежнему меняет
  пользователей только в памяти — на диск их пишет `ACL SAVE` (Redis не делает этого сам); это сказано в подсказках мастера.** Без тома
  данных файл живёт только с подом.
- **Тест «убили под»** (его не хватало, об этом писал эксперт): на dev-кластере, и для Redis, и для Valkey — пользователь входит; default
  выключен; в файле хэш, а не пароль; `ACL SETUSER` + `ACL SAVE` → под удалён и пересоздан → именованный и добавленный пользователи на
  месте; добавленный **после** `ACL SAVE` — потерян (честное поведение Redis). 26 проверок.
- **Рецепт Marketplace (оператор `ot-container-kit`) — НЕ сделано как «постоянный ACL».** Оператор монтирует `user.acl` из Secret **только
  на чтение**, поэтому `ACL SAVE` там невозможен, а пользователи, созданные на лету, не переживут перезапуск; режим с PVC у оператора
  требует заранее подготовленного тома с файлом (нужен отдельный Job). Вместо этого рецепт прямо говорит об ограничении: пользователей
  меняют правкой `user.acl` в Secret + перезапуск, а для постоянных рантайм-пользователей — «Install from an image». Если нужен ACL на PVC
  и для оператора, это отдельная фаза (Job, который создаёт том и файл).

## Phase 74 — Дашборды по тому, что установлено, и exporter в один клик (P2) ✅ done (74a, 74b; 74c — подсказками и документацией)

**Заметка 14.** Три ветки:
- **74a ✅ done (2026-10-16, ветка feat/dashboards-detect-apps). Обнаружение приложений.** Определять по кластеру (метки `app.kubernetes.io/name`, образы, релизы Helm, Service'ы) какие приложения
  стоят (PostgreSQL, Redis/Valkey, MinIO, Keycloak, …) и показывать их дашборды **динамически**: вкладки появляются только для
  найденного; для найденного приложения без exporter — карточка «Нет метрик: установить exporter».
  **Итог 74a.** Бэкенд: `internal/apps` (чистая логика) + `GET /api/v1/apps/detected` (чтение подов **от имени вызывающего**, ничего не
  пишет): приложение узнаётся по **репозиторию образа контейнера**, а не по меткам (их можно поставить какие угодно), exporter не считается
  приложением, которое он экспортирует (`postgres-exporter`, `redis_exporter`, `minio/operator`, `keycloak-operator` — не совпадают);
  поды собираются в экземпляры (StatefulSet / Deployment без хэша ReplicaSet / одиночный под), завершённые поды (Job) не считаются.
  Распознаются PostgreSQL (в т. ч. CloudNativePG, Bitnami), Redis/Valkey (в т. ч. Opstree), MinIO (в т. ч. AIStor), Keycloak. Тесты
  (`TestImagesAreRecognisedByTheirRepository` и др.) и `FuzzRepoAndTag`. Интерфейс: дашборд приложения в навигации — только если оно
  найдено в кластере **или** его метрики и так есть в Prometheus (база вне кластера); группы без видимых дашбордов скрыты, внизу подсказка;
  дашборд по-прежнему открывается по адресу `?d=…`; страница пишет «Найдено в этом кластере: pg (app74, 1/1 ready)»; если приложение
  есть, а метрик нет, — «PostgreSQL работает здесь, но никто не отдаёт его метрики» и ссылка «Установить exporter →» (пока — на страницу
  чарта в Маркетплейсе; настоящий «один клик» — 74b). Проверено на dev-кластере (поднял PostgreSQL, Valkey и nginx: навигация меняется,
  nginx не находится, экземпляры названы верно).
- **74b ✅ done (2026-10-16, ветка feat/dashboards-exporter-oneclick). Exporter одной кнопкой — PostgreSQL и Redis.** На основе Phase 71: найденный экземпляр + его Secret → exporter с паролем по
  ссылке (значение Vinaire не читает) + настройка сбора. Проверка на живых экземплярах из мастера «из образа».
  **Итог 74b.** На странице дашборда найденной базы без метрик — форма (`components/dashboards/ExporterInstall.tsx`,
  `lib/dashboards/exporters.ts`), заполненная по кластеру: Service экземпляра (тот же по имени, затем `<имя>-rw`), порт, пользователь и база
  (`app`/`app` для экземпляра из мастера «из образа» — его Secret несёт ключи `username`/`dbname`; иначе `postgres`), Secret с паролем (по
  имени экземпляра, `<имя>-app` у CloudNativePG, для PostgreSQL — любой с ключом `password`; для Redis только по имени — без Secret
  принимается «пароля нет», с галочкой отмены). Кнопка запускает **обычную установку из Маркетплейса** (`startInstallJob`, от имени
  пользователя, с аудитом) чарта `prometheus-postgres-exporter` / `prometheus-redis-exporter` рядом с базой, в её namespace; значения
  — Service, порт, пользователь/база и **имя Secret и ключ** (пароль не читается и не вводится). Сбор метрик: аннотации
  `prometheus.io/*` на Service (стандартный стек Vinaire) или ServiceMonitor с меткой `release` (kube-prometheus-stack; **этот вариант
  вживую не проверялся** — на dev стоит обычный Prometheus). Пока списки Service/Secret грузятся, форма это говорит и кнопка выключена. После
  установки страница раз в 15 с перепроверяет метрики, и карточка сама исчезает, а графики заполняются. **Проверено на dev-кластере:**
  PostgreSQL → exporter → `pg_up = 1`; Valkey без пароля → exporter → `redis_up = 1`; значения установленного релиза без пароля.
- **74c ✅ done (2026-10-16, ветка feat/dashboards-exporter-oneclick) — решением владельца подсказкой и документацией, а не правкой чужого приложения. MinIO и Keycloak (метрики уже внутри приложения).** Нужно включить метрики у **уже работающего** приложения
  (`MINIO_PROMETHEUS_AUTH_TYPE=public`, `KC_METRICS_ENABLED=true`) и добавить сбор — это правка существующего объекта. Идёт через
  общий YAML-apply (Phase 25, от имени пользователя, с показом diff), нового пути записи не создаёт, но **это решение владельца**
  (правка чужого рабочего приложения) — обсуждаем перед началом.
  **Итог 74c (решение владельца 2026-10-16: «сделаем подсказку, что да как, и опишем в доке»).** Vinaire **не меняет** работающие MinIO и
  Keycloak. Если приложение найдено, а метрик нет, дашборд показывает (`components/dashboards/MetricsHowTo.tsx`) две готовые команды с
  подставленными именами экземпляра: переменная (`MINIO_PROMETHEUS_AUTH_TYPE=public` / `KC_METRICS_ENABLED=true`) и аннотации
  `prometheus.io/*` на Service (порт 9000, пути `/minio/v2/metrics/cluster` и `/metrics`), с оговорками (первая команда перезапускает поды;
  у экземпляра от оператора/чарта переменную нужно задавать в его настройках; с kube-prometheus-stack — ServiceMonitor). Документация:
  раздел справки «Метрики, логи, алерты» (RU и EN) описывает дашборды, откуда берутся данные, exporter в один клик, эти команды, свои дашборды
  и «Add to Grafana» — и **исправлен устаревший абзац «интеграции с Grafana нет»**. Команды не прогонялись на настоящих MinIO/Keycloak
  (на dev поднят только под с образом MinIO, чтобы проверить подстановку имён).

## Phase 75 — Диагностика зависших подов и «умные» мастера (P2) ✅ done (75a, 75b)

**Эксперт, направления 2 и 3.** (1) Под в `ContainerCreating`/`Pending`/`ImagePullBackOff`/`CrashLoopBackOff`: на странице пода и в
мастерах установки — человеческое объяснение по событиям и состоянию (скачивается образ, не хватает ресурсов/нет подходящей ноды,
том не привязался, реестр недоступен, команда падает) и что делать. (2) Мастера предупреждают до установки: оператор без нужных
CRD/самого оператора, LoadBalancer без контроллера, HTTP-Ingress для Redis/БД (нужен NodePort/LoadBalancer), отсутствует
StorageClass по умолчанию. (3) В мастере «из образа» — явное предупреждение «резервных копий нет» (первый шаг к Phase 77). Только
чтение (события, состояние, список классов) — от имени пользователя.

**75a ✅ done (2026-10-16, ветка feat/pod-diagnostics) — диагностика подов.** `internal/diagnose` (чистая логика над подом и его
событиями) возвращает находки: заголовок (фиксированный, переводится), собственные слова кластера как подробность, что делать;
распознано: образ не существует / приватный / реестр недоступен / лимит загрузок / неверное имя; образ ещё качается (информация, не
ошибка); нет ноды с нужным CPU/памятью/диском; taint, nodeSelector/affinity, «слишком много подов»; claim отсутствует или не привязан;
нет Secret/ConfigMap или ключа; том не монтируется; сеть ноды (sandbox); OOM (с лимитом); падение сразу после старта (коды 126, 127, 137,
139, 143 объяснены); проваливающиеся readiness/liveness-пробы; вытеснение. **Чего не угадывает:** незнакомая ситуация — без догадки.
Подключено: поле `diagnosis` в ответе страницы пода (карточка над вкладками, `PodDiagnosis`), мастер «из образа» (`InstanceWatch` вместо общей
строки показывает диагноз пода, общая остаётся запасной), у подов установки из Маркетплейса — ссылка «Почему?» на страницу пода. Тесты
(по сообщению каждой причины, порядок «ошибки — предупреждения — информация», дедупликация) и `FuzzPodDiagnosis`.
**Проверено на dev-кластере** на настоящих сообщениях k3s: несуществующий образ, падение с кодом 3, OOMKilled, под, который не влезает ни на
одну ноду, отсутствующий Secret, nodeSelector, отсутствующий claim, провальная readiness-проба; у здорового пода находок нет, карточка на его
странице не показывается. **Не проверено вживую:** образ из приватного реестра, лимит Docker Hub, сбой сети ноды (sandbox), вытеснение,
том, который не монтируется, — они проверены на текстах сообщений в юнит-тестах.

**75b ✅ done (2026-10-16, ветка feat/install-warnings) — «умные» мастера и предупреждение про бэкапы.**
- **Установка чарта (план установки, `internal/helm/plan.go`, `preflight.go`):** новое предупреждение `missing-crd` — чарт создаёт объекты
  вида, которого кластер не знает, а их описаний сам не приносит (ни `crds/`, ни CustomResourceDefinition в рендере): «сначала поставьте
  чарт оператора» (чарты операторов, приносящие свои CRD, не предупреждаются; «неизвестное» из-за ошибки чтения — не «отсутствует»);
  `no-load-balancer` — Service типа LoadBalancer, а отвечать ему некому (признаки: облачный провайдер в `providerID` нод, поды `svclb-` k3s,
  MetalLB, kube-vip); `database-ingress` — Ingress у чарта из репозитория категории «Databases». Прежние (StorageClass, IngressClass) остались.
- **Мастер «из образа»** строит свои объекты без рендера, поэтому читает окружение: `GET /api/v1/install/environment` (StorageClasses и какой по
  умолчанию, IngressClasses, есть ли балансировщик; чтение от имени пользователя, часть, которую нельзя прочитать, — «неизвестно»).
  Блок предупреждений над кнопкой Install (`WizardWarnings`): нет StorageClass по умолчанию или указанного класса нет (том останется Pending),
  LoadBalancer без обслуживающего, нет тома (данные пропадут при перезапуске) и — для всего, что хранит данные, — «**резервной копии нет**»
  (первый шаг к Phase 77).
- **Проверено на dev-кластере:** `cnpg/cluster` без оператора → `missing-crd: Cluster`; чарт оператора CloudNativePG (приносит CRD) — без
  предупреждения; на k3s LoadBalancer **не** помечается (там есть свой балансировщик); эндпоинт окружения видит `local-path` по умолчанию,
  `traefik` и балансировщик; мастер для Redis показывает только «резервной копии нет», при снятой галочке тома — «без тома данные пропадут»,
  при несуществующем классе — называет его. Юнит-тесты (fake-клиент): балансировщик (k3s, облако, MetalLB, голый кластер, kind), Service
  типа LoadBalancer, база за Ingress, окружение. **Не проверено вживую:** предупреждение «нет балансировщика» на кластере без него и
  `database-ingress` (на dev нет такого кластера/чарта с Ingress у базы) — проверены юнит-тестами.

## Phase 76 — Долговременный аудит и понятные зависимости (P2) ✅ done (аудит на томе; зависимости — предупреждением Phase 75b)

**Эксперт 1 (средний).** (1) Журнал аудита пишется в файл пода и пропадает при его пересоздании: опция чарта — том для аудита
(`audit.persistence`), в `docs/security.md` — как отправлять журнал наружу (stdout → Loki/syslog); без изменения того, что и как
пишется. (2) Объяснения зависимостей в установке: у оператора — «нужен чарт X», у экземпляра — «нужен оператор Y» (данные в
`catalog.json`/рецептах), рекомендуемые сценарии для типовых задач.

**Итог (2026-10-16, ветка feat/audit-persistence).**
- **Аудит.** В чарте `audit.persistence` (`enabled`, `size`, `storageClass`, `existingClaim`; по умолчанию выключено — отрисованный чарт
  **идентичен** прежнему, это проверено сравнением). PVC `<имя>-audit` монтируется в `/audit`, помечен `helm.sh/resource-policy: keep` (журнал —
  запись о действиях, при `helm uninstall` остаётся), Deployment при включении получает стратегию `Recreate` (том ReadWriteOnce не отцепится от
  старого пода при RollingUpdate), а `replicaCount > 1` чарт **отвергает** с объяснением (один писатель на файл; с несколькими репликами —
  отправлять stdout). Размер проверяет `values.schema.json`. `docs/security.md` и `security.ru.md`: раздел «Как сохранить журнал аудита» — том
  и/или stdout (строки `audited action` с полями `action`, `namespace`, `name`, `identity`, `remoteAddr`; пример для Loki); прежнее
  утверждение «лежит на emptyDir и теряется» заменено ссылкой на опцию. **Проверено на dev-кластере двумя релизами чарта:** с томом аудируемая
  запись (`apply-create`) осталась после замены пода, в контрольном релизе на `emptyDir` — пропала; claim существует, `Recreate` стоит, claim
  остаётся после `helm uninstall`.
- **Зависимости.** Направление «у экземпляра: нужен оператор» закрыто Phase 75b (предупреждение `missing-crd` до установки: «сначала поставьте
  оператор»). **Не сделано:** обратное — подпись на странице чарта-оператора «этот чарт нужен для: …» (для этого нужны данные «какие чарты
  экземпляров обслуживает оператор» в каталоге); отдельным мелким заходом, если понадобится.

## Phase 77 — Lifecycle Management приложений (P2) ✅ done (77a–77d, 2026-10-21)

**Эксперт 1 (высокий), направление 1.** Обновление версии, резервное копирование и восстановление, безопасное удаление приложений,
созданных через Маркетплейс и «из образа» (с понятием «экземпляр»: что в него входит). Ориентир: снимки томов (VolumeSnapshot, где
есть CSI), логические дампы PostgreSQL/Redis Job'ом по расписанию, восстановление в новый экземпляр.

**Решение владельца (2026-10-21):** берём всё сразу (не одно направление первым); Vinaire может создавать VolumeSnapshot, Job и CronJob
— от имени вызывающего, с отдельной неприкреплённой ролью в чарте (по образцу `-node-admin`); место хранения дампов настраиваемое и
необязательное, на выбор: PVC в кластере или внешнее S3. «Всё сразу» — это одна фаза, но порядок работ внутри неё по зависимостям:

- ✅ **77a — «Экземпляр» и безопасное удаление.** Что входит в экземпляр (релиз Helm / набор объектов «из образа»: StatefulSet, Secret,
  Service, PVC), страница экземпляра, удаление со списком того, что уйдёт и что останется (PVC, Secret), с набором имени.
- ✅ **77b — Резервные копии.** VolumeSnapshot (только если в кластере есть CSI-класс снимков; иначе «недоступно», не «ошибка»), логический
  дамп PostgreSQL/Redis Job'ом по требованию и CronJob'ом по расписанию, приёмник: PVC или S3. Список копий, удаление копии.
- ✅ **77c — Восстановление** из копии в **новый** экземпляр (на месте — не делаем: риск затереть данные).
- ✅ **77d — Обновление версии** экземпляра с предложением копии перед ним и откатом.

**Вопросы к 77b — решены по рекомендации (2026-10-21; владелец вправе изменить):** (1) адрес S3 и учётные данные — только имя существующего Secret и ключи, значения не вводятся
и не читаются; а endpoint — из конфигурации оператора (`BACKUP_TARGETS`), а не из запроса (правило «запрос не называет URL»)? (2) образы для
Job'ов дампов (`pg_dump`, `redis-cli`) — только официальные, закреплённые версиями, как пресеты Phase 67? (3) права: новая роль
`<fullname>-lifecycle-admin` (volumesnapshots, jobs, cronjobs create/get/list/delete).

## Phase 78 — Проверка реальных установок и независимый аудит (P2) ✅ done (PostgreSQL и Redis в CI; Keycloak и оператор — не покрыты, см. ниже)

**Эксперт 1.** (1) CI-сценарии на k3d для того, что обычно ломается: установка Redis/PostgreSQL/Keycloak из мастера, пересоздание
пода (данные и пользователи на месте), установка рецепта с оператором, удаление. (2) «Независимый аудит авторизации и сессий» — это
внешняя работа: готовим материалы (модель угроз, список ручек и прав, `docs/security.md`), сами проводим повторную проверку по чек-листу
AGENTS.md; сторонний аудит — решение владельца.

**Сделано (2026-10-21).** (1) `backend/integration/lifecycle_test.go` + `frontend/scripts/render-image-fixtures.ts`: манифесты PostgreSQL и Redis
отдаёт **код самого мастера** «Из образа» (поэтому сценарий не расходится с мастером), CI на k3d проверяет: экземпляр найден вместе с томом;
данные на месте после пересоздания пода; дамп в том; загрузка дампа в новый экземпляр; восстановление не идёт поверх источника; проверки
смены версии; после удаления экземпляра остаются том и копии; Redis (AOF) переживает пересоздание пода и снимается дампом RDB.
(2) `docs/threat-model.md` (активы, нарушители, границы доверия, угрозы → меры → где в коде → чем держится, с чего начать проверяющему),
строка 24 и остаточный риск в `docs/security.md`; чек-лист AGENTS.md пройден по коду Фазы 77 (результат — в конце `threat-model.md`);
добавлены fuzz-тесты (`FuzzRequestValues`, `FuzzLoadConfig`, `FuzzPlanUpgradeTag`, `FuzzPlanRevertAnnotation`).

**Не сделано, осознанно:** сценарий **Keycloak** (тяжёлый: ≈1–2 ГБ памяти и 1–2 минуты старта на раннере; пересоздание пода с пользователями — отдельным
заходом, если CI позволит) и сценарий **«рецепт с оператором»** (нужны CRD и образ оператора; зависит от выбранного чарта). Сторонний аудит —
по-прежнему решение владельца.

## Phase 79 — Вход через Keycloak на домашнем сервере без HTTPS (P2) ✅ done

**Заметка владельца (2026-10-21):** Keycloak для Sign-in не ставится, «надо https», а на домашнем сервере HTTPS нет и не нужен (в интернете — нужен).
**Решение владельца:** opt-in оператора + только частная сеть (не галочка в интерфейсе и не для публичных адресов).
**Сделано:** `OIDC_ALLOW_HTTP_PRIVATE_NETWORK` / `keycloak.allowHttpPrivateNetwork` (по умолчанию выключено). `netguard.Options.AllowHTTPOnPrivate`: http — только на частный адрес
(RFC 1918, 100.64.0.0/10, IPv6 ULA), проверка в dialer по адресу, к которому идёт соединение; редирект https → http не выполняется. Пароль администратора Keycloak по http принимается только от клиента
из частной сети (peer и вся цепочка `X-Forwarded-For`). Вкладка Sign-in показывает, разрешено ли это. Тесты: `netguard_test.go`, `keycloak_private_test.go`.
**Оговорка:** по http cookie сессии не может быть `Secure` (`cookie.secure=false`); пароли в частной сети идут открытым текстом — записано в `docs/security.md` как остаточный риск.

## Phase 80 — Вход через Keycloak без доверия API-сервера к Keycloak (P1) ✅ done

**Проблема (2026-10-22, домашний K3s без HTTPS):** после настройки Keycloak по http Vinaire показывал флаги `--oidc-issuer-url=http://…` для kube-apiserver, а Kubernetes принимает issuer
только по https (в `AuthenticationConfiguration` и `url`, и `discoveryURL` проверяются как https), так что вход «работал», а каждый запрос к API давал 401.
**Решение владельца (3 пункта, «да»):** Vinaire сам проверяет вход и выдаёт человеку собственный ServiceAccount + короткий токен (TokenRequest) в выделенном пространстве имён;
запись с собственной учёткой Vinaire (ServiceAccount create + token create) — только там; режим по умолчанию для http — только `serviceaccount`; группы Keycloak в первой версии не переносятся.
**Сделано:** `internal/oidcbroker` (аккаунт на `sub`, имя `oidc-<username>`, не берёт чужие аккаунты, не создаёт привязок), `authn.IdentityBroker` + `Session.KubernetesUser`, режим `identityMode`
в мастере (http + API-сервер отклоняется), `GET /api/v1/auth/me`, чарт (`<fullname>-users` + узкая Role), вкладка Sign-in и меню пользователя, README/security/threat-model.
**Проверено вживую** (dev-кластер, настоящий Keycloak по http): вход по логину и паролю, 403 до выдачи прав, `view` читает и не удаляет, остановка Keycloak не ломает кластер и открытую сессию,
токен-вход жив, удаление аккаунта завершает сессию за ≈6 с; интеграционный тест роли из чарта в CI. **Не сделано:** группы Keycloak; продление токена по refresh-токену Keycloak (сейчас
жизнь сессии = `SESSION_MAX_TTL`); страница Access control не подсказывает аккаунты людей.

---

# Заметки 2026-10-22: заметка владельца и ревью эксперта №2 → фазы 81–87

Источник: `Заметки.md` (одна заметка владельца про форму входа и подробное ревью эксперта №2 после релиза 1.2.2). Утверждения эксперта **проверены по коду** до планирования
(2026-10-22): всё подтвердилось — `FRONTEND_URL` по умолчанию `http://localhost:3100` и чарт передаёт его только если задан `frontendURL`; токен брокера живёт 1 час, пока не задан
`SESSION_MAX_TTL` (`BrokerTTL` = 0 → `oidcbroker.DefaultTTL`); README (EN и RU) ставит `--version 1.0.0`; `docs/security-review.md` описывает только передачу ID-токена в Kubernetes.
Заодно исправлена неточность в AGENTS.md (там было «срок токена = `SESSION_MAX_TTL`», на деле при пустом значении — час).

**Оценка сложности:** S — до полудня, M — около дня, L — два-три дня (с живой проверкой).

| Фаза | Что | Приоритет | Сложность | Нужно решение владельца |
|---|---|---|---|---|
| 81 | Стабилизация входа: `FRONTEND_URL`, срок токена, документы, готовые наборы прав для первого администратора | P1 | S + S + S + S–M | нет |
| 82 | Идентичность OIDC = `iss` + `sub`, с миграцией существующих аккаунтов | P1 (безопасность) | M | расширение Role (update/patch ServiceAccount в том же пространстве) |
| 83 | Браузерный e2e Keycloak в CI (реальный браузер, реальный кластер) | P1 | L | нет |
| 84 | Продление и отзыв сессии (refresh-токен Keycloak, отключённый пользователь, back-channel logout) | P2 | M–L | политика, если Keycloak недоступен |
| 85 | Своя форма входа (заметка владельца): что реально можно | P2 | S (автопереход) + M (тема) | **да — отказ от password grant** |
| 86 | Предупреждения о настройках самой установки (аудит на томе, NetworkPolicy, сессии в памяти…) | P3 | S–M | нет |
| 87 | Группы Keycloak → RBAC | P3 | L | **да — вероятнее всего отказ** (см. ниже) |

**Маршрут.** `81 → 82` — один небольшой релиз стабилизации **1.2.3**, как и советует эксперт («не добавлять десять функций, сначала стабилизация»): обе фазы чинят то, что уже
выпущено. Дальше `83` (сначала тест, потом доработка того, что он охраняет) → `84` → `85` → `86` → релиз **1.3.0** (это новая функциональность: продление сессии, вход без лишнего экрана).
`87` — по решению. Зависимости: 83 зависит от 81 (без исправленного `FRONTEND_URL` браузерный сценарий не пройдёт) и лучше после 82; 84 строится уже под защитой 83; тема в 85 — после 83.

## Phase 81 — Стабилизация входа через Keycloak (P1) ✅ done (81a–81d; выходит релизом 1.2.3 вместе с Phase 82)

- ✅ **81a. Редирект на `localhost:3100` в Helm-установке (S).** Баг, который владелец уже видел на своём сервере: после входа через Keycloak браузер уходит на
  `http://localhost:3100`. Причина — `defaultFrontendURL` в `internal/config` и пропуск `FRONTEND_URL` в `deployment.yaml` при пустом `frontendURL`. Исправление: чарт передаёт
  `FRONTEND_URL=/` по умолчанию (один origin — API и статика с одного порта), dev-значение остаётся только для `npm run dev`; тест `HandleOIDCCallback` с пустым и относительным адресом;
  проверка `helm template` (переменная есть всегда). Живая проверка: вход через Keycloak в кластере заканчивается на главной странице Vinaire.
- ✅ **81b. Срок токена и сессии (S).** Сейчас токен брокера — час, если `SESSION_MAX_TTL` не задан, а сессию это обрывает посреди работы. До фазы 84 (настоящее продление): явное значение
  по умолчанию (4 ч), значение в чарте `sessionMaxTTL` описано, формулировки в AGENTS.md/`docs/security.md` совпадают с кодом; тест «`BrokerTTL` при нуле = согласованное значение».
- ✅ **81c. Документы (S).** README (EN, RU): быстрый старт без закреплённой `1.0.0` (или с актуальной версией, которую обновляет `release-prepare.sh`); `docs/security-review.md` (+RU) —
  брокер ServiceAccount в схеме доверия, угрозах и инструкции аудитору; таблица «настройки по умолчанию и как их менять» (аудит на томе, NetworkPolicy, сессии в памяти, http-Keycloak —
  по ревью); `docs/security.md` синхронизирован с `threat-model.md`.
- ✅ **81d. Готовые наборы прав вместо `cluster-admin` (S–M).** Мастер и подсказка первому администратору предлагают `cluster-admin` — для чужих кластеров это опасная рекомендация по умолчанию.
  Вместо этого: «только просмотр» (`<fullname>-viewer`), «просмотр + установка приложений» (`-installer`), «просмотр + узлы» (`-node-admin`), **«администратор Vinaire»** (`-viewer` + `-admin` +
  `-rbac-admin` — достаточно, чтобы дальше выдавать права людям на странице Access control, не будучи cluster-admin; рекомендуется для первого) и «полный администратор» (`cluster-admin`, с явным
  предупреждением). Для готовых команд Vinaire должен знать имена ролей чарта — чарт передаёт префикс (`ROLE_PREFIX`). Чисто интерфейс и чарт, новых прав записи нет.

**Сделано (2026-10-23).** 81a: чарт всегда передаёт `FRONTEND_URL` (`/`), а бэкенд по умолчанию берёт `/`, если сам отдаёт UI (`STATIC_DIR`) — тесты `defaultFrontendURLFor`, редирект после входа, `helm template`.
81b: `oidcbroker.DefaultTTL` = 4 ч (раньше 1 ч при пустом `SESSION_MAX_TTL` — это касалось запуска без чарта; **чарт всегда задаёт `sessionMaxTTL: 12h`, и у Helm-установок токен жил 12 ч**), тест фиксирует значение, формулировки в AGENTS.md/security.md совпадают с кодом. 81c: README (EN, RU) названы текущей версией, `release-prepare.sh`
теперь сам обновляет версию в README; `security-review.md` (+RU) описывает брокер; таблица «значения по умолчанию» в `security.md` (+RU). 81d: `lib/rolePresets.ts` + `FirstAdminCommands` (администратор Vinaire = viewer + admin + rbac-admin — рекомендуется;
только чтение; чтение + установка; чтение + узлы; `cluster-admin` последним, с предупреждением), чарт передаёт `ROLE_PREFIX`. Заодно починен `npm audit` (dompurify 3.4.17).
**Не выполнено:** живой прогон входа через Keycloak после правок и выкатка образа в dev-кластер — `k3d-vinaire-dev` не стартует (порт 8090 попал в зарезервированный Windows диапазон 8019–8118); проверено тестами и `helm template`. Живая проверка войдёт в браузерный e2e (Phase 83).

## Phase 82 — Идентичность OIDC: `iss` + `sub`, с миграцией (P1, безопасность) ✅ done → релиз 1.2.3

Эксперт прав по существу: сейчас метка `vinaire.io/oidc-sub` = хэш **только** `sub`; при смене Keycloak/realm с тем же `sub` (экспорт/импорт realm сохраняет id пользователей; администратор Keycloak может
задать id при создании пользователя) чужой человек попадёт в старый аккаунт вместе с его правами. Реальная вероятность мала (UUID), но чинить дешевле сейчас, пока установок мало.
Сложность **M**: (1) метка = хэш(`iss` + `sub`), аннотация `vinaire.io/oidc-issuer`; (2) **миграция**: при входе, если по новой метке аккаунта нет, ищется старая (только `sub`) без аннотации issuer, и такой
аккаунт «усыновляется» (метка и аннотация обновляются) — только если сейчас настроен тот же Keycloak, что и при его создании; иначе новый аккаунт; (3) смена адреса Keycloak (http → https, другое имя) меняет `iss` —
нужен явный «перенос»: действие администратора в Settings, которое пишет в аудит, а не автоматическое усыновление; (4) Role получает `update`/`patch` на `serviceaccounts` **в том же пространстве** (вторая часть
решения владельца по Phase 80); (5) регрессионные тесты: два issuer с одинаковым `sub` → два разных аккаунта, миграция не берёт чужое, повторный вход идемпотентен; интеграционный тест на кластере.
Риск: ошибка миграции оставляет людей без прав — поэтому тест на «старый аккаунт сохраняет привязки RBAC» обязателен.

**Сделано (2026-10-23).** Метка аккаунта = хэш(`iss` NUL `sub`), аннотация `vinaire.io/oidc-issuer`; два issuer с одним `sub` — два аккаунта. **Миграция:** при первом запуске нового кода `RestoreOIDC` закрепляет в запечатанных настройках
`legacyAdoptIssuer` = текущий issuer; аккаунты 1.2.0–1.2.2 (метка только по `sub`, без аннотации issuer) присваиваются **один раз, перелейблированием** (имя и RoleBinding сохраняются) при входе человека под *этим* issuer и больше ни под каким;
без закреплённого issuer не присваивается ничего; смена Keycloak на другой — новые аккаунты без прав (явный «перенос» из исходного плана не понадобился: закрепление делает то же без действий администратора и без новой поверхности).
Role чарта получила `patch` на ServiceAccount (только в пространстве людей). Тесты: два issuer / один `sub`, присвоение сохраняет аккаунт, чужой issuer не присваивает, пустой issuer отказ, разделитель в хэше; интеграционные подтесты на настоящем кластере (присвоение с Role чарта, `patch` вне пространства запрещён) — **написаны, но локально не запускались** (dev-кластер не стартует, см. Phase 81).

## Phase 83 — Браузерный e2e-тест входа через Keycloak (P1) ✅ done

Сейчас Keycloak-вход проверен только вручную (curl по моему сценарию) и юнит/интеграционными тестами брокера. Сложность **L**, потому что нужен Vinaire **внутри** кластера (брокеру нужна учётка пода): job в CI собирает образ,
импортирует в k3d, ставит чарт, поднимает Keycloak (контейнер на раннере или пресет мастера «из образа»), а Playwright проходит: Settings → Sign-in → настройка → вход первого пользователя →
обязательная смена временного пароля → callback → `/auth/me` показывает ServiceAccount → 403 до выдачи прав → `kubectl create clusterrolebinding` → список подов → повторный вход под тем же аккаунтом (идемпотентность).
+8–10 минут к PR-прогону — поэтому отдельный job и запуск по метке/ночью. Риски: нестабильность старта Keycloak, объём памяти раннера. Это тест, который сразу поймал бы 81a.

**Сделано (2026-10-23).** `frontend/e2e/keycloak.spec.ts` + job `keycloak-e2e` в CI (только PR): образ из этого коммита, чарт в k3d, настоящий Keycloak на адресе шлюза docker-сети (частный адрес, достижимый и браузером, и подом — ровно случай
домашнего сервера по http), Chromium проходит: вход администратора токеном → Settings → Sign-in → настройка → вход человека через Keycloak со сменой временного пароля → возврат на *этот* Vinaire (не `:3100`) → `/auth/me` = ServiceAccount →
403 → роль чарта → чтение 200, удаление 403, Secret 403 → повторный вход = тот же аккаунт, один аккаунт на человека. **Прогнан локально** на временном кластере `vinaire-e2e-tmp` (настоящий Keycloak, настоящий Chromium): проходит за ≈7 с.
**Находка по ходу:** тест сначала упал на «читать можно, удалять нельзя» — роль чарта `-viewer` **не** только для чтения (читает Secret, `pods/exec`, удаляет поды/деплойменты/пространства имён), а мой пресет «Read only» из Phase 81d (релиз 1.2.3) привязывал именно её.
Исправлено: новая роль `<fullname>-reader` (`rbac.reader.create`), пресеты «Read only» и «Администратор Vinaire» теперь на ней, у `-viewer` честное описание везде (README, security.md, AGENTS.md, values.yaml, пресеты); `rbac-admin` может выдавать и `-reader`.
Следует выпустить исправление (релиз 1.2.4: пользователи 1.2.3 могли привязать `-viewer` как «только чтение»).

## Phase 84 — Продление и отзыв сессии (P2) ✅ done (без back-channel logout)

Пользователь работает, а через час неожиданно попадает на экран входа; а заблокированный в Keycloak человек сохраняет рабочий токен до его конца. Сложность **M–L**: токен брокера становится коротким (10–30 мин),
Vinaire хранит refresh-токен Keycloak в сессии (в памяти; в общем хранилище — запечатанным, как остальное) и перед истечением **продлевает**: refresh у Keycloak (если пользователя отключили или SSO-сессия
закончилась — продления нет, сессия завершается) + новый токен ServiceAccount. Дополнительно (по желанию) back-channel logout: Keycloak сообщает Vinaire о выходе/блокировке, сессия гасится сразу.
**Нужно решить:** что делать, если Keycloak недоступен при продлении — закрывать сессию (строго) или доживать до предела (терпимо; отозванный человек остаётся до предела). Рекомендация: терпеть недоступность
Keycloak ограниченное время (например, до часа), потом закрывать. Тесты: отключённый пользователь не продлевается; недоступность Keycloak; два параллельных продления; перезапуск пода (сессия в общем хранилище).

**Сделано (2026-10-23).** `internal/authn/renew.go`: токен брокера короткий (`SESSION_TOKEN_TTL`, по умолчанию 30 мин, 10 мин–2 ч), сессия длинная (`SESSION_MAX_TTL`); за треть срока до конца токена следующий запрос продлевает сессию — refresh-токен
(на сервере, в общем хранилище запечатан) предъявляется Keycloak. Решения: `invalid_grant` (отключён, SSO закончилась, токен отозван) — сессия закрывается сразу; Keycloak недоступен — терпим `RenewGrace` = 1 ч с его последнего «да»,
**продление всё равно выдаёт токен Kubernetes в это время** (ему Keycloak не нужен); чужой subject/issuer в обновлённом токене — закрытие; удалённый аккаунт — закрытие, **`RenewToken` никогда не создаёт аккаунт**; параллельные запросы делят
одно продление (`singleflight`, ротируемый refresh-токен нельзя использовать дважды). Работает и для режима, где API-сервер доверяет issuer (продлевается сам ID-токен). Новое в `Store`: `Update`. Аудит: `oidc-token-renewed`.
Тесты: `renew_test.go` (9 сценариев: короткий токен/длинная сессия, продление, отключённый человек, недоступный провайдер и срок терпения, удалённый аккаунт, чужой subject, конкуренция, нет refresh-токена, общее хранилище с запечатыванием), брокер.
**Проверено вживую** (временный кластер, настоящий Keycloak 26 по http, токен 10 мин): продление через 7 мин 3 с после входа (`oidc-token-renewed`), сессия жива после срока исходного токена; после отключения человека в Keycloak сессия закрылась
на следующем продлении (401 через 4 мин, запись «the identity provider no longer accepts this person's session»); в логе нет ни токенов, ни паролей, ни refresh-токена.
**Не сделано:** back-channel logout (Keycloak сообщает Vinaire сразу) — отключённый человек отрезается при следующем продлении (≤ срок токена); Keycloak с включённой ротацией refresh-токенов при нескольких репликах — повторное использование старого токена другой репликой
до обновления её снимка хранилища возможно (по умолчанию ротация выключена).

## Phase 85 — «Своя форма входа» вместо перехода на страницу Keycloak (заметка владельца) (P2) ✅ решено: только 85b

Заметка: чтобы логин и пароль вводились в форме Vinaire и уходили в Keycloak без перехода. Технически это **password grant** (Direct Access Grants), и в проекте он запрещён сознательно (Phase 47: «authorization-code с PKCE,
без password grant»). Причины, по которым это плохая идея: пароль проходит через Vinaire (его компрометация = кража паролей, а не только сессий); перестают работать двухфакторная аутентификация, обязательная смена
временного пароля, «забыли пароль», защита Keycloak от перебора и единый вход (SSO); OAuth 2.1 убирает этот поток. Поэтому предлагаются два безопасных шага, дающих почти тот же результат:
- **85a. Автопереход (S).** Если открыт только вход через Keycloak, страница входа Vinaire сразу перенаправляет на Keycloak (кнопка «войти по паролю токеном» остаётся ссылкой). Пользователь видит один переход вместо двух.
- **85b. Оформление страницы Keycloak под Vinaire (M).** Тема входа (цвета, логотип, шрифты Vinaire), которую мастер подключает к realm. Для Keycloak, установленного мастером (Phase 69), тема монтируется ConfigMap'ом
  автоматически; для чужого Keycloak администратор ставит тему вручную по инструкции. После этого «переход» выглядит как та же страница.
**Решение владельца:** подтвердить 85a + 85b вместо password grant (рекомендуется) или принять password grant сознательно, с оговорками выше (тогда это отдельная фаза с отдельным документированным исключением).

**Итог (2026-10-23).** Владелец отказался от автоперехода (85a). Сначала была сделана форма с password grant как опция, затем **снята до слияния** (пароль проходит через Vinaire, поток устарел в OAuth 2.1, лишний маршрут и открытый `directAccessGrantsEnabled`); в AGENTS.md сохранено правило «только authorization code». Остался 85b:

**Сделано (2026-10-23).** Тема входа `vinaire` (`keycloak/theme/vinaire`, родитель `keycloak.v2`: только стили, формы Keycloak не тронуты; свои цвета тёмная/светлая, название realm вместо логотипа, русский и английский). Мастер: чекбокс «страница входа Keycloak в оформлении Vinaire» (включён), бэкенд ставит `loginTheme` и языки в realm **только если** `GET /admin/serverinfo` показывает тему (иначе шаг «skipped»); чужой список языков и выбранную тему не трогает. В Keycloak, который ставит сам Vinaire (Фаза 69), тема монтируется ConfigMap'ом; для чужого — zip и ConfigMap для скачивания (генерируются в браузере, `src/lib/keycloakTheme.ts`, источник правды — `keycloak/theme/vinaire`, `npm run gen:keycloak-theme`). Форма Фазы 85 в мастере теперь по умолчанию выключена. Тесты: `TestLoginThemeIsSetOnlyWhenAskedAndInstalled`. **Проверено вживую** на Keycloak 26.7 (тема подхватилась, `serverinfo` её показал, `Setup` выставил realm, скриншот светлой версии). **Не проверено:** тёмная версия (headless Chrome не эмулирует), монтирование ConfigMap в поде.

## Phase 86 — Предупреждения о настройках самой установки (P3) ✅ done

По ревью: аудит на томе выключен, NetworkPolicy выключена, сессии в памяти при одной реплике, `cookie.secure=false`, разрешён http-Keycloak. Это осознанные значения по умолчанию, но человек должен о них знать.
Сложность **S–M**: новое семейство проверок «эта установка» на странице Security checks, считается из собственной конфигурации Vinaire (и, как вызывающий, из наличия NetworkPolicy), ничего не пишет; каждое
предупреждение с причиной и тем, как изменить в чарте. Не блокирует и не меняет умолчаний.

**Сделано (2026-10-24).** Группа «Эта установка» в проверках безопасности (`internal/securitychecks/installation.go`): вход выключен, переключатель только для разработки включён, реестр кластеров не зашифрован, `cookie.secure=false`, Keycloak по http, журнал аудита не на томе, сессии в памяти, нет NetworkPolicy. Факты берутся из собственных настроек Vinaire и двух информационных переменных чарта (`INSTALL_AUDIT_PERSISTENT`, `INSTALL_NETWORK_POLICY`), кластер не читается (отличие от плана: NetworkPolicy — по переменной чарта, а не списком объектов от имени вызывающего: так не нужны лишние права на чтение и факт точнее для чарта); чего не знает — `unknown`, не `pass`. Тесты: `installation_test.go`, `install_facts_test.go`, `securitychecks_install_test.go`.

## Phase 88 — Показывать версию Vinaire (заметка владельца, S) ✅ done

Версия работающего Vinaire в меню пользователя и в шапке Настроек. Чарт задаёт `VINAIRE_VERSION` = тег образа (иначе «dev»), значение проверяется шаблоном и отдаётся с существующим `GET /api/v1/auth/me` (нового маршрута нет, до входа версия не видна). Тест: `version_test.go`. **Не проверено** в браузере.

## Phase 87 — Группы Keycloak → RBAC (P3) ❌ отказ (решение владельца, 2026-10-24)

Сложность **L** и конфликт с моделью безопасности. Токен ServiceAccount не несёт групп, поэтому «группа Keycloak → роли» в режиме ServiceAccount возможна только так: Vinaire сам создаёт привязки ролей к аккаунтам участников группы.
Это значит, что Vinaire **выдаёт права** (а правило проекта: он только раздаёт имеющиеся роли от имени вызывающего, а не от себя) и должен иметь право `bind`/эскалации — компрометация Vinaire становится компрометацией кластера.
Честная рекомендация: для групп — нативный OIDC через API-сервер (нужен https, Phase 80 оставляет этот режим), а для домашнего http-сценария — привязка ролей к аккаунтам по одному (страница Access control). Записано как
отказ по умолчанию; вернуться, если владелец захочет принять эту цену.

**Решение владельца (2026-10-24): отказ.** Причины и что делать вместо этого — в docs/decisions.md («Keycloak groups are not turned into rights»). Для групп — нативный OIDC через API-сервер при https, для http — привязки по одному (Access control).

## Маршрут после 1.3.0 (план от 2026-10-24: заметки владельца и мнение эксперта №3)

Две группы работ. **1.3.1 — исправления** (небольшой релиз, без новых функций): 92, 93, 94, 90, 97. **1.4.0 — улучшения и надёжность нескольких реплик**: 89, 91, 95, 96. Порядок внутри релиза — по приоритету ниже.

## Phase 92 — Helm upgrade с `--reuse-values` не должен падать (P1, эксперт №3; размер S + CI-тест M) ✅ done, **для 1.3.1**

Подтверждено в коде: `charts/vinaire/templates/clusterrole.yaml` читает `.Values.rbac.reader.create` (и так же `viewer`, `installer`, `nodeAdmin`, `lifecycleAdmin`, `rbacAdmin`, `adminRole`, `clusterManagement`). При обновлении старого релиза с `--reuse-values` новых ключей в сохранённых values нет, и шаблон падает с `nil pointer evaluating interface {}.create` — именно эту ошибку получил владелец при переходе на 1.3.0. Тесты чарта ставят его только с текущими умолчаниями.
Что сделать: во всех таких местах читать значение безопасно (`dig`/`default dict`: «ключа нет» = умолчанию из values.yaml, а не ошибка); отдельно просмотреть весь чарт на обращения вида `.Values.a.b.c` без защиты (`helm template` со старыми values 1.2.3 как тест). Добавить в CI job «upgrade»: поставить предыдущий релиз (реальный `helm install` версии из OCI), затем `helm upgrade --reuse-values` на ветку — упасть, если не получилось, и проверить, что Deployment поднялся. Размер: шаблоны — S, job в CI с реальным кластером — M.
Риск: умолчания «ключа нет» должны совпадать с values.yaml, иначе upgrade молча изменит поведение (напр. создаст роль, которой раньше не было): сверять таблицей в тесте.

**Сделано (2026-10-24).** Причина точнее, чем в разборе: Helm при `--reuse-values` подменяет `chart.Values` значениями **старого** релиза, так что новых ключей нет вообще. Каждый шаблон (первой строкой) вызывает `vinaire.defaults`: он дополняет `.Values` на месте **только отсутствующими** ключами из `charts/vinaire/files/defaults.yaml` — точной копии `values.yaml` (шаблон не может читать `values.yaml`, а `.Files` его не отдаёт); заданное человеком (включая `false`, `0`, пусто) не трогается. Тесты: `TestChartDefaultsFileIsACopyOfValuesYaml` (копия не расходится), `TestEveryChartTemplateFillsInTheDefaultsFirst` (ни один шаблон не забыт), job `chart-upgrade` в CI (ставит самый старый и последний прежний релизы из тегов и обновляет с `--reuse-values`, затем проверяет, что `rbac.reader.create=false` соблюдается). **Проверено вживую** на временном кластере: на main — та самая ошибка `nil pointer … .create`, с исправлением — обновление с v1.0.0 и v1.2.3 проходит, `reader.create=false` убирает роль, `true` возвращает; вывод `helm template` для обычной установки не изменился (побайтно).

## Phase 93 — Владелец фоновой задачи по issuer + subject, а не по имени (P1, эксперт №3; размер S) ✅ done, **для 1.3.1**

Подтверждено: `Session.OwnerKey()` (`internal/authn/session.go`) для сессии с именем возвращает `"user:" + Username`. Идентичность OIDC давно issuer + subject (Фаза 82), а доступ к фоновым задачам Helm (`internal/helm/jobs.go`) и SSH-provisioning (`internal/provision/job.go`) проверяется по OwnerKey. Одинаковое `preferred_username` в двух realm (или смена имени) даёт один ключ. Чужую задачу всё равно нужно знать по случайному ID, но разграничение не должно держаться на отображаемом имени.
Что сделать: для сессии с Subject/Issuer — `"oidc:" + sha256(issuer\0subject)[:16]`; для вставленного токена — как сейчас (хэш токена); `Username` в ключе больше не участвует. Тесты: два человека с одним username из разных issuer получают разные ключи и не видят задач друг друга; один человек после смены username — тот же ключ; ключ не содержит имени. Затронутые места найти по `OwnerKey(`.
Совместимость: задачи живут минуты (хранятся 15 минут после конца) — после обновления идущая задача «потеряется» для автора; допустимо, написать в CHANGELOG.

**Сделано (2026-10-25).** `Session.OwnerKey()`: для сессии с issuer и subject — `oidc:` + первые 8 байт sha256(issuer\0subject); иначе (вставленный токен, сессия без личности) — хэш токена; **имя в ключе больше не участвует вообще** (сессия, у которой есть только имя, получает ключ по токену, а не по имени). Ключ не содержит ни имени, ни токена. Так как ключ — хэш, строка аудита `session-revoke` теперь пишет и `username`. Тесты (`ownerkey_test.go`): одинаковые имена в двух realm и два subject в одном — разные ключи; переименование и продление токена не меняют ключ; в ключе нет имени/subject/токена; имя без личности ключом не служит. Идущая во время обновления задача перестаёт быть видна автору (живут минуты) — в CHANGELOG.

## Phase 94 — Продление сессии: таймаут и потеря нового refresh-токена (P1, эксперт №3; размер S–M) ✅ done, **для 1.3.1**

Два подтверждённых дефекта в `internal/authn/renew.go`:
1. **Один контекст с таймаутом 15 с** на запрос к Keycloak и на выпуск токена Kubernetes (`broker.RenewToken(ctx, …)` после `context.WithTimeout`). Если Keycloak не отвечает до таймаута, контекст уже отменён и выпуск токена падает, хотя `RenewGrace` (1 час) ещё не вышел — человека выбрасывает раньше срока.
2. **Новый refresh-токен теряется.** Keycloak ротирует токен; `next.RefreshToken` обновляется, но если `RenewToken` вернул ошибку, функция делает `return &next` **без** `Sessions.Update` — старый токен уже недействителен, и следующее продление кончится `invalid_grant` и закроет сессию.
Что сделать: у запроса к Keycloak — свой контекст с таймаутом, у `RenewToken` — отдельный от родителя (или отдельный таймаут); после успешной ротации refresh-токена **всегда** сохранять его (`Update`), даже если Kubernetes-токен выдать не удалось (сессия живёт на прежнем токене, пока он не истечёт). Тесты: Keycloak, который «висит» дольше таймаута (сервер с задержкой, а не быстрый 503) — сессия продолжается в пределах grace; `RenewToken` падает после успешной ротации — следующий refresh использует новый токен (fake-провайдер отвергает повтор старого).

**Сделано (2026-10-25).** `renew.go`: `renewTimeout` — переменная (для теста), у вызова провайдера и у выпуска токена Kubernetes **свои** дедлайны от общего родителя; сам продлевающий вызов не привязан к запросу (`context.WithoutCancel`), иначе клиент, оборвавший запрос на середине, терял бы уже ротированный токен; новая функция `keep`: если продление не дало нового токена Kubernetes (ошибка выпуска или брокер без `TokenRenewer`), а провайдер уже ответил (и, значит, ротировал refresh-токен), новая сессия **сохраняется**, а не возвращается «в воздухе». Тесты (`renew_test.go`; провайдер научили зависать и ротировать строго — спент-токен отвергается): провайдер, который не отвечает, не съедает время выпуска токена; ротированный токен сохранён при сбое Kubernetes и следующее продление проходит; оборванный запрос не отменяет продление. **Проверено**, что все три теста падают на прежнем коде и проходят на новом.

## Phase 95 — Продление сессии при нескольких репликах (P1 для HA, эксперт №3; размер M–L) ✅ done, **для 1.4.0**

`singleflight` в `renew.go` защищает от двойного продления только внутри одного процесса. При `replicaCount > 1` и общем хранилище (`SESSION_STORE=secret`) две реплики могут одновременно предъявить один refresh-токен; при ротации вторая получит `invalid_grant` и закроет сессию. `SharedStore.Update()` пишет без сравнения версии (нет compare-and-swap). Для `replicaCount: 1` (дом) неактуально.
Что сделать: оптимистичная блокировка — у сессии счётчик/версия, `Update` пишет только если в хранилище всё ещё та версия, которую продлевали (условный патч Secret по `resourceVersion`); при конфликте — перечитать сессию и, если её уже продлила другая реплика, взять её результат вместо второго обращения к Keycloak. Дополнительно — короткая «аренда» продления (ключ в том же Secret: кто начал, до какого времени), чтобы вторая реплика ждала, а не шла в Keycloak. Тесты: два `Manager` на одном общем хранилище и fake-провайдере с ротацией и запретом повтора — параллельные запросы дают одну ротацию и ни одной закрытой сессии. Делать после Фазы 94.
Решение владельца не нужно; но если HA не нужна вообще, фазу можно отложить — риск реален только при нескольких репликах.

**Сделано (2026-10-25).** Не CAS на сессии (как в плане), а **аренда**, потому что вред — не потеря записи, а двойное предъявление refresh-токена (Keycloak может закрыть и всю SSO-сессию при повторе): `KV.Claim/Release` — ключ `l-<хэш id сессии>` в том же Secret, берётся merge-патчем с `metadata.resourceVersion` (сервер отвечает Conflict, если Secret изменился, — роли хватает прежнего `patch`, права не менялись), живёт `2×renewTimeout+10 с` и истекает сам; `SharedStore.AcquireRenewal/Fresh` (интерфейс `RenewalCoordinator`); в `renewCoordinated`: не получили аренду — ждём (до 20 с) результата держателя и берём его сессию; получили — перечитываем сессию (вдруг уже продлена) и только потом идём в Keycloak; аренду взять нельзя (хранилище недоступно) — **ничего не ротируем**, пробуем на следующем запросе. `singleflight` стал полем `Manager` (по реплике, как и должно быть). Тесты: `renew_shared_test.go` — две реплики на одном хранилище и «строгом» провайдере (использованный токен отвергается), 12 одновременных запросов → одна ротация, ни одной закрытой сессии; **проверено, что без аренды тест падает** (6 запросов отказано); ожидание держателя; аренда умершей реплики истекает; недоступность аренды не вращает токен. `sessions_lease_test.go` — одна аренда на двух, чужой Release не освобождает, истёкшая берётся, аренда не трогает сессии, Conflict перечитывается и чужая аренда, взятая «между», уважается. Остаточный риск (документирован): реплика умерла после ротации токена и до сохранения — новый токен потерян, человек входит снова.
**Не проверено:** на настоящем кластере с двумя репликами и Keycloak (только fake-клиент Kubernetes и fake-провайдер).

## Phase 96 — Заголовок X-Forwarded-Proto только от доверенных прокси (P2, эксперт №3; размер M) ✅ done, **для 1.4.0**

Подтверждено: `transportIsSecure` (`internal/api/provision.go`) верит `X-Forwarded-Proto: https` от любого клиента. При прямом доступе к бэкенду (в обход ingress) клиент может подделать заголовок и пройти «только HTTPS» проверку для роутов, принимающих пароли и токены (SSH, git, Keycloak-админ, пароль первого пользователя). Это не обход авторизации Kubernetes, а ненадёжная проверка транспорта.
Что сделать: настройка `TRUSTED_PROXIES` (список CIDR; значение чарта `trustedProxies`) — `X-Forwarded-Proto`, `X-Forwarded-For` и т. п. учитываются только если адрес соседа по TCP входит в список; иначе нужно настоящее TLS-соединение. Тест: подделанный заголовок от недоверенного адреса не проходит; от доверенного — проходит.
**Нужно решение владельца о значении по умолчанию.** Пустой список = «заголовку не верим», и каждая установка за ingress-контроллером с TLS-терминацией сломает пароли в формах, пока не укажет CIDR ingress'а (адрес пода ingress'а заранее неизвестен). Варианты: (а) пустой список и явное предупреждение в «Эта установка» + подсказка в чарте/README (безопаснее, но ломает обновляющихся); (б) по умолчанию частные диапазоны (10/8, 172.16/12, 192.168/16, 100.64/10, fc00::/7) — работает у всех, кто за ingress'ом в кластере, но подделать может любой под кластера (риск сохраняется внутри кластера, снаружи — закрыт); (в) (б) плюс предупреждение. Рекомендация: **(в)**.

**Решение (2026-10-25, по присланной владельцем рекомендации): список по умолчанию пустой**, а не частные диапазоны (вариант (а), не (в): в кластере частные диапазоны — это все поды). **Сделано:** `internal/trustedproxy` (разбор списка: адреса и CIDR, `/0` отказ, не больше 64 записей, широкие — шире /24 и /64 — в предупреждения; `IsHTTPS`: TLS самого Vinaire, либо адрес соседа по TCP из списка **и** последняя запись `X-Forwarded-Proto` равна `https` — клиент не может дописать `https` впереди; IPv4-mapped IPv6 сводится к IPv4); `TRUSTED_PROXIES` / значение чарта `trustedProxies` (схема, `files/defaults.yaml`, пример production, строка в NOTES.txt, если TLS заканчивается на ingress, а список пуст); `main.go` — нечитаемый список фатален, широкие диапазоны в лог; `requireSecureTransport` использует `h.TrustedProxies.IsHTTPS` (единственное место, где проверяется транспорт для учётных данных; сообщение об отказе называет адрес, который увидел Vinaire); новая проверка «Эта установка» `inst-proxies-broad`; пустой список — норма, не находка. HSTS по-прежнему по одному заголовку (браузер игнорирует его по http) — осознанно, записано в коде и `decisions.md`. Тесты: `trustedproxy_test.go` (+ `FuzzParseTrustedProxies`), обновлён `keycloak_private_test.go` (раньше принимал заголовок от кого угодно), `installation_test.go`, `install_facts_test.go`.
**Последствие при обновлении (в CHANGELOG, README, NOTES, документации безопасности):** у тех, кто за TLS-прокси, ввод пароля/токена/SSH-ключа в Vinaire перестанет проходить, пока прокси не назван — отказ говорит, какой адрес указать. **Не проверено** на настоящем ingress (Traefik/Nginx Proxy Manager): какой адрес Vinaire видит у вас — скажет само сообщение отказа; если между Nginx Proxy Manager и Vinaire стоит ещё и Traefik, нужен адрес его пода, а не NPM.

## Phase 97 — Закрепить версии инструментов в CI (P2, эксперт №3; размер S–M) ✅ done, **для 1.3.1**

Не уязвимость Vinaire, а воспроизводимость и цепочка поставок. Подтверждено: в `.github/workflows/ci.yml` (2 места) и `security.yml` k3d ставится скриптом с ветки `main` (`curl … k3d-io/k3d/main/install.sh | bash`), Helm — скриптом `get-helm-3` с `main`, `govulncheck` и `gosec` — `go install …@latest` (gitleaks уже скачивается по версии с проверкой контрольной суммы — это образец).
Что сделать: все эти инструменты — по закреплённой версии с проверкой sha256 (скачать бинарник релиза, сверить сумму из репозитория, положить в PATH); версии вынести в одно место (переменные в начале workflow или файл `.github/tool-versions`) и дать Dependabot/ручной задаче их обновлять. Тест на правило: проверка в репозитории (как `TestInsecureSkipVerifyOnlyWhereReviewed`) — в workflow нет `| bash`, `@latest` и `/main/` в URL установки; падает при возврате.
Риск: при закреплении надо не забыть обновлять — вписать в docs/releasing.md.

**Сделано (2026-10-25).** `.github/tool-versions.env` — одно место для версий (k3d 5.9.0, Helm 3.22.1 — как SDK в `go.mod`, govulncheck 1.9.0, gosec 2.30.0) и sha256 бинарников linux/amd64 для k3d и Helm; `.github/scripts/install-tools.sh k3d|helm` скачивает релизный бинарник и сверяет **с зашитой в репозитории суммой** (не с суммой, скачанной вместе с файлом), при несовпадении отказывается ставить; Go-сканеры ставятся `go install …@v<версия>`. Заменены все 4 места со скриптами с ветки `main` (3 в `ci.yml`, 1 в `security.yml`), `get-helm-3`, оба `@latest`. Тесты: `TestWorkflowsInstallNothingUnpinned` (запрещает `| bash`, `@latest`, файлы из `raw.githubusercontent.com/…/main/`, `get-helm-3` в workflow; проверено, что падает на подложенной строке), `TestToolVersionsFileHasWhatTheInstallerNeeds`. **Проверено**: хэши зашитых бинарников совпали с опубликованными и с скачанными мной; установщик принимает верный хэш и отказывается при подменённом. Не проверено в самом GitHub Actions (первый прогон — на вашем PR). **Не закреплено осознанно:** официальные actions (`actions/checkout@v4` и т. п. — по тегу, а не по коммиту, как в `release.yml`) и образ ZAP — это отдельное решение; процесс обновления версий описан в начале `tool-versions.env`.

## Phase 89 — Страница Ingress: правила, TLS, редактирование (заметка владельца, размер M) ✅ done, **для 1.4.0**

Заметка: открываю Ingress, а там нет ни маршрута, ни хоста, ни бэкенда, ни кнопки «Редактировать» (чтобы, например, прикрутить TLS); скопировать значения (адрес Keycloak) нечем. Сейчас у страницы объекта в Routing (`/network/detail`) для Ingress тот же общий обзор, что у любой вещи: тип, namespace, возраст, метки.
Что сделать (только чтение + переход к уже существующей записи, **нового пути записи нет**): специальный обзор Ingress — класс, адрес(а) балансировщика, таблица правил «хост → путь (тип) → сервис:порт» (ссылка на Service и состояние: есть ли у него endpoints), блок TLS (хосты и Secret, есть ли такой Secret и его срок — только метаданные, не значения), аннотации, события. У каждого значения — кнопка «Скопировать» и ссылка «Открыть как адрес» (http(s)://host/path). Кнопка «Редактировать» открывает вкладку YAML (запись — через уже существующий YAML-apply Фазы 25). Подсказка «Как включить HTTPS»: показывает, какие поля добавить в `spec.tls`, и вставляет заготовку в YAML-редактор (не пишет сама).
Не делаем без вашего решения: отдельную форму «включить TLS одной кнопкой» с записью (это новая запись; по правилам проекта нужно решение). Тот же принцип можно потом применить к Service и Gateway/HTTPRoute (отдельно).
Тесты: данные берутся из уже читаемого Ingress (вызывающим); тест рендера на нескольких формах (несколько правил, default backend, resource backend, без TLS). Проверить на dev-кластере (Ingress из скриншотов: keycloak, grafana, vinaire).

**Сделано (2026-10-25).** Чисто фронтенд, **нового пути записи нет**: `lib/ingress.ts` (`describeIngress` читает YAML объекта — класс, адреса из `status`, правила «хост → путь/тип → Service:порт», TLS, аннотации; всё приводится к строкам и ограничено — 200 маршрутов, 50 хостов, потому что это чужие данные) и `components/network/IngressOverview.tsx` (таблица маршрутов, ссылка на Service в Routing, ссылка на Secret TLS, «Без TLS» с подсказкой, что добавить, кнопки «Копировать» у хоста и бэкенда, ссылка «Открыть», кнопка «Изменить (YAML)» переключает на вкладку YAML, где запись — прежний YAML-apply Фазы 25). Подключено в `ResourceDetailView` для `networking.k8s.io/v1/ingresses`; остальные виды — прежний общий обзор. Тесты: `lib/ingress.test.ts` (6, на правила, TLS/https, устаревшую аннотацию класса, не-Ingress, враждебные и странные значения, ограничения) — **впервые у фронтенда есть unit-тесты**: `npm run test:unit` (встроенный раннер Node с отсечением типов), в CI добавлен шаг и Node поднят с 20 до 22 (как в Dockerfile; README: «Node.js 22+»).
**Не сделано сознательно:** форма «включить TLS одной кнопкой» с записью (это новая запись — по правилам проекта нужно решение владельца); проверка, что Secret с сертификатом существует и когда истекает (нужно читать Secret). **Не проверено в браузере** (на этой машине браузер не достаёт локальных адресов), только тесты логики, сборка и eslint/tsc.

## Phase 90 — «PVC near capacity» на Overview пусто, хотя PVC есть (заметка владельца, баг, размер S–M) ✅ done, **для 1.3.1**

Заметка: на Overview блок «PVC Near capacity» ничего не показывает, хотя PVC есть.
Гипотеза (проверить первой): блок берёт использование томов из Prometheus (`kubelet_volume_stats_used_bytes` / `…_capacity_bytes`). Эти метрики отдаёт kubelet; на k3s и с kube-prometheus-stack их может не быть или они с другими метками, а если метрик нет, блок показывает пустоту вместо объяснения — как раньше было с диском (Фаза 72). Другая возможность — ошибка отбора (только PVC выше порога и пустой список = «всё хорошо», когда на деле «данных нет»).
Что сделать: воспроизвести на кластере владельца (какой запрос идёт, что отвечает Prometheus); различать три состояния — «ничего не близко к лимиту» (зелёная строка с числом проверенных PVC), «нет данных» (причина и ссылка на Metrics stack, как у диска), «нет прав»; если kubelet-метрик нет — показывать хотя бы заявленный размер PVC и статус. Тест на разбор ответа Prometheus и на три состояния.

**Сделано (2026-10-25).** Причина оказалась проще гипотезы: карточка вообще не была подключена — `frontend/src/lib/api/dashboard.ts` всегда отдавал заглушку «Not available yet» (в коде комментарий: «источник данных готов, подключение отложено»), никаких запросов не было. Теперь `internal/api/dashboard_pvc.go`: список claim'ов (от имени вызывающего) + запрос в Prometheus `used / capacity` по `kubelet_volume_stats_*`; три состояния — `near` (счётчик и самые заполненные первыми, порог 80%), `ok` («измерено N из M, все ниже 80%»), `nodata` (причина: нет Prometheus / не ответил / kubelet не сообщает заполненность этих томов — как у local-path в k3s). Учитываются только существующие claim'ы. Тесты: `dashboard_pvc_test.go`. **Не проверено на вашем кластере**: на k3s с local-path kubelet, скорее всего, метрик томов не даёт, и карточка покажет «claim'ов N, заполненность неизвестна — …» (это честнее пустоты; реальную заполненность для таких томов дал бы только запрос `df` внутри пода — новая запись, не делаю без решения).

## Phase 91 — Тема входа Keycloak: фон и поля тоже в стиле Vinaire (заметка владельца, размер S–M) ✅ done, **для 1.4.0**

Заметка: после Фазы 85b на странице Keycloak есть название Vinaire, но фон и поля остались «кейклоаковскими».
Причина требует проверки на кластере владельца: мои переопределения в `keycloak/theme/vinaire/login/resources/css/vinaire.css` проверены на Keycloak 26.7 в светлой схеме (там фон и карточка стали Vinaire'овскими); у владельца версия может быть другой (другое имя классов PatternFly), а тёмная схема не проверялась вовсе (`prefers-color-scheme` и класс `pf-v5-theme-dark` у `keycloak.v2`), и тема может не подхватиться кэшем/старым ConfigMap.
Что сделать: посмотреть, что реально отдаёт Keycloak владельца (версия, какие css подключены, какие селекторы бьют), расширить стили на фон страницы (`.login-pf body`, `.pf-v5-c-login`), карточку, поля, кнопки, фокус, сообщения об ошибках, тёмную схему; добавить тему на страницы смены пароля/OTP/ошибок. Проверять на Keycloak 26.x обеих схем скриншотом (headless Chrome в docker с флагом цветовой схемы, как сегодня), закрепить скриншоты как фикстуры, `npm run check:keycloak-theme` для синхронизации. Если классов PatternFly не хватает — перейти от «тонкого слоя CSS» к своему `template.ftl` (дороже: следить за обновлениями Keycloak).

**Сделано (2026-10-25).** **Причина, скорее всего, не в стилях:** название «Vinaire» на странице входа — это displayName realm, оно есть и у **родной** страницы Keycloak. «Название есть, фон и поля родные» — это признак того, что темы в этом Keycloak нет (поставленный до Фазы 85b не имеет её; мастер тогда пропускал шаг и писал об этом мелкой строкой). Проверено вживую: на Keycloak 26.0, 26.5.4 и 26.7 с установленной темой фон, карточка, поля, кнопки и ошибки — Vinaire'овские, в **тёмной и светлой** схемах (скриншоты в настоящем Chromium через Playwright в Docker). Поэтому: (1) кнопка «Добавить тему в этот Keycloak» на вкладке Sign-in (`KeycloakThemeInstall.tsx`: находит Keycloak в кластере через `/api/v1/apps/detected`, создаёт ConfigMap темы и добавляет том и монтирование в StatefulSet/Deployment — обычными YAML create/update Фазы 25 от имени вызывающего; чистая функция `withThemeMounted` с тестами, один перезапуск Keycloak); (2) пропущенная тема в итоге настройки выделена цветом предупреждения с объяснением; (3) стили переписаны на переменные PatternFly (`--pf-v5-global--*`), вместо правил по каждому классу, — поля, кнопки, ссылки, ошибки и прочие страницы Keycloak подхватывают цвета сами; убран двойной контур фокуса. Справка (RU/EN) обновлена.
**Не проверено:** на **вашем** Keycloak (версия и вид страницы неизвестны — если после кнопки и повторной настройки страница не изменилась, пришлите скриншот и версию Keycloak); страницы смены пароля, ввода одноразового кода и ошибок — только по общим переменным, не снимками; сама кнопка в браузере (логика — тестами).

## Phase 98 — Ревизия документации и правило «документация в каждой фазе» (запрос владельца 2026-10-25) ✅ done

Проверены все документы против кода. Найдено и исправлено: в README (EN/RU) — «три роли» при семи, нет роли `lifecycle-admin` и (в RU) `reader` в примерах привязок, устаревший абзац «Обновление» (0.2.0/0.3.0), нет упоминания темы входа, продления сессии и версии, неполная схема репозитория; во встроенной справке (`HelpGuides.tsx`, `settings/page.tsx`) — нет ролей reader и lifecycle-admin, утверждение «API-сервер всегда должен доверять Keycloak» и «только https» (неверно для режима ServiceAccount и `allowHttpPrivateNetwork`) — русский текст и английские записи словаря; `docs/security.md/.ru` — числа (19 целей фаззинга вместо 11, 20 закрытых обработчиков вместо 12), нет строки про проверки «Эта установка», про закреплённые инструменты CI, про `OwnerKey` и новые гарантии продления, **не названы два известных пробела** (`X-Forwarded-Proto`, продление при нескольких репликах — теперь в остаточных рисках); `docs/threat-model.md` — новые строки угроз; `docs/security-review.md/.ru` — неверное «сторонние действия закреплены по коммиту» (так только в release.yml), список фаззинга; `docs/gap-analysis.md` — помечен снимком фазы 38, исправлены строки про темы, i18n, резервные копии; `docs/releasing.md/.ru` — `files/defaults.yaml`, job `chart-upgrade`, закреплённые инструменты; `AGENTS.md` — устаревшее «unit-тестов пока нет», схема репозитория; `keycloak/README.md` — тема входа, и она смонтирована в dev-compose.
**Проверка стала механической:** `backend/docs_rules_test.go` — `TestDocsLinksResolve` (каждая ссылка ведёт к файлу), `TestDocsNameOnlyChartValuesThatExist` (всё, что документация называет значением чарта, есть в `values.yaml`), `TestDocsNameOnlyEnvironmentVariablesThatExist` (каждую названную переменную что-то читает); проверено подложенной ошибкой, что все три падают. **Правило** — раздел «Documentation in every phase» в `AGENTS.md`: что обновлять, как проверять (механические проверки + прочитать против кода + не писать числа, которые может изменить тест + EN/RU вместе + аудит перед релизом).
**Не проверено:** смысл предложений тесты проверить не могут — это работа читающего (чек-лист в `AGENTS.md`); в браузере справку не открывала.

## Маршрут после 1.4.0 (план от 2026-10-26: заметка владельца и мнение эксперта №4)

Все пункты проверены по коду 1.4.0 — подтверждаются. **1.4.1 — исправления**, по приоритету: 100 → 99 → 101 → 102 (+104) → 103. Решения владельца нужны в 102 и 103 (ниже).

## Phase 99 — Тема входа Keycloak по-прежнему родная: самопроверка страницы входа (заметка владельца 2026-10-26, скриншот; размер S–M) ✅ done (1.4.1)

На скриншоте — **не наша тема, а стандартная `keycloak.v2`**: синий акцент и синяя кнопка, фон-«многоугольники» (`keycloak-bg-darken.svg`), острые углы, «VINAIRE» заглавными с разрядкой (это `#kc-header-wrapper` родной темы), нет переключателя языка. Наша тема всё это переопределяет (проверено на Keycloak 26.0/26.5/26.7 в тёмной и светлой схемах) — значит, на этом realm она **не активна**, а не «активна, но некрасива». Вероятные причины: темы нет в поде Keycloak (кнопка «Добавить тему» не нажималась или Keycloak не перезапустился); тема в поде есть, но realm не переключён (после неё нужно ещё раз запустить «Set up Keycloak sign-in» с паролем администратора — переключает `loginTheme`); у клиента в Keycloak задана своя тема входа (перекрывает realm); вход идёт в другой realm, чем настроенный.
Что сделать: Vinaire сам узнаёт, какая тема отдаётся, **без паролей** — загружает публичную страницу входа realm (`GET …/protocol/openid-connect/auth?client_id=…` через `netguard`, как и остальные обращения к Keycloak) и ищет в HTML путь ресурсов `/resources/<версия>/login/<тема>/` (имя темы стоит в пути). Новый **read**-маршрут `GET /api/v1/auth/keycloak/theme-check` (право `get` на `auth.vinaire.io`), ответ: какая тема отдаётся, ждём ли `vinaire`, причина и что делать. На вкладке Sign-in — строка состояния («Страница входа: тема Vinaire ✓ / родная тема Keycloak `keycloak.v2` — …») и шаги по причине: нет в Keycloak → кнопка «Добавить тему» (Фаза 91); есть, но realm не переключён → «запустите настройку ещё раз»; перекрыто клиентом → где это поправить в Keycloak. Парсер чужого HTML — с `Fuzz*` (никогда не принимать имя темы с символами вне `[A-Za-z0-9._-]`), строгий лимит размера ответа. Новый маршрут → `docs/api-routes.md`, тесты на разных ответах Keycloak, документация (RU/EN).
**Просьба к владельцу:** версия Keycloak и как он поставлен (мастером Vinaire или сам), нажимали ли «Добавить тему в этот Keycloak» и перезапускали ли настройку; вывод `kubectl -n <ns> get cm keycloak-vinaire-theme` и `kubectl -n <ns> get sts keycloak -o yaml | grep -n vinaire-theme`. Самопроверка покажет то же самое сама.

Сделано: `internal/keycloak/theme.go` (`ThemeNames` — `FuzzThemeNames`, `CheckPage`, `ApplyLoginTheme`), `GET /auth/keycloak/theme-check` и `POST /auth/keycloak/login-theme`, компонент `KeycloakLook.tsx` на вкладке Sign-in. Ответ владельца («я не знал, что после обновления надо что-то жать») сделал из трёх шагов одну кнопку: добавить тему → дождаться Keycloak → переключить realm паролем администратора (один запрос, не хранится; пароль, созданный Vinaire, берётся кнопкой через аудируемое раскрытие Secret). **Не проверено:** кнопка не прогонялась на живом Keycloak; клиент со своей темой входа в Keycloak перекрывает realm — подсказка выводится, автоматически это не лечится.

## Phase 100 — Отзыв сессии не должен «воскресать» продлением (P1, эксперт №4; размер M) ✅ done (1.4.1)

Подтверждено в коде: `SharedStore.Update` (`internal/authn/shared.go`) проверяет только **локальный** снимок и пишет `kv.Put` — обычный merge-патч без проверки, что ключ ещё есть в Secret. Если администратор отозвал сессию (`DELETE /auth/sessions/{ref}`) в тот момент, когда другая реплика заканчивает продление, её запись **возвращает** отозванную сессию. Дополнительно в `renew.go` при ошибке `Update` (в том числе `ErrNoSession`) возвращается `sess` — отозванная сессия продолжает обслуживать этот запрос. Аренда Фазы 95 разводит два продления, но не продление и отзыв.
Что сделать: `KV.PutIfPresent(ctx, key, sealed)` — читает Secret, **пишет только если ключ есть**, патчем с `metadata.resourceVersion` (Conflict → перечитать, повторить; ключа нет → `ErrNoSession`); `SharedStore.Update` использует его (локальный снимок больше не решает); в `renew.go` `ErrNoSession` = сессия закончена → вернуть `nil` (и не сохранять ротированный refresh-токен). Отзыв сессии (`Revoke`/`Delete`) остаётся удалением ключа. Тест `RevokeDuringRenewalMustNotRestoreSession` на двух `SharedStore` над одним Secret (отзыв между началом и концом продления) + тест в `sessions_kv` на fake-клиенте с Conflict; проверить, что без правки тест падает.
Риск: каждая запись продления становится GET + PATCH (раньше PATCH) — раз в ~10 минут на сессию, допустимо.

Сделано: `KV.PutIfPresent` (патч с `resourceVersion`, ключа нет → «сессия закончена»), `SharedStore.Update` решает по хранилищу, а не по локальному снимку, `renew.go` отбрасывает продление отозванной сессии. Тест `TestRevokeDuringRenewalMustNotRestoreTheSession` падает на старом коде (проверено откатом). Цена: GET + PATCH вместо PATCH на запись продления.

