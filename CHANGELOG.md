# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

## [1.10.0] - 2026-12-27

**Before upgrading from 1.9.0**, read the
[checklist](https://github.com/F1nn17/Vinaire/blob/v1.10.0/README.md#before-upgrading-from-190).

### Security
- **A WebSocket through the port-forward proxy is checked for its `Origin`** (Roadmap Phase 166). Before, a page on a
  sibling subdomain of the same domain could open a WebSocket into a forwarded pod with your session. Such a handshake
  now gets `403` (the browser reports a failed connection, close code 1006). This site, `CORS_ALLOWED_ORIGINS` and
  tools that send no `Origin` pass as before. The forwarded app's own WebSocket (`Origin: null`) does not work: with
  the default cookie the browser sends no session with it (`401`), with `cookie.sameSite: none` it is refused (`403`). If a reverse proxy in front of Vinaire
  changes the `Host` header, an upgrade from Vinaire's own address is refused, as the other WebSockets already are.
  *Affected:* 1.9.0 and earlier, where a page you do not trust can be served on the same site as Vinaire (a sibling
  subdomain of its domain), or on any site with `cookie.sameSite: none`. *Until you upgrade:* keep `cookie.sameSite`
  at `strict` (the default), take `create pods/portforward` away from people who do not need "Forward port", or have your
  reverse proxy refuse requests under `/proxy/` that carry an `Upgrade` header and an `Origin` other than Vinaire's own.
- **A forwarded pod can no longer let another origin read it with your session** (Roadmap Phase 167). The port-forward
  proxy now removes `Access-Control-Allow-Credentials` from everything a pod answers; the app's other `Access-Control-*`
  headers pass as before. Before, an app that allowed the origin of a page on a sibling subdomain, with credentials,
  let that page read its answers as you. Who can notice: with `cookie.sameSite: none`, a forwarded app's page (sandboxed,
  `Origin: null`) that calls itself with cookies can no longer read the answers.
  *Affected:* 1.9.0 and earlier, if you forward an app that allows credentials to the origin of such a page (one that
  answers with whatever `Origin` it was sent, for example). *Until you upgrade:* do not forward such apps, or have your
  reverse proxy remove `Access-Control-Allow-Credentials` from the responses under `/proxy/`.
- **A port-forwarded connection ends with the session** (Roadmap Phase 165). The session was checked once, when a request
  through `/proxy/` arrived, so a WebSocket, an event stream, a long download or poll and an upload stayed open after
  sign-out, a revoke, expiry or the removal or replacement of the cluster. They are now cut within about 10 seconds, and
  the audit log gets `portforward-ended` with the reason. A valid session's connections have no new time limit.
  *Affected:* everyone on 1.9.0 and earlier who uses "Forward port". *Until you upgrade:* after ending a session or
  removing a cluster, restart Vinaire (`kubectl -n vinaire rollout restart deployment/vinaire`, with your namespace and
  release name), which cuts every connection; with sessions kept in memory it also signs everyone out.
- **A right taken away in the cluster now closes what is already open** (Roadmap Phase 171). A terminal, node terminal,
  log follow or port-forward connection used to stay open after the person's RBAC for it was removed. Vinaire now asks
  the cluster again every 10 seconds, as that person: "no" closes the connection at once (`rights-revoked`), and three
  checks in a row that get no answer close it too (`rights-unverifiable`). The end is audited, including the new
  `logs-ended` record, and the terminal or log says why. Who can notice: during an outage of a cluster's API longer
  than about half a minute, open terminals, logs and forwarded connections are closed; and a cluster that does not let
  users create `selfsubjectaccessreviews` (allowed to everyone by default) closes them after three checks.
  *Affected:* 1.9.0 and earlier: terminals, log follows and port-forwards that were open when the right was removed.
  *Until you upgrade:* after removing someone's right, restart Vinaire (`kubectl -n vinaire rollout restart
  deployment/vinaire`). Ending their session closes a terminal and a log, but in 1.9.0 not a forwarded connection.
- **Terminals and port-forwards of an added cluster go through the dial guard** (Roadmap Phase 163). Vinaire refuses to
  connect an added cluster to link-local (cloud metadata), multicast and unspecified addresses, but pod terminals,
  volume measurements and port-forwards did not pass that check: client-go's SPDY transport does not use it. They do now;
  TLS verification and the use of an HTTP proxy are as before.
  *Affected:* 1.9.0 and earlier, for pod terminals and port-forwards of a cluster added in Vinaire whose server
  *name* resolves (or is made to resolve) to such an address; a literal address was already refused. TLS was verified as
  usual, so a request with its token went only to a peer the cluster's CA accepts (or to any peer where verification is
  switched off). *Until you upgrade:* let only people you trust add clusters (`create` on `clusters.vinaire.io`), and use
  `networkPolicy.enabled` (with a CNI that enforces it), whose egress rules leave out `169.254.0.0/16`.
- **A forwarded pod can no longer sign you out of Vinaire** (Roadmap Phase 170). Its `Clear-Site-Data` header is removed
  from everything the proxy returns, under `/proxy/` and on an app's own address. An app that used it to clear its own
  data at sign-out no longer can through Vinaire.
- **A sandboxed frame on a sibling subdomain can no longer write through `/proxy/`** (Roadmap Phase 170): `Origin: null`
  with `Sec-Fetch-Site: same-site` is refused (`403`), also without `portForward.domain`. The forwarded page's own
  requests are `cross-site` and pass as before.
- **Upgrade note (breaking for API callers): the server now asks before volume claims are deleted** (Roadmap Phase
  172). It covers every route of Vinaire's that can do it: deleting a StatefulSet, Helm uninstall, upgrade and rollback,
  scaling a StatefulSet, a YAML update of one, and GitOps "Sync now". That is a change that deletes a StatefulSet with
  `persistentVolumeClaimRetentionPolicy.whenDeleted: Delete` (an upgrade or rollback that drops it too), or removes pods
  (fewer replicas, or a moved `spec.ordinals.start`) of one with `whenScaled: Delete`. Such a request gets `409` until it
  carries `"confirmClaimDeletion": true` (a git source also needs `"revision"`); `DELETE
  /api/v1/statefulsets/{namespace}/{name}` takes it in a JSON body. These routes now read the StatefulSet as the caller
  first **when the request is not confirmed**, and refuse if they cannot: a role with `delete` or `statefulsets/scale`
  and no `get` on StatefulSets now gets `403` for an unconfirmed delete or scale, and should be given `get`. A request
  that carries `"confirmClaimDeletion": true` skips that look and is decided by the caller's own rights to delete or
  scale, by design. An unconfirmed Helm uninstall is likewise refused if the release's StatefulSets cannot be read. Cancelling an install whose release would take claims with it
  leaves the release installed and says so. Automatic native sync does not apply such a StatefulSet: the source shows it
  as waiting for you, and the audit log records it. Argo CD "Sync now" asks whenever an out-of-sync StatefulSet has
  volume claims or cannot be looked at; **Argo CD's automatic sync is not covered**.
- **Vinaire's Argo CD Application template no longer turns on automatic sync** (Roadmap Phase 172): an Application
  created from it waits for "Sync now". Applications that already exist are not changed; remove `spec.syncPolicy.automated`
  from them yourself if you want Vinaire's question to apply.
- **Settings → Security warns about a TLS proxy missing from `trustedProxies`** (Roadmap Phase 172), when a signed-in
  browser shows an `https` page on requests Vinaire sees as plain http and `cookie.secure` cannot settle it. Nothing is
  refused; the warning is per replica and since its start.
- **The `http` address of an `https` installation is no longer accepted as Vinaire itself** (Roadmap Phase 169). `Origin`
  was compared by host alone, so a page served at `http://<host>` passed the cross-site check for changes, for
  WebSockets and for upgrades under `/proxy/`. It is now refused (`403`) when the request came over TLS (Vinaire's own,
  or a proxy in `trustedProxies`) or when `cookie.secure` is `true` and sign-in is on. `localhost` / `127.0.0.1` /
  `::1` over http (`kubectl port-forward`) and `CORS_ALLOWED_ORIGINS` entries work as before, as do installations with
  `cookie.secure: false` behind no listed proxy. Who can notice: someone who opens a `cookie.secure: true` installation
  over plain http now gets this `403` with an explanation at sign-in, instead of landing back on the sign-in screen.
- **Editing a StatefulSet's YAML to fewer replicas asks first when that deletes volume claims** (Roadmap Phase 169), as
  the Scale button does: `persistentVolumeClaimRetentionPolicy.whenScaled: Delete`, also when the same edit sets it.
  GitOps syncs and Helm upgrades and rollbacks: see Phase 172 above.
- **A forwarded pod's interim answers no longer reach the browser** (Roadmap Phase 168). The port-forward proxy passed
  `1xx` answers (`103 Early Hints` and the like) on with the pod's headers, `Set-Cookie` among them, and the final answer
  then lacked the headers Vinaire itself had set, such as its CORS ones. They are now dropped; `101` and uploads with
  `Expect: 100-continue` work as before. An app that relies on Early Hints or `102 Processing` no longer gets them
  through the proxy.
- **A pod that switches protocols without being asked no longer keeps its connection open** (Roadmap Phase 167). The
  answer was already `502`, but the connection into the pod stayed open; the same went for a switch to another protocol
  than the one asked for.
- **Watching a provisioning run ends with the session** (Roadmap Phase 162). After a sign-out, a revoke or the session's
  expiry the progress log of a node or cluster run stayed connected until the run ended. It now closes within about 10 s
  with `[session closed: session-ended]`, and `provision-watch-ended` is written to the audit log. The run itself goes on.
- **A panic in a request no longer prints its value** (Roadmap Phase 159). The router's recovery wrote it to stderr, and it
  can quote cluster data. The log now has the panic's type, the stack, the request id and the route pattern; the value only
  for Go's own runtime errors. The answer is `500` with `{"error":"internal error"}` (before, an empty body), and
  `vinaire_panics_recovered_total{where="request"}` counts it.
- **Failed logins are counted by all replicas together** with `sessions.store: redis` (Roadmap Phase 139), so the limit no
  longer grows with the number of replicas. With the Secret store nothing changes. An ACL user of your Redis needs `INCR`,
  `PTTL`, `PEXPIRE`, `SET` and `DEL` on the key prefix. Every limit kept in memory, and what is shared, is listed in
  `docs/session-store.md`.
- **`es-toolkit` 1.52.0 → 1.53.1** (GHSA-mc5p-3gj7-h877, high; a transitive dependency of the frontend).
- **Security:** development and build dependencies updated for published advisories (`cross-spawn`, `semver`, `zod`, `shell-quote`).

### Fixed
- **The `kubectl` command on the GitOps page names the source's namespace** (Roadmap Phase 179). Without `-n`, objects
  with no namespace of their own were checked in `kubectl`'s current one, so it could report success where Vinaire meets a
  conflict. A file that names another namespace has to be run on its own, without `-n`; the page says so.
- **The GitOps page is in Russian throughout** (Roadmap Phase 179): the mode descriptions, the source's details and the
  messages about a sync. Status words such as `Synced` and the text of an error from Kubernetes or git stay as they are.
- **With several replicas a GitOps error now says where it is** (Roadmap Phase 178). Since Phase 176 the page named only
  the kind, such as `(Invalid)`. It now adds, without any of the error's own text: for a refusal by the API server the
  type and field of up to three causes (the path is cut before names a person chose, such as keys of a Secret's data or
  labels); for a manifest the file and line; for git whether it was DNS, TLS, a timeout or refused access. The page says
  how to read the full text yourself.
