# Vinaire — security review package

**English** · [Русский](./security-review.ru.md)

For whoever reviews or pen-tests Vinaire before it is reachable outside a trusted network
(Roadmap Phase 50). Scanners (govulncheck, gosec, npm audit, gitleaks, Trivy, ZAP) are already
in CI; they do not find *logic* flaws — a wrong permission check, an identity mix-up, a missing
gate. This document points a human at the places where such a flaw would matter most, says
what is already proven by tests so the time goes elsewhere, and says what is out of scope.

Read [security.md](./security.md) first (threat model, verified properties, residual risks), then
[AGENTS.md](../AGENTS.md) (the rules every change is held to) and [api-routes.md](./api-routes.md)
(every HTTP route, generated from the router).

## 1. What Vinaire is, in one paragraph

A web UI in front of Kubernetes clusters. A Go backend (chi, client-go) serves a static
Next.js export and a JSON/WebSocket API. Almost every call runs **as the signed-in user**: their
Kubernetes token (a pasted ServiceAccount token, a short-lived ServiceAccount token Vinaire obtained for a person who signed in through Keycloak, or — only when the API server trusts the issuer — an OIDC ID token) sits server-side behind an
opaque, HttpOnly session cookie and is used for the call, so the cluster's RBAC — not Vinaire —
decides. Vinaire holds credentials of the clusters registered in it (sealed at rest) and has a few
actions that run with its **own** identity (live-update informers, its own settings, background
GitOps).

## 2. Trust boundaries

```mermaid
flowchart LR
  B[Browser] -- "HTTPS, session cookie" --> V[Vinaire backend]
  V -- "caller's token" --> K[(Kubernetes API of a cluster)]
  V -- "own identity: informers, own Secrets" --> K
  V -- "SSH, one job, credentials in memory" --> N[Server being provisioned]
  V -- "OIDC: discovery, code exchange" --> KC[Keycloak]
  V -- "own identity at sign-in: one ServiceAccount + a short-lived token per person, in the users namespace only" --> K
  V -- "Admin REST, once" --> KC
  V -- "Transit wrap/unwrap at start" --> VA[Vault / OpenBao]
  V -- "guarded client: https only" --> H[Helm repos, OCI registries, git]
  V -- "seals / opens" --> S[(Secret or file: registry, settings, sessions)]
```

Untrusted: the browser and everything it sends; **all data read from clusters** (names, labels,
log lines — rendered as text only); Helm repositories, registries and git repositories; a
Keycloak URL typed into the wizard. Trusted (operator configuration): environment variables, the
chart's values, the key provider's address.

## 3. Critical paths — where to spend the time

For each: the code, the property to try to break, and what the tests already prove.

