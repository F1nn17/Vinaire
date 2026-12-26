# AGENTS.md

Instructions for AI coding agents (Claude Code and similar) working in this
repository. Key project decisions that are not rules for code: [docs/decisions.md](docs/decisions.md).

## The core rule: writes are narrow, explicit, and always audited

Vinaire's UI defaults to **read-only** against the Kubernetes API. As of
Roadmap Phase 9, a specific, deliberately narrow set of write actions is
the exception, implemented as **direct client-go calls** — not a GitOps-PR
flow.

> This file is the source of truth for the current rule; anything elsewhere (old comments, prior discussion) that
> describes writes going through a GitOps pull request is stale (history: [docs/decisions.md](docs/decisions.md)).

**What's actually allowed to write, today** — and nothing beyond this list. The full entry of each path, with its guard
rails, is in [docs/agents/write-paths.md](docs/agents/write-paths.md). **It is binding, and you read a path's entry
before you touch its code.** The index:

| Writes | Where the rules are |
| --- | --- |
| Deployments: restart, delete, rollback, scale, pause/resume; StatefulSets: scale | write-paths |
| StatefulSets, DaemonSets, Jobs, Pods: delete | write-paths |
| Services, Ingresses, Secrets, PVCs, Namespaces: delete | write-paths |
| Nodes: cordon, uncordon, drain, labels, taints, delete | write-paths |
| RoleBindings and ClusterRoleBindings: create, delete (never a Role or ClusterRole) | write-paths |
| Measuring a volume claim (runs `du` in a pod) | write-paths |
| Generic YAML create/update (`/api/v1/resources`) | write-paths |
| Helm releases: install, upgrade, rollback, uninstall, install jobs, recipes, icons | write-paths |
| GitOps: mode, sources, sync (Argo CD and native) | write-paths |
| Backups, restore, version upgrade of an instance | write-paths |
| Vinaire's own state: clusters, credentials, key provider, sessions, Redis, logout | write-paths |
| Vinaire's own identity: identity broker, groups become rights | write-paths |
| Keycloak: setup, sign-in page theme | write-paths |
| Screens that add no write path (and must keep it so) | write-paths |

Not on this list but just as binding: [port-forward proxy, SSH provisioning, node terminal](docs/agents/sensitive-paths.md).

Every other resource kind (Pods, ConfigMaps, Secrets, Ingress, ...) and
every other verb, on any cluster a user browses, stays read-only.

> **Reading is broad, writing is not.** The "All resources" page
> (`internal/api/allresources.go`, Roadmap Phase 39) *lists and gets* any kind the
> cluster's discovery shows the caller — as the caller, with strictly validated path
> parts, never touching Vinaire's own credentials. It writes nothing; editing goes
> through Phase 25's generic YAML apply above. A core Secret's values are redacted
> there, and apply refuses a Secret that still carries the `<redacted>` placeholder.

**Rules for touching this list:**
- Do not add a write verb to `internal/k8s` (`Create*`, `Update*`,
  `Patch*`, `Delete*`, `Apply*`) for a resource kind or action not already
  covered above without raising it as a deliberate decision first — the
  same way Phase 9 itself was an explicit, discussed change, not a quiet
  addition. If a task seems to call for a new write path, stop and flag it
  instead of implementing it.
- Every write action — existing or new — MUST be structured-logged (who
  called it, what action, which object). Non-negotiable; this is the hook
  Phase 10's real authentication plugs into later without touching this
  code again.
- A *browsed* cluster's Secrets stay list/describe metadata only. Decoded
  values are returned **only** through the explicit, audited
  `POST /api/v1/secrets/{namespace}/{name}/reveal` endpoint (Phase 6) —
  never from a list/get endpoint. This part of the original rule is
  unchanged. (The `vinaire-clusters` Secret above is a different thing
  entirely — Vinaire's own config, in its own namespace, never exposed
  through any browse/list endpoint at all.)

If a request conflicts with this — asks for a write action on a resource
kind or verb not already covered above — stop and flag it rather than
silently extending write access.

## Security checklist for every phase

Roadmap Phase 36 audited the project against these; every future phase keeps them. `docs/security.md`
records what was verified and how.

