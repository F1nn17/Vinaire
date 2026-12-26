# Vinaire — threat model

Material for an independent review of authorisation and sessions (Roadmap Phase 78). It states what is
protected, who may attack it, where the trust boundaries are, and which control answers which threat — each
with the place in the code and the test that keeps it true. [security.md](./security.md) holds the verified
properties and the residual risks; [api-routes.md](./api-routes.md) is the generated list of every route.
The rules a change must keep are the checklist in [AGENTS.md](../AGENTS.md).

## What is protected

| Asset | Why it matters |
|---|---|
| The Kubernetes bearer token of a signed-in user (held in a server-side session) | It is the user's whole authority over their clusters. |
| The cluster registry: server URLs and credentials of every registered cluster | One store holds the means to reach many clusters. |
| Vinaire's own keys: the registry's data key, the OIDC client secret, GitOps tokens | They unseal the above. |
| Secret values of browsed clusters | Only the audited `reveal` returns them. |
| The data of applications Vinaire installs and backs up | Dumps are copies of a database. |
| The audit log | The record of who did what. |

## Actors

- **Anonymous network client** — can reach the listener, nothing more.
- **Signed-in user** — a real Kubernetes identity; may do exactly what the cluster's RBAC allows them.
- **Malicious or compromised user** — tries to exceed their RBAC through Vinaire (confused deputy).
- **Malicious web page** — in a signed-in user's browser; tries CSRF, cross-origin WebSocket, framing.
- **Hostile cluster data** — names, labels, annotations, events, logs and chart text written by anyone with
  write access to a browsed cluster; rendered in Vinaire's UI and parsed by its backend.
- **Hostile remote content** — chart repositories, registries, git hosts, icons, Keycloak responses.
- **Operator** — configures Vinaire (environment, chart values, catalog, backup targets); trusted, but a typo
  must not become a hole.
- **Compromised Vinaire pod** — the assumed worst case the design limits.

## Trust boundaries

1. Browser ⇄ Vinaire: cookie session, CSP, `OriginGuard`, rate limits.
2. Vinaire ⇄ browsed cluster: **always the caller's own `rest.Config`** (`resolveRESTConfig`); Vinaire's own
   identity only for the documented informers and its own namespace (and pod lists and searched names answered from the
   informers after an access review as the caller).
3. Vinaire ⇄ outside world (Helm repositories, OCI, git, registries, icons, S3 endpoints, Keycloak): one guarded
   HTTP client (`internal/netguard`); targets come from operator configuration, never from a request.
4. Vinaire ⇄ nodes over SSH: host key pinned, credentials in memory only.
5. Pods Vinaire starts (dump, restore, install helpers) ⇄ the instance's Secret: referenced, never read.

## Threats and controls