| Path | Code | Try to break | Already proven |
|---|---|---|---|
| **Sign-in and sessions** | `internal/authn` | log in as someone else; keep a session after logout/expiry/revoke; fixation; brute-force; read another session; confuse token and OIDC modes; the run-time Keycloak switch | session id entropy and rotation, cookie flags, throttle, 12 h cap, shared store holds no readable token or id, revoke reaches all replicas, a revoke no Redis replica confirmed is never reported as done, token login can't be switched off while OIDC is off |
| **Identity broker (Keycloak sign-in by ServiceAccount)** | `internal/oidcbroker`, `internal/authn/oidc.go`, chart `templates/users-namespace.yaml` | get more than the person has: reuse another person's account, make Vinaire create a binding or a role, mint a token outside the users namespace, read a Secret with the broker's Role | the broker creates ServiceAccounts and tokens only and never a binding (`TestFirstSignInCreatesAnAccountWithNoRightsAndATokenForIt`); a same-named account that is not ours is never adopted; the chart's Role is shown on a real cluster to stop at its namespace (`integration/broker_test.go`); deleting an account ends its tokens in seconds; an http Keycloak can't be paired with the API-server mode. The identity is issuer + subject (the same subject under two issuers is two accounts); accounts made before that are claimed once, only for the issuer pinned at the first start (`TestALegacyAccountIsNeverClaimedByAnotherIssuer`). **Known limit:** whoever administers Keycloak can create a user with a chosen subject — the issuer is trusted |
| **Authentication coverage** | `backend/router.go` | find a route that answers without a session | `TestEveryRouteNeedsASessionExceptTheSignInFlow` walks the router; the six public routes are named with reasons |
| **Per-user authorization** | `internal/api/*`, `internal/stream/authz.go` | read or change what the caller's RBAC forbids; reach a cluster with Vinaire's identity instead of theirs | handlers use the caller's `rest.Config`; the live stream is filtered per event; the "caller's token, never the backend's" tests |
| **Lists and names from the informers** | `internal/api/podlist.go`, `internal/api/search.go`, `internal/stream/podcache.go` | see a pod or a name the caller may not list; keep seeing it after losing the right; get a Secret or ConfigMap into the cache | a review as the caller first, only the two readers (`TestPodCacheHasOneReader`, `TestNameCacheHasOneReader`), the watched kinds only (`TestSearchAddsNoInformer`), `security.md` #60 |
| **Exec / terminal** | `internal/stream/exec.go` | open a shell without `pods/exec`; keep one after logout or after the right is taken away (`internal/stream/rights.go`, also logs and port-forward); bypass the origin check | start **and** end are audited; origin check on every WebSocket (a test fails the build otherwise) |
| **Secret reveal** | `internal/api/secrets.go` | read a value without the audited endpoint; skip the audit | values only via `reveal`, as the caller, audited; list endpoints return metadata only |
| **YAML apply** | `internal/api/apply.go`, `internal/k8s/apply.go` | write something the caller isn't allowed to; apply two documents; smuggle a Secret placeholder; skip the dry-run/resourceVersion check | exactly one document, size cap, strict fields, dry-run first, 409 on a stale resourceVersion; `FuzzParseSingleManifest` |
| **SSH provisioning** | `internal/provision`, `internal/api/nodes/provision.go` | get a command executed that the user didn't type; reach loopback/metadata; leak a credential; skip host-key pinning | strict patterns + single-quoting (`FuzzShQuote`, `FuzzProvisionValidators`), `ValidateTarget`, host-key pinning, `Secret` redaction, the canary test |
| **Registry / key storage** | `internal/clusters` | open the store without the key; swap or downgrade it; find a credential in a log or response | AES-256-GCM, key rotation, key provider (wrapped key only, fail-closed), canary test, `FuzzParseKubeconfig` |
| **Keycloak wizard** | `internal/keycloak`, `internal/api/signin` | make Vinaire talk to an internal address; lock everyone out; read the client secret or admin password back | guarded client, `auth.vinaire.io` gate, unencrypted store refused, secrets never returned, `FuzzParamsValidate` |
| **Helm install** | `internal/helm`, `internal/api/catalog` | install something with more rights than the caller; name a repository/URL in a request; skip the digest check | caller's `rest.Config`, repositories only from configuration, sha256 verified, preflight |
| **GitOps (native)** | `internal/gitops` | apply as Vinaire instead of the supplied ServiceAccount; leak the tokens; read outside the source path | per-source ServiceAccount token, sealed, `netguard`, in-memory git |
| **Port-forward proxy** | `internal/api/portforward.go` | reach a pod the caller can't; get the session cookie to a pod; script on Vinaire's origin | caller's identity, CSP `sandbox`, cookies not forwarded, `FuzzParseProxyTarget`; writes and protocol upgrades (WebSocket) under `/proxy/` are `Origin`-checked (`null` only without `SameSite=None`); the pod's `Access-Control-Allow-Credentials` is removed, and connections into the pod are closed with the request. **Known limit:** the proxy shares Vinaire's origin — moving it to its own is left to the owner |
| **Forwarded apps' own hosts** | `internal/forwardhost`, `internal/api/portforward_hosts.go`, `internal/authn/forwards.go` | reach the API or UI from an app's host; redeem a code twice or for another host; plant or shadow Vinaire's cookie; drive one app from another | `Host`-only split, single-use bound code, `__Host-` cookies, fetch-metadata/`Origin` rule, `Set-Cookie` filter, `FuzzClassify`, `FuzzFilterSetCookie` ([ADR](./adr/port-forward-hosts.md)) |
| **Web security** | `backend/security_headers.go`, `internal/api/origin.go`, frontend | XSS from cluster data; CSRF; clickjacking; CSP bypass | CSP by hash, origin guard on every state-changing route and WebSocket, ESLint bans HTML sinks, browser checks in CI |
| **Multi-replica** | `internal/authn/shared.go`, `internal/leader`, `internal/api/configsync.go`, `internal/clusters/store*.go` | forge or replay a session via the shared Secret; make two replicas apply at once; change a setting on one replica and find it unchanged (or wrongly reverted) on another; lose a registry write to a concurrent one; make an unreadable Secret open or close sign-in | sealed + hashed keys, leader Lease; settings reconciled from the sealed Secret every `CONFIG_SYNC_INTERVAL` and written by version-checked read-modify-write (`TestConcurrentRegistryAddsAreAllKept`, `TestTokenLoginAndKeycloakSwitchedOffOnOneReplicaAreOffOnTheOtherToo`, `TestAnUnreadableSettingsStoreKeepsTheSignInRunning`); a renewal that doesn't fit the Secret fails closed (`TestARenewalThatWouldPassTheSecretsBudgetIsRefusedAndTheOldStateStays`). **Tested on a fake clientset** — the conflict path by an injected reactor, not against a real API server |
| **Probes** | `backend/readiness.go` | learn more than "ready / not ready" from `/readyz`; make it a way to reach the cluster with Vinaire's identity; slow the pod by hammering it | public like `/healthz`, a generic 503 body, 2 s cap and 3 s cache (`TestReadyzDoesNotWaitForAHangingCheck`); the only call is `GET /version` |
| **Metrics listener** | `internal/metrics`, `backend/main.go` | reach `/metrics` from outside; make a request value a label; blow up cardinality; use the listener for anything but `GET /metrics` | separate port (startup refuses the main port), fixed label values or route pattern, 256-set cap, `FuzzNoRequestDataBecomesALabel`; **unauthenticated by design** — restrict by NetworkPolicy |
| **Release pipeline** | `.github/workflows/release.yml` | publish from a commit whose checks failed or that isn't on `main`; push an image before it is scanned; run an unpinned tool | `gate` job, Trivy before push, pinned Helm and Keycloak (`TestReleaseWorkflowIsGatedAndScansBeforePush`, `TestWorkflowJobsThatUseHelmInstallThePinnedOne`). **Not yet seen on a real release by an outsider** |