- **Never log, return or store in the clear** a token, Secret value, kubeconfig, SSH credential, git
  token or session id. Wrap credentials in a type that prints `[REDACTED]`, scrub them from job output,
  keep them out of URLs and error messages. The canary test (`backend/security_test.go`) is the model:
  add your flow to it.
- **Check the caller's permissions before returning data.** Use the caller's own `rest.Config`
  (`resolveRESTConfig` / `callerConfig`) — never `entry.Clientset`, `entry.MetricsClientset` or
  `entry.GatewayClientset`, which carry Vinaire's own identity, except for the documented informers. Data
  that comes out of a shared cache (the live stream) is checked per event as the user.
  **One owner-approved exception (decision of 2026-12-24): pod lists** (`/pods`, the pod counts of `/namespaces`,
  `/capacity`) are served from the live stream's pod informer — `internal/api/podlist.go`, the only reader of
  `Entry.PodCache()`. Rules to keep: first a `SelfSubjectAccessReview` **as the caller** for `list pods`, cluster-wide or
  in the one namespace (kept at most 10 s per credential, entry and namespace; an error refuses and isn't kept; "no"
  falls back to the caller's own list, so the 403 is the API server's); only the informer of the very entry resolved,
  and only while synced and its list/watch calls succeed; no new informer, no new right for Vinaire's ServiceAccount,
  never Secrets or ConfigMaps; the cached objects are read only.
  **The second one (decision of 2026-12-25): the search** (`internal/api/search.go`, the only reader of `Entry.NameCache()`)
  takes **names only** of the kinds already watched (pods, deployments, statefulsets, daemonsets, jobs, nodes), after the
  same review for `list` of that resource and under the same rules. Another kind or another handler is a new decision.
- **Validate any input that ends up in a path, a URL, a command or a query**, with a strict pattern; build
  paths with a containment check; fetch only through `internal/netguard` (or `rest.Config.Dial` for
  clusters); take repositories and registries from operator configuration, never from a request.
- **Audit-log every mutating action** (who, what, which object — never the secret), including the
  background ones (`AuditBackground`) and long-lived sessions (start *and* end, as `exec` does).
- **Changes to Vinaire's own configuration** call `requireVinaireRight` first.
- **The chart's NetworkPolicy never opens egress to a public address or 169.254.0.0/16**; the one http rule is TCP/80 to the RFC 1918 ranges, only with `networkPolicy.enabled` and `keycloak.allowHttpPrivateNetwork` (Roadmap Phase 103, docs/decisions.md).
- **A forwarded header (`X-Forwarded-Proto`, `X-Forwarded-For`) is believed only from `trustedproxy.Set`** — never read directly from a request for a decision (Roadmap Phases 96 and 102). `trustForwardedFor` with an empty list is ignored.
- **A new WebSocket endpoint** must use `originChecker` (a test fails the build otherwise); a new
  state-changing REST route is covered by `OriginGuard` automatically. What "this site" means, scheme included, is
  `internal/originrule` alone (Roadmap Phase 169) — don't compare `Origin` with `Host` anywhere else.
- **Cluster data is untrusted input in the UI**: render as text; `dangerouslySetInnerHTML`, `innerHTML`,
  `eval` and web storage are lint errors.
- **Don't weaken a guard to make something work** (CSP, SameSite, origin check, TLS verification, the
  dial guard). If a feature seems to need it, raise it as a decision. `TestInsecureSkipVerifyOnlyWhereReviewed`
  and the other codebase rule tests make a quiet weakening fail the build.
- **A new route** is named in `backend/router.go`; `TestEveryRouteNeedsASessionExceptTheSignInFlow` and
  `TestEveryStateChangingRouteIsRateLimited` (backend/router_test.go) fail if it skips the session or, being
  state-changing, the write rate limiter — unless it is added, with the reason, to the lists there — and
  `docs/api-routes.md` must be regenerated (`UPDATE_ROUTES=1 go test . -run TestRouteInventory`). Every handler
  that reads a request body bounds it with `http.MaxBytesReader` (a rule test enforces it). A new parser of outside
  text gets a `Fuzz*` test stating what it must never accept.
- **Add a test that fails if the property is lost**, and run `govulncheck`, `gosec -severity medium
  -confidence medium` and `npm audit` (the `Security` workflow does).