| Threat | Control | Where | Kept true by |
|---|---|---|---|
| Use Vinaire to do more than the user's RBAC allows | Every call uses the caller's identity; no app-level permission layer to bypass | `resolveRESTConfig`, `callerConfig` | codebase rule tests; integration suite |
| A person sees pods out of the informer (read with Vinaire's identity) that they may not list, or keeps seeing them after losing the right | An access review as the caller before the cache is touched, for the same scope; error refuses; 10 s at most per credential, entry and namespace; only the resolved entry's cache, only while healthy | `internal/api/podlist.go`, `internal/api/search.go` (names only), `internal/stream/podcache.go` | `security.md` #60; `TestPodCacheHasOneReader`, `TestNameCacheHasOneReader` |
| Stolen / guessed session | 256-bit random id, `HttpOnly` `Secure` `SameSite=Strict`, new id at login, expiry, revocation list | `internal/authn` | `security.md` #6, #21 |
| CSRF, cross-origin WebSocket | Cross-origin or `null` `Origin` refused on state-changing routes; every upgrader checks origin; on an https site the `http` origin of the same host is refused too (security.md row 70) | `origin.go`, `originChecker`, `originrule` | `TestEveryStateChangingRouteIsRateLimited`, codebase rule tests |
| Brute force / write flood | Login throttle; per-identity write limiter on every state-changing route | `ratelimit.go`, `router.go` | `router_test.go` |
| Credential leak into logs, errors, audit | Credentials wrapped in types that print `[REDACTED]`; request logger records no body/query/headers | `Secret` types, `requestLogger` | canary test (`security_test.go`) |
| Escalation through role bindings | Kubernetes' own escalation check applies (calls are the caller's); Vinaire never creates a Role | `rbac_actions.go` | `rbac_actions_test.go` |
| Arbitrary code via a chart / YAML | Helm and apply run as the caller; the caller's RBAC bounds the result; preflight says what is missing first | `internal/helm`, `apply.go` | `security.md` #13 |
| SSRF through a repository, icon, registry, S3 or git URL | Operator-configured targets; guarded dialer (no loopback / link-local / multicast, checked on the connected address); https only | `internal/netguard`, `backup.Config.Validate` | `Fuzz*` of the parsers; `TestInsecureSkipVerifyOnlyWhereReviewed` |
| SSRF through a registered cluster's server name (resolving or rebound to the metadata address) | Guarded dialer on every connection to it, the upgraded ones (terminal, `du`, port-forward) included; through a proxy only the proxy's address is checked | `clusters.guardDial`, `internal/kubeclient` | `TestSPDYGoesThroughTheDialGuard`, `TestUpgradedConnectionsAreBuiltOnlyByKubeclient` |
| Command injection through a typed value | Fixed scripts and templates; values pass as validated environment variables or single-quoted parts | `internal/backup`, `internal/provision` | `FuzzRequestValues`, `FuzzPlanUpgradeTag`, `FuzzLoadConfig` |
| Backup / restore / upgrade used to reach another image or workload | The image is the instance's own; only the tag may change; label and image repository must agree; a restore never targets its own source; delete needs Vinaire's label | `internal/backup`, `internal/instances/upgrade.go` | `backup_test.go`, `upgrade_test.go`, integration lifecycle suite |
| Database password exposed by a dump Job | `secretKeyRef` only — Vinaire never reads the Secret; pod runs non-root, no escalation, no capabilities | `backup.PodSpec` | `TestPVCDumpUsesSecretRefsAndNoPlainPassword` |
| Hostile cluster text rendered as script | Cluster data is rendered as text; `dangerouslySetInnerHTML`, `innerHTML`, `eval`, web storage are lint errors; strict CSP | `frontend/eslint.config.mjs`, `security_headers.go` | lint; `security.md` #8, F1 |
| Hostile cluster text breaking a parser | Bounded parsers with fuzz tests stating what they must never accept | `Fuzz*` tests | `go test -fuzz` runs |
| Reading the audit log to learn others' activity | Right `get` on `audit.vinaire.io`, asked of the cluster as the caller | `audit_view.go` | `audit_view_test.go` |
| Changing Vinaire's own configuration without being allowed | `requireVinaireRight` first, as the caller; a test lists every gated handler | `vinaire_authz.go` | `codebase_rules_test.go` |
| Lockout by turning off sign-in | Token login cannot be disabled while OIDC is off | `internal/api/signin` | `internal/api/signin/handler_test.go` |
| Plain http used where it should not be (Keycloak, administrator's password) | https by default; http only when the operator sets `OIDC_ALLOW_HTTP_PRIVATE_NETWORK`, and then only to/from private-network addresses, decided on the connected address and the forwarding chain | `internal/netguard`, `internal/api/signin/keycloak.go` | `netguard_test.go`, `internal/api/signin/handler_test.go` |
| An OIDC sign-in used to obtain more than the person has | The credential is a ServiceAccount of the person's own in one namespace; Vinaire never creates a binding, so rights come only from RBAC an administrator set; an account not made by Vinaire for this subject is never reused | `internal/oidcbroker`, chart Role | `broker_test.go`, `integration/broker_test.go` |
| The same OIDC subject from a different Keycloak or realm reaching a person's account | The identity is issuer + subject; the issuer is verified by the OIDC library against the configured one; accounts from before are claimed once, only for the pinned issuer | `internal/oidcbroker` | `TestTheSameSubjectUnderTwoIssuersIsTwoPeople`, `TestALegacyAccountIsNeverClaimedByAnotherIssuer` |
| A person disabled (or signed out) at the identity provider keeps working | Short credential + renewal through the refresh token; the provider's refusal ends the session, an unreachable provider is tolerated for an hour only; deleting the account ends it too; each call of a renewal has its own deadline and the refresh token the provider rotated is always saved, so a slow provider does not end a session early | `internal/authn/renew.go` | `renew_test.go`, live run |
| Two people with the same display name (in different realms, or after a rename) see each other's background jobs | A job's owner is a hash of issuer + subject (of the token for a pasted one), never the name | `Session.OwnerKey` | `ownerkey_test.go` |
| A moving or hijacked CI tool runs in the build that signs releases | Tools are installed at pinned versions, binaries checked against a sha256 kept in the repository; no pipe-to-shell, no `@latest` | `.github/tool-versions.env`, `.github/scripts/install-tools.sh` | `TestWorkflowsInstallNothingUnpinned` |
| A weak setting nobody noticed (sign-in off, a development switch on, an unsealed registry…) | Settings → Security lists them with the reason and the chart value that changes them; unknown is never "pass" | `internal/securitychecks/installation.go` | `installation_test.go` |
| A client claims https with a forged `X-Forwarded-Proto` to get a credential accepted over plain http | The header is believed only when the connection comes from an address the operator listed (`trustedProxies`, empty by default; the last header entry is read; `/0` refused, wide ranges reported); a real TLS connection always counts | `internal/trustedproxy`, `requireSecureTransport` | `trustedproxy_test.go`, `FuzzParseTrustedProxies`, `internal/api/transport_test.go` |
| A click, an API call, a chart or a commit that shrinks or removes a StatefulSet destroys its data unnoticed (`whenScaled` / `whenDeleted: Delete`) | Delete, scale, YAML update, Helm upgrade/rollback/uninstall and "Sync now" are refused until confirmed; automatic native sync holds the StatefulSet; what cannot be checked is not applied. Argo CD's automatic sync is not covered | `internal/scaledown`, `internal/api`, `internal/helm/claims.go`, `internal/gitops` | `security.md` #72 |
| Two replicas renew one session at once and one presents a spent refresh token, which the provider treats as theft | A lease in the shared session Secret (taken with a version check, lapsing by itself): only the holder presents the refresh token, the others wait for its result; if the lease can't be taken nothing is rotated | `internal/authn/renew.go` (`renewCoordinated`), `shared.go`, `internal/clusters/sessions_kv.go` | `renew_shared_test.go` (two replicas on one store, a strict provider), `sessions_lease_test.go` |
| An http Keycloak that Kubernetes would refuse, silently leaving every call a 401 | The wizard refuses the API-server mode for an http Keycloak and does not print `--oidc-*` flags for it | `chooseIdentityMode` | `TestAnHTTPKeycloakIsNeverPaired…` |
| A setting changed on one replica (sign-in switched off, a cluster rotated or removed, a GitOps source deleted) still in force on another | Settings live in the sealed Secret; each change is a version-checked read-modify-write and every replica re-reads it every `CONFIG_SYNC_INTERVAL`; an unreadable Secret keeps the last state (never opens or closes sign-in by accident); entries from the environment are never touched | `internal/api/configsync.go` (and `clusteradmin/reconcile.go`, `signin/reconcile.go`), `clusters.UpdateRegistry`/`UpdateDocument`, `gitops.Manager.Sync` | `configsync_test.go` (`TestTokenLoginAndKeycloakSwitchedOffOnOneReplicaAreOffOnTheOtherToo`, `TestAnUnreadableSettingsStoreKeepsTheSignInRunning`), `TestConcurrentRegistryAddsAreAllKept` |
| A password sent over plain http because the whole server was told to relax | Token sign-in over http has its own opt-in (`AUTH_ALLOW_INSECURE_TOKEN_LOGIN`, off by default, logged, listed by the security check); every other credential-taking route still needs TLS and never reads it | `authn.Manager.AllowInsecureLogin`, `requireSecureTransport` | `TestTheTokenLoginSwitchDoesNotUnlockOtherCredentialRoutes`, `TestChartInsecureTokenLoginIsOffUnlessAsked` |
| An install exposed with no sign-in by a typo | The chart refuses `authMode: disabled` together with an Ingress or a non-ClusterIP Service unless `auth.iUnderstandNoAuthentication`; the backend logs an error at start | chart templates, `main.go` | `TestChartRefusesDisabledAuthOnAnExposedInstall` |
| A renewal that doesn't fit the shared Secret evicts or corrupts other sessions | The write is checked against the size limits inside the version-checked patch and fails closed: the session keeps its old credential and nothing is written; a key is never re-created | `KV.ReplaceGuarded`, `internal/authn/renew.go` | `TestARenewalThatWouldPassTheSecretsBudgetIsRefusedAndTheOldStateStays` |
| A page served through the pod proxy makes a state-changing call as the person | Writes under `/proxy/` are `Origin`-checked; the sandboxed page's `null` origin is accepted only when the cookie is not `SameSite=None` (the chart schema forbids that without `cookie.allowSameSiteNone`) and never from a `same-site` page, such as a sandboxed frame on a sibling subdomain; the pod's `Clear-Site-Data` is removed, so it cannot sign the person out | `internal/api/origin.go`, `portforward.go`, `router.go` | `TestOriginGuardRefusesNullProxyOriginWhenTheCookieIsSameSiteNone`, `TestOriginGuardRefusesASiblingsNullOriginOnProxy`, `TestAPortForwardDropsThePodsClearSiteData` |
| A forwarded pod plants a cookie or speaks for other origins in an interim (`1xx`) answer, which the proxy does not filter | Interim answers are not passed on | `internal/api/portforward.go` | `TestAPortForwardKeepsThePodsInterimAnswers` |
| A page on a sibling subdomain (same site, so the cookie goes with it) opens a WebSocket into a forwarded pod | A protocol upgrade under `/proxy/` is `Origin`-checked like a write, before the pod is reached | `internal/api/origin.go` | `TestAPortForwardUpgradeChecksTheOrigin`, `TestTheRouterChecksTheOriginOfAProxiedUpgrade` |
| A forwarded app allows another origin with credentials, and a page there (a sibling subdomain) reads its answers as the person | The pod's `Access-Control-Allow-Credentials` is removed from every answer; Vinaire's own CORS headers stay. Residual: the request still reaches the pod | `internal/api/portforward.go` | `TestAPortForwardDropsThePodsAllowCredentials` |
| A pod answers `101` nobody asked for and holds the connection into it open | `502`; every connection opened into the pod for a request is closed when it ends | `internal/api/portforward.go` | `TestAPortForwardRefusesASwitchNobodyAskedFor` |
| Outbound calls (Keycloak, git) reaching an address the operator did not intend | Optional allow-list `EGRESS_ALLOW_CIDRS` on top of the guarded dialer; empty means the old behaviour; loopback, link-local, multicast and unspecified stay blocked whatever the list says | `netguard.Options.EgressAllow` | `TestParseAllowlistRefusals`, `FuzzParseAllowlist` |
| A release built from a commit whose checks failed, or an image pushed before it was scanned | The release workflow's `gate` job needs Security and CI green on that commit in `main`; Trivy scans before the push; Helm comes from the pinned installer | `.github/workflows/release.yml` | `TestReleaseWorkflowIsGatedAndScansBeforePush` |
| Keycloak/MFA-only policy bypassed by making Keycloak unreachable (a restart while it is down reopens pasted-token sign-in) | The "token sign-in off" policy is kept independently of the OIDC client and applied before any Keycloak call; an unreadable document keeps the last policy; only the logged `AUTH_BREAK_GLASS_TOKEN_LOGIN` opens it | `authn.Manager`, `internal/api/signin/reconcile.go` | `TestADisabledTokenLoginStaysOffOnAReplicaThatCannotReachKeycloak`, `TestADisabledTokenLoginStaysOffAfterARestartWhileKeycloakIsDown` |
| A replica that cannot refresh its settings keeps enforcing an old policy or credential for ever | `CONFIG_MAX_STALENESS` (automatic with several replicas): past it `/readyz` 503, new sign-ins 503, automatic recovery | `ConfigFreshness`, `readiness.go` | `TestAReplicaThatCannotReadTheSettingsGoesStaleRefusesNewSignInsAndRecovers` |
| A credential replaced elsewhere (rotated or revoked) that a replica cannot apply keeps being used on it | The same limit: past it that cluster is dropped on that replica (only it); an open stream ends with its session | `enforceRevokeBound`, `internal/api/clusteradmin/reconcile.go` | `TestACredentialThatCannotBeReplacedIsNotUsedBeyondTheBoundAndOnlyThatClusterGoes` |
| The audit trail names the wrong person (a display name another person can share or edit) | Records carry the stable `subject` (hash of issuer + subject) and `kubernetesUser`; the viewer filters on it | `auditLog`, `audit.Entry` | `TestAuditRecordsTheStableIdentityNextToTheDisplayName` |
| Someone with write access to the audit file edits, removes or inserts a record | Hash chain over the records (HMAC with `AUDIT_CHAIN_KEY`); verification by API, UI and offline tool; a stdout copy of seq + hash for the SIEM | `internal/audit/chain.go` | `chain_test.go` |
| A person is disabled or signs out at the identity provider and keeps a Vinaire session | Back-channel logout: a signed logout token ends the sessions at once on every replica; otherwise the next renewal does | `internal/authn/backchannel.go` | `backchannel_test.go` |
| A revoked session comes back after a Redis failover | A revoke and a sign-out wait for the replicas (`WAIT`) and say when none confirmed them. Residual: a revoke reported as not confirmed, and the replica that did confirm not being the one promoted; revoking again closes it | `internal/redisstore`, [session-store](./session-store.md) | `TestARemovalIsConfirmedOnlyByEveryReplica`, `TestDrillRevokeThenFailover` |
| A copy of the sessions' Redis (a dump, a replica, a backup) hands out sessions | Sessions are sealed with the registry's key before they reach it; the hash fields are SHA-256 of the ids; TLS by default, verification never skipped; the password is only ever read from a Secret | `internal/redisstore` | `redisstore_test.go` (`TestTheStoredValueIsSealed`, `TestTLSIsTheDefaultAndNeverSkipsVerification`, `TestThePasswordNeverPrints`) |
| A forged or replayed logout token signs people out (a denial of service) | Signature, issuer, audience, expiry, event, no nonce, single-use `jti`, 5-minute window, own rate limit | `internal/authn/backchannel.go` | `TestABadLogoutTokenEndsNothing`, `TestALogoutTokenCannotBeUsedTwice` |
| A provider group (or whoever edits group membership at the provider) is used to obtain rights beyond reader/viewer, or rights for someone else | Roles are an allow-list in code and Kubernetes' escalation check backs it (`bind` only on the chart's `-reader`/`-viewer`); only the signing-in person's own account is bound; rules are sealed and changed under `update` on `auth.vinaire.io`, audited; group text never reaches a name/label; bindings not labelled by Vinaire are never touched; a failure refuses the sign-in. Residual: a provider-side group administrator can grant reader/viewer in the namespaces the rules name; removal applies at the next renewal | `groupRoles.enabled` off by default; prefer namespace rules; limit who administers groups |
| A compromised Vinaire removes bindings that are not its own (its ServiceAccount has `delete` on all bindings with `groupRoles` on; RBAC cannot narrow it) | A `ValidatingAdmissionPolicy` limits that one ServiceAccount to bindings named `vinaire-gr-*` with Vinaire's labels (`groupRoles.admissionPolicy`, Kubernetes 1.30+); without it Settings → Security warns. Residual risk without the policy: any binding can be deleted | `charts/vinaire/templates/group-roles.yaml`, `internal/securitychecks` | `TestGroupRolesRendersAnAdmissionPolicyForVinairesIdentity`, `scripts/e2e-keycloak-groups.sh` (foreign binding refused, own deleted) |
| Guessing tokens or passwords across several replicas to get N times the attempts | A block set by one replica is shared through the sessions Secret (hashes only, capped) | `internal/authn/sharedblocks.go` | `sharedblocks_test.go` |
| The metrics endpoint leaks who uses what | Separate listener, `GET /metrics` only; labels from fixed values or the route pattern, capped; NetworkPolicy opens the port only to named peers | `internal/metrics` | `FuzzNoRequestDataBecomesALabel`, `TestListenerServesOnlyGetMetrics`, `TestChartNetworkPolicyOpensMetricsOnlyToNamedPeers` |
| A release published without evidence from the full test suite, or an image that differs from the scanned one | The gate requires a passed full-verification run for the exact SHA (explicit logged exception only); one build is scanned, pushed, signed and verified by digest | `.github/scripts/verify-gate.sh`, `release.yml` | `TestVerifyGateScriptDecisions`, `TestReleaseWorkflowIsGatedAndScansBeforePush` |
| Compromised Vinaire pod | No Secrets access and no write verbs for its own ServiceAccount in token/OIDC mode; read-only root filesystem; registry sealed at rest; key optionally in Vault | chart `clusterrole.yaml`, `internal/clusters/crypto.go` | `security.md` #3, #11, I1 |
| The node terminal used to get more than the person has in the cluster, or to reach other hosts | Off by default; only addresses the cluster's Node objects name (a guard against a mistake — whoever creates a Node writes them; `nodeTerminal.allowedCIDRs` is the boundary); needs `create nodes`; the person's own SSH login each time, so the rights are that account's — give it only what it should have. Not recorded: what is typed | `internal/api/nodes/terminal.go`, `TestTheNodeTerminalOnlyReachesTheClustersNodes`, `TestTheNodeTerminalStaysInsideTheAllowedNetworks`, `TestARevokedNodeTerminalClosesSSHThoughTheBrowserDoesNotRead` |
| A port-forwarded WebSocket, stream or download keeps reaching into the pod after sign-out, a revoke, expiry or the cluster's removal | The proxy's requests run under the stream guard: both connections are closed within one check interval and `portforward-ended` is recorded. RBAC taken away mid-way closes it too (row below) | `internal/api/portforward.go`, `stream.Guard` | `TestAnUpgradedPortForwardEndsWithItsSession`, `TestAStreamingPortForwardResponseEndsWithItsSession` |
| A terminal, log follow or forwarded connection keeps working after the person's RBAC for it was taken away | The guard re-asks a `SelfSubjectAccessReview` as the caller every 10 s; "no" closes at once, three failures in a row close too. Residual: up to one interval; processes already started in the pod or node keep running | `internal/stream/rights.go` | `TestALogStreamEndsWhenTheRightIsTakenAwayOrCannotBeChecked`, `TestATerminalEndsWhenTheRightToExecIsTakenAway`, `TestAnUpgradedPortForwardEndsWhenTheRightIsTakenAway` |
| A forwarded app on its own host (`portForward.domain`) acts as the person on Vinaire or on another forwarded app, or takes their session | Names under the domain reach only the proxy; a per-host `__Host-` cookie that is not the session; Vinaire's cookies carry `__Host-`; other origins may only navigate to an app; no `Domain` in the pod's cookies, no service workers; single-use code bound to session, target and `Origin`. Residual: on a shared registrable domain, parent-domain cookies reach the pod and apps can set cookies for their neighbours | `internal/forwardhost`, `internal/api/portforward_hosts.go` | `TestNothingOfVinaireAnswersOnAnAppsHost`, `TestAnAppsHostRefuses`, `TestACodeIsGoodOnceForItsHostAndOrigin` |