## 4. What is checked automatically (so a reviewer needn't repeat it)

* **Every route needs a session** except the named sign-in routes, **every state-changing route is
  rate limited** except the named ones (`backend/router_test.go`); `docs/api-routes.md` is regenerated
  from the router and a test fails when it is stale.
* **Every request body is size-limited** (`TestEveryRequestBodyIsSizeLimited`).
* **Codebase rules** (`backend/codebase_rules_test.go`): no `InsecureIgnoreHostKey`, TLS verification
  skipped only in three reviewed places, WebSocket origin checks, and more.
* **Goroutines** (`backend/goroutine_rules_test.go`): a function run on a goroutine of Vinaire's must recover a panic, or be
  listed with the reason.
* **Fuzzing** (Security workflow, 30 s per target on every run; seeds run on every build):
  kubeconfig parsing, cluster server URLs, token/key parsing, single-document YAML, proxy targets,
  node label/taint and RBAC-binding validation, shell quoting and the SSH-install validators, the
  metrics-stack options (YAML injection), the Keycloak parameters, the backup configuration, upgrade tags, pod diagnosis, account names and the egress allow-list (`FuzzParseAllowlist`).
* **Race detector:** the Security workflow runs `go test -race` on the authn, clusters, stream, gitops and api packages. It
  cannot run on every developer machine (it needs a C compiler), so CI is the only place it is seen.
* **The chart's refusals** (`backend/chart_render_test.go`) render the chart with the Helm SDK: `authMode: disabled` on an exposed install is refused, plain-http token sign-in is off unless asked.
* **Canary test:** a marker placed in every credential-carrying field never reaches a log or an
  error response.