- **Documentation is part of the phase** — see "Documentation in every phase" below: update what the phase changes, and check it.

**Forwarded apps' own hosts (Roadmap Phase 170):** a name under `PORTFORWARD_DOMAIN` reaches only the proxy; Vinaire's
cookies are `__Host-` then; the rules are in [docs/agents/sensitive-paths.md](docs/agents/sensitive-paths.md) (binding).

## Enterprise hardening rules (Roadmap Phase 115)

Kept from the independent audit of 2026-11-30; each has a test that fails if it is lost.
- **A session's token goes only to the cluster that accepted it** — build a caller's config through `Manager.TokenForCluster` (or
  `resolveRESTConfig`/`callerConfig`), never straight from `sess.K8sToken`; another cluster gets `403` (not `401`: the UI signs out on 401).
- **A stream into a cluster re-asks for the right it was opened with** (Roadmap Phase 171, `internal/stream/rights.go`,
  `newStreamGuard`): every 10 s, a `SelfSubjectAccessReview` as the caller with exactly the verb, resource, subresource, namespace
  and name the API server authorized at open — no more, or working users are cut. "No" closes at once; three failed checks in a
  row close too (owner's decision of 2026-12-26). A new WebSocket or long request into a cluster names its rights.
- **A stream's context ends with its session** (`internal/stream/guard.go`: re-checked every 10 s; the terminal also has an idle and a
  maximum lifetime). A new long-lived socket uses the guard.
- **The shared-session limits are checked inside the version-checked write** (`KV.PutGuarded`); a new `KV` implementation must provide it.
- **A cluster without a CA is verified**, never silently skipped (`CLUSTER_ALLOW_INSECURE_TLS` is the one logged opt-out); the sealed
  registry is `enc:v2` (the name is authenticated data) and unsealed data is refused when a key is configured
  (`CLUSTER_STORE_ALLOW_PLAINTEXT_MIGRATION` is the one-time exception).
- **A Secret never leaves with `last-applied-configuration` or `managedFields`** (`redactSecret`, `apply.go`).
- **Prometheus/Alertmanager at a fixed URL are read only after a `SelfSubjectAccessReview` as the caller** for `metrics.vinaire.io` `get`.
- **Provisioning**: the k3s installer and CNI manifests are verified by a pinned sha256 before they run; the SSH host-key probe is secure-
  transport only, port 22 or `PROVISION_SSH_PORTS`, rate-limited, one generic error; `sudo -n true` decides whether the password is sent.
- **Supply chain**: base images by digest, every `uses:` by commit SHA, `permissions: contents: read` on each workflow.
- CORS is off by default (`CORS_ALLOWED_ORIGINS` empty); an empty list must never reach the CORS middleware (it would mean `*`).

## Phase 116 rules (audit of 2026-12-10)

- **Settings are reconciled from the sealed Secret** (`internal/api/configsync.go` with the halves in `internal/api/clusteradmin/reconcile.go` and `internal/api/signin/reconcile.go`, `gitops.Manager.Sync`): the registry, Keycloak sign-in and GitOps sources are re-read every `CONFIG_SYNC_INTERVAL` on every replica. A change handler persists first (version-checked read-modify-write: `clusters.UpdateRegistry`/`UpdateDocument`) and the loop applies; an unreadable Secret keeps the last state; a cluster with `Removable=false` is never touched. A new piece of runtime configuration joins this loop.
- **`AUTH_ALLOW_INSECURE_TOKEN_LOGIN` relaxes token sign-in only**; `requireSecureTransport` never reads it. Don't widen it.
- **`/readyz` is the one probe that uses Vinaire's own identity** (`GET /version`, no data returned). Nothing else may.
- **A session renewal goes through `KV.ReplaceGuarded`** (size limits, never re-creates a key).
- **`/proxy/` writes are `Origin`-checked**, and so are protocol upgrades (WebSocket), like writes (`null` only without `SameSite=None`); don't exempt the path again. The pod's `Access-Control-Allow-Credentials` is stripped.
- **The Release workflow's `gate` job is not bypassed**; Helm in any workflow job comes from `install-tools.sh`; no `npm install` in workflows.

## Phase 117 rules (audit of 2026-12-11)

