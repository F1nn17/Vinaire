# Runbook: when something is wrong

**English** · [Русский](./runbook.ru.md)

Each section starts from what you see (an alert of the chart's `metrics.prometheusRule`, a user's report, a log line) and says what it means and what to do.
Commands assume the release is `vinaire` in the namespace `vinaire`; adjust. The metric names are in [observability](./observability.md); the dashboard is
`charts/vinaire/examples/grafana-dashboard.json`.

## A replica is not ready (`VinaireNotReady`)

`/readyz` is 503. It fails when Vinaire cannot read the Kubernetes API with its own identity, cannot read the shared sessions (the Secret with `SESSION_STORE=secret`, the Redis with `SESSION_STORE=redis` — see [session-store.md](./session-store.md)), or its saved
settings are stale beyond `configMaxStaleness`. The Service takes the replica out; the others keep serving.

1. `kubectl -n vinaire logs deploy/vinaire --tail=100` — the line before the first failing probe names the cause.
2. API server or network: `kubectl -n vinaire exec deploy/vinaire -- wget -qO- --no-check-certificate https://kubernetes.default.svc/version` (a 401/403 body still proves the route).
3. Sessions Secret: `kubectl -n vinaire get secret vinaire-sessions`; the Role `-cluster-manager` must allow `get`/`patch` on it.
4. It recovers by itself when the read succeeds. Do not delete the pod first: restarting hides the cause and changes nothing if the cause is the API.

## Saved settings are stale (`VinaireSavedSettingsStale`)

The replica could not read the sealed registry Secret for longer than `configMaxStaleness` (automatic with several replicas). New sign-ins on it are refused; existing sessions continue.
Check the same Secret and RBAC as above, and `kubectl -n vinaire get secret vinaire-clusters`. If the logs say the registry cannot be **opened**, the key is wrong — see
[key backup](./key-backup.md): do not start over with a new key, restore the right one.

## Many 5xx answers (`VinaireServerErrors`) or slow requests (`VinaireSlowRequests`)

1. Which route? `topk(5, sum by (route) (rate(vinaire_http_requests_total{code_class="5xx"}[5m])))`, and the "Slowest routes" panel.
2. A cluster's API server slow or down: the access-log lines of those routes show `status=502/504`; the fix is the cluster's. A registered cluster that is down does not affect the others.
3. Throttling by Vinaire's own limiter: the log says `client-side throttling`. Raise `kubeClient.qps` / `kubeClient.burst` (default 100/200) if the API server can take it.
4. Search (`/api/v1/search`) is the slowest route by design; a few people hammering it look like load. Check [performance](./performance.md) for the baseline.

## Sign-ins fail (`VinaireSignInFailures`)

- `result="denied"`: wrong or expired token, or a user the provider disabled. `"throttled"`: the sign-in limiter is refusing a client (a script or an attack): find the source address in the access log; the limit is per replica.
- `result="error"`: Vinaire could not talk to the provider. Check the Keycloak/OIDC URL from inside the pod, its certificate, and the clock. Pasting a token stays open as the way back unless an administrator turned it off; `auth.breakGlassTokenLogin`
  (`AUTH_BREAK_GLASS_TOKEN_LOGIN`) is the documented emergency exit when Keycloak is down and token sign-in was disabled — remove it once Keycloak is back.
- Everyone gets 401 on cluster calls after signing in through a **direct** OIDC provider: the API server does not trust the issuer yet ([sso](./sso.md)).

## The registry key is lost or wrong

Never let Vinaire create a new key over existing data. Restore the key from where you keep it and the data from the backup: [key backup](./key-backup.md). The registry is only Vinaire's list of clusters,
the Keycloak settings and GitOps sources; no cluster is touched by losing it, and the clusters can be added again.

## A cluster dropped out of the list on one replica

The saved credentials of that cluster were replaced elsewhere and this replica could not apply them within `configMaxStaleness`, so it dropped that cluster (and only it) on purpose. Open
streams into it end within ten seconds. Fix the credentials in Settings (or the sealed Secret's readability); the cluster comes back by itself on the next sync.

## A person must lose access now

1. Disable them in the identity provider (Keycloak). Their next renewal ends the session; the exposure is at most one credential lifetime (`SESSION_TOKEN_TTL`, default 30 minutes).
2. To cut it immediately: delete their account in the users' namespace (`kubectl -n vinaire-users delete serviceaccount oidc-<name>`) — the credential stops working within seconds — and end their sessions on the Sessions page. With Redis replicas, a page that says the end was not confirmed by a replica means a failover may bring the session back. The ended session is no longer in the list; after a Redis failover, check the list and end a session that came back.
3. Terminals, logs and live streams they opened end with their session (checked every 10 seconds); a `kubectl` they already have is the cluster's to revoke.

## No free node terminal (`VinaireNodeTerminalSlotsExhausted`)

A replica takes 5 node terminals at once, 2 per person; the sixth is refused. The alert fires when all slots are taken for 5 minutes or a
terminal was refused for that reason.

1. Who holds them: the audit trail's `node-terminal` records without a matching `node-terminal-ended` (host, user, per replica's stdout).
2. Terminals end by themselves after `EXEC_IDLE_TIMEOUT` (15 minutes) without input and after `EXEC_MAX_LIFETIME` (4 hours). To free them now, end the
   holder's session (Settings → Sign-in): the SSH connection closes within seconds.
3. Other refusals are in `vinaire_node_terminal_refusals_total{reason}` (`forbidden`, `rate`, `auth`, `host-key`, `unreachable`, `timeout`, `request`, …);
   closes by the guard in `vinaire_node_terminal_closed_total{reason}`. A burst of `auth` or `host-key` is worth a look: somebody is trying logins,
   or a node was reinstalled.

## The Redis primary failed

With Sentinel (`sessions.redis.sentinel`) Vinaire follows the new primary by itself; sign-in is back a few seconds after the Sentinels have decided
(`down-after-milliseconds` plus the election). Writes the old primary had not replicated are lost. A session that was ended is gone from the list, so there
is nothing to end again in advance: after a failover, check the Sessions list (Settings → Sign-in) and end a session that came back
([session-store](./session-store.md)). Without Sentinel, point `sessions.redis.addr` at the new primary.

## Upgrading and rolling back

`helm upgrade --reuse-values` to a newer chart, `helm rollback <release> <revision>` back. What survives both, tested by `scripts/upgrade-drill.sh` in CI
from the three latest releases with two replicas and `sessions.store: secret` (with `memory` a restart always signs people out):

- signed-in sessions, including ones made by the newer version after a rollback;
- the registry of clusters;
- group rules: saved by 1.9.0 or newer, they are read by 1.9.0; an older version ignores them and they are there again after the next upgrade.

Check the [changelog](../CHANGELOG.md) before a rollback for anything a newer version writes that the older one does not know. A rollback does not undo
what was done while the newer version ran (bindings, clusters added).

## Where the audit trail is

`GET /api/v1/audit` (the audit page) shows this replica's file; the complete trail with several replicas is the stdout of every pod ([observability](./observability.md)).

## What this runbook does not cover (not verified)

A Vault/OpenBao outage while restoring, and the behaviour of an alert against your traffic: each alert is tested with `promtool test rules` on made-up series
(`scripts/alerts/alerts_test.yaml`), not on live traffic. Losing the cluster Vinaire runs in is drilled weekly ([key backup](./key-backup.md)).