- **With several replicas a GitOps error also says when a manifest doesn't fit the schema, or its kind is unknown**
  (Roadmap Phase 180). Three common errors showed no cause: a field the schema doesn't know, a value of the wrong type
  (both now with the field's path, without the unknown name) and a kind the cluster doesn't serve ("is its
  CustomResourceDefinition installed?"). A failed API discovery is no longer reported as an unknown kind, on one replica
  either. None of the error's own text is shared or logged.
- **The documented Redis ACL line works on Redis 7.0** (Roadmap Phase 177). It ended with `+client|setinfo`, a subcommand
  Redis 7.0 does not know, so the whole `ACL SETUSER` was refused and no rights changed. The word is gone from the line in
  the READMEs and in `docs/session-store`; on Redis 7.2 or newer it can be added separately
  (`ACL SETUSER vinaire +client|setinfo`), and Vinaire works without it. CI now runs the documented line on Redis 7.0 and
  7.4 and the session store's tests as that user.
- **The limit of 10 sessions per person ends the oldest one** (Roadmap Phase 175; present since 1.5.0). Sessions were
  ordered by when they expire, and every sign-in with one pasted token expires when the token does, so an arbitrary one
  was ended. They are now ordered by when they were signed in, on every replica; a renewal keeps that time. Sessions
  stored by an earlier version have none and are ended first. While replicas of both versions run, the older one still
  ends an arbitrary session, and a session it renews loses its sign-in time and counts as oldest.
- **Every replica shows the same status of a native GitOps source** (Roadmap Phase 176). With two or more replicas only
  the leader polls git, so the page alternated between its result ("OutOfSync", "waiting for you") and "Pending". The
  result is now shared through a sealed document in Vinaire's own Secret (no new right), for display only: "Sync now"
  still looks at git and the cluster itself. With several replicas an error's own text (from the API server, the
  repository or a manifest) is no longer shown: the source and the object say what kind of error it was (and, since
  Phase 178, where). A result
  nobody has refreshed for too long, or that cannot be read, is shown as "Pending" with the reason, never as "Synced".
- **With two or more replicas a new sign-in is no longer thrown back to the sign-in page** (Roadmap Phase 173). A replica
  that had not seen the login yet read the shared store for the first request and refused the others that arrived while it
  was reading. They now wait for a read that started after they arrived; unknown cookies still cost at most one such read
  per half second, and a request with one may wait up to about that long before its `401`. A read that started before a
  session ended on a replica no longer puts it back into that replica's view.
- **WebSockets behind Traefik count as https** (Roadmap Phase 173). Traefik writes `X-Forwarded-Proto: wss` (or `ws`) on a
  WebSocket, and only `https` was read: with the proxy in `trustedProxies` the node terminal still answered `400`
  ("may only be sent over HTTPS"), and a WebSocket's `Origin` was not judged by scheme on that header. `wss` from a listed
  proxy now counts as `https`.
- **A refused pod or Secret is reported as refused, not as missing** (Roadmap Phase 173). The pod page and the Secret
  reveal answered `404` to every error; they now answer what the cluster said (`403`, `404`, ...). A pod page that is
  already open stays, with the refusal above it, so a terminal or a log that was closed keeps its reason on screen.
- **A closed terminal says why, at once** (Roadmap Phase 161). When a session ended (sign-out, revoke, expiry, a cluster
  removed or its credentials replaced) while the cluster had not yet answered the request to open a pod's terminal, nothing
  was said and no `exec-ended` record was written until the cluster answered. Both happen at once now. A node terminal ended
  that way while it was still connecting shows `[session closed: …]` instead of the error of the step that was cancelled.
- A long value in a detail page's card (an image with its digest) no longer runs out of the card: it wraps, and is copied
  as it is. The same for the names in "Uses these Secrets and ConfigMaps" and the images in a Deployment's revisions.
- **A panic in the background no longer ends the process** (audit 13 W-2). The router's recovery covered only a request's own
  goroutine: a panic in one of the search's questions, a GitOps sync, a Helm install or any other goroutine restarted the whole
  replica. Each now recovers: the search names that kind in `X-Search-Skipped` and answers with the rest, a sync, install or
  provisioning run fails with "internal error", a stream whose session check panics is closed. The log has the place, the
  panic's type and the stack, never its value; `vinaire_panics_recovered_total{where}` counts them. A provisioning job that
  panicked used to show the panic's own text in its error; it no longer does.
- Audit log, port-forward: two people signed in with pasted tokens have no display name, so within one minute the second one to
  open the same pod port was not recorded. The one-a-minute limit is now counted by the stable identity.
- Audit log, GitOps: the `gitops-apply` record of a **Sync now** carried only the display name (`user` for a pasted token), not
  the stable identity or the Kubernetes user. It carries all three now.
- The action buttons in tables whose last column has no header were never drawn: **Remove** and **Replace token** on Clusters,
  **Sync now** of an Argo CD application, and the actions of Instances and Helm releases.
- A back-channel logout that ends several sessions removes them all first and waits for the Redis replicas once (audit VNR-27).
  Before, it waited session by session: with a hung replica ten sessions took 20 s and the last stayed usable until then. A sign-in
  at the session limit no longer waits for a replica while it ends the oldest session.
- A read the cluster doesn't answer within 60 s now gives `504` with "the cluster did not answer in time" (it gave `502` with
  Go's "context deadline exceeded").
- **Deleting a backup asks first** (audit VNR-26): a volume snapshot needs its name typed (its data cannot be brought back), a
  schedule or a Job a confirmation that says what stays. Before, **Delete** acted at once. A project's **Remove access**,
  **Save rules** for group roles and allowing or forbidding token sign-in also ask first; an error stays in the dialog.
- Buttons and input fields take their size and weight from their style again (`font: inherit` overrode them): some text is
  now smaller or bolder than before.
- Administrator guide: the commands for HTTPS, more replicas and a persistent audit log; with Helm 4, switching
  `audit.persistence.enabled` on in a running release needs `--server-side=false`.
- docs/key-backup.md: the `vinaire-clusters` Secret exists only once something has been saved.
- Signing in through your own OIDC provider with a private certificate authority: docs/sso.md now says in the steps themselves that
  Vinaire has to trust the CA too, and how (`extraVolumes`, `SSL_CERT_FILE`); before, that was only said further down, under groups.
- **Live updates no longer lose events silently** (Roadmap Phase 144): under a large cluster's churn a busy connection's 32-event
  buffer overflowed and rows stayed stale until the page was reloaded. The buffer is 1024, and when something still cannot be
  delivered (or an access check goes unanswered) the page is told to fetch its list again, at most once in 10 s.
- **Less CPU for pod lists** (Roadmap Phase 144): ordering them built two strings per comparison.
- A node terminal waiting for a cluster that accepts and never answers no longer keeps its slot: leaving or a revoked session
  ends the wait, and the node list has 15 s (Roadmap Phase 142, audit VNR-25).
- An ordinary read of the API now gives up after 60 s instead of waiting for such a cluster for ever. Live streams and
  writes are not cut.
- **Simultaneous sign-ins with shared sessions** (`sessions.store: secret` or `redis` in a cluster): most of 200 logins
  arriving together got `503`. The client Vinaire writes its own Secrets with was held to 5 requests a second, and logins
  refused each other; it now has the same limits as the rest (`KUBE_CLIENT_QPS`), and a replica writes one session at a time,
  retrying with growing random pauses when another replica was first.
- **Live updates with many pods**: the 10-minute informer resync no longer replays every unchanged object to every browser, which
  filled their buffers and could drop real changes.
- A wrong SSH password in the node terminal (and node setup) could be audited as `other` instead of `auth` (OpenSSH
  refusing the keyboard-interactive attempt); found by the new end-to-end test.
- **Colours and text on buttons and links** (Roadmap Phase 138): a global `color: inherit` overrode every colour class on them,
  so a red **Delete** looked like ordinary text and the active theme and language switches had dark text in the light theme.
- **Node terminal** (Roadmap Phase 138): the password or key no longer stays in the page's state after it has been sent.
- **Accessibility** (Roadmap Phase 138): contrast of hints and of PASS badges, table headers, scrollable blocks, the theme switch's name.
- **Node terminal** (audit № 10, VNR-21/22): a revoked or expired session now closes SSH at once even if the browser has stopped
  reading; a node that accepts the connection and says nothing no longer holds a slot for ever, and leaving while it connects frees
  the slot. Every WebSocket write has a deadline. A failed login is audited with a reason (`auth`, `host-key`, `unreachable`,
  `timeout`, `other`).
- **Measuring a volume claim** (VNR-23): `du` now runs under `timeout 90`, so a measurement that takes too long is stopped in the
  pod (in an image without `timeout` it may run on, and Vinaire says so). After one that took too long the claim is held back for
  10 minutes; one measurement per claim at a time; absurdly large figures no longer overflow.
- **Ctrl+V pastes in the pod terminal** (Roadmap Phase 130): the terminal sent `^V` to the shell and cancelled the key, so nothing was pasted. Ctrl+V, Ctrl+Shift+V and Cmd+V now go to the browser, with any keyboard layout.

### Changed
- **The Scale button of a StatefulSet asks before it deletes volume claims** (Roadmap Phase 164). With
  `persistentVolumeClaimRetentionPolicy.whenScaled: Delete`, applying a smaller number first says that the claims of
  the removed pods and their data are deleted, as the arrows already do.
- **Ending a session and signing out wait for the Redis replicas** (owner's decision of 2026-12-25, Roadmap Phase 149). With
  `sessions.store: redis` and a replica, the revoke is done when a replica has it too (`WAIT`, up to 2 s). When none confirms it the
  answer is `{"status":"unconfirmed"}` instead of done, the Sessions list and the sign-in page say so in both languages, and the audit
  record has `replica_confirmed=false`. The session is ended on the primary either way. A Redis user with ACLs needs `WAIT`, `INFO`
  and `EVAL` allowed. Without a replica, or with the Secret store, nothing changes.
- The backups and restore handlers are now the package `internal/api/backups`, the first step of splitting `internal/api`
  (docs/adr/split-api-by-area.md). No behaviour change.
- More tests: refusals, bad input and audit records of the handlers that change or reveal data; the edges of the checks in
  `internal/stream` and `internal/provision` that mutation testing found unheld; the sign-in page, sign-out, the install questions
  and the dashboard editor. The coverage and mutation minimums are raised to match.
- **Search is faster on a large cluster.** Names of pods, deployments, statefulsets, daemonsets, jobs and nodes come from the
  copy the live updates keep, after an access review as you; the other kinds are listed as you, as before. One person can hold
  at most 4 of the 16 list slots. A search that isn't done in 2.5 s answers with what it has and names the kinds it didn't
  look through (header `X-Search-Skipped`, shown in the search window). New metrics: `vinaire_search_queue_wait_seconds`,
  `vinaire_search_unsearched_total`.
- **A search that is full answers at once** (audit 13, W-2). Once the kinds earlier in the order give the 50 results, the answer
  doesn't wait for the rest. PersistentVolumeClaims, ConfigMaps, Secrets and Ingresses are listed only after the kinds served
  from the cache have answered, and not at all when those alone fill the result. The order of results, the rights checks and the
  per-person limit are unchanged. A list or access review that is left behind is not cancelled: the next search shares it.
- Ending another person's session asks first. Dialogs keep the focus inside, close on Escape and give the focus back;
  **Ctrl+M** leaves a terminal by keyboard (Roadmap Phase 145).
- `AGENTS.md` keeps the rules and links; long lists and examples are in `docs/agents/`.
- **Pod lists come from the live-update cache** (Roadmap Phase 140, owner's decision): the Pods page, the pod counts on
  Namespaces and Overview capacity no longer fetch every pod from the API server for each person. Vinaire first asks the
  cluster whether you may list those pods; you see exactly what you saw before. A right taken away may show for up to 10 s.
- **The chart's default memory limit is 1Gi** (was 512Mi, below the measured peak at 1000 pods). Requests are unchanged.
  `helm upgrade --reuse-values` keeps your old value: set `resources.limits.memory` yourself. Clusters near 5000 pods need more.
- **Faster under load** (Roadmap Phase 140): search asks for object names only and keeps them for 10 s per identity (a right taken
  away may still show in search for that long); Overview capacity and the Nodes page make one call for all nodes instead of one per
  node; live updates check a cluster-wide right once instead of once per namespace.
- **Overview** (Roadmap Phase 134): the cluster usage history is right under the figures, so it is visible without scrolling.
- **Scrollbars** (Roadmap Phase 134) are thin and appear when the pointer is over what scrolls; the sidebar's is hidden.
- **Frontend quality** (Roadmap Phase 138): component tests for the actions that delete, restart, reveal or run something,
  an accessibility check of the main screens, a bundle size budget and no lint warnings — all in CI. The three largest screens are
  split into files; nothing about what they do changed.
- **Overview** (Roadmap Phase 131): the Namespaces card has its own scroll bar, so a long list no longer stretches the page; Recent events takes the height of the right column.
- **Usage bars move smoothly** (Roadmap Phase 132) instead of jumping when new figures arrive (off with the system's reduced-motion setting).

### Added
- **The ring of pods on the StatefulSet page** (Roadmap Phase 160), with the same arrows as on the Deployment page. The
  confirmation before 0 says that the volume claims stay; for a StatefulSet whose
  `persistentVolumeClaimRetentionPolicy.whenScaled` is `Delete` the arrows ask before any reduction and say that the
  claims of the removed pods are deleted.
- **A ring of pods on the Deployment page** (Roadmap Phase 154): how many pods there are and how many are ready,
  starting, failing or terminating, with up and down arrows that scale the Deployment. The clicks of one second make
  one request (the existing scale call), reaching 0 asks first, and with a HorizontalPodAutoscaler on the Deployment the
  arrows are off. A person who may not list autoscalers is told that they could not be checked.
- **Live-update counters** (Roadmap Phase 144): `vinaire_stream_events_total{stage}` and `vinaire_stream_clients` on the metrics
  listener, see docs/observability.md. The load-test bench gained log streams, terminals, several clusters, OIDC sign-in and Redis
  over TLS.
- **Tests, CI and supply chain** (Roadmap Phase 143): a coverage minimum for each security package and a separate figure for the
  screens; `scripts/verify-release.sh` checks the signature of the CI evidence and that it is for the tag's commit
  (`--without-evidence` for older releases); a `Release rehearsal` workflow that signs and verifies evidence without publishing;
  `docs/ci-status.md` lists the open code scanning alerts with the decision on each.
- **Resilience drills in CI** (Roadmap Phase 146): a revoked session against a Redis failover (how often it comes back, with and without
  `min-replicas-to-write`), a live Redis primary cut off from Sentinel, token guessing spread over two pods, recovery with the store
  key in Vault/OpenBao Transit, and how old the pod list can be after a silent cut of the API server connection. Figures and a
  recommendation for `min-replicas-to-write` in docs/session-store.md and `values-ha.yaml`; the recovery steps with Vault in
  docs/key-backup.md (the new cluster has to be named in Vault's Kubernetes auth before the install); `docs/adr/session-stale-limit.md`.
- **Load-test bench** (Roadmap Phase 140): `scripts/perf/` (fake nodes and pods with KWOK, scenarios, replicas and session stores),
  `vinaire-loadtest` signs each virtual user in with its own token, holds WebSockets and compares two sets of reports; a nightly
  `Performance` workflow fails when the code is more than 20 % worse than the baseline commit. See docs/performance.md.
- Coverage gate (Go and frontend logic), weekly mutation tests for the security-critical packages, CodeQL, OpenSSF Scorecard
  and an end-to-end test of the node terminal.
- Releases will carry a signed archive of CI results and coverage (`vinaire-<version>-ci-evidence.tar.gz`); a weekly pull
  request updates `docs/ci-status.md`.
- `deploy/policy/`: an example Kyverno policy that admits only the signed Vinaire image.
- **Administrator guide** (Roadmap Phase 139): one page with links, `docs/admin-guide.md` and `.ru.md`.
- **High-availability profile** `charts/vinaire/examples/values-ha.yaml` (Roadmap Phase 141): three replicas spread over the nodes, sessions in Redis
  with Sentinel, NetworkPolicy, metrics and alerts. CI installs it, drains a node and fails the Redis primary.
- **Redis Sentinel** (`sessions.redis.sentinel`, `REDIS_SENTINEL_ADDRS`/`_MASTER`/`_PASSWORD`): Vinaire follows the primary through a failover.
- **Node terminal metrics** (open, limit, refusals by reason, closed by the guard) and the alert `VinaireNodeTerminalSlotsExhausted`; every alert has a
  `promtool` test.
- **Drills in CI**: recovery from a lost cluster (weekly), upgrade from the three latest releases and rollback.
- `nodeTerminal.allowedCIDRs`: the networks the node terminal may connect into (checked on the IP dialed). The "only node
  addresses" rule is documented as what it is — a guard against a mistake, not a boundary. Settings → Security shows when the
  terminal is on; the install notes warn when the NetworkPolicy blocks SSH.
- **SSH terminal on the nodes** (Roadmap Phase 135, `nodeTerminal.enabled`, off by default): Nodes → Node terminal. The login is typed each time and not stored; only the cluster's node addresses; needs the right to create nodes and HTTPS; opening and closing are audited. The shell has the SSH account's rights, not your cluster rights.
- **Measure how full a volume claim is** (Roadmap Phase 133): on a claim's page, **Measure** runs `du` in a pod that mounts it, for storage the kubelet reports nothing about (local-path and the like). As you (needs `pods/exec`), audited, only on request.

### Forwarded apps on their own addresses: experimental (Roadmap Phase 170)
- **Experimental: a forwarded app can have an address of its own**, where its cookies, sign-in and WebSocket work. Off by default: set
  `portForward.domain` to a wildcard domain (with its DNS record and certificate; https and sign-in required). Each forwarded
  target gets `<opaque name>.<domain>`; only the person who opened it gets in, and only while their Vinaire session lasts.
  Use a registrable domain that nothing else uses ([ADR](./docs/adr/port-forward-hosts.md)).
  It is **experimental**: not yet verified in a real browser against a real wildcard Ingress, DNS and certificate.
- **Upgrading with it on:** Vinaire's session cookie becomes `__Host-vinaire_session`, so everyone signs in once more, and
  scripts that send `vinaire_session` must send the new name.

### Port-forward grants end with their session (Roadmap Phase 174)
- **Signing out, a revocation, a back-channel logout or an eviction now removes the session's forwarded-app codes and grants.**
  Until now they stayed until the session would have expired, and one person signing in again and again could fill the common
  limit so that nobody could open an app. One person now holds at most 32, the oldest making way, and in the sessions' Secret
  they have a share of their own that takes no room from sign-ins.
- **Opening an app now asks the cluster first**, as you, whether you may `create pods/portforward` on that pod: `403` if not.
- New metric `vinaire_port_forward_grants` (no labels), with `portForward.domain` set.

## [1.9.0] - 2026-12-17

### Added
- **Groups become rights** (Roadmap Phase 127; owner's decision of 2026-12-16, which supersedes the decision of 2026-10-24 that groups are never mapped): with `groupRoles.enabled=true` and the Keycloak ServiceAccount sign-in, Settings → Sign-in has a **Groups and roles** editor — "people in group X get `reader` or `viewer`, cluster-wide or in these namespaces". At every sign-in and renewal Vinaire makes the person's own RoleBindings match their groups (leaving a group removes the role at the next renewal). Off by default; it gives Vinaire's identity only `create`/`delete` on bindings and `bind` on exactly the chart's `-reader` and `-viewer` roles (new ClusterRole `<fullname>-group-roles`); never a Role; every change audited (`group-roles-update`, `group-roles-applied`). New: `GET`/`PUT /api/v1/auth/group-roles`, `OIDC_GROUPS_CLAIM` / `groupRoles.claim`, and a Keycloak setup option that adds the group-membership mapper to Vinaire's client. With an API server that trusts the provider nothing changes: bind a `Group` subject. See docs/sso.md.
- **`oidc.extraScopes` (`OIDC_EXTRA_SCOPES`)**: extra scopes for the sign-in request — Dex and Okta send the person's groups only when the scope `groups` is asked for, so direct OIDC with an API server that reads groups did not work with them before. **`extraVolumes` / `extraVolumeMounts`** in the chart, for example to mount a private certificate authority of the identity provider. Found by the new live stand `scripts/e2e-oidc-groups.sh`.
- **Two live stands in CI** (`keycloak-groups`, `oidc-groups`): groups become rights through a real Keycloak, and through an API server that trusts a real Dex over https. The full verification now needs nine jobs.

### Documentation
- **Offline render: what warns and what doesn't** (audit of 2026-12-17, VNR-20): docs/air-gapped (EN+RU) said NOTES warn on an offline render, but `helm template` does not print NOTES.txt — only `helm install`/`upgrade` do, and after the install Settings → Security. Fixed, and added how Kustomize `helmCharts` (`apiVersions`), Argo CD and Flux supply the API list.
- **Rendering the chart offline with group rights** (audit of 2026-12-17, VNR-19): without a cluster `helm template` knows no `ValidatingAdmissionPolicy` API, so `groupRoles.admissionPolicy: auto` skipped the policy. The docs (sso, air-gapped, EN+RU), the values comment and NOTES.txt now say to pass `--api-versions admissionregistration.k8s.io/v1/ValidatingAdmissionPolicy` or set `true`; NOTES warns when the policy is missing.

### Security
- **Group rights: an admission policy limits Vinaire's delete right** (Roadmap Phase 128, audit of 2026-12-16 VNR-17): with `groupRoles.enabled` Vinaire's ServiceAccount may delete any RoleBinding/ClusterRoleBinding as far as RBAC goes. The chart now installs a `ValidatingAdmissionPolicy` (Kubernetes 1.30+, `groupRoles.admissionPolicy: auto|true|false`) that lets it create/delete only `vinaire-gr-*` bindings with its own labels; without the API Settings → Security warns (`inst-grouproles-no-policy`), `true` fails the install. Verified live on k3d (foreign binding refused, own deleted, sign-in unchanged).

### Fixed
- **Sessions in Redis no longer read the whole hash for every login and renewal** (Roadmap Phase 129, audit of 2026-12-16 VNR-18): a Lua script checks the session count and the byte budget against two counters and writes in one round trip; Snapshot reads the hash only when its version moved. Under 50 parallel clients the old code refused almost every login ("the sessions kept changing"); the new one stored and renewed 2000 sessions in about 0.7 s with no refusal (real Redis 7, local). The counters are rebuilt when missing and corrected by the exact path; see docs/session-store.md.
- **Back-channel logout is retryable after a store failure** (audit of 2026-12-16, finding A): the token's `jti` was used up before the sessions were ended, so Keycloak's retry after a 503 was refused as "already used" and the person stayed signed in until the next renewal. The `jti` is now used up only once the sessions are really ended.
- **The back-channel logout route is limited per source address** (finding B): one bucket for the whole process let anyone who could reach the route starve the provider's calls. Each source has its own bucket; the process keeps a higher ceiling. The docs say to let only Keycloak reach the path at the ingress.
- **The S3 upload image of backups is pinned by tag and digest** (`amazon/aws-cli:2.17.40@sha256:…`); an operator's own `uploadImage` may carry a digest as well.

### Added
- **Docs: "Groups and rights"** in [docs/sso.md](./docs/sso.md): how a provider's group gets rights with direct OIDC (the API server reads the groups; a `Group` binding) and with Keycloak (per person, or one binding for the users' namespace), and why Vinaire does not map groups itself.
- **Sessions in a Redis** (`sessions.store: redis`, `sessions.redis.*`): thousands of sessions instead of the Secret's two hundred or so, no Kubernetes API write per login. Still sealed with the registry's key, TLS by default and never unverified, the password from a Secret, a Redis that can't be used stops start-up instead of falling back; `/readyz` follows it. Vinaire does not install the Redis. See [docs/session-store.md](./docs/session-store.md); `scripts/chaos-redis.sh` and the new `ha-redis` CI job (part of full verification) drill it with two real pods, TLS and 250 sessions.
- **Back-channel logout**: Keycloak tells Vinaire the moment a person signs out, is disabled or has the SSO session ended, and their sessions end on every replica (`POST /api/v1/auth/oidc/backchannel-logout`, a signed logout token). Optional in the Keycloak setup. See [docs/sso.md](./docs/sso.md).
- **Login blocks are shared between replicas** (`SESSION_STORE=secret`): an address or token one replica blocks is blocked on all of them (hashes only, capped).
- **Audit trail tamper evidence**: each audit record carries `seq`, `prev` and `hash` (a hash chain; HMAC with `AUDIT_CHAIN_KEY`). `GET /api/v1/audit/verify`, a "Verify integrity" button on the Audit page and the offline `vinaire-audit-verify` tool name the first record that was edited, removed or inserted. See [observability](./docs/observability.md).
- **Dependency licence check**: `scripts/license-report.py` fails the `Security` workflow on a non-permissive licence; the list is [docs/licenses-report.md](./docs/licenses-report.md), the policy [docs/licenses.md](./docs/licenses.md).
- **Alerts and a Grafana dashboard for Vinaire itself**: `metrics.prometheusRule.enabled` renders a `PrometheusRule` (not ready, saved settings stale, 5xx rate, slow requests, sign-in failures, sessions ending at renewal; checked with `promtool`), `charts/vinaire/examples/grafana-dashboard.json` is the matching dashboard.
- **Docs for operators**: [docs/runbook.md](./docs/runbook.md) (what each alert means and what to do), [docs/air-gapped.md](./docs/air-gapped.md), [docs/support-policy.md](./docs/support-policy.md) — each with a Russian twin.
- **Live tests on k3d**: a real terminal (typed command runs, then the session is closed with its reason when the cluster entry is replaced) and the restore rehearsal of the registry Secret (backup, loss, restore into another namespace; the wrong key is refused, never read as empty).

### Added
- **A real-cluster test of the stream guard** (`backend/integration/stream_replace_test.go`): a live log stream into k3d ends 10 s after its registry entry is replaced or removed, a stream into another entry stays open, and a new stream into a removed cluster is refused.
- **A load test** (`backend/cmd/vinaire-loadtest`, GET only) and [docs/performance.md](./docs/performance.md) with the measured baseline and what is not measured.
- **OpenTelemetry traces**, off by default (`tracing.enabled`, `tracing.endpoint`, `tracing.sampleRatio`): one span per request with the route pattern, never a URL, header, cookie or body; W3C `traceparent` continued; `trace_id` in the access log. See [docs/observability.md](./docs/observability.md), which also says how to ship the audit trail to a SIEM.
- **Backup and restore of Vinaire's own state**: [docs/key-backup.md](./docs/key-backup.md), with its claims held by tests (`restore_drill_test.go`).

### Changed
- **Vinaire no longer throttles itself to five Kubernetes calls a second.** client-go's default limit (5/s, burst 10) applied to the one client per cluster, so 50 simultaneous people got a 9-second median and errors; the limits are now `KUBE_CLIENT_QPS` (default 100) / `KUBE_CLIENT_BURST` (default 200), chart `kubeClient.qps` / `kubeClient.burst`. Same test, 50 people: 3.4 → 43.6 requests/s, errors 28 → 0.
- **ROADMAP.md** keeps the current phases (101 onward); phases 0–100 moved unchanged to [ROADMAP-archive.md](./ROADMAP-archive.md).

### Security
- **A stream is bound to the cluster entry it was opened on (audits VNR-16 / VAI-07).** A terminal, log or live stream now also ends within about 10 seconds when its cluster's credentials are replaced (the name belongs to a rebuilt entry, also after a remove + re-add between two checks) or when the default cluster is another one — not only when the cluster is removed. The terminal says why (`[session closed: cluster-credentials-replaced]`). Other clusters' streams are untouched.

## [1.8.0] - 2026-12-13

### Security
- **A terminal, log or live stream ends when its cluster is removed (audit VAI-07 residual).** The stream guard (re-checked every 10 s) now also ends a stream whose cluster is no longer registered, e.g. one the strict revoke bound dropped on that replica. The port-forward proxy (`/proxy/`) is not covered: each of its requests already goes through the registry, so a removed cluster stops answering at the next request.

### Changed
- **CI fails on unformatted Go code (audit VNR-15).** The backend job runs `gofmt -l .`; seven files that had drifted were formatted, and `TestCIChecksGofmt` fails if the step is removed.

## [1.7.0] - 2026-12-12

### Security
- **The audit trail names a person by a stable identity (audit VNR-14).** Every record now carries `subject` (a hash of issuer + subject, or of the token) and `kubernetesUser` next to the display name, which is
  whatever the identity provider sent (editable, not unique — more so now that `name`/`email` are fallbacks). The viewer shows them under the name and can filter by `subject`; exec, GitOps/RBAC background records and a
  RoleBinding's `created-by-subject` annotation carry it too. Older records are read as before.
- **A credential that cannot be replaced is not used for ever (audit VAI-07, strict profile).** With `configMaxStaleness` set, a cluster whose saved credentials changed elsewhere and could not be built on a
  replica is used on the old ones for at most that long, then dropped on that replica (that cluster only; the replica stays ready, the sign-in goes on) until the saved details can be applied. Without the limit nothing changes.
- **`configMaxStaleness` is automatic with more than one replica** (`auto`: 2 minutes or four sync intervals, at most 1 h; `"0"` switches it off; one replica stays off). If you run several replicas and set nothing, a replica that
  cannot read or apply the saved settings now leaves the Service and refuses new sign-ins after that time instead of carrying on for ever.

### Added
- **`oidc.offlineAccess` / `OIDC_OFFLINE_ACCESS`** (off by default; direct OIDC, `authMode: oidc`): also asks for the scope `offline_access`, so providers that issue refresh tokens only for it (Dex,
  Entra ID, Okta) let a session be renewed in the background while the provider still vouches for the person, instead of ending with the ID token. Renewal itself was already there (Phase 84); a test now
  covers it without a broker. Checked that Dex accepts the scope and the sign-in works.
- **The name shown for a person can come from another claim** (`oidc.usernameClaim` / `OIDC_USERNAME_CLAIM`, empty by default). Without it Vinaire now tries `preferred_username`,
  then `name`, then `email` — so a provider that does not send `preferred_username` (Dex) no longer gives an empty name. The name is display and audit only, never an identity;
  it is cleaned (no control characters, 128 characters at most) and an invalid claim name stops the pod at start.

### Documentation
- **Signing in through a company's SSO** ([docs/sso.md](./docs/sso.md), [sso.ru.md](./docs/sso.ru.md)): the two ways (through Keycloak, which can federate SAML/LDAP/OIDC; or an OIDC provider directly, where the Kubernetes API server must trust the issuer), the chart values and API-server flags, and what was verified against Dex v2.41.1 (sign-in works; the user name is empty when the provider sends no `preferred_username`).

## [1.6.0] - 2026-12-11

### Security
- **A disabled "paste a token" sign-in stays disabled on a replica that cannot reach Keycloak (audit VNR-12).** The policy is kept apart from the OIDC
  client: a replica whose Keycloak is down no longer reopens token sign-in; it answers 403 and the sign-in page says why. The emergency way in is the new
  `auth.breakGlassTokenLogin` / `AUTH_BREAK_GLASS_TOKEN_LOGIN` (off by default, logged as an error, listed in Settings → Security; it does not relax the TLS
  rule). An unreadable Secret keeps the last known policy.
- **Bounded freshness of the applied settings (audit VAI-07).** New `configMaxStaleness` / `CONFIG_MAX_STALENESS` (off by default; 3× the sync interval … 1 h;
  the enterprise example sets `2m`). A replica that could not read or apply its settings for longer leaves the Service (`/readyz` 503), refuses new sign-ins
  with 503 and logs an error once a minute; it recovers by itself. A saved Keycloak that cannot be switched on counts as not fresh; a single bad cluster entry does not.
  A new security check tells when the limit is off.
- **No lock is held across a network read (audit VNR-13).** The registry and GitOps re-reads happen before the lock and a generation counter discards a read
  that a local write overtook, so a slow Kubernetes API no longer blocks the add/remove handlers.
- **The release needs full verification on its own commit (audit VAI-08).** CI can be started by hand for an exact commit (`sha`; job *Full verification passed*:
  integration/e2e, chart upgrade, Keycloak browser, both HA drills); the release gate requires it by default (`fullVerification=false` is a logged exception).
  The image is built once, scanned and pushed as the same image, signed, and `cosign verify` / `verify-attestation` run against the pushed digest before the
  release is created. BuildKit's own registry SBOM/provenance were dropped in favour of the signed CycloneDX SBOM and GitHub's provenance attestation.

### Added
- **Optional Prometheus metrics of Vinaire itself** (`metrics.enabled`, `METRICS_ADDR`; off by default): a separate listener serving only `GET /metrics`, no
  sign-in, no new dependency; labels come only from fixed values or the matched route pattern and are capped. Chart: metrics Service, optional ServiceMonitor,
  NetworkPolicy rule only for the peers named in `metrics.networkPolicy.from`.
- The HA drill checks that a setting changed on one pod reaches the other within the sync interval.
- 72 more frontend unit tests (schema form, metrics settings, Keycloak theme zip, browser state, built-in dashboards, i18n dictionaries).

## [1.5.2] - 2026-12-10

### Security
- **Settings follow the Secret on every replica (audit VNR-01).** The cluster registry, Keycloak sign-in (including "token sign-in on/off") and GitOps
  sources were saved in the Secret but applied only on the replica that handled the request (and on the others at start), so disabling a sign-in method
  or removing a cluster credential on one replica left the other still accepting it. Every replica now re-reads the Secret every `CONFIG_SYNC_INTERVAL`
  (chart `configSyncInterval`, 5s by default, 1s–5m) and matches it; a Secret it cannot read changes nothing (the last state is kept, never "no sign-in").
  Clusters set by the deployment itself are never touched.
- **Registry and GitOps writes are version-checked (VNR-04).** Two administrators adding clusters at the same moment no longer lose one; GitOps edits only
  the source or mode concerned, so a source deleted on one replica is not applied again or brought back by another.
- **A session renewal obeys the same size limits as a sign-in (VAI-06).** A renewed token cannot push the shared Secret past 128 KiB per session / 900 KiB
  in total; the renewal then fails closed and the session keeps its old credential.
- **`/proxy/` state-changing requests check `Origin` (VNR-07).** A foreign origin is refused; `Origin: null` (the sandboxed page itself) stays allowed, except
  with `cookie.sameSite: none`, which now also needs `cookie.allowSameSiteNone: true`.
- **A release is gated (VNR-03).** The Release workflow first checks that the commit is on `main` and that Security and CI succeeded on it (waits up to
  30 minutes for runs still in progress), and scans the built image with Trivy before pushing. There is no bypass.

### Added
- `auth.allowInsecureTokenLogin` (`AUTH_ALLOW_INSECURE_TOKEN_LOGIN`, off): lets a pasted token be sent over plain http — for a homelab behind an http Ingress
  (`examples/values-local.yaml` sets it). It relaxes token sign-in only; cluster credentials, kubeconfigs, SSH and Keycloak admin logins still need TLS. The
  installation checks list it.
- `GET /readyz` and a `startupProbe`: readiness now reflects the session Secret and the Kubernetes API; `/healthz` stays the liveness check.
- `egressAllow` (`EGRESS_ALLOW_CIDRS`): optional networks that GitOps and Keycloak outbound requests may reach (empty: as before; loopback/link-local stay blocked).
- The audit view says which replica it shows and that it is partial when there are several (`INSTALL_REPLICAS`); ship stdout to a log system for the whole picture.

### Changed
- `authMode: disabled` together with an Ingress or a NodePort/LoadBalancer Service is refused by the chart unless `auth.iUnderstandNoAuthentication: true`.
- `cookie.sameSite: none` needs `cookie.allowSameSiteNone: true`.
- CI: `go test -race` on the concurrent packages, `npm ci` everywhere, Helm and the Keycloak image pinned, more frontend unit tests. Release builds use `-trimpath`.
- README: pasted-token sign-in over http is affected since 1.5.0 (the text said it was not).

## [1.5.1] - 2026-12-10

### Fixed
- **Two replicas starting at the same moment now share one store key.** When the store key did not exist yet, each replica generated its own and
  the second wrote over the first's in the Secret, so one replica kept a key nobody else had and silently could not read the sessions the other
  sealed (a person signed in on one pod got `401` on the other). A new key is only created when none exists; a replica that lost the race reads
  and uses the stored one. This is what made the two-pod failure drill flaky.

### Changed
- Dependencies: `go-jose` 4.1.9, `golang.org/x/oauth2` 0.38, `tailwindcss` 4.3.5; GitHub Actions `docker/login-action` 4.8, `actions/setup-go` 7,
  `anchore/sbom-action` 0.24.4, `sigstore/cosign-installer` 4.1.4 (still pinned by commit).

## [1.5.0] - 2026-12-10

### Security
- **A session's token is no longer shown to another cluster (Phase 115).** The token is checked only on the cluster that accepted it at
  sign-in; with several clusters registered, `X-Cluster` naming another one used to send it there. Now such a request is refused (`403`,
  "sign in to this cluster"; not `401`, which the UI answers by signing out). `SESSION_TOKEN_ALL_CLUSTERS=true` is the opt-out for an
  identity that is really valid on every cluster. Sessions saved before this release carry no cluster and are not bound.
- **Open streams end with their session.** Live updates, logs and the terminal check the session every 10 s and close when it was ended,
  revoked or expired (and, with `sessions.staleLimit`, when the store cannot be read). A terminal also closes after `EXEC_IDLE_TIMEOUT`
  (15m) without input and after `EXEC_MAX_LIFETIME` (4h); `0` turns a limit off.
- **The shared-session limit is atomic.** The count (200) and the size (900 KiB of the 1 MiB Secret; one session at most 128 KiB) are checked
  inside the version-checked write, so two simultaneous sign-ins at 199 sessions admit exactly one and a refusal leaves nothing written
  (`413`/`503` with a clear message).
- **At most 10 sessions per identity** (the oldest are evicted), and successful sign-ins are rate-limited too (60 per address, 30 per
  token in 10 minutes).
- **Token sign-in and registering a cluster need a secure transport**, like the other credential-taking routes (TLS, a proxy named in
  `TRUSTED_PROXIES`, loopback, or the existing `PROVISION_ALLOW_INSECURE=true`).
- **A cluster without a CA is verified against the system roots** instead of silently not verified; `CLUSTER_ALLOW_INSECURE_TLS=true` is the
  explicit, logged opt-out. A kubeconfig loaded from the store is held to the same rules as one being imported.
- **The registry is bound to its place and plaintext is refused.** With a key configured, unsealed data is rejected unless
  `CLUSTER_STORE_ALLOW_PLAINTEXT_MIGRATION=true` (once, on the first start after turning encryption on); new data is sealed `enc:v2`
  (the name is authenticated data), old data still opens and is re-sealed at the next write.
- **Secrets**: `kubectl.kubernetes.io/last-applied-configuration` and `managedFields` are removed from a Secret in the YAML view, the diff
  and "All resources" (the first holds the values in plain text).
- **Metrics and alerts read through `PROMETHEUS_URL` / `ALERTMANAGER_URL`** (Vinaire's own identity) now first ask the cluster whether the
  *caller* may `get` the virtual resource `metrics.vinaire.io` (granted by the chart's `-viewer` and `-reader`).
- **The git clone is capped** (`GITOPS_MAX_CLONE_BYTES`, 64 MiB per response); the guarded HTTP client no longer lets a proxy hide a
  forbidden target; the SSH host-key probe needs a secure transport, only port 22 (or `PROVISION_SSH_PORTS`), is rate-limited per person
  and answers every failure alike; with passwordless `sudo` the SSH password is no longer sent to the remote shell.
- **The k3s installer and the kubeadm CNI manifests are checked by sha256** before they run (the installer comes from a release tag, not
  from `get.k3s.io`); a replacement `kubeadm.json` must carry the digests.
- **The audit log names token sign-ins** (the token's own user, else its stable id) and records the client address through
  `TRUSTED_PROXIES` only.
- **Go 1.27.5** (GO-2026-6859 in `net/http`) and `golang.org/x/net` 0.65 (CVE-2026-78661); base images are pinned by digest, every GitHub
  Action by commit, and `ci.yml` has `permissions: contents: read` (`TestWorkflowActionsArePinnedByCommitAndLeastPrivilege`).

### Changed
- **Upgrade notes (breaking for some installs).** (1) Behind an ingress, token sign-in now needs `trustedProxies` set (or TLS on Vinaire).
  (2) Clusters added without a CA and with a self-signed certificate stop connecting: add the CA, or set `CLUSTER_ALLOW_INSECURE_TLS=true`.
  (3) With `PROMETHEUS_URL`/`ALERTMANAGER_URL`, people need `metrics.vinaire.io` `get` — the chart's roles have it; custom roles need
  the rule. (4) The chart's `-rbac-admin` may `bind` only `-reader` and `-viewer`; give `-installer`/`-admin` with `kubectl`, or add a
  `bind` rule of your own. Granting `-installer`/`-admin` cluster-wide is cluster-admin-equivalent. (5) `CORS_ALLOWED_ORIGINS` is empty by
  default (same origin); `npm run dev` sets it for the dev frontend. (6) A person's new ServiceAccount is named `oidc-<user>-<hash>`;
  existing ones keep their names. (7) Saving a Secret from the YAML editor drops its `last-applied-configuration` annotation.

### Added
- `charts/vinaire/examples/values-enterprise.yaml` — two replicas, shared sessions with `staleLimit: 1m`, network policy, secure cookie.

## [1.4.2] - 2026-10-30

### Added
- **A drill of the renewal of a Keycloak session with two real pods and a real Keycloak (Phase 113, `scripts/chaos-keycloak.sh`, a CI
  job).** A person signs in through Keycloak (the form is walked with curl), the credential comes due while one pod is cut off from
  the API: that pod does not spend the refresh token and the session goes on, the other pod renews it (the realm rotates refresh
  tokens), and after the cut is lifted and the original credential has run out the person still works on the cut pod. About 13
  minutes; PR-only.
- **"This installation" says when sessions have no stale limit (Phase 112).** With the shared session store and no `sessions.staleLimit`,
  the security checks show a low-severity note: this is the availability-first default, with what it costs and how to change it.
- **`sessions.staleLimit` — sessions can fail closed while the Kubernetes API is unreachable (Phase 111).** A replica that cannot read
  the shared sessions' Secret used to go on admitting the sessions it last saw for as long as the outage lasted, so a session revoked
  meanwhile elsewhere was honoured there. With `sessions.staleLimit: 1m` (`SESSION_STALE_LIMIT`) it refuses every session past that
  limit until the Secret can be read again (nothing is deleted). Default unchanged (empty).
- **A failure drill with two real pods (Phase 111, `scripts/chaos-ha.sh`, a CI job).** A login on one pod works on the other, a pod is
  deleted and nobody signs in again, a pod is cut off from the API and recovers without a new login.

### Fixed
- **A slow save of a rotated refresh token can no longer outlast the renewal lease (Phase 114).** The lease that lets one replica present a
  session's refresh token lasted 40 s, while saving the rotated token to the Secret could take up to about 47 s (five attempts of up to 8 s,
  with waits) after the calls to Keycloak and the API — a second replica could take the lease meanwhile and present the token Keycloak had
  just rotated away. The save's retries now stop after a 20 s budget and the lease is computed from the worst case (both provider calls,
  the save and its last call, plus a margin: about 76 s). A test with a store that hangs and a second replica that keeps asking fails on
  the old lease.
- **Helm accepted a `sessions.staleLimit` the backend then refused to start with (Phase 114).** `5s` passed the chart's schema, and the
  pods crash-looped on "shorter than 10s"; `0` was refused by Helm though the backend takes it. The schema now takes exactly what the
  backend takes in its plain forms (empty or `0`, or at least 10 s in seconds, minutes and hours, such as `90s`, `1m`, `1h30m`) and stops
  the rest before the install touches the cluster; a test compares the two through the real `helm template`.
- **A mistyped `SESSION_STALE_LIMIT` no longer switches the protection off (Phase 112).** `60sec` used to be read as "no limit"; now
  Vinaire refuses to start with a message (a value must be a Go duration of at least 10 s; empty or `0` is off).
- **A short API outage no longer ends a Keycloak session at renewal (Phase 112).** If the provider had just rotated the refresh token and
  the shared Secret could not be written, the new token was lost and the person had to sign in again. The save is now retried for
  about 8 s. A longer outage still ends that session (tested and documented).
- **During an API outage a request no longer waits out the API's timeout (Phase 111).** The drill showed every request on a cut-off
  replica hanging 10 s or more; after the first failed read, retries now run in the background.

### Changed
- **Signing out is confirmed only when the session is really ended (Phase 109).** With `sessions.store: secret`, *Sign out* used to answer
  "ok" and clear the cookie even when the Kubernetes API refused to delete the session, so a copy of the cookie could still work on
  another replica. Now the answer is `503`, the cookie stays and the menu says "you are still signed in — try again".
- **"Update the look of the sign-in page" never assumes a Keycloak (Phase 109).** A single Keycloak found in the cluster is no longer
  picked unless the saved issuer points at it; otherwise you choose it, or "None of these — my Keycloak is outside this cluster".
- **The chart upgrade test covers every release since 1.3 (Phase 108).** CI used to upgrade from the oldest and the newest earlier
  release only. It now also upgrades from each release since 1.3.0 with `--reuse-values`, and once more with NetworkPolicy, an http
  Keycloak and `trustedProxies` switched on.
- **How fast a revoked session stops working is now stated and tested (Phase 107).** With shared sessions another replica may honour
  a revoked session until it reloads the Secret: 3 s, never more than 5 s in normal operation (docs/security). A test fails if the
  cache time is raised past that. Revocation stays bounded, not instantaneous.

### Fixed
- **"Update the look of the sign-in page" changes one Keycloak (Phase 106).** It used to mount the theme into every Keycloak found
  in the cluster (each one restarts). Now it picks the one the saved issuer points at (an in-cluster address), or the only one
  found, or asks which one — and says which will restart. Other Keycloaks are never touched.
- **Ending a session is reported only when it is saved (Phase 105).** With `sessions.store: secret`, *Revoke* used to answer "ok" even
  when the Kubernetes API refused to delete the session from the shared Secret, so another replica could still honour it. Now the
  answer is `503` ("still valid, try again") and nothing is forgotten locally until the deletion is saved.

## [1.4.1] - 2026-10-28

### Added
- **One button for Keycloak's sign-in look (Phase 99).** Settings → Sign-in now checks which theme the realm's sign-in page really
  serves (a read of the public page, no password) and, when it is not the Vinaire one, offers *Update the look of the sign-in page*:
  it adds the theme to a Keycloak that runs in the cluster, waits for it to come back and switches the realm to the theme with the
  administrator's login (used for one request, never kept; *Use the password Vinaire generated* fills it in for a Keycloak Vinaire
  installed). New routes `GET /api/v1/auth/keycloak/theme-check` and `POST /api/v1/auth/keycloak/login-theme`; the latter is audited as
  `keycloak-login-theme`.

### Changed
- **Incompatible: `trustForwardedFor` now needs `trustedProxies` (Phase 102).** The login throttle used to believe the first
  `X-Forwarded-For` entry from any client, so a client that reached Vinaire directly could pick its own address and walk around the
  per-address counter. Now `X-Forwarded-For` is believed only from the proxies named under `trustedProxies`, and read from the
  right. **If you have `trustForwardedFor: true` and an empty `trustedProxies`, the header is ignored after the upgrade**: failed logins are
  counted by the address of the connection (behind one ingress that is its address, shared by everybody) until you name your proxy.
  "This installation" in the security checks shows a warning for exactly that combination, and the log says so at start. The production
  example now names a proxy. Private ranges are never trusted automatically.
- The address Keycloak sends the browser back to (`publicOrigin`) believes `X-Forwarded-Proto` only from `trustedProxies` too.
- **NetworkPolicy and a Keycloak on plain http (Phase 103).** With `networkPolicy.enabled` and `keycloak.allowHttpPrivateNetwork` the
  chart now also lets Vinaire out to TCP port 80 of 10.0.0.0/8, 172.16.0.0/12 and 192.168.0.0/16 (before, a policy cut Vinaire off
  from such a Keycloak). **This opens port 80 of every private address, not only the Keycloak**; set
  `networkPolicy.httpKeycloakEgress: false` and name the Keycloak under `extraEgress` to be stricter. Public addresses and 169.254.0.0/16 are
  never included. A Keycloak inside the cluster behind a Service is CNI-dependent and not verified - use `extraEgress`.
- "This installation" warns when the NetworkPolicy is on but `networkPolicy.ingressFrom` is empty (any source may reach Vinaire).

### Fixed
- **A revoked session could come back (Phase 100).** With shared sessions (`SESSION_STORE=secret`), ending a session on one replica while
  another was renewing it could write the session back, and the request being renewed was still served. Renewal now writes only if
  the session is still in the store (a version-checked patch, `PutIfPresent`), and a session that ended meanwhile stays ended.
- **The write rate limit counts people, not names (Phase 101).** It was keyed by user name, so two people with the same `preferred_username` under different realms shared (and could exhaust) one limit. It now uses the session's owner key (issuer + subject, or the pasted token).

## [1.4.0] - 2026-10-25

### Changed

- **Behind a reverse proxy that ends TLS, name the proxy (Roadmap Phase 96) — an upgrade note.** Vinaire used to believe `X-Forwarded-Proto: https` from anyone, so a client that reached it directly could send the header and have a password, a token or an SSH key accepted over plain http. It now believes the header only from an address listed under the new chart value `trustedProxies` (`TRUSTED_PROXIES`), and the list is **empty by default**. **If TLS ends at your ingress controller or proxy, a password, token or SSH key sent through it is refused ("may only be sent over HTTPS") until you add the proxy** — the refusal names the address Vinaire saw, and the install notes say so. Signing in with a pasted token is not affected. List the proxy's own address, not a whole network; `0.0.0.0/0` is refused at start, and wide ranges are reported in Settings → Security → "This installation".

### Fixed

- **Two replicas no longer fight over one Keycloak session (Roadmap Phase 95).** With `replicaCount > 1` and a Keycloak that rotates refresh tokens, two replicas could renew the same session at the same moment: one presented a refresh token the other had just spent, Keycloak refused it (and may treat the reuse as theft), and the person was signed out. Renewal now takes a lease in the shared session Secret (a version check on the Secret — no extra rights needed): only the replica that holds it presents the refresh token, the others wait for its result and use it; if the lease can't be taken the token is simply not rotated and the next request tries again. A lease whose holder died lapses by itself after about 40 seconds. A single replica is not affected.

### Added

- **A Keycloak that is already running can get Vinaire's sign-in theme (Roadmap Phase 91).** If the sign-in page showed only the name "Vinaire" and everything else was Keycloak's own look, the theme was simply not in that Keycloak (a Keycloak installed before the theme existed has none): the setup then skips it, and used to say so only in a small line. Settings → Sign-in now finds the Keycloak in this cluster and has a button, "Add the theme to this Keycloak", that creates the theme's ConfigMap and mounts it into the Keycloak (one restart), as you, through the generic YAML create and update; after it, run the setup again and the realm switches to the theme. A skipped theme is shown in warning colour with what to do. The theme itself was rebuilt on PatternFly's own colour variables, so the inputs, buttons, links, errors and the other Keycloak pages follow, in both dark and light; checked on Keycloak 26.0, 26.5 and 26.7.

- **The Ingress page shows what the Ingress does (Roadmap Phase 89).** Opening an Ingress from Routing used to show only its kind, namespace and labels. It now shows the class and the address the controller gave it, a table of routes (host, path and its type, the Service and port it goes to — a link to that Service — and whether the host is served over HTTPS), the TLS block (hosts and the Secret, a link to it) or a plain "no TLS" with what to add, the default backend and the annotations. Each host and backend has a Copy button, a host has an Open link, and "Edit (YAML)" opens the YAML tab, whose apply is the generic one — no new way to write. It reads only what the page already read, as you.

## [1.3.1] - 2026-10-25

### Documentation

- **The documentation was audited against the code, and is now checked.** The README (and its Russian twin) described three roles when the chart ships seven, listed an upgrade note from 0.3.0, and said nothing of the login theme, session renewal or the version display; the in-app help said the API server must always trust Keycloak (not so in the ServiceAccount mode) and that Vinaire talks to Keycloak over https only; `docs/security.md` had stale counts and no row for the installation checks; the threat model, the review package, the gap analysis and the releasing notes lagged the same way. All corrected, with the two known gaps (`X-Forwarded-Proto`, renewal with several replicas) now stated as residual risks. Three new tests fail the build when a link goes nowhere, when the docs name a chart value that `values.yaml` lacks, or an environment variable nothing reads; and `AGENTS.md` now says every phase updates and checks its documentation.

### Security

- **CI installs only pinned tools (Roadmap Phase 97).** k3d and Helm were installed by scripts fetched from a moving branch, and `govulncheck` and `gosec` at `@latest`. Now `.github/tool-versions.env` fixes every version, k3d and Helm are downloaded as release binaries and checked against the sha256 written there (`.github/scripts/install-tools.sh`; a mismatch refuses to install), the Go scanners are installed at a fixed version, and a test (`TestWorkflowsInstallNothingUnpinned`) fails the build if a workflow pipes a download into a shell, fetches from a branch or uses `@latest`.

### Fixed

- **"PVC near capacity" on the Overview shows real data (Roadmap Phase 90).** The card was a stub that said "Not available yet" whatever the cluster held. It now reads how full the volume claims are from the cluster's Prometheus (the kubelet's `kubelet_volume_stats_*`, as you) and says which of three things is true: some claims are at or above 80% (counted, fullest first), none is ("N of M measured, all below 80%"), or nobody can tell — with the reason (no Prometheus, Prometheus didn't answer, or the kubelet reports no usage for those volumes, which it doesn't for some storage such as k3s's local-path). It never shows a made-up zero.
- **A Keycloak session survives a slow Keycloak, and no longer loses its refresh token (Roadmap Phase 94).** Two defects in the renewal of 1.3.0: (1) one 15-second deadline covered both the call to Keycloak and the minting of the new Kubernetes credential, so a Keycloak that never answered used up the time the second call needed and a person was signed out although the one-hour grace period had barely begun; each call has its own deadline now, and a renewal no longer dies with the request that happened to start it. (2) Keycloak rotates the refresh token on every use, but when the Kubernetes credential could not be minted the new token was dropped along with the unsaved session, and the next renewal presented the spent one — `invalid_grant`, session over; the rotated token is now always saved.
- **A background job's owner no longer depends on the display name (Roadmap Phase 93).** Who may watch an install or a node-provisioning job was decided by `user:<preferred_username>`, so two people with the same name in different realms (or one person after a rename) got the same key, although the identity everywhere else has been issuer + subject since 1.2.3. The key is now a hash of issuer and subject (a pasted token: a hash of the token); the session-revoke audit line carries the person's name separately. A job still running when Vinaire is updated is no longer shown to its author — start it again.
- **`helm upgrade --reuse-values` no longer fails after a release that lacks a newer value (Roadmap Phase 92).** Upgrading 1.2.3 to 1.3.0 stopped with `nil pointer evaluating interface {}.create`: `--reuse-values` replaces the new chart's defaults with the old release's values, so a key added since (`rbac.reader.create`) was missing and the template read it. Every template now first fills in, in place, only the keys that are **absent** with the chart's defaults (`files/defaults.yaml`, an exact copy of `values.yaml` that a test keeps in step); a value you set — `false`, `0` or empty included — is never replaced, and a fresh install renders exactly as before (checked: identical output). CI has a new job that installs the oldest and the latest earlier release from their tags and upgrades each to the checkout with `--reuse-values`.

### Added

- **The version of Vinaire is shown (Roadmap Phase 88).** The user menu (the round button in the top bar) and the Settings header say which release is running ("Vinaire 1.3.0"). The chart sets `VINAIRE_VERSION` to the image tag; without it (a run from source) it says "dev". It comes with the existing `GET /api/v1/auth/me`, so there is no new route and the version is not shown before sign-in.

## [1.3.0] - 2026-10-24

### Fixed

- **"Read only" in Settings → Sign-in bound a role that is not read-only.** The first-person presets added in 1.2.3 labelled the chart's `-viewer` role "Read only" (and built "Administrator of Vinaire" on it), but `-viewer` means *use Vinaire fully*: it reads Secrets, opens a shell in any pod, restarts and deletes workloads and pods and deletes namespaces. The chart now has a role that really only looks, `<fullname>-reader` (get/list/watch of what the pages show — no Secrets, no `pods/exec`, no port-forward, no change of any kind; `rbac.reader.create`, on by default, unbound), the presets bind it, "Administrator of Vinaire" is now reader + admin + rbac-admin, and the `-viewer` presets say plainly what the role includes. **If you bound `-viewer` from the 1.2.3 wizard believing it was read-only, replace that binding with `-reader`** (the rbac-admin role may hand out the new role too).

### Added

- **Warnings about how Vinaire itself is set up (Roadmap Phase 86).** Settings → Security has a new group, "This installation": sign-in switched off, a development-only switch on, the cluster registry stored unencrypted, `cookie.secure=false`, Keycloak reachable over plain http, an audit log that doesn't survive a restart, sessions kept in memory, no NetworkPolicy. Each says why it matters and which chart value changes it. It reads Vinaire's own settings (and two informational variables the chart now sets), writes nothing and changes no default; what it can't know shows as "unknown", never "pass".
- **Keycloak's sign-in page in Vinaire's look (Roadmap Phase 85b).** A login theme named `vinaire` — Keycloak's own page restyled with Vinaire's colours (dark and light) and the realm's name instead of Keycloak's logo, English and Russian — so signing in through Keycloak feels like Vinaire while the password still never reaches Vinaire and passkeys, two-step codes and password reset keep working. The Keycloak that Vinaire installs itself gets it mounted automatically; for any other Keycloak the setup wizard hands out the theme as a zip (unpack into `themes/`) or a ConfigMap. The wizard's new checkbox (on by default) sets the realm's theme once Keycloak reports the theme installed.
- **A Keycloak session no longer ends mid-work, and a disabled person is cut off within minutes (Roadmap Phase 84).** Until now the session was exactly as long as the Kubernetes credential Vinaire obtained at sign-in, so either people were thrown back to the login screen while working or the credential was long and someone disabled in Keycloak kept working until it ran out. The credential is now short (`sessionTokenTTL`, 30 minutes by default, 10 minutes to 2 hours) and the session long (`sessionMaxTTL`); while a person is active, shortly before the credential ends, Vinaire presents the refresh token to Keycloak and, if Keycloak still vouches for them, gets a new credential. If Keycloak says no — the user was disabled, their Keycloak session ended, the token was revoked — the Vinaire session ends at once; if Keycloak can't be reached the session carries on for up to an hour since it last confirmed the person, then ends; a refreshed token for someone else ends it; and a renewal never creates an account, so deleting a person's account still cuts them off. The refresh token stays on the server (sealed in the shared session store, never sent to the browser or listed). Renewal is audited as `oidc-token-renewed`. It also works for a cluster whose API server trusts the issuer (the ID token itself is renewed). Without a refresh token from the provider nothing changes.
- **A browser test of the whole Keycloak sign-in runs in CI (Roadmap Phase 83).** A new `keycloak-e2e` job builds the image, installs the chart into a throwaway cluster, starts a real Keycloak and drives Chromium through: setting Keycloak up from Settings, a person signing in (replacing a temporary password), landing back on the same Vinaire, being a ServiceAccount of their own with no rights, getting the read-only role (reads, cannot delete, cannot list Secrets), and signing in again to the same account. It runs on pull requests.

## [1.2.3] - 2026-10-23

### Security

- **A person who signs in through Keycloak is now identified by issuer *and* subject.** Until now the account Vinaire gave a person (Phase 80) was found by the subject alone, so the same subject under another Keycloak or realm — for example after moving to a different server with an imported realm, or with a user created with a chosen id — would have reached the first one's account and its rights. The account now carries a label made from both, plus the issuer as an annotation.
  **Upgrading from 1.2.0–1.2.2:** nothing to do. On its first start Vinaire pins the issuer it is set up with; the accounts made before are *claimed* — relabelled in place, keeping their name and therefore their RoleBindings — when their person next signs in under that issuer, audited as `oidc-account-adopted`, and under no other. The chart's Role for Vinaire in the users' namespace gains `patch` on ServiceAccounts for this (still only there). If you point Vinaire at a different Keycloak, people are new accounts with no rights, as they should be.

### Fixed

- **After signing in through Keycloak the browser no longer lands on `http://localhost:3100`.** The backend's development default for `FRONTEND_URL` was used by every Helm install that didn't set `frontendURL`. The chart now always passes `FRONTEND_URL` (`/` — Vinaire serves its own UI), and the backend itself defaults to `/` whenever it serves the UI (`STATIC_DIR`, as in the image), keeping the `:3100` default only for `npm run dev`.
- **A Keycloak session no longer ends after an hour when `SESSION_MAX_TTL` isn't set** (running the image or the binary without the chart; the chart always sets it, 12h by default). The token Vinaire obtains for a person then lived one hour while the docs said otherwise; the default is now four hours, stated in `docs/security.md`.
- **`npm audit` passes again:** `dompurify` is raised to 3.4.17 (it reached the build through `monaco-editor`).
- The README's install and verify commands named chart 1.0.0; they now name the current release, and `scripts/release-prepare.sh` keeps them on it.

### Changed

- **The first person signing in through Keycloak is no longer pointed at `cluster-admin`.** Settings → Sign-in offers sets of the chart's roles — administrator of Vinaire (viewer + admin + rbac-admin, recommended), read only, read and install, read and operate nodes — and prints the matching `kubectl` commands; `cluster-admin` stays available last, behind a warning. The chart passes its role prefix to Vinaire (`ROLE_PREFIX`) so the commands name the right roles.

### Documentation

- `docs/security-review.md` (EN, RU) now describes the ServiceAccount identity broker next to the ID-token path (trust boundaries, critical paths, known limits); `docs/security.md` (EN, RU) gets a table of defaults worth reviewing for a permanent install (audit on a volume, NetworkPolicy, sessions in memory, cookie, http Keycloak, token lifetime, groups).

## [1.2.2] - 2026-10-22

### Added

- **Keycloak sign-in now works without the cluster trusting Keycloak (Roadmap Phase 80).** After setting up Keycloak from Settings → Sign-in, Vinaire used to hand Keycloak's ID token to the Kubernetes API and print `--oidc-*` flags for the API server — but Kubernetes accepts an OIDC issuer over https only, so with an http Keycloak (a home server) the wizard said all was well while every call came back 401. Vinaire now verifies the sign-in itself and gives each person a ServiceAccount of their own in a dedicated namespace (`<release>-vinaire-users`, chart value `keycloak.userNamespace`) with a short-lived token for it, so nothing about the API server or K3s needs to change, Kubernetes RBAC still decides everything, and a new account has no rights until a role is bound to it. If Keycloak is down only new sign-ins wait; pasting a token still works. The Sign-in tab lets you choose how people reach the cluster and shows the first administrator's `kubectl` command, and the user menu shows the name the cluster knows you by (`GET /api/v1/auth/me`). The chart creates the namespace and a narrow Role (ServiceAccounts get/list/create and their tokens, in that namespace only). Audited as `oidc-user-provisioned` and `oidc-token-issued`. Keycloak groups are not carried over.

### Fixed

- **The Keycloak wizard no longer pairs an http Keycloak with the API-server mode**, which printed flags (`--oidc-issuer-url=http://…`) that Kubernetes refuses.

## [1.2.1] - 2026-10-22

### Added

- **Keycloak sign-in on a home server without a certificate (Roadmap Phase 79).** Setting up sign-in through Keycloak refused an `http://` Keycloak, and refused the administrator's password over plain http, wherever Vinaire was not on loopback. The operator can now allow plain http for a private network only — `keycloak.allowHttpPrivateNetwork` in the chart (`OIDC_ALLOW_HTTP_PRIVATE_NETWORK`), off by default: Keycloak may be reached over http, and its administrator's password may arrive over http, only when the address is RFC 1918, `100.64.0.0/10` (NetBird/Tailscale) or IPv6 unique-local; the address is checked where the connection is made, so a name that resolves to a public address is still refused, and an https to http redirect is never followed. The Sign-in tab says whether it is allowed. The session cookie still needs `cookie.secure=false` over http.
- **Real-installation checks in CI (Roadmap Phase 78).** The integration job now installs what the "Install from an image" wizard builds — its own code renders the manifests — for PostgreSQL and Redis on the k3d cluster and checks what usually breaks: the instance and its volume claim are found, data survives the pod being recreated, a dump succeeds, it loads into a new instance, a restore never goes over its source, version changes are validated, deleting the instance keeps its claim and its backups.
- **Material for an independent security review:** `docs/threat-model.md`, a new verified property (24) and a residual risk in `docs/security.md`, and fuzz tests for the new parsers (`FuzzRequestValues`, `FuzzLoadConfig`, `FuzzPlanUpgradeTag`, `FuzzPlanRevertAnnotation`).
- **Change the version of an application installed from an image (Roadmap Phase 77d).** The Instances page has a "Version" action: for an image install it changes only the image tag (the repository stays the running one), can take a dump first and waits for it, requires an explicit acknowledgement for a change of major version, refuses a lower major, and can go back to the previous image; for a chart it opens the Marketplace's upgrade. Audited as `instance-upgrade` / `instance-revert`.
- The chart's new unbound role is `<fullname>-lifecycle-admin` (backups, restore and version change of image installs).
- **Restore from a backup, into a new instance (Roadmap Phase 77c).** A dump is loaded into another, new instance of the same database in the namespace (a Job in that instance's image, reading the backup claim read-only; the target's name must be typed), never over the one it came from; a volume snapshot is restored into a **new** claim. Redis and Valkey are restored from a snapshot, since a running server does not load an RDB file. Audited as `backup-restore` / `backup-restore-snapshot`.
- **Backups of an application installed from an image (Roadmap Phase 77b).** From the Instances page: a **dump** of a PostgreSQL, MySQL, MariaDB, Redis or Valkey now or on a cron schedule (a Job / CronJob running in the instance's own image with a fixed script; the password is passed as a reference to the instance's Secret, never read by Vinaire), to a **volume claim** in the namespace or to an **S3 store the operator configured** (`backup.targets` in the chart / `BACKUP_TARGETS`; the person names a Secret with the keys), and **volume snapshots** where the cluster supports them. Backups can be listed and deleted (files already written stay). The rights are the new, unbound `<fullname>-lifecycle-admin` role. Backups never carry the instance label, so deleting an instance keeps them. Audited as `backup-create` / `backup-delete`.
- **Instances (Roadmap Phase 77a).** A new page lists the applications installed from the Marketplace or from an image as *instances* — everything that belongs to each (workloads, Services, volume claims, Secrets) — and `GET /api/v1/instances` backs it (read-only, as the caller; a kind the caller may not list is reported, not hidden). Deleting an instance shows what goes and what stays: volume claims always stay unless each is ticked by name, and the instance's name must be typed. It adds no write path — it uses Helm uninstall and the existing workload and volume-claim deletes.


### Fixed

- **A row in Routing now opens inside Routing.** Clicking a Service, a NodePort/LoadBalancer or an Ingress used to land on the "All resources" page with the Settings header, so editing an Ingress (HTTP to HTTPS, a wrong host) felt like being thrown into Settings. It now opens at `/network/detail` — the same overview and YAML editor, with Routing kept selected in the sidebar and a way back to the list. The rows of the Gateway API tab (Gateways and HTTPRoutes), which were not clickable at all, open there too.

## [1.2.0] - 2026-10-16

### Added

- **The audit log can survive the pod.** It was written to an `emptyDir`, so replacing the pod lost it. The chart has `audit.persistence` (off by default, the rendered chart is unchanged): `enabled`, `size`, `storageClass`, or your own `existingClaim`. The claim is mounted at `/audit`, kept on `helm uninstall`, and the Deployment is then replaced rather than rolled (a ReadWriteOnce volume has one writer, so it needs `replicaCount: 1` — the chart refuses more). `docs/security.md` (and the Russian one) now say how to keep the log either way: the volume, or the container's stdout (`audited action` lines) shipped to Loki or a syslog.
- **Installs warn before they fail.** The install plan of a chart now also says when it creates objects of a kind this cluster doesn't know and doesn't bring (an instance chart without its operator — "install the operator's chart first"), a Service of type LoadBalancer that nothing in the cluster would answer (no cloud provider, MetalLB, kube-vip or k3s service load balancer), and an Ingress on a database's chart (an Ingress carries HTTP, a database speaks TCP). "Install from an image" shows its own warnings through the new `GET /api/v1/install/environment` (StorageClasses, the default one, whether a load balancer exists — all read as the caller): no default StorageClass or a class that doesn't exist (the volume would stay Pending), a LoadBalancer nobody answers, no volume at all, and — for anything that keeps data — that nobody makes a backup of it.
- **A pod that doesn't start now says why, in plain words.** The pod page gets a diagnosis (`diagnosis` in `GET /api/v1/pods/{namespace}/{name}`, from `internal/diagnose`), read from the pod's conditions, its containers' states and its events: an image that doesn't exist / needs a login / can't be reached / is rate-limited, an image still being downloaded, no node with enough CPU or memory, a node selector or taint nothing satisfies, a claim that is missing or not bound, a Secret or ConfigMap that doesn't exist, a volume that can't be mounted, a node whose network can't set the pod up, a container killed for memory (with its limit), one that exits at once (the exit code explained: 126, 127, 137, 139, 143), a failing readiness or liveness probe, an evicted pod. Each finding has a fixed title, the cluster's own message and what to do about it; a situation it doesn't recognise gets no guess. The image wizard's wait for the new pod shows the same diagnosis instead of a generic line, and a Helm install's pod list has a "Why?" link to it.
- **The exporter for a PostgreSQL or Redis, in one click, from its dashboard.** When Vinaire finds a database with no metrics, its dashboard shows a form filled in from the cluster — the instance's Service and port, the user and database (app for an instance made with "Install from an image"), the Secret that holds the password and its key — and "Install the exporter" installs the Marketplace's `prometheus-postgres-exporter` / `prometheus-redis-exporter` next to it, as the signed-in user, through the usual audited install. The password is neither read nor typed: the exporter is given the Secret's name and key. Prometheus finds the exporter through annotations on its Service (the metrics stack Vinaire installs) or a ServiceMonitor (kube-prometheus-stack); a minute later the form disappears and the charts fill in. Redis with no password is assumed when no Secret is named after it, with a box to undo that. Verified end to end: PostgreSQL → exporter → `pg_up = 1`, Valkey → exporter → `redis_up = 1`.
- **MinIO and Keycloak: what to switch on, spelled out.** They serve their own metrics, so no exporter is offered; their dashboards, when the application is found but silent, show the two commands to run (`MINIO_PROMETHEUS_AUTH_TYPE=public` / `KC_METRICS_ENABLED=true`, and the `prometheus.io/*` annotations on the Service), with the instance's own names filled in. Vinaire does not change an application that already runs. The help section "Метрики, логи, алерты" now describes the dashboards, the exporters, these commands and "Add to Grafana" (it still said there was no Grafana integration).
- **Dashboards follow what is installed.** `GET /api/v1/apps/detected` finds the well-known applications among the pods the caller may list — PostgreSQL, Redis/Valkey, MinIO, Keycloak — by the repository of their container images (an exporter is not the application it exports), grouped into instances (a StatefulSet, a Deployment). The Dashboards page now lists an application's dashboard only when the application runs in the cluster (or its metrics are in Prometheus anyway, for a database outside); the cluster, node and workload dashboards are always there. The dashboard says where it found the application, and when nothing reports its metrics it says so and offers the Marketplace's exporter for it.
- **Marketplace recipes for `prometheus-postgres-exporter` and `prometheus-redis-exporter`.** Which PostgreSQL / Redis, the password as a reference to an existing Secret (or a whole connection string in a Secret), and how Prometheus finds it (annotations on the Service — on by default — or a ServiceMonitor). Verified end to end: PostgreSQL → exporter → `pg_up = 1` in Prometheus.

### Fixed

- **Redis and Valkey with ACL keep their users across a restart.** "Use ACL" in "Install from an image" passed the user as command-line options, so it was created afresh at every start and anything added later with `ACL SETUSER` was gone. The users are now in an ACL file on the data volume (`/data/users.acl`, `--aclfile`): written once on the first start from the generated password — as a SHA-256 hash, the password itself is not left on the volume — and read at every start after that. Run `ACL SAVE` after changing users (Redis writes the file only then): a user saved that way survives deleting the pod, one never saved does not. The Marketplace recipe for the operator's charts now says plainly that its ACL file comes from a read-only Secret, so users made at runtime are not kept there.
- **The disk chart of a node and of the cluster no longer says "No filesystem data" on k3s.** Metrics → Filesystem read only cAdvisor's `container_fs_usage_bytes`, which containerd (k3s and most current clusters) doesn't fill for containers and kube-prometheus-stack drops for the root cgroup. For a node and for the whole cluster, when cAdvisor has nothing at all, the chart now uses the node-exporter's `node_filesystem_*` (used = size − available of the real root disks, each block device once, one line per device; a node is found through `node_uname_info`). A pod's or a workload's disk chart, which only cAdvisor can answer, now says why it is empty (the container runtime doesn't report it) and where the node's disk is instead; with no node-exporter at all it points at the Metrics stack page.
- **A chart that needs a value no longer fails at install time with Helm's raw sentence.** Installing `prometheus-postgres-exporter` from the Marketplace died with "config.datasource.password is required when not using config.datasource.passwordSecret…". The install page now renders the chart first, reads what it asks for and shows "This chart needs a value before it can be installed" with the chart's own words and a field for each way of giving it (a Secret reference is preselected, so the password stays out of Helm's release record; "Create the Secret with a generated password and use it", or an existing Secret, or a typed/generated password); the answer is written into the values, the chart is checked again, and the next missing value (if any) appears. It works for any chart whose message names its values — as a dotted path, as a YAML example (`cluster:` / `name: …`), or as a new key inside a known map — and Install stays disabled until the chart renders. A `fail` after a lookup of something in the cluster ("Secret … not found") is not treated as a requirement, because a client-side render can't see the cluster.
- **Settings → Sign-in is easier to fill in.** The Keycloak version in "I don't have Keycloak yet" is a drop-down of the registry's full versions (the latest first and marked; "Another version…" lets you type one) instead of a text box; every field of the sign-in wizard says where its value comes from and what the default is, and is filled in from the Keycloak just installed; and the help section "Вход по логину и паролю" was rewritten for the current flow (the Sign-in tab does the realm and the client itself; the environment variables are only for an operator who sets it up in advance) — in Russian and English.
- **"All resources" and "Security checks" now open inside Settings.** They stay pages of their own (the addresses `/resources` and `/security` are unchanged), but the Settings title and tab bar are on them too — and on an object opened from "All resources" — with the current page marked, so a click on "Sign-in", "Custom Resources" or "Справка" goes straight to that tab instead of having to find the way back.
- **Dashboard legends no longer spill out of their cards.** The legend of a chart sat inside the chart's fixed-height box, so a long list of pods ran past the card and was cut off; it is now below the chart (the card grows), a long name is cut with an ellipsis and shown in full on hover, and a series that lacks the legend's label (`{pod}` on a series without a pod) is called "(no label)" instead of showing the raw placeholder.

## [1.1.0] - 2026-10-14

### Fixed

- **The bell no longer lists alerts that have already resolved.** Alertmanager keeps a resolved alert for a while (its `endsAt` is already in the past); those are now left out, and silenced or inhibited ones are marked as such and don't count as news.

### Added

- **Keycloak for Vinaire's sign-in, installed in one click.** Settings → Sign-in has a new card "I don't have Keycloak yet": give a namespace and the address Keycloak will be reached on (and whether it has https — the ingress controller's own certificate, or a certificate Secret), and Vinaire creates a PostgreSQL and a Keycloak of their own (the official images, as in "Install from an image") plus an Ingress, waits for Keycloak to start and fills in the sign-in form below with its address and the generated administrator, so one more click sets the sign-in up. Everything is created through the generic YAML create as the signed-in user; the passwords are generated in the browser and live only in the Secrets `keycloak-db` and `keycloak`. Vinaire itself only talks to a Keycloak over https, so for sign-in the address needs https.
- **Dashboards: live charts from Prometheus, your own dashboards, and "Add to Grafana".** A new **Dashboards** page in the sidebar, drawn by Vinaire itself (no Grafana needed) from the cluster's Prometheus, as the signed-in user, refreshed every 10 s with a 15 min – 24 h window: built-in dashboards in groups — *Cluster overview*, *Nodes* (pick one node or all), *Workloads by namespace*, and, where the exporter's series are scraped, *PostgreSQL*, *Redis / Valkey*, *MinIO* and *Keycloak* (a dashboard whose series are missing says what to install). **"+ New dashboard"** is a constructor: panels (chart or single number, unit, one or more PromQL queries, legend), a metric finder that lists the metric names Prometheus has, and a live preview; a built-in one can be copied and changed. Saved dashboards are ConfigMaps `vinaire-dashboard-<name>` written through the generic YAML create/update as the caller (no new endpoint). **"Add to Grafana"** saves the dashboard as a ConfigMap labelled `grafana_dashboard=1`, which Grafana's dashboard sidecar picks up (variables become Grafana template variables); "Download Grafana JSON" gives the file instead.
- **Redis from the Marketplace: password or ACL.** Install recipes for the `redis` and `redis-replication` charts (ot-container-kit): one shared password, **ACL** (the default user keeps its own generated password for the operator, a named user `app` gets another for applications; the Secret holds `password`, `app-password` and the `user.acl` file and is wired to `redisSecret` and `acl.secret`), or none. The Secret is created from the page with generated passwords — nothing goes into the Helm values.
- **Notifications: "read" and an unread count.** The bell shows the number of unread alerts on its badge; each alert has "Mark as read", and "Mark all as read" clears the lot. Read and silenced alerts stay in the list, dimmed, under the unread ones. What was read is remembered in a cookie, per occurrence (an alert that fires again later is unread again).

### Added

- **Overview: the cluster's disk, and percentages on the cards.** A new "Cluster disk" card shows the nodes' disks added together — used against size, with a bar that turns amber at 75 % and red at 90 % — from the node-exporter's filesystem series in Prometheus (each block device counted once per node, however many places it is mounted; memory-backed, overlay and loop filesystems left out). Without Prometheus it shows only the size the nodes report as ephemeral storage and says what is needed for the rest. The CPU and memory cards now show the percentage next to "used / total". (`GET /api/v1/dashboard/summary` has a new `disk` field.)
- **MinIO AIStor from an image (the "Install from an image" wizard).** A new preset runs `quay.io/minio/aistor/minio` as `minio server /mnt/data --console-address :9001 --license /minio.license`, as in the owner's compose file: the licence is pasted into the form (the decoded `eyJ…` JWT; the encrypted `ZXlK…` block is refused), stored only in the instance's Secret, masked in the preview, and mounted read-only as the file `/minio.license` — in no environment variable. Root user, a generated password, 1 vCPU-light defaults, a data volume and the metrics open inside the cluster, as in the compose file. Tag lists now work for Quay's nested repositories (`quay.io/minio/aistor/minio`) and no longer show cosign's `sha256-….sig` tags. Run against the real image: the server formats its drive and reads the licence file.

### Added

- **Redis and Valkey from an image: an ACL option.** A check box "Use ACL" switches the instance from one shared password (Redis' default user, no user name) to a named user: the default user is turned off and a user (default `app`, may run every command, password generated) is created — what applications that sign in with a user name and password need. The Secret then also holds `username`. Checked against a real Redis 7.4: the named user signs in, the default user gets `NOAUTH`.

### Fixed

- **The Logs tab fills faster.** The backfill arrives as ~200 WebSocket messages and each one re-rendered the whole list (up to 1000 rows); lines are now collected and handed to the page once per animation frame.
- **Node and whole-cluster usage charts showed "No cpu data" on kube-prometheus-stack** (the "Full" profile of the Metrics stack page). Those charts read the node's root cgroup (`id="/"`), and kube-prometheus-stack's kubelet scrape drops every cgroup series that has no pod ("Drop cgroup metrics with no pod"), that one included — while pod and workload charts, which are built from pod series, kept working. The node and cluster queries now fall back to the sum of the pods' containers (CPU, memory) or pods (network, disk) when — and only when — the root cgroup has no series at all, so the two are never mixed. With the fallback the numbers are the pods' usage (the node's own overhead is not in them).

### Changed

- **The metrics stack's node-exporter no longer takes port 9100.** It runs with `hostNetwork`, so its port is a port of the node itself, and 9100 is where every other node-exporter expects to be — someone installing one later (or running one by hand) found the port taken by Vinaire. Both profiles (Prometheus, kube-prometheus-stack) now set `prometheus-node-exporter.service.port` and `targetPort` to **19100**; Prometheus finds the exporter through its Service, so nothing else changes. A stack that is already installed keeps its port until it is installed again from the Metrics stack page.

## [1.0.0] - 2026-10-12

The first public release. Everything below was built up over Roadmap phases 1–67; from here on, changes go into `[Unreleased]` and a release cuts them (see docs/releasing.md).

### Release

- **A release is made by one workflow run** (Roadmap Phase 64): `scripts/release-prepare.sh <version>` bumps the chart and cuts this changelog in a pull request; the Release workflow, run from `main` with that version, builds, signs (cosign), attests (SBOM, provenance), publishes the image and the chart to ghcr.io and creates the tag and the GitHub Release with these notes. `scripts/verify-release.sh` checks a published release. See docs/releasing.md.
- **Ready to open** (Roadmap Phase 65): the Go module path now matches the repository (`github.com/f1nn17/vinaire/backend`), the history was scanned for secrets (none found), and the README, `SECURITY.md` and `CONTRIBUTING.md` are written for outside readers.

### Added

- **Secrets: "Add or change a key".** A button on every Secret opens a small form (key, value, quick picks `username`, `password`, `dbname`, `host`, `port`) to add the login — or any key — to a Secret, or replace a value. The other keys are read through the audited reveal and written back unchanged (an update replaces the object), via the generic YAML update; a replaced key is flagged first.
- **Namespace filters are drop-downs** (Workloads, ConfigMaps, Secrets, Routing, Storage, Access control, Custom resources, All resources) listing the namespaces that exist, with "All namespaces" first, instead of a text box to type into.
- **Secrets: "where is the login?"** A Secret that holds a password but no user name now says where the login is — it looks in the workload that owns or uses the Secret (`POSTGRES_USER`, `MYSQL_USER`, `*_DB` …) — and a button copies it in as `username` / `dbname` (existing values are read through the audited reveal and written back unchanged, via the generic YAML update). Secrets made by the image wizard already carry `username`, `dbname`, `host` and `port`.
- **Topology: every namespace at once, and every kind of workload.** The graph opens on all namespaces (a drop-down lists them instead of asking to type one; "All namespaces" is the default and the choice is remembered), each namespace is a folded-open panel of its own, the cluster's `kube-*` namespaces start folded, and ConfigMaps/Secrets nothing uses are hidden unless asked for. StatefulSets, DaemonSets and Jobs are in the graph now (a PostgreSQL from the image wizard was missing because only Deployments were), and relations are matched inside a namespace, so same-named Services or same-labelled pods of different namespaces are no longer joined. `GET /api/v1/topology?namespace=all`.
- **"Services & Ingress" is now "Routing" (Маршрутизация), with Node ports and Load balancers tabs.** Beside Services, Ingress and Gateway API there are two lists of the Services published on a node port (with the address to reach them at: a node's IP and the port) and through a load balancer — same table as everywhere: filter, sort, columns, multi-select, delete, a click opens the object. **"Publish a Service outside"** puts a database (or anything) that is already running on the outside without touching it: it creates one more Service of type NodePort or LoadBalancer with the same selector and the chosen ports of an existing Service (preview shown, optional fixed node port, firewall warning); deleting that Service closes the door again. Created through the generic YAML create — no new write path.
- **Services & Ingress: a Services tab, multi-select, delete, edit.** The page now lists Services (type, cluster IP, external IP, ports) next to Ingresses and Gateway API; rows can be ticked and deleted in bulk (`DELETE /api/v1/services/{ns}/{name}`, `DELETE /api/v1/ingresses/{ns}/{name}`, audited, system namespaces and the `kubernetes` Service refused) and a click opens the object, whose YAML tab edits it.
- **Secrets: a Copy button** beside Show (reveals through the audited reveal and puts the value on the clipboard without drawing it). **Search** on the Secrets and ConfigMaps pages (name, namespace, keys; ConfigMaps also values) and links that open one object (`?namespace=&name=`).
- **From a workload to its Secrets and ConfigMaps in one click:** Deployment, StatefulSet, DaemonSet, Job and Pod pages list the Secrets and ConfigMaps they use (env, envFrom, volumes, imagePullSecrets) as links.
- **Image wizard: reach a database from outside.** Databases and brokers offer "No / NodePort / LoadBalancer" (an Ingress can't carry plain TCP), with an optional fixed node port, a warning, and the outside address shown after the install. The instance Secret now also holds `username`, `dbname`, `host` and `port` — not only the password.
- **Image wizard, Keycloak: the database finds itself.** The preset looks for the PostgreSQL that already runs in the cluster (the same Services the Marketplace's guided setup knows: the common chart's and CloudNativePG's) and fills its address and port; when the credentials Secret is in the install namespace it fills the user, the database and the Secret too, otherwise a click copies it into the install namespace through the audited reveal. No password is shown.
- **Image wizard: tags from a list, more programs.** The tag field offers the newest versions of the image from Docker Hub or quay.io (`GET /api/v1/images/tags?image=`, anonymous, through the guarded client, cached 10 min; a request names an image, never a URL) and warns about a tag that isn't among them. New presets: Keycloak (connected to an existing PostgreSQL through its Secret), nginx, Memcached, NATS, Grafana, Adminer, Uptime Kuma.
- **Namespace page: a Workloads tab** with the pods (and deployments, StatefulSets, DaemonSets, Jobs) of that namespace.
- **Overview: cluster usage history** (CPU, memory, network, disk of the whole cluster from Prometheus; `GET /api/v1/cluster/metrics`).
- **Russian interface: no all-capitals labels** ("УПАВШИЕ ПОДЫ" is now "Упавшие поды").
- **Install one instance from a publisher's image (Roadmap Phase 67).** Marketplace → "Install from an image": PostgreSQL, MySQL, MariaDB, Redis, Valkey, RabbitMQ, MongoDB or any image, with every value explained and checked and the three objects (StatefulSet, Secret with a generated password, Service) shown before they are created. Applied through the generic YAML create, as the caller — no new write path; the Secret and Service belong to the StatefulSet, so deleting it removes them.
- **Marketplace: filter by type — single instance / cluster / operator.** Every chart is told apart (by the operator's `roles` list in `catalog.json`, then by name: `*operator*`, `*-ha`, `*-cluster`, `*-db`) and a filter row separates what works once installed from clusters and operators, with a line explaining each; cards carry an `operator`/`cluster` badge. `GET /api/v1/catalog/charts?role=single|cluster|operator`.
- **Delete a Secret** (owner's decision of 2026-10-09): `DELETE /api/v1/secrets/{namespace}/{name}` and a Delete button on the Secrets page, for what an uninstalled chart leaves behind. The name is typed, system namespaces and Helm release records are refused; audited as `delete-secret`.
- **A list page remembers its tab** (Workloads tab and namespace, Marketplace, Storage, Network, Nodes, Settings, Access control) while you look at a detail page and come back; the detail pages' breadcrumbs name their tab.
- **Pages refresh themselves.** Lists and detail pages of resources (workloads, nodes, storage, namespaces, Helm releases, …) re-read every 5 s, so the result of a scale, restart or delete appears without reloading (the action's own refetch ran before the cluster caught up). Forms, install checks and searches do not poll.
- **Marketplace hides Bitnami by default.** Charts from the three Bitnami repositories (`unmaintained: true` in `catalog.json`) are left out of a search, with a check box "Show Bitnami charts (their images are no longer updated)" and a count of what is hidden; they carry a badge and a warning on the install page. Naming the repository shows them. The Marketplace is now translated (title, tabs, categories), and the catalog no longer reloads: a stale repository index is served at once and refreshed in the background (kept warm by a timer).
- **Marketplace: "Show the manifests".** In the "This install will create" box, the full YAML the install would apply, rendered locally with the values
  entered (`POST /api/v1/catalog/install/manifest`, a read as the caller): Secret values are replaced with `<redacted>`, capped at 512 KiB.
- **Guided setup for Bitnami's Keycloak and WordPress, and a hint for every other chart that bundles a database.** `bitnami-apps/keycloak` and `bitnami-apps/wordpress` now have recipes (own PostgreSQL / MySQL instead of the bundled one, administrator Secret, storage size, Ingress). A chart without a recipe that bundles a database the usual way (a `<db>.enabled` sub-chart plus an `externalDatabase` block) gets a box with a button that switches the bundled one off and adds the chart's own `externalDatabase` skeleton to the values.
- **Multi-select and delete on every Workloads tab.** The check boxes, the "N selected" bar and the typed-count confirmation now work on StatefulSets,
  DaemonSets and Jobs as well (they were only on Deployments and Pods), and those pages have a Delete button. New
  `DELETE /api/v1/{statefulsets,daemonsets,jobs}/{namespace}/{name}`: a plain delete as the caller with the pods removed in the background; audited.
- **Delete a volume claim (owner's decision of 2026-10-09).** `DELETE /api/v1/pvcs/{namespace}/{name}`, from the PVC page and from the list of
  volume claims left behind after an uninstall or a rolled-back install. Irreversible, so the claim's name must be typed, system
  namespaces are refused, and a claim a pod still mounts is refused with the pods named. Audited as `delete-pvc`; the chart's `-installer`
  role grants the verb.
- **Marketplace install: what it will create, and what the cluster lacks (Roadmap Phase 59, second stage).** Before Install the page lists
  the objects and the storage the chart will create and warns about a missing default StorageClass or ingress controller; under a
  "my own PostgreSQL" it checks that the Service has ready pods and that the Secret exists with the keys. New recipe sections
  (administrator account, storage size, resources, Gateway API HTTPRoute), recipes for Metabase and Grafana, "where to go next" hints
  after an install, and `CATALOG_RECIPES` for the operator's own recipes. After an uninstall the volume claims Helm leaves behind are listed.
- **Guided Marketplace setup (Roadmap Phase 59, first stage).** For Keycloak (both charts), Gitea and Nextcloud the install page now
  asks the questions that matter: *database* — the bundled one, or **your own PostgreSQL** (host, port, database, user and the name of
  an existing Secret holding the password; PostgreSQL Services found in the cluster are offered) — and *how to reach it* (Ingress with
  class and TLS Secret, NodePort, LoadBalancer). The answers become values in "Your values" and can be taken back by choosing
  another option; every generated set of values was checked to render with `helm template`. Also: "Start from the documented defaults"
  (the chart's own commented values.yaml as a template) and "Load a values file…", and a short guide on what each choice means.
- **StatefulSet, DaemonSet and Job pages show their pods and usage history (Roadmap Phase 66).** Their Overview now has the table of
  the object's pods and the CPU / memory / network / disk charts, the way a Deployment's does — one shared component for all four.
  New `GET /api/v1/{statefulsets,daemonsets,jobs}/{namespace}/{name}/metrics`; the detail responses carry `pods`, listed as the
  caller by the object's own selector.
- **Service, Ingress and HTTPRoute forms fill themselves in (Roadmap Phase 63).** Pick the application (or the Service) and the form
  takes its name, namespace, selector, ports, backend and port; an Ingress offers the cluster's Ingress classes, and there is a new
  HTTPRoute (Gateway API) form with a Gateway and Service picker. Everything stays editable and goes through the usual reviewed
  apply — no new write path.
- **Node and namespace Overviews in two columns (Roadmap Phase 62).** They were the only Overview pages still stacked in one column.

### Fixed

- The chart's `-viewer` role now also lets a viewer read `endpoints` and `ingressclasses`, which the install page's checks and the Ingress-class picker need.
- **Metrics and log search for a non-admin viewer.** The chart's `-viewer` role listed bare Service names for `services/proxy`, but the
  API server authorizes a service proxy by `scheme:service:port` (which is how Vinaire always calls it), so Prometheus and Loki
  answered "forbidden" to a viewer who had the right on paper. The role now lists `http:<service>:<port>` for the standard
  Services; a rule test fails if a bare name comes back.
- **Node metrics on the node's Overview, and they work with the community Prometheus chart (Roadmap Phase 61).** The charts
  (CPU, memory, network, disk) are now a card on the node's Overview instead of a separate tab. They previously looked for the
  `node` label only, so a Prometheus that names the node in `instance` / `kubernetes_io_hostname` (the community `prometheus`
  chart) always showed "No cpu data"; every common labelling is tried now. When there is still no data, the message says
  whether Prometheus isn't scraping the kubelet at all or has data it can't tie to the node.
- **Cancel with rollback for Marketplace installs (Roadmap Phase 60).** An install can now be stopped at any stage. Once Helm
  is creating objects, "Stop and roll back" interrupts it and uninstalls the release the install itself made (as the caller,
  audited `helm-install-rollback`); the same button undoes an install that failed halfway. A release that existed before is never
  touched, and the namespace and volume claims are not deleted behind your back — they are listed, with the existing namespace
  delete offered.
- **Bulk restart / delete (Roadmap Phase 58).** Tick rows in the Deployments and Pods lists (or "select all" for the filtered rows)
  and restart or delete them together. Deleting needs the number of selected objects typed. It uses the same endpoints as the
  single actions — one audited request per object, the caller's own RBAC decides, the write rate limit is waited out rather
  than loosened — and shows progress and a per-object result. No new write path.
- **First release plumbing (1.0.0).** The chart and the app are versioned 1.0.0 together; a `v1.0.0` tag builds the image
  (`ghcr.io/f1nn17/vinaire:1.0.0`, lower-cased — the old name would have been rejected), signs it, and now also pushes the Helm
  chart as an OCI artifact (`oci://ghcr.io/f1nn17/charts/vinaire`), signs it, and creates a GitHub Release with the chart and
  the SBOM attached. The release refuses to run when the tag, `version` and `appVersion` disagree. The chart's default
  `image.repository` is now the published image.
- **Security checks, light version (Roadmap Phase 54).** A "Security checks" page with 16 read-only checks over what the
  signed-in user may already read: cluster-admin holders, wildcard roles, anonymous and `default`-ServiceAccount
  bindings, privileged / host-sharing / risky-capability / root / unpinned-image / no-memory-limit pods, namespaces
  without Pod Security, NetworkPolicy or quota, NodePort/LoadBalancer Services and Ingresses without TLS. Each has a
  severity, an explanation and a fix; findings in system namespaces are listed but not counted; a kind the user can't
  list makes the check "unknown", never a false pass. No privileged Job and no new write path.
- **Light theme (Roadmap Phase 56).** A ☀ / Auto / ☾ switch in the top bar; the choice is a cookie and the theme is set
  before first paint, so there is no flash. Monaco and the terminal follow it. `npm run check:theme` (CI) checks WCAG AA
  contrast for every text colour on every surface in both themes and fails on a hard-coded colour outside the tokens.
  The dark theme's faint text was nudged lighter to pass.
- **Projects (Roadmap Phase 53).** Group namespaces under the label `vinaire.io/project`, kept in the cluster itself:
  a *Projects* page with a create wizard (new or existing namespaces, a quota template), a project page with quotas,
  members (a role in every namespace at once) and namespace management, a Project column on Namespaces and a project
  filter on Workloads. Reading is two new GET routes; every change reuses the YAML apply and RBAC binding endpoints,
  so nothing new can write to a cluster.
- **Security review package and automated checks (Roadmap Phase 50).** `docs/security-review.md` (+ Russian) for a
  reviewer; `docs/api-routes.md` generated from the router; tests that fail when a route skips the session or the write
  rate limit, or a handler reads an unbounded body; 11 fuzz targets (CI runs each for 30 s); a CycloneDX SBOM job; a
  release workflow that signs the image with cosign and attaches an SBOM and provenance attestations.
- **Fixed by those checks:** six state-changing routes (Keycloak setup/token-login/disable, session revoke, add and remove
  cluster) were not behind the write rate limiter, and five handlers (including the token sign-in) read their body without a
  size limit.
- **The store's master key can live outside the cluster (Roadmap Phase 49).** `keyProvider.type: vault`
  (HashiCorp Vault / OpenBao Transit): only the *wrapped* data key is stored, an existing store is migrated in place,
  Vinaire refuses to start when Vault is unreachable, and the Transit key can be rotated (`rewrapOnStart`). Without a
  provider the key stays in a Secret as before. The Clusters page shows tokens that never expire / expire soon /
  have expired and can replace a cluster's token (`PUT /api/v1/clusters/{name}/credentials`).
- **Shared sessions and several replicas (Roadmap Phase 48).** `sessions.store: secret` (default for
  `replicaCount > 1`) keeps sessions sealed in a Secret of Vinaire's own namespace, one key per session: they survive
  restarts and are shared by every replica. A *Signed-in sessions* list with *End session* in Settings → Sign-in;
  one replica is elected leader (a Lease) for GitOps polling; the chart adds client-IP affinity and a
  PodDisruptionBudget for more than one replica.
- **Sign-in through Keycloak in one click (Roadmap Phase 47).** *Settings → Sign-in*: with a Keycloak
  administrator's credentials (used once, never stored) Vinaire creates a realm, a confidential PKCE-only client
  and an optional first user, then switches OIDC sign-in on without a restart; it is restored after a restart.
  Pasting a token stays available until turned off. Secret sealed in the encrypted store; guarded HTTP client;
  `auth.vinaire.io` right (chart `-admin` role); audited. `OIDC_ALLOW_INSECURE` for local development.
- **Grow the Prometheus volume** of an installed metrics stack from its Settings panel (storage classes that allow
  expansion; never shrinks).
- Roadmap: planned Phases 48–56 (shared session store, credential isolation, security review, cluster upgrade,
  projects, CIS scans, light theme); cloud providers (52) postponed, desktop app dropped.
- **Metrics stack: profiles, Alertmanager, node choice and settings (Phase 37, completed).** *Standard*, *Full*
  (`kube-prometheus-stack`, Grafana off) and *Lite* (metrics-server) profiles; an optional Alertmanager that
  feeds the alert bell and is found and read through the API-server proxy as the caller; a node selector; and a
  *Settings* panel that changes retention, node selector and Alertmanager of an installed stack with a Helm
  upgrade that keeps the release's own values and volume.
- **Metrics stack in one click (Roadmap Phase 37).** A *Metrics stack* page detects what the cluster has
  (metrics-server, Prometheus, kube-state-metrics, node-exporter, the operator's CRDs) and installs
  `prometheus-community/prometheus` (version pinned) as the signed-in user, with the Marketplace's permission
  preflight and live progress. Prometheus is found automatically and read through the API server's service
  proxy as the caller, so metric charts need no `PROMETHEUS_URL` and respect the cluster's RBAC (`-viewer` gets
  `get services/proxy` for Prometheus's own names). `GET /api/v1/metrics/status` and `/metrics/plan`.
- **Translations everywhere:** code blocks in the help, backend and Kubernetes error messages, and counted/plural
  messages are translated; the language switch now says *English* / *Русский* with a check mark. Russian README
  (`README.ru.md`), security notes (`docs/security.ru.md`) and a reference translation of the license
  (`LICENSE.ru.md`).
- **Interface language switch (RU / EN)** in the top bar. The language follows the browser by default and
  the choice is kept in a `vinaire_lang` cookie. UI text is translated as React elements are created (a
  custom `jsxImportSource` runtime), from `src/lib/i18n/dict/{ru,en}.json`; the Russian help in Settings
  has an English dictionary too. `npm run check:i18n` (CI) fails when a Russian help fragment has no English
  entry.
- **Marketplace installs run in the background with live progress** (download bytes,
  speed and time left, permission check, install, pods coming up) and can be cancelled before
  objects are created. `POST /api/v1/catalog/install/preflight` renders the chart and checks
  the caller's rights on every kind it creates; an install they can't finish is refused up
  front with the list of what is missing. Chart icons are served by the backend, deprecated
  charts are hidden and need an explicit "install anyway".
- **Helm chart 0.3.0:** an Ingress, `values.schema.json`, `examples/values-local.yaml` and
  `values-production.yaml`, a new `<fullname>-installer` ClusterRole, a clearer `NOTES.txt`; a
  `chart` CI job. README: three install scenarios, K3s, importing a local image.
- **Requests & Limits page** (cluster, nodes, namespaces) with donut charts and progress bars;
  `GET /api/v1/requests-limits`.
- UI: one fill-the-window scrolling pattern, metrics dashboards on the Deployment and Pod
  Overview, live log search, tooltips on action buttons, "+ Create" forms for Service and
  Ingress, a grape favicon, a wider and more complete Settings -> Справка.
- Licence changed to Apache License 2.0 (`LICENSE`, `NOTICE`).

- **All resources** page (`/resources`): any kind the cluster serves, as `kubectl get` tables, with
  Events, CronJobs, ReplicaSets, HPA, PDB, NetworkPolicies and more; Secret values redacted.
- **Node lifecycle:** cordon / uncordon, drain (Eviction API, PodDisruptionBudgets honoured, explicit
  consent for pods without a controller or with emptyDir), labels, taints and deleting a Node object;
  all audited; chart role `<fullname>-node-admin`.

- **Tables:** every list sorts by header, filters across columns and hides columns, and keeps the view in the
  URL; "All resources" also filters by label selector.

- **Audit log page:** searchable view of the records Vinaire writes for every change (filter by action, user,
  namespace, object, text, period); gated by `get` on `audit.vinaire.io` (chart `-admin` role).

- **Marketplace settings form:** a chart's `values.schema.json` becomes a searchable form next to the YAML
  editor; both edit the same text, comments are kept and only changed settings are written.

- **RBAC management:** bind an existing role to a user, group or ServiceAccount (RoleBinding /
  ClusterRoleBinding), remove bindings, and ask the cluster "what can X do?" (SubjectAccessReview). Vinaire never
  creates roles, and Kubernetes' escalation check applies; chart role `<fullname>-rbac-admin`.

- **Logs stack in one click** (Loki + Grafana Alloy, pinned charts, single-binary Loki for small clusters) on the new
  Logs stack page; installed as the signed-in user through the Marketplace's Helm path. Loki is found in the cluster
  and queried through the API server's service proxy as the caller.

### Fixed

- **Log search authorization:** the history search (`/pods/{ns}/{pod}/logs/search`) read Loki without checking that the
  caller may read that pod's logs, so any signed-in user could read any namespace's logs. It now checks `get pods/log`
  as the caller first (with a test that fails if the check is lost).
- CI: the Trivy step referenced a non-existent `trivy-action` tag; it is now pinned to a release commit.
- Marketplace: a 502 from the backend showed "backend is unavailable"; the real reason is shown.
- The `-admin` role is documented as not granting any Kubernetes access (it only permits changes to
  Vinaire's own settings), and `-viewer` now also reads NetworkPolicies, CronJobs, PDBs and HPAs.

### Added (earlier)

- Initial monorepo scaffold: `/frontend` (Next.js + TypeScript + Tailwind) and
  `/backend` (Go + client-go) with a placeholder dashboard page and a
  `/healthz` endpoint.
- Project documentation: README, AGENTS.md, ROADMAP.md.
- CI workflow for backend (`go build` + `go vet`) and frontend
  (`npm install` + `npm run build` + `eslint`).
- Frontend UI built out to match the design concept: dark theme, Sidebar/
  Topbar shell, and all 8 screens (Dashboard, Topology, Workloads, Pod/
  Deployment detail, ConfigMaps, Secrets, Network) wired to mock data behind
  an SWR-based data layer that mirrors the shape of the future backend API.
- Root `package.json` orchestrator: `npm run dev` runs backend and frontend
  together via `concurrently`.
- **Roadmap Phase 0 (dev infrastructure):** backend now has env-driven
  config (`internal/config`: `PORT`, `KUBECONFIG`, `CORS_ALLOWED_ORIGINS`),
  structured logging via `log/slog`, CORS restricted to the frontend origin,
  and graceful shutdown on `SIGINT`/`SIGTERM`. Frontend gained a shared
  `apiFetch` wrapper (`lib/api/http.ts`) and a live "backend: connected /
  unreachable" status pill in the Topbar, backed by a `useHealthz()` SWR
  hook polling `GET /healthz`.
- **Roadmap Phase 1 (Pods & Deployments, read-only):** new
  `GET /api/v1/{pods,deployments,statefulsets,daemonsets,jobs}?namespace=`
  endpoints (`internal/k8s` listers + `internal/api` handlers that derive
  status/color/age server-side). The Workloads page's five tabs now show
  real cluster data instead of `lib/mock/workloads.ts`, with a namespace
  filter input. Pod/Deployment detail routes moved from
  `/workloads/{pods,deployments}/[name]` to `[namespace]/[name]` to avoid
  name collisions across namespaces (detail data itself is still mocked
  until Phase 3). Verified end-to-end against a real local k3d cluster.
- **Roadmap Phase 2 (live updates via informers + WebSocket):** new
  `internal/stream` package — a `SharedInformerFactory` watches Pods/
  Deployments/StatefulSets/DaemonSets/Jobs across all namespaces and
  broadcasts added/modified/deleted diffs (reusing `internal/api`'s row
  mappers) to every connected client over `GET /api/v1/stream/workloads`
  (WebSocket, via `gorilla/websocket`). Frontend's new
  `useWorkloadsStream()` hook opens one WS connection per Workloads page
  visit and merges diffs straight into the active `useWorkloads()` SWR
  cache entry via `mutate(..., { revalidate: false })` — no polling, no
  reconnect on tab/namespace-filter changes. Verified end-to-end against a
  real k3d cluster: scaled a test Deployment up/down live and watched the
  Ready column and Pods table update within ~1s with zero page reloads,
  including catching a newly created pod mid-"Pending".
- **Roadmap Phase 3 (Pod detail: Overview + Events):** new
  `GET /api/v1/pods/{namespace}/{name}` returns real metadata, labels,
  per-container status, and CPU/memory usage — metrics-server was already
  installed on the target k3d cluster, so real `k8s.io/metrics` usage is
  wired directly (degrades to `"—"` if a cluster has no metrics-server,
  rather than failing the request). Real pod events now come from
  `clientset.CoreV1().Events()` with an `involvedObject` field selector,
  newest first. The YAML tab is also real (free once the pod object is
  fetched, via `sigs.k8s.io/yaml`); Logs/Terminal stay on mock/empty data
  until Phases 4/5. `NewClientset` now also returns the `*rest.Config` it
  built, so `internal/api` can construct the metrics client against the
  same cluster without re-resolving kubeconfig. Verified end-to-end against
  a real k3d pod with resource limits, including confirming non-ASCII
  characters (event metadata's "·" separator) render correctly end-to-end.
- **Roadmap Phase 4 (live logs):** new
  `GET /api/v1/pods/{namespace}/{name}/logs` — a dedicated point-to-point
  WebSocket (`internal/stream.ServeLogs`, separate from Phase 2's broadcast
  `Hub`) streaming one container's `kubectl logs -f` equivalent output live.
  Requests `PodLogOptions.Timestamps` so each line gets a real per-line
  time; log level is a best-effort `error`/`warn`/info keyword heuristic
  (arbitrary container output has no structured level to parse). Frontend's
  `useLogsStream()` hook + new `LogsTab` component add a container picker
  (for multi-container pods) and a Follow/Pause toggle that actually
  opens/closes the WebSocket, with autoscroll that backs off once the user
  scrolls up and a 1000-line render cap. Verified end-to-end against a real
  k3d pod emitting timestamped ticks every 2s: compared side-by-side with
  `kubectl logs -f`, confirmed Pause genuinely stops new lines and Follow
  resumes them, zero console errors.
- **Roadmap Phase 5 (Terminal/exec):** new
  `GET /api/v1/pods/{namespace}/{name}/exec` — a WebSocket bridge
  (`internal/stream.ServeExec`) to a real TTY shell inside the container via
  `remotecommand.NewSPDYExecutor`, with small adapters translating between
  the WebSocket and the exec stream's stdin/stdout/stderr/resize. Frontend's
  `TerminalTab` replaces the old scripted `TerminalPane` demo with a real
  `xterm.js` terminal (`@xterm/xterm` + `@xterm/addon-fit`), forwarding
  keystrokes and resize events over the socket. Verified end-to-end against
  a real k3d pod: `whoami` and `ls /` in the UI matched `kubectl exec`
  byte-for-byte, and a distroless/no-shell pod
  (`registry.k8s.io/pause:3.9`) surfaces a clear "no such file or directory"
  error in the terminal instead of hanging. Shipped without an auth gate —
  deliberate, accepted for local-dev-only use (see ⚠ note in ROADMAP.md);
  Phase 10 needs to close this properly before any non-local use.
- **Roadmap Phase 6 (ConfigMaps & Secrets):** new
  `GET /api/v1/configmaps?namespace=` (values included — ConfigMap data
  isn't sensitive) and `GET /api/v1/secrets?namespace=` (metadata + key
  *names* only, values never included, not even masked) endpoints, plus
  `POST /api/v1/secrets/{namespace}/{name}/reveal` — the only path that
  ever returns a decoded secret value, audit-logged on every call
  (namespace/secret/key/remote address — never the value) with
  `Cache-Control: no-store`. Frontend's ConfigMaps/Secrets pages swap mock
  data for real fetches; Secrets' "Show" button now calls the reveal
  endpoint per key with a loading state, keeping decoded values in local
  component state only (never the SWR cache) so switching secrets re-masks
  them. Both pages gained a namespace filter. Verified end-to-end against a
  real k3d cluster: confirmed via the raw network response body that
  `GET /api/v1/secrets` contains no plaintext anywhere (checked against
  real cluster secrets too — TLS keys, Helm release data, node-password
  hash — not just the test one), watched the audit log line appear the
  instant "Show" was clicked, and confirmed the revealed value matches what
  was actually stored.
- **Roadmap Phase 7 (Topology graph):** new `GET /api/v1/topology?namespace=`
  computes the whole graph server-side from owner references and label
  selectors — Ingress→Service (backend service name match), Service→Pod and
  Deployment→Pod (selector match, skipping the ReplicaSet hop),
  Deployment→ConfigMap/Secret (scanned from the pod template's envFrom/
  env/volumes). ConfigMap/Secret nodes get an "In use"/"Unused" status from
  a post-pass over the collected edges. Frontend's `TopologyNode`/
  `TopologyData` types changed from a fixed 7-node shape to a real
  `nodes[]`/`edges[]` graph; the Topology page got a full rewrite with a
  manual layered-column layout (one row per node kind, empty rows
  skipped, nodes spread evenly within a row) instead of 7 hardcoded pixel
  positions, plus a namespace input replacing the decorative "namespace:
  auth" button. Verified end-to-end against a real k3d namespace with a
  full Ingress→Service→Deployment(2 pods)→ConfigMap+Secret chain — traefik
  picked up the Ingress and reported it Active, and the auto-created
  per-namespace `kube-root-ca.crt` ConfigMap correctly showed "Unused"
  (nothing references it) right next to the real ConfigMap/Secret showing
  "In use" — then switched to `kube-system` and confirmed a completely
  different shape rendered correctly (no Ingress row at all, 3 services, 4
  deployments, 7 pods), zero console errors either time.
- **Roadmap Phase 8 (Ingress / Gateway API):** new
  `GET /api/v1/ingresses?namespace=` with *real* TLS validity checking —
  fetches each referenced Secret, parses the actual `tls.crt` certificate,
  and reports "Valid" / "Expiring in Nd" / "Expired" from its real
  `NotAfter`, not just "a tls block exists". New
  `GET /api/v1/gateway-routes?namespace=` via `sigs.k8s.io/gateway-api`'s
  typed client, returning `{ available: false, reason }` instead of a 500
  or empty list when the CRDs aren't installed (detected via
  `apierrors.IsNotFound` on the `List()` call). Frontend's `NetworkPage`
  swaps mock data for real fetches on both tabs, with a namespace filter
  and a dedicated "Gateway API isn't available" panel for the unavailable
  case. Verified end-to-end: two self-signed certs (365-day and 5-day) came
  back "Valid" and "Expiring in 4d" respectively; and — since this cluster
  turned out to already have Gateway API CRDs installed — spun up a second,
  genuinely vanilla throwaway k3d cluster specifically to verify the
  "not installed" path for real, then tore it down.
- **Roadmap Phase 9 (Write actions: Restart / Delete / Rollback):** new
  `POST /api/v1/deployments/{namespace}/{name}/restart` (strategic merge
  patch of the pod template's `kubectl.kubernetes.io/restartedAt`
  annotation), `DELETE /api/v1/deployments/{namespace}/{name}`, and
  `POST /api/v1/deployments/{namespace}/{name}/rollback` (finds the target
  `ReplicaSet` by its `deployment.kubernetes.io/revision` annotation and
  patches the Deployment's `spec.template` from it) — the three direct
  `client-go` write actions the architecture pivot below named as the
  deliberate exception to the read-only rule. Every call is
  structured-logged (`slog.Warn("write action", ...)`) with the action,
  namespace, name, caller address, and (for rollback) the target revision.
  Frontend gained reusable `ConfirmModal`/`Toast` components; the
  Deployment detail page's Restart/Delete/Rollback buttons are now real,
  each behind a confirmation modal and followed by a success/error toast,
  with Delete redirecting to `/workloads` on success. Verified end-to-end
  against `k3d-vinaire-dev` with a real 3-revision Deployment: Restart
  triggered a real rollout, Rollback reverted `spec.template` to revision
  1's image, and Delete removed the object — all three confirmed via the
  backend's audit log and `kubectl`, with zero browser console errors.
- **Roadmap Phase 10 (Authentication + single image):** `internal/authn` —
  three login modes via `AUTH_MODE`: `token` (default; paste a Kubernetes
  ServiceAccount token, session TTL read from its own JWT `exp` claim),
  `oidc` (a real Authorization Code + PKCE exchange against Keycloak,
  entirely server-side in this Go process — never in the frontend), and
  `disabled` (no login, local k3d dev only). The browser only ever holds an
  opaque, HttpOnly `vinaire_session` cookie; every Kubernetes API call runs
  as the *caller's own* identity (`internal/clusters.Entry.ClientsetForToken`),
  so authorization is whatever the target cluster's real RBAC decides — a
  denied call now correctly comes back as `403`/`401` from the backend
  (`internal/api.respondK8sError` maps the underlying `apierrors` instead of
  flattening every failure to `502`). Frontend: a `/login` page (token paste
  or a Keycloak redirect, depending on `/api/v1/auth/config`), and — since
  the frontend is now a static export with no server of its own (see
  below) — every backend call goes out cross-origin with
  `credentials: "include"`, using a `SameSite=None; Secure` cookie
  (confirmed working over plain `http://localhost` in a real browser,
  which treats `localhost` as a secure context). Verified end-to-end with a
  real, RBAC-scoped (not cluster-admin) ServiceAccount against
  `k3d-vinaire-dev`, and with a real Keycloak login through the dev
  instance in `/keycloak`.
  **Single combined image:** a root `Dockerfile` (multi-stage: Node builds
  the frontend, Go builds the backend, the final layer is
  `gcr.io/distroless/static-debian12:nonroot`) — `docker build .` produces
  one ~50 MB image with no shell, Node, or npm in it; `docker run` serves
  the API and the static frontend from the same port (`STATIC_DIR`, see
  `backend/static.go`), verified directly against a running container.
  **Rendering model:** the frontend now builds with `output: "export"`
  (Next.js used purely as a build tool — see AGENTS.md's "Rendering model")
  ; the two resource-detail pages moved from `[namespace]/[name]` dynamic
  route segments to `?namespace=&name=` query params, since a static export
  can't pre-render a path for a resource name it doesn't know at build
  time. This design replaces an earlier, briefly-shipped version of this
  phase that used a Keycloak-only OIDC bearer-token flow with an app-level
  `internal/authz` policy layer and `next-auth` — removed as part of this
  change, along with the local-Proxifier-networking workaround that
  version needed (moving OIDC server-side removed the only Node code path
  that ever made an outbound call, so there's nothing left for it to break).
- **Roadmap Phase 11 (Multi-cluster):** new `internal/clusters.Registry` —
  one client set per configured kubeconfig context (`CLUSTER_CONTEXTS`),
  selected per-request via an `X-Cluster` header (`Handler.resolveCluster`,
  defaulting to the first configured cluster). New `GET /api/v1/clusters`
  lists them. Chose to start a live-update informer hub eagerly for every
  configured cluster (not lazily per-selection) per the phase's own risk
  note. Frontend: a real Topbar cluster dropdown backed by that endpoint,
  a `lib/clusterStore.ts` (localStorage-backed) read synchronously by
  `apiFetch`/`buildStreamURL` outside of React, every SWR hook's cache key
  and every WebSocket URL (workload stream, logs, exec) now includes the
  selected cluster so switching it refetches/reconnects cleanly. Verified
  against two real clusters (`k3d-vinaire-dev` and a second
  `k3d-vinaire-dev-2`), both over curl and live in a real browser after
  Phase 10's rework: switching the Topbar dropdown swaps the Workloads
  table over to the other cluster's own real data with no stale rows
  lingering.
- **Roadmap Phase 12 (StatefulSet / DaemonSet / Job detail pages):** new
  `GET /api/v1/{statefulsets,daemonsets,jobs}/{namespace}/{name}` endpoints
  (mirroring Phase 3's Pod-detail `Get()` + events + YAML pattern, minus the
  CPU/Memory/Containers fields that don't naturally apply to a controller
  object). `StatefulSetRow`/`DaemonSetRow`/`JobRow`'s `Href` now point at
  real detail pages instead of the `"/workloads"` placeholder. Frontend:
  three new query-param-routed detail pages
  (`/workloads/{statefulsets,daemonsets,jobs}/detail?namespace=&name=`),
  following the same static-export routing convention as Pod/Deployment
  detail. Jobs are scoped to plain `batch/v1` `Job` objects only, not
  `CronJob`. Verified end-to-end against `k3d-vinaire-dev`, including a
  live browser click-through from the Workloads list to a real StatefulSet's
  detail page.
- **Roadmap Phase 13 (Storage: PVC / PV / StorageClass):** new
  `GET /api/v1/{pvcs,pvs,storageclasses}` list endpoints and
  `GET /api/v1/pvcs/{namespace}/{name}` detail (metadata, real provisioning
  events, YAML, and which pods mount it — a pod-spec scan for
  `volumes[].persistentVolumeClaim.claimName`, the same style Phase 7's
  topology graph uses for ConfigMap/Secret references). PVCs are namespaced;
  PVs and StorageClasses are cluster-scoped — the first cluster-scoped
  resource kind in the app, so their list pages correctly have no namespace
  filter. "Near capacity" is requested/provisioned capacity, not real
  bytes-used (no metrics source for that yet — Phase 16's territory).
  Frontend: a new sidebar "Storage" section, a tabbed list page for all
  three kinds, and a PVC detail page linking each mounting pod to its own
  real Pod detail page. Verified end-to-end against `k3d-vinaire-dev`,
  including a live browser click-through from the PVC list through to a
  mounting pod's own detail page.
- **Roadmap Phase 14 (RBAC viewer, read-only):** new
  `GET /api/v1/{roles,clusterroles,rolebindings,clusterrolebindings,serviceaccounts}`
  list endpoints and `GET /api/v1/rbac/summary?namespace=` — a static
  "what's configured" rollup correlating each namespace's RoleBindings
  against the rules their referenced Role/ClusterRole actually grants
  (never a live SubjectAccessReview). Role/RoleBinding/ServiceAccount are
  namespaced; ClusterRole/ClusterRoleBinding are cluster-scoped, so those
  two tabs correctly have no namespace filter. Frontend: a new sidebar
  "Access control" section with six tabs (five list tabs plus "Who can do
  what"). Verified end-to-end against `k3d-vinaire-dev` with a throwaway
  Role/RoleBinding/ServiceAccount and the real `vinaire-viewer` ClusterRole/
  ClusterRoleBinding from Phase 10 — the summary correctly resolved a test
  binding down to its role's exact rule.
- **Roadmap Phase 15 (Custom Resources — generic CRD viewer):** new
  `GET /api/v1/crds` (discovers every installed CRD via
  `k8s.io/apiextensions-apiserver`'s typed clientset),
  `GET /api/v1/crds/{crdName}/instances?namespace=`, and
  `GET /api/v1/crds/{crdName}/instances/{name}?namespace=` — fully generic,
  driven by `k8s.io/client-go/dynamic` against each CRD's own storage
  version, with no hardcoded per-CRD Go code. Refactored `resolveCluster`
  into a shared `resolveRESTConfig` plus a new `resolveDynamic`, so the
  dynamic/apiextensions clients authenticate as the caller's own identity
  exactly like every typed-clientset handler already does. Frontend: a
  dynamic sidebar "Custom Resources" section built from the discovered CRD
  list itself (no static nav entries), a generic instance list (name/
  namespace/age — not each CRD's own printer columns), and a YAML detail
  view reusing the existing `CodeBlock` pattern. Verified end-to-end
  against `k3d-vinaire-dev`'s real installed CRDs (33 of them, no
  throwaway test CRD needed) — a namespaced CRD with real instances
  (`HelmChart`) and a cluster-scoped CRD with none (`GatewayClass`) both
  behaved correctly, confirmed via a live browser click-through from the
  dynamic sidebar to a real YAML view matching `kubectl get ... -o yaml`.
- **Roadmap Phase 16 (Prometheus / Loki / Alertmanager integration):** new
  `GET /api/v1/metrics/{query,query_range}`, `GET /api/v1/alerts`, and
  `GET /api/v1/pods/{namespace}/{name}/logs/search?query=&since=` — plain
  HTTP proxies to an already-running observability stack, configured via
  `PROMETHEUS_URL`/`LOKI_URL`/`ALERTMANAGER_URL` (all optional; Vinaire
  never installs or manages these itself). Any unconfigured or unreachable
  integration responds with an explicit `{"available": false, "reason"}`
  instead of erroring — the same pattern Phase 3 (metrics-server) and
  Phase 8 (Gateway API) already use. Frontend: the Topbar bell is now a
  real dropdown sourced from Alertmanager, and the Pod detail Logs tab
  gained a "History" mode (LogQL search via Loki) alongside the existing
  live tail. Dashboard CPU/Memory/Pods-down wiring is deliberately left to
  Phase 18, per that phase's own scope note. Verified both the
  unconfigured (`available: false`, no crash) and configured paths — the
  latter against minimal mock HTTP servers replaying real Prometheus/Loki/
  Alertmanager response shapes — including a live browser click-through
  showing real mock alerts in the Topbar bell and a real pod's historical
  logs correctly parsed and level-highlighted.
- **Roadmap Phase 17 (Production hardening):** the three Phase 9 write
  endpoints are now rate-limited per logged-in identity (1/sec sustained,
  burst 5, real `429` past that — never a silent drop); Phase 9's writes
  and Phase 6's secret reveal now go through one shared `Handler.auditLog`
  that durably records every action (`internal/audit`, rotated/compressed,
  10MB/5 backups/30 days) in addition to the existing stdout log line, so
  the trail survives a pod restart; and a Forbidden response's message is
  now Kubernetes' own clean explanation instead of this backend's internal
  wrapping prefix tacked in front of it. Frontend: a new shared
  `TableSkeleton`/`ListSkeleton` replaced every list page's bare
  "Loading…" text (wired into `DataTable` itself, plus the two
  `ListDetailSplit` pages), and every list's empty state is now specific
  (e.g. `No deployments found in namespace "x".`) rather than generic.
  `Toast`/`ConfirmModal` turned out to already be properly shared
  components — nothing to change there. Verified end-to-end against
  `k3d-vinaire-dev`: real `429`s after a burst of 5, audit entries
  surviving a backend process restart, a real RBAC-restricted
  ServiceAccount getting the clean Forbidden message, and a real browser
  showing both the loading skeleton and a specific empty state.
- **Roadmap Phase 18 (Dashboard / Overview — finishing with real data):**
  new `GET /api/v1/dashboard/summary` (pods-down/healthy-pods counts and
  per-namespace pod counts, aggregated from the same pod list Phase 1
  already fetches — no new Kubernetes API surface) and
  `GET /api/v1/events?namespace=&limit=` (a general recent-events feed).
  ArgoCD detection reuses Phase 15's generic-CRD discovery/dynamic-list
  machinery against one specific, well-known CRD
  (`applications.argoproj.io`) to report both whether ArgoCD is installed
  and how many Applications are `OutOfSync`. PVC-near-capacity and CPU/
  Memory stay explicit frontend-side "not available yet" stubs — Phase
  13/16 built the real data sources, but wiring them into the Dashboard
  is intentionally out of this phase's scope. `StatCardData.value` is now
  `number | null`, rendered as a visibly muted "—" rather than a bold
  number, so "unavailable" can never be confused with a real 0; the
  Drifted-from-Git card hides entirely (not a zero) when ArgoCD isn't
  detected. This retires the last of the mock dashboard data
  (`lib/mock/dashboard.ts` deleted). Verified end-to-end against
  `k3d-vinaire-dev`, including through a real cluster restart (correctly
  reflecting pods transiently down during recovery, settling to match
  `kubectl get pods -A` exactly) and a throwaway ArgoCD-like CRD with a
  `Synced` and an `OutOfSync` Application, confirmed both installed
  (correct drifted count) and removed (card fully absent) in a live
  browser. Along the way, fixed a real bug: an empty Go slice declared
  with `var x []string` marshals to JSON `null`, not `[]`, which crashed
  the frontend's `.length` check — fixed with `make([]string, 0, n)`.
- **Roadmap Phase 24 (Cluster management via the web UI):** connect a
  second (or third, ...) cluster entirely from the Settings page — no
  editing Deployment env vars, no mounting a kubeconfig Secret by hand, no
  redeploy. `internal/clusters.Registry` gained `AddDynamic`/`Remove`
  (mutex-guarded — it previously had none, safe only because nothing
  mutated it after startup) and a lifecycle hook that starts/stops a
  cluster's live-update informers (`internal/stream.HubRegistry`, also
  newly mutex-guarded); persistence is a Secret (`vinaire-clusters`) in
  this backend's own namespace, written with its own in-cluster identity
  via a dedicated, narrow `Role`/`RoleBinding` — a genuinely new write
  path, flagged and confirmed with the project owner first per AGENTS.md's
  core rule, and clearly distinct from Phase 9's three (this is Vinaire
  managing its own config, not a per-user action on a browsed cluster's
  resources). `POST /api/v1/clusters` verifies submitted credentials
  against a real API call before persisting anything. Verified end-to-end:
  added a real second cluster live through the UI, saw its distinct real
  data immediately after a Topbar cluster switch, survived a full pod
  restart with zero reconfiguration, and removed cleanly through the same
  UI. Also fixed two real bugs surfaced along the way: `apiFetch` was
  showing raw `{"error":"..."}` JSON blobs as error text everywhere (now
  parsed into a clean message, plus a new `friendlyErrorMessage` helper
  mapping status codes to human copy, wired into all sixteen list/detail
  pages); and `vinaire-viewer`'s `ClusterRole` had never been updated past
  Phase 10's original resource list, so Phases 8/13/14/15's endpoints were
  all silently 403ing on the real in-cluster deployment — fixed in both
  AGENTS.md's documented example and the live cluster.
- **Roadmap Phase 19 (Nodes: cluster machine list + detail):** new
  `GET /api/v1/nodes` and `GET /api/v1/nodes/{name}`, a new "Nodes" sidebar
  entry, a nodes table (Name, Status, Roles, CPU/Memory, Age), and a detail
  page (Capacity/Allocatable, Conditions, Taints, scheduled pods via
  `spec.nodeName`). Live updates reuse the existing informer/hub/WebSocket
  pipeline — `internal/stream`'s `Event.Row`/`registerInformer` were
  generalized from a hardcoded `WorkloadRow` to a generic type parameter so
  Nodes' differently-shaped row fits without a parallel pipeline; the
  frontend does a partial-field merge on live diffs (not a full replace)
  so a status-only event like a cordon doesn't blank out the last known
  CPU/Memory reading. Verified against `k3d-vinaire-dev`: `kubectl cordon`/
  `uncordon` flips the list's Status live with no reload, exactly this
  phase's Definition of done.
- Fixed a batch of issues found alongside Phase 19: Phase 15's Custom
  Resources sidebar section (33 entries) moved into Settings as its own
  tab instead of cluttering the main nav; `vinaire-viewer`'s ClusterRole
  was missing the `metrics.k8s.io` API group entirely, so every
  metrics-server call (Pod detail, the Dashboard, this phase's Node usage)
  was silently 403ing and degrading to "—" — fixed in both AGENTS.md's
  example and the live cluster, and the Dashboard's Cluster CPU/Memory
  cards wired to real metrics-server data as a result (switched from a
  planned Sparkline to a percentage bar, since there's no historical time
  series to draw a real line from); the Dashboard's Namespaces card no
  longer stretches to match the Events column's height; Healthy pods now
  precedes Pods down; Settings gained a Russian-language "Справка" tab
  walking through adding a cluster; Deployment detail was still 100% mock
  data (`Deployment "default/other" not found in mock data"`) despite
  Phase 9's write actions being real — replaced with a real
  `GET /api/v1/deployments/{namespace}/{name}`; and the Gateway API tab
  crashed the whole page on a cluster with zero Gateways/HTTPRoutes,
  caused by Go's `omitempty` dropping an empty (but non-nil) slice's JSON
  key entirely — fixed on that field and two others with the same latent
  bug (Alertmanager's `alerts`, Loki search's `lines`).
- **Roadmap Phase 20 (Global search / ⌘K):** the topbar's previously
  decorative search field is now a real command palette — `GET
  /api/v1/search?q=` substring-matches on name across Pods, Deployments,
  StatefulSets, DaemonSets, Jobs, Nodes, and PVCs (deep-linking to their
  real detail pages) plus ConfigMaps/Secrets/Ingresses (to their list
  pages), capped at 50 results. Opens via Ctrl/Cmd+K from anywhere or by
  clicking the search field; arrow keys move the selection, Enter
  navigates and closes it, Escape closes it.
- Rewrote Settings' "Справка" (help) tab after feedback that it read like
  internal dev notes: dropped the bare "Phase 15" reference, added a plain
  explanation of what Custom Resources actually are and what an empty
  list vs. an access error means, split it into a two-item side nav
  ("Подключение кластера" / "Кастомные ресурсы"), and rewrote the
  cluster-connection steps to cover multiple local clusters (`kubectl
  config get-contexts`/`use-context`), choosing or creating a namespace,
  the complete ready-to-apply ClusterRole YAML (not a "customize this
  example" framing) alongside a clearly-labeled `cluster-admin` shortcut
  for disposable local clusters, and finding the API server address.
- **Roadmap Phase 21 (Helm chart):** an installable chart under
  `/charts/vinaire` — Deployment/Service/ServiceAccount/ClusterRole/
  ClusterRoleBinding, plus a Role/RoleBinding scoped to the one Secret
  Phase 24's cluster-management feature needs. `values.yaml` switches
  `authMode` (token/oidc/disabled) and exposes `rbac.extraRules` for a
  cluster's own installed CRDs. Added two more Settings -> Справка
  sections: "Вход по логину и паролю" (connecting Keycloak/OIDC) and
  "Метрики, логи, алерты" (connecting Prometheus/Loki/Alertmanager, and
  clarifying Grafana isn't integrated at all). Verified with a real
  `helm install` on `k3d-vinaire-dev`: token login and a real pod list
  worked from a clean namespace with zero manual manifest edits.
- Fixed two real bugs found while building the chart's RBAC from scratch,
  both silently broken on the actual deployed instance the whole time:
  every WebSocket endpoint (Pod logs, Pod terminal, Phase 2's live table
  updates) 403'd because `originChecker` never exempted a same-origin
  request, only the `CORS_ALLOWED_ORIGINS` allowlist (which defaults to
  the local dev frontend's origin, never overridden on the real
  deployment) — masked because plain `fetch()` calls are naturally
  same-origin and unaffected; and `pods/log`/`pods/exec` (separate RBAC
  subresources from `pods` itself) were never granted at all, so Logs and
  Terminal got an explicit 403 straight from Kubernetes even once the
  WebSocket connected. Both fixed and confirmed live: real streamed nginx
  logs and a working in-pod shell.
- **Roadmap Phase 22 (Capacity planning):** `GET /api/v1/capacity` — total
  Requests vs. Allocatable (CPU, memory, pod count) per node and
  cluster-wide, as its own `CapacityUsage` type distinct from the existing
  metrics-server-backed one, to keep "what's requested" and "what's
  actually running" from being conflated. Shows as a new "Capacity" tab on
  the Nodes page, color-coded (warn at 80%, err at 95%). Fixed a real bug
  found while building it: constructing a `resource.Quantity` from an
  already-millicore value with `NewQuantity` instead of `NewMilliQuantity`
  made every CPU figure 1000x too high. Verified end-to-end: a real
  throwaway pod requesting 10Gi memory turned that node's memory bar
  yellow live in the browser, then cleaned up.
- Fixed three more issues: the Dashboard's Recent events list could drag
  the whole page down instead of scrolling on its own (no bounded height
  for its `overflow-auto` to clip against — fixed with a fixed max-height
  on the card); the cluster picker showed the literal word "Default"
  instead of anything real (added a `CLUSTER_NAME` env var, defaulted to
  the Helm release name, plus auto-derived the kubeconfig current-context
  name as a fallback for local dev). Topology and the four "Create"
  buttons were investigated and left as-is: Topology turned out to already
  show real live data (Phase 7) — it just looked sparse because the dev
  cluster has little deployed — and the "Create" buttons are inert mockup
  leftovers with no handler at all, which the project owner asked to leave
  alone for now rather than deciding a new write path on the spot.
- **Roadmap Phase 23 (Automated tests against a real k3d cluster in CI):**
  `backend/integration/` — real HTTP requests against a real running
  backend pointed at a real cluster (never mocked client-go), behind a
  `go:build integration` tag so it's invisible to the normal build/test
  path; fixture manifests covering one of each major workload kind plus
  Service/ConfigMap/Secret/PVC/Ingress. `frontend/e2e/` — a Playwright
  smoke test doing a real token login and clicking through every sidebar
  section. `.github/workflows/ci.yml` gained a PR-only `integration` job
  that stands up k3d, applies the fixtures, runs both suites, and tears
  the cluster down. Verified for real: ran the full backend suite against
  `k3d-vinaire-dev` (17/17 pass), deliberately broke the namespace filter
  to confirm this phase's own Definition of done (immediate, specific
  failure), caught two real bugs in the test suite itself along the way,
  ran the e2e suite against a live token-mode backend, and dry-ran the
  CI job's k3d cluster setup on a genuinely fresh cluster.
- **Roadmap Phase 33 (Scale and a consolidated resource action bar):**
  four new write actions extending AGENTS.md's core rule beyond Phase 9's
  original three and Phase 24's cluster management — Deployment/
  StatefulSet Scale (via the Scale subresource's `GetScale`/`UpdateScale`,
  not a direct `spec.replicas` patch), Deployment Pause/Resume rollout,
  and pod-level Delete (owned pods effectively restart once their
  controller recreates them; bare pods are gone for good —
  `PodDetailResponse.HasController` is what the frontend uses to show
  "Restart" vs. "Delete"). Every detail page's actions (Scale, Restart,
  Pause/Resume, jump-to-Revisions, Delete) are now a compact icon toolbar
  instead of scattered text buttons. `vinaire-viewer`'s ClusterRole
  (AGENTS.md's example and the live cluster) gained the new subresource
  grants this needed. Verified end-to-end: scaling 1→3 replicas matched
  `kubectl get deployment` within seconds; pausing a rollout and then
  changing the image via `kubectl set image` left every pod on the old
  image until Resume was clicked; an owned pod's action bar showed only
  "Restart" (confirmed it gets recreated), a bare pod's showed only
  "Delete" (confirmed gone via `kubectl get pod` returning NotFound); all
  six write calls landed in the audit log.
- Full YAML editor — create and edit (Roadmap Phase 25). Every detail page's
  YAML tab (Pod, Deployment, StatefulSet, DaemonSet, Job, Node, PVC, custom
  resource instance) is now an editable Monaco editor (bundled with the app,
  not loaded from a CDN); "Apply" first runs a server-side dry-run through
  the Kubernetes API itself, shows a before/after diff, and only a second
  click performs the real write. The "+ Create" buttons (Workloads,
  ConfigMaps, Secrets, Network) open the same editor pre-filled with a
  template. New endpoints `POST /api/v1/resources/dry-run`,
  `POST`/`PUT /api/v1/resources` work for any resource kind the cluster
  serves — the project owner's explicit choice over an allowlist, so
  AGENTS.md's write section and example ClusterRole were extended; the
  caller's own RBAC remains the real limit. Strict field validation rejects
  typo'd fields, Secret values are redacted from diffs, the diff is pinned
  to a `resourceVersion` so busy resources don't spuriously conflict, and
  every real write is audited. The Helm chart's ClusterRole also gained the
  Phase 33 scale/pod-delete grants it had missed.
- Create via a form, with a YAML toggle (Roadmap Phase 31). The "+ Create"
  modal opens in Form mode for Deployment (name, namespace, image, replicas,
  port, env vars, CPU/memory requests and limits, optional node from the
  Phase 19 node list), ConfigMap, Secret (values masked) and Namespace; a
  Form/YAML segmented control switches between the form and the generated
  manifest in Monaco. YAML -> Form only succeeds if the form can represent
  the manifest exactly (read it into form state, serialize back, require
  equality) — otherwise switching is refused with "too complex to edit as a
  form" and nothing is lost. Everything after that is Phase 25's unchanged
  dry-run -> diff -> apply. New read-only `GET /api/v1/forms/{resourceType}`
  serves the hand-written field schemas; no new write path.
- Namespaces as a managed resource (Roadmap Phase 27). A new Namespaces page
  (Cluster group) lists namespaces with status, pod count and ResourceQuota
  usage bars; the detail page has an Overview (labels, quotas with live usage,
  limit ranges — each editable through Phase 25's YAML editor, plus "+ Add
  quota"/"+ Add limit range"), a Resources tab (what's inside — a kind the
  caller can't list shows "—", never a false 0) and a YAML tab. Creating a
  namespace uses the Phase 31 form. Deleting is the one new write
  (`DELETE /api/v1/namespaces/{name}`): irreversible and cascading, so the UI
  requires typing the namespace's name and the backend re-checks it and
  refuses `default`/`kube-system`/`kube-public`/`kube-node-lease`; audited as
  `delete-namespace`. New read endpoints `GET /api/v1/namespaces[/{name}]`;
  the Helm chart and AGENTS.md ClusterRole gained `namespaces`/
  `resourcequotas`/`limitranges` read and an explicit `namespaces` delete.
- A Metrics tab on Pod, Deployment and Node detail (Roadmap Phase 32): a
  step-line chart (recharts, `stepAfter`) of CPU / Memory / Network /
  Filesystem history with a time-range (1h/6h/24h/7d) and resolution
  (low/medium/high) selector, a hover tooltip with the exact time and value,
  live polling every 10s as a sliding window, and a Pause/Resume that really
  stops the polling. New read-only endpoints
  `GET /api/v1/{pods|deployments}/{namespace}/{name}/metrics` and
  `GET /api/v1/nodes/{name}/metrics` build the PromQL server-side (names are
  validated before they go into a selector) over the existing
  `PROMETHEUS_URL`; a Deployment matches its pods by the
  `<name>-<hash>-<hash>` pattern so earlier rollouts stay in the history. An
  unconfigured/unreachable Prometheus returns `available: false` with a
  reason and a Prometheus that simply has no samples returns `noData: true` —
  the UI shows an explicit message for each, never an empty chart. Settings'
  Prometheus help was rewritten (it still said no chart used Prometheus).
- Browser-based port-forward (Roadmap Phase 26). A "Forward port" button on
  Pod detail lists the pod's declared ports (plus an "Other port" field and an
  HTTPS checkbox) and opens the pod's web UI in a new tab, with no terminal
  command. It goes through a new authenticated reverse HTTP proxy at
  `/proxy/{cluster}/{namespace}/{pod}/{port}/` (`https:port` for TLS) that
  reaches the pod via the Kubernetes `pods/portforward` subresource with the
  caller's own RBAC, without opening any port on the server. Every connection
  is tied to its request, so closing the tab closes the connection (verified:
  opened == closed, active back to 0). Because the page is served from
  Vinaire's origin it is sandboxed (`Content-Security-Policy: sandbox`), the
  session cookie/Authorization are never forwarded to the pod and the pod's
  Set-Cookie is dropped; concurrency is capped and the first reach per
  (user, pod, port) per minute is audited as `portforward`. Pod detail now
  also returns the declared container ports. New optional `LOG_LEVEL` env.
  `pods/portforward` `create` was added to the Helm chart and AGENTS.md
  ClusterRole.
- Adding worker nodes over SSH (Roadmap Phase 30). An "Add node" button on
  the Nodes page: enter a bare server's IP, port and login (SSH key —
  recommended — or password), confirm its host key fingerprint, and Vinaire
  logs in over SSH, runs the k3s installer as root and joins it to the
  cluster, streaming the install log live; the node appears in the list
  within a minute or two. The join token is pasted, or read off the control
  plane over a second SSH login. Built behind a `ClusterProvisioner`
  interface (k3s now; control-plane install and a kubeadm provider are
  Phases 34/35). Security rules, all enforced and tested: credentials only
  over HTTPS, held in memory only and scrubbed from every log/stream, never
  audited; the SSH handshake aborts on a host-key mismatch before sending any
  credential; loopback/link-local/metadata targets are refused; every input
  is validated and quoted, and the installer script travels over stdin; the
  caller needs RBAC `create` on `nodes`; runs are audited as `provision-node`.
  New `PROVISION_ALLOW_INSECURE` env (dev only) and `golang.org/x/crypto`.
- Adding clusters four ways, with cluster types (Roadmap Phase 34). A Clusters
  page (Cluster group) and an "Add cluster" wizard, also reachable from the
  cluster picker: **Found on this machine** (for Vinaire running on a home
  machine or server — it scans the kubeconfig files it can read for other
  clusters such as a second k3s or k3d/kind, marks the one already in use and
  adds the chosen one after a confirmation; read-only, never uses sudo or the
  Docker socket), **Import existing (SSH)** (reads a k3s server's kubeconfig),
  **Create new (SSH)** (installs a single-server k3s on a clean server with the
  right `--tls-san`, waits for its API, registers it; refuses a machine that
  already has k3s or a busy port 6443) and **Import via kubeconfig** (paste or
  upload; any distribution). Every cluster gets a detected, correctable type
  (k3s, k3d, kind, minikube, microk8s, kubeadm, managed) shown in the picker
  and the Clusters page, and "Add node" is offered only where it makes sense.
  The registry of added clusters is now sealed with AES-256-GCM (key from
  `CLUSTER_STORE_KEY`, a separate Secret, or a 0600 key file) and, for a Vinaire
  outside a cluster, kept in an encrypted file under the new
  `VINAIRE_DATA_DIR`. Pasted kubeconfigs are accepted only in a safe subset:
  one chosen context, inline credentials only, no exec/auth-provider plugins,
  no file references. Removing a cluster only removes Vinaire's connection.
  Adding a cluster now lives in exactly one place — the Clusters page (also reachable from "+ Add cluster" in the cluster picker); the Clusters tab is gone from Settings, and the original "server URL + token" way is the wizard's fifth option. Inside a pod, "Found on this machine" explains why it can't see the host and offers the kubeconfig import with the exact `kubectl` command. Settings -> Справка got a rewritten "Подключение кластера" section (all five ways, discovery requirements, types, what is stored and how it is protected, common errors, and the original ServiceAccount walkthrough) and a new "Добавление ноды" section (prerequisites, dialog steps, host-key check, security, troubleshooting, removing a node by hand).

- A kubeadm provider — full upstream Kubernetes (Roadmap Phase 35). In the Add
  cluster wizard, "Distribution" can be Kubernetes (kubeadm) next to k3s: a clean
  Debian/Ubuntu server becomes a working cluster with no manual commands — Vinaire
  checks the machine (OS, 2 CPU / 2 GB, free ports, reachability of pkgs.k8s.io and
  registry.k8s.io), prepares it (swap off, kernel modules and sysctls, containerd
  with the systemd cgroup driver, held kubelet/kubeadm/kubectl), runs `kubeadm init`
  with the pod CIDR its CNI expects, installs Flannel or Calico from manifests at
  **pinned** versions, and waits for the node and CoreDNS. Options: Kubernetes
  version, CNI, single-node (untaint the control plane) and a control-plane
  endpoint (with a warning that it can't be added later). The versions and CNIs
  live in a configuration file (`kubeadm.json`, or `KUBEADM_CONFIG`), not in code.
  "Add node" now follows the cluster's type and takes a `kubeadm join` command (or
  reads one off the control plane); a new node is checked against the existing
  ones for a duplicate hostname/product_uuid and for clock drift. kubeadm's join
  token and CA hash are masked in the log. A failed install can be undone with
  **Reset** (`kubeadm reset -f`, CNI config and iptables cleared; k3s runs its own
  uninstall script), gated behind re-entering the SSH login, a fresh host-key
  confirmation and typing the server's address. Settings -> Справка documents it.

- A Helm application catalog — the Marketplace (Roadmap Phase 28). Browse charts
  from a fixed list of repositories (ingress-nginx, metrics-server, cert-manager,
  Prometheus, Grafana, CloudNativePG by default; `catalog.json`, or `CATALOG_CONFIG`
  to replace it), read a chart's README and default values, and install it from the
  UI: release name, namespace (created if it doesn't exist), chart version, your
  own values in the YAML editor next to the read-only defaults, and — for charts
  with a top-level `nodeSelector` value — a node to run on. An Installed tab lists
  Helm releases with Upgrade (values pre-filled from the release), Rollback to an
  earlier revision, and Uninstall (type the release name to confirm). It all runs
  through the Helm SDK as the signed-in user's own Kubernetes identity, so the
  cluster's RBAC decides what a chart may create. A chart is only used if its
  download matches the digest in the repository index; the catalog's HTTP client
  can't reach loopback or cloud-metadata addresses; a request can never name a
  repository. Every action is audited without the values. A chart that needs CRDs
  that aren't installed yet fails with an explicit hint rather than a generic error.
  The default catalog is wide — about fifty sources grouped by category (Databases,
  Messaging, Networking, Security, Observability, Storage, CI/CD, Platform, Apps):
  CloudNativePG, Zalando and Percona for PostgreSQL/MySQL/MongoDB, Strimzi and
  Redpanda for Kafka, Redis operators, ClickHouse, OpenSearch, MinIO, Argo, GitLab,
  Keycloak, cert-manager, Prometheus/Grafana/VictoriaMetrics and more. OCI registries
  are supported (anonymous, TLS-only, digest-verified), which brings Bitnami's
  PostgreSQL, MySQL, Redis, Kafka, RabbitMQ and others — note Bitnami's free images are
  :latest-only. Search is ranked by relevance (name, keywords, configured per-chart
  tags — so "postgres" finds CloudNativePG's `cluster`), has category filters, and a
  slow repository no longer holds the page up: it is reported as still loading and the
  list fills in by itself. Indexes load in the background at startup.

- GitOps per cluster (Roadmap Phase 29). Each cluster has a mode: **off** (the
  GitOps menu entry is hidden), **native** or **argocd**; it is switched on the
  GitOps page (reachable from the Clusters page). **Native** is a small
  poll-and-apply loop for clusters without Argo CD: add a git repository (https,
  optional read-only token), a branch or tag and a path, and Vinaire clones it in
  memory on an interval, compares each manifest with the cluster using a server-side
  dry-run and applies what differs (server-side apply), with per-object status,
  the commit that was checked and applied, "Sync now" and an option to apply
  automatically — which also puts back hand edits. It applies as a ServiceAccount
  whose token you give it for that source, never as Vinaire itself, so the cluster's
  RBAC bounds what a repository can do (the page shows who it applies as, and warns
  if that is a cluster-admin). It does not delete: objects removed from git are listed
  as "no longer in git" and stay. Tokens are stored sealed and never shown again.
  **Argo CD** mode lists the cluster's Applications with sync and health, has Sync now,
  and creates an Application from a template; selecting native on a cluster where Argo
  CD is detected shows a warning (two controllers applying to one cluster).

- Security audit and hardening (Roadmap Phase 36); see `docs/security.md`.
  **Fixed:** the live-update WebSocket sent every pod/deployment/node event of the whole
  cluster to any logged-in user — it is now checked per event against the user's own RBAC
  (a token scoped to one namespace sees only that namespace); the Gateway/HTTPRoute list and the
  metrics gauges used Vinaire's own credentials and now act as the caller; exec sessions were not
  audited and now are (start and end); a token pasted at login created a session without being
  checked and without any limit — it is now validated against the cluster first, throttled (per token and per
  address, with backoff), sessions are capped and expired ones purged, and a session lasts at most 12 h
  (`SESSION_MAX_TTL`); a cluster added by server URL accepted `http://` and link-local addresses — it
  is now checked, and every connection to a registered cluster refuses metadata/link-local addresses.
  **Added:** changes to Vinaire itself (add/remove/import/discover a cluster, cluster type, GitOps mode
  and sources) need a permission on `clusters.vinaire.io` / `gitops.vinaire.io`, granted with an
  ordinary ClusterRole (`<fullname>-admin` in the chart); CSRF `Origin`/`Sec-Fetch-Site` check on
  every state-changing request; security headers and a Content-Security-Policy that allows inline scripts
  only by hash; the registry's encryption key can be rotated (`CLUSTER_STORE_KEY_PREVIOUS`);
  `CORS_ALLOWED_ORIGINS` may no longer contain a wildcard; ESLint rules against HTML sinks and web storage;
  revealed Secret values hide themselves after 30 s; a `Security` CI workflow (govulncheck, gosec,
  npm audit, gitleaks, Trivy, OWASP ZAP baseline, browser CSP checks) and Dependabot.
  **Changed (Helm chart 0.2.0):** the pod runs non-root with a read-only root filesystem, no capabilities and
  a RuntimeDefault seccomp profile, with default requests/limits; Vinaire's own ServiceAccount no longer
  gets Secrets or any write verb (token/OIDC mode: users act as themselves) — a separate, unbound
  `<fullname>-viewer` role is for people (see the chart notes: log in as a ServiceAccount bound to
  it, not as Vinaire's own); the OIDC client secret comes from a Secret; an optional NetworkPolicy; the
  session cookie defaults to `SameSite=Strict`.

### Changed

- Replaced the draft `ROADMAP.md` with a detailed, phase-by-phase technical
  plan organized as vertical slices (one working end-to-end feature per
  phase, each with a concrete Definition of done, dependency list, and
  complexity/risk notes) instead of a horizontal frontend/backend split.
- **Architecture pivot (project owner decision):** ROADMAP.md's Phase 9
  (Restart/Delete/Rollback) no longer goes through a GitOps-PR flow —
  it's now direct `client-go` writes (annotation/template patches and a
  plain `Delete()`) against the live cluster, scoped to exactly those
  three Deployment actions. AGENTS.md's core rule was updated to match:
  the UI is still read-only by default, but these three actions are now
  named as the explicit, audited exception. Implemented and verified — see
  the Phase 9 entry under Added above.