- **The token sign-in policy is the saved document's, independent of the OIDC client** (`Manager.SetTokenLoginPolicy`); an unreadable or unparsable document keeps the last policy. `AUTH_BREAK_GLASS_TOKEN_LOGIN` is the only way round it and, like the other switch, `requireSecureTransport` never reads it.
- **A reconcile read never holds a shared lock**; a generation counter discards a read that a local write overtook (`clusterGen`, `gitops.Manager.gen`).
- **`CONFIG_MAX_STALENESS` stale means**: `/readyz` 503, new sign-ins 503, existing sessions untouched. A new piece of saved configuration must report fresh/not fresh in `ReconcileConfig`.

## Phase 118 rules (audit of 2026-12-11, v1.6.0)

- **An audit record names a person twice**: the display name (`Identity`, untrusted text) and the stable `Subject` (`Session.OwnerKey`) plus `KubernetesUser`. A new audit call site (`auditLog`, or `AuditBackground` with `audit.DetailSubject`/`DetailKubernetesUser` in the detail) must carry them; never use the display name as a key.
- **A cluster whose saved credentials could not be applied is dropped on that replica after `CONFIG_MAX_STALENESS`** (`enforceRevokeBound`), only that cluster, and only when the limit is on; with several replicas the limit is `auto` unless set. Readiness is not authorization.
- **`oidc.extraScopes` / `OIDC_EXTRA_SCOPES`** (Phase 127, direct OIDC): extra scopes (e.g. `groups` for Dex/Okta) added to the sign-in request, each validated (`ParseExtraScopes`, `FuzzParseExtraScopes`), operator configuration only, never a request.
- **`oidc.usernameClaim` / `OIDC_USERNAME_CLAIM` and `oidc.offlineAccess` / `OIDC_OFFLINE_ACCESS`** (direct OIDC): the name is display and audit only, cleaned and bounded (`UsernameFromClaims`); `offline_access` is asked for only when switched on.
- **`/metrics` lives only on the `METRICS_ADDR` listener** (never the main port, never a session, `GET` only). A metric label comes only from a fixed enum or the matched route pattern — never request data — and each metric keeps its label-set cap. The authn hooks receive fixed words only.
- **A release needs a passed `Full verification passed` run for its exact commit** (`.github/scripts/verify-gate.sh`); the image is built once and signed, attested and verified by its pushed digest.

## Phase 121 rules (audit of 2026-12-13)