* **Supply chain:** SBOM (CycloneDX) for the repository on every run and for each released image;
  released images are signed with cosign (keyless) with a provenance attestation
  (`.github/workflows/release.yml`); every workflow pins every action by commit and installs its tools at pinned versions with checked hashes (`.github/tool-versions.env`; `TestWorkflowsInstallNothingUnpinned`, `TestWorkflowActionsArePinnedByCommitAndLeastPrivilege`).
* **Coverage and mutation:** coverage may not drop by more than 0.5 points (CI), with a minimum of its own for each of `api`,
  `authn`, `clusters`, `gitops`, `oidcbroker` and `stream`; `authn`, `oidcbroker`, `stream` and `provision` are mutation-tested
  weekly (`mutation.yml`). **CodeQL** and **OpenSSF Scorecard** report to the Security tab.
* **Node terminal end to end** (`scripts/e2e-node-terminal.sh`): a real sshd on a k3d node, token sign-in.
* **Resilience drills** (on pull requests): revocation against a Redis failover, a primary cut off from Sentinel, the failed-login
  count over two pods (`ha-redis`), the age of the pod list after a cut or a lost right (`ha-chaos`); weekly, recovery with a local
  and a Vault-wrapped key (`recovery.yml`). The drills report figures; they assert bounds, not that nothing is lost.
* **Release evidence and admission:** a signed archive of job results and coverage on each release (`ci-evidence.sh`), checked
  against the tag's commit by `scripts/verify-release.sh` (`TestVerifyReleaseChecksTheCIEvidence`); an example
  policy admitting only the signed image (`deploy/policy/`, checked weekly).

## 5. What is *not* covered — please look here

* **Authorization is delegated to Kubernetes.** A correct Vinaire cannot tell that a ClusterRole is too
  generous. Review the roles the chart ships (`charts/vinaire/templates/clusterrole.yaml`).
* **The browser side beyond the CSP/XSS checks:** a manual pass over `dangerouslySetInnerHTML`-free rendering
  of cluster data, the Monaco/xterm integrations and the `postMessage`-free design.
* **Race conditions and logic across handlers:** session creation vs. revocation; the order of the
  token/OIDC switch; the registry's read-modify-write (now version-checked, but exercised only against a fake
  clientset); the apply dry-run → write gap.
* **Known gaps left to the owner (Phase 116):** the failed-login limiter is per replica, not shared; `/proxy/` shares
  Vinaire's origin; there are no Prometheus metrics of Vinaire's own; there is no load test; `/readyz`'s "snapshot older than
  `SESSION_STALE_LIMIT`" case has no test of its own; `scripts/chaos-ha.sh` does not yet drill the settings sync.
* **Denial of service:** per-identity write limits exist; the read side, WebSocket counts and the
  informer fan-out have caps but have not been load-tested.
* **The deployment around it:** ingress, TLS, NetworkPolicy enforcement by the CNI (the policy renders and is
  accepted, enforcement was not verified), Vault/KMS policy, who can read Vinaire's namespace.

## 6. Running everything yourself

```bash
cd backend
go build ./... && go vet ./... && go test ./...                 # includes the route and rule tests
gosec -severity medium -confidence medium ./...
govulncheck ./...
go test ./internal/clusters -run '^$' -fuzz FuzzParseKubeconfig -fuzztime 2m   # any Fuzz* target
UPDATE_ROUTES=1 go test . -run TestRouteInventory                              # regenerate docs/api-routes.md
cd ../frontend && npm run lint && npm run check:i18n && npm audit
```

A disposable cluster for dynamic testing: `k3d cluster create vinaire-sec` and the chart's
`examples/values-local.yaml`; `keycloak/docker-compose.yml` gives a Keycloak to exercise the wizard.
Do not point tests at a cluster that holds anything you care about: Vinaire can restart, scale and delete
what the token it is given may.

## 7. Reporting

Please send, for each finding: the route or file, the steps to reproduce, the identity used (which RBAC),
the impact in terms of the properties in [security.md](./security.md), and a suggested fix if you have one.
Findings that are accepted as residual risks go into the "Known residual risks" list there; the rest become
issues with a regression test.