## Where authorisation is decided

- **Kubernetes RBAC, as the caller** — every route under `/api/v1` except the sign-in flow. The route list is
  [api-routes.md](./api-routes.md); the rights each feature needs are the chart's roles
  (`reader`, `viewer`, `installer`, `node-admin`, `rbac-admin`, `lifecycle-admin`, `admin`).
- **Vinaire's own state** — `requireVinaireRight` on the virtual resources `clusters.vinaire.io`,
  `gitops.vinaire.io`, `auth.vinaire.io`, `audit.vinaire.io`, again asked of the cluster as the caller.
- **Nothing else.** There is no second permission system; adding one is a decision to raise first.

## What an independent review should look at first

1. `internal/authn` — session creation, rotation, storage (memory and the sealed shared Secret), logout, expiry.
2. `resolveRESTConfig` and its callers — any handler that reaches for `entry.Clientset` instead of the caller's
   config is a finding. `go vet` plus the rule tests cover the known shapes, not a new one.
3. The writes in AGENTS.md's list — each is one call, one audit entry, one validated input.
4. `internal/netguard` — the single dialer everything outside is fetched through.
5. The Phase 77 additions: `internal/backup`, `internal/instances`, `internal/api/backups`,
   `internal/api/catalog/upgrade.go`.
6. The Phase 116 additions: `internal/api/configsync.go` (with `clusteradmin/reconcile.go` and `signin/reconcile.go`) and the version-checked writes in `internal/clusters/store.go`
   (a settings change must reach every replica and a failed read must never change a state), `readiness.go`
   (the one probe that uses Vinaire's own identity), and the release `gate` in `.github/workflows/release.yml`.

## Re-check against the AGENTS.md checklist (Phase 78, Phase 77 code)

| Checklist item | Result |
|---|---|
| Never log, return or store a credential in the clear | Backup/restore/upgrade audit entries carry kind, target name, schedule, image tags — no credential; the S3 credentials are a Secret *name*; the database password is a `secretKeyRef`. |
| Check the caller's permissions before returning data | Every new handler uses `resolveCluster` / `resolveDynamic` (the caller's config); no `entry.Clientset`. |
| Validate any input that reaches a path, URL, command or query | Tags, schedules, sizes, file names, claim and snapshot names, secret names: strict patterns, fuzzed. S3 endpoints: operator configuration only. |
| Audit-log every mutating action | `backup-create`, `backup-delete`, `backup-restore`, `backup-restore-snapshot`, `instance-upgrade`, `instance-revert`. |
| Changes to Vinaire's own configuration call `requireVinaireRight` | None of the new routes changes Vinaire's own configuration. |
| New WebSocket endpoint | None. |
| Cluster data is untrusted input in the UI | Labels (instance name, app, version, images) are validated before being returned and rendered as text. |
| Don't weaken a guard | None changed. |
| New routes named, rate-limited, inventory regenerated, bodies bounded | Routes in `router.go`, state-changing ones behind the write limiter, `docs/api-routes.md` regenerated, `http.MaxBytesReader` on every body. |
| A test that fails if the property is lost; `govulncheck`, `gosec`, `npm audit` | Unit, fuzz and the integration lifecycle suite; `govulncheck` (go.mod now requires Go 1.27.5) and `gosec` clean. |

An external audit remains the owner's decision; this document and the rest of `docs/` are its starting
material.