- **A stream is bound to the registry entry it was opened on** (`internal/stream/guard.go` `streamCheck`; the entry comes from `clientsetAndEntryFor`/`restConfigFor`, never looked up again). A new long-lived stream uses it.
- **Every Kubernetes client Vinaire builds for a cluster goes through `internal/kubeclient.Apply`** (client-go's 5 requests/s default made Vinaire a bottleneck; found by `cmd/vinaire-loadtest`). A new place that builds a `rest.Config` calls it.
- **A span or a metric label never carries a URL, query, header, cookie, token or body** (`internal/tracing`): the matched route pattern only. Tracing stays off unless the operator turns it on.
- **The audit file is a hash chain** (Roadmap Phase 123, `internal/audit/chain.go`): every record goes through `Logger.Write`, which numbers and chains it under one lock; a new audit sink must not write records around it. `Hash` stays the last field of `Entry`. `AUDIT_CHAIN_KEY` is never logged or returned.
- Phases 0–100 of the roadmap live in `ROADMAP-archive.md`; "ROADMAP.md Phase N" with N ≤ 100 means that file.

## Goroutines (audit 13, W-2)

- **A panic outside a request's own goroutine ends the process**, so every goroutine, every `DoChan` function and every
  `AfterFunc` callback recovers: `safego.Go`, or `defer safego.Recover(place)`, or a recover of its own that calls
  `safego.Report` and still does what its waiters need (sends on the channel, closes it, fails the job, ends the stream).
  `TestEveryGoroutineRecoversAPanic` holds it. The panic value is never logged, returned or stored.
- **A request's own panic** is recovered by `safego.Recoverer` in the router; chi's `middleware.Recoverer` prints the value
  and is not used.

## Performance rules (Phase 140)

- **A cache of cluster data is keyed by the credential it was read with and expires** (`internal/api/searchcache.go`, 10 s); it is never
  filled with Vinaire's own identity and never keeps an error. A new cache, or serving anything beyond the two exceptions
  above from the shared informers to a caller, is a decision to raise first.
- **A live update is never dropped silently** (Phase 144, `internal/stream/pump.go`): a loss marks the connection, which is sent
  one `resync` (at most per 10 s) so the page fetches its list again. A new consumer of the stream handles `resync`.
- **One person holds at most `searchFillPerPerson` of the search's list slots**, and a search that is out of time
  names the kinds it didn't look through (`X-Search-Skipped`) instead of passing a part for the whole.
- **No question per node, namespace or object** where one list answers it (`capacity` and `nodes` each made one call per node).
- A load-test figure is quoted with its hardware. "Not slower" is judged against `scripts/perf/baseline-ref` built and run on the same
  runner; move that file only in a reviewed change.

## Phase 137 rules (CI and supply chain)

- **Coverage and mutation numbers are ratchets** (`.github/coverage-baseline.json`, `.github/mutation-thresholds.env`): take them
  from a CI run; lowering one is argued for in the pull request.
- **A release attaches signed CI evidence** (`.github/scripts/ci-evidence.sh`, collected by the gate, before anything is built).
- **`deploy/policy/` names the Release workflow exactly** as the only signer; renaming that workflow changes the policy too.

## Documentation in every phase

A phase is not finished until what it changed is written down where a person will look — in the **same branch**, not
"later". A sentence that was true when written and is not
revisited when the code moves is the failure this prevents (history: [docs/decisions.md](docs/decisions.md)). So, in every phase:

1. **Decide what changed for a reader** and update each place that says it — only those the phase touches, but all of them:
   - `README.md` **and** `README.ru.md` — install, upgrade, roles, sign-in, anything an operator types;
   - `docs/security.md` + `security.ru.md` — a new verified property (with the test that keeps it true) or a residual risk,
     including a gap you knowingly leave; `docs/threat-model.md` — a new threat and its control;
     `docs/security-review.md` + `.ru.md` — a new critical path, a new automatic check;
   - the in-app help (`frontend/src/app/(shell)/settings/HelpGuides.tsx`, `settings/help/`): the Russian text **and** its
     English entry in `lib/i18n/dict/en.json` (`npm run check:i18n` fails without it);
   - `charts/vinaire/values.yaml` comments (and its copy `files/defaults.yaml`), `charts/vinaire/examples/`;
   - `docs/decisions.md` — a decision of the owner and why; `docs/releasing.md` + `.ru.md` — anything about making a release;
   - `CHANGELOG.md` `[Unreleased]` — everything a user or operator can notice; `ROADMAP.md` — the phase's "done" note, with
     what was **not** verified and any decision left to the owner; this file — a new rule, a new write path.
   If nothing needs updating, say so in the phase's closing note ("docs: unchanged, because …"). Silence is how drift starts.
2. **Check what you wrote, don't trust it.**
   - Run the mechanical checks: `go test . -run TestDocs` in `backend/` (every link resolves, every chart value and environment
     variable the docs name exists), `npm run check:i18n`, `npm run check:keycloak-theme`, and `UPDATE_ROUTES=1 go test . -run
     TestRouteInventory` when routes changed.
   - Then **read** the docs the phase touched against the code: each command copy-pasted from the README must be a real
     command, each value a real key, each default the real default. Run the command when it is cheap to (a `helm template`, a
     `kubectl create …` in a scratch cluster).
   - Don't write a number a test could change (how many fuzz targets, handlers, routes) unless you just counted it; prefer
     wording without one. When a claim can't be checked in this session, say "not verified" in the doc, not nothing.
3. **Keep the mirrors together.** Every Russian/English pair (`README`, `security`, `security-review`, `releasing`) changes in
   the same commit; a translation that lags is a discrepancy.
4. **A docs audit before every release:** read the README's quick start and upgrade notes against the chart that is about to
   be released, and re-run the mechanical checks (docs/releasing.md).

## Security checks (Phase 54, light) — read-only

`GET /api/v1/security/checks` (`internal/api/securitychecks.go`, engine in `internal/securitychecks`)
lists pods, services, ingresses, network policies, quotas, roles and bindings **as the caller** and
evaluates a fixed list of checks over that snapshot. It writes nothing and must stay that way: a
kube-bench-style scan needs a privileged Job on every node and is a deliberate decision of its own
(declined for now). A kind the caller can't list makes the checks that need it `unknown` — never
"pass". A new check is a function over `Snapshot` plus a test; don't add a code path that reads with
Vinaire's own identity.

**"This installation" group (Roadmap Phase 86, `internal/securitychecks/installation.go`, `Handler.addInstallation`):** the same
list also warns about how Vinaire itself was set up — sign-in off, a development-only switch on, an unencrypted cluster registry,
`cookie.secure=false`, Keycloak over plain http, audit log not on a volume, sessions in memory, no NetworkPolicy. It reads **no
cluster**: the facts are this process's own settings plus two informational variables the chart sets (`INSTALL_AUDIT_PERSISTENT`,
`INSTALL_NETWORK_POLICY` — they change nothing); a fact that isn't known is `unknown`, never `pass`. It only warns: no default is
changed, nothing blocks, nothing is written. A new check is a `Check` in that file plus a case in `installation_test.go`.

## Port-forward, SSH provisioning, node terminal

The three ways Vinaire reaches into a pod or a machine. Their rules are in
[docs/agents/sensitive-paths.md](docs/agents/sensitive-paths.md) — **binding; read it before you touch**
`internal/api/portforward.go`, `internal/k8s/portforward.go`, `internal/provision`, `internal/api/nodes/provision.go`,
`internal/stream/provision.go`, `internal/stream/node_terminal.go`, `internal/api/nodes/terminal.go`.

## Authentication (Phase 10) and multi-cluster (Phase 11)

How sign-in and the cluster registry work: [docs/agents/authentication.md](docs/agents/authentication.md) (binding), with
an example of the RBAC a person needs in [docs/agents/clusterrole-example.md](docs/agents/clusterrole-example.md).
The rule that governs both:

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

## Rendering model

The frontend uses Next.js purely as a build tool, not a runtime server.
`next build` runs with `output: "export"`, which renders every page once,
at build time, into static HTML/JS/CSS files under `/frontend/out`. At
runtime, Next.js never runs as a server — not in dev-via-Docker, and
especially not in the single combined production image (Phase 10's second
half): the Go backend serves that `out/` directory as-is
(`backend/static.go`'s `http.FileServer`-based handler, mounted only when
`STATIC_DIR` is set) from the same port as the API. All dynamic
content loads client-side, via `fetch`/WebSocket calls to the Go backend —
Go never does HTML templating or rendering; it only ever serves static
files, answers JSON/WebSocket on `/api/*`, or (Phase 26) reverse-proxies
an authenticated pod port under `/proxy/*`. `next dev` is the one
exception: local development still runs a normal Next.js dev server with
hot reload, exactly as before — `output: "export"`'s constraints (no
Route Handlers with server logic, no Middleware, no Server Actions, no
`next/image` without a custom loader) only bind at `next build` time. This
is also why dynamic routes like a pod's `[namespace]/[name]` don't exist
as Next.js route segments — a static export can't pre-render a path for a
resource name it doesn't know at build time — these pages instead read
`?namespace=&name=` query params client-side.

## Repository structure

See [docs/agents/repository-structure.md](docs/agents/repository-structure.md).

## Conventions

### Commits and pull requests

- **Do not add a `Co-Authored-By: Claude …` trailer to a commit message** (owner's rule, 2026-12-11). The line `🤖 Generated with [Claude Code](https://claude.com/claude-code)` at the end of a pull request description may stay.

### Go (`/backend`)

- Format with `gofmt` (tabs, standard Go style) before committing.
- Lint with [`golangci-lint`](https://golangci-lint.run/) if available
  locally (`golangci-lint run ./...`); CI runs `go build` + `go vet` at
  minimum.
- `internal/k8s` stays read-only except the exact Phase 9 write actions
  already covered by the core rule above — don't add another write verb
  there without raising it first. New listers go there; new routes get
  wired up in `main.go`.
- Errors are wrapped with context (`fmt.Errorf("...: %w", err)`), not
  swallowed.

### Frontend (`/frontend`)

- Lint with ESLint (`npm run lint`), format with Prettier
  (`npm run format` / `npm run format:check`).
- Tailwind CSS for styling; theme tokens (background, surface, border,
  foreground, muted, accent) are defined in `src/app/globals.css` — reuse
  them instead of hardcoding colors.
- Dark is the default theme; a light theme and a ☀ / Auto / ☾ switch exist
  (Roadmap Phase 56). Every colour comes from a token in `globals.css` (one set of values
  for each theme) — no hex/rgb in components; `npm run check:theme` fails on one, and
  on a text colour below WCAG AA (4.5:1) on its surface. Colours that a canvas needs
  (xterm) live in `src/lib/theme.ts`. The theme is a cookie, set on `<html data-theme>`
  by `public/theme-init.js` before first paint.
- Fonts are wired through `next/font` in `src/app/layout.tsx`
  (`--font-sans` = IBM Plex Sans, `--font-mono` = JetBrains Mono). Use the
  Tailwind `font-sans` / `font-mono` utilities rather than importing fonts
  elsewhere.
- `frontend/AGENTS.md` and `frontend/CLAUDE.md` are auto-generated/managed by
  the Next.js CLI (`next dev` regenerates them) — leave them as-is.
- **Known local issue:** Next.js 16's Turbopack compiler currently panics on
  this Windows dev machine while processing `globals.css`. `dev` and `build`
  scripts in `package.json` are pinned to `--webpack` as a workaround. If you
  hit a Turbopack panic mentioning `evaluate_webpack_loader` or "node process
  exited before we could connect to it", that's this issue — don't spend time
  debugging the CSS, just confirm the `--webpack` flag is still in place.
- **No server-side Node code at runtime** (the frontend is a static export, the OIDC exchange is in Go). Before
  reintroducing any (an API route, middleware) read "Proxifier" in [docs/decisions.md](docs/decisions.md): on this dev
  machine it breaks Node's outbound TCP connections, even to `localhost`.

## Running tests / checks

```bash
# Backend
cd backend
go build ./...
go vet ./...
gofmt -l .          # should print nothing
golangci-lint run ./...   # if installed

# Frontend
cd frontend
npm run lint
npm run format:check
npm run build
```

`npm run test:components` in `frontend/` runs the component tests (Vitest + Testing Library, `src/tests/`): a screen that deletes, restarts, ends a session, reveals or runs something gets one that fails if it does so without being asked. `npm run lint` allows no warnings, `npm run check:bundle` (after a build) holds the export to the size budget in `scripts/check-bundle.mjs` — raising it is a reviewed choice — and `e2e/a11y.spec.ts` runs axe-core over the main screens.
`npm run test:unit` in `frontend/` runs the unit tests of the pure logic in `src/lib/*.test.ts` (Node's own test runner with type stripping; keep such logic free of
the `@/` alias and of React so it can be tested). `go test ./...` in `backend/` runs the unit tests, the route and codebase rule tests, the documentation checks (`TestDocs…`) and the seeds
of every fuzz target; the fuzz targets themselves run in the `Security` workflow. Roadmap Phase 23 added a real integration/e2e suite, run against an
actual disposable cluster rather than mocked client-go:

```bash
# Backend integration tests (needs a real cluster + a running backend —
# see .github/workflows/ci.yml's `integration` job, or run
# backend/integration/testdata/manifests.yaml + `go run .` locally first)
cd backend
go test -tags=integration -count=1 ./integration/...

# Frontend e2e (needs E2E_TOKEN — a real ServiceAccount token — and
# E2E_BASE_URL pointed at a running frontend/backend pair)
cd frontend
npm run test:e2e
```

Both are excluded from the fast `go build`/`go vet`/`npm run build` path
above (the integration tests sit behind a `go:build integration` tag; the
e2e test skips itself when `E2E_TOKEN` is unset) and only run in CI on
pull requests into main, not every push — they need a real k3d cluster,
which is noticeably slower than the lint/build jobs. A test goes in the phase
that adds the feature, not later.

## Git module path

The Go module is `github.com/f1nn17/vinaire/backend`. If the actual GitHub
org/repo location changes, update `go.mod`'s module line and all internal
import paths together in one commit.
