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
2. To cut it immediately: delete their account in the users' namespace (`kubectl -n vinaire-users delete serviceaccount oidc-<name>`) — the credential stops working within seconds — and end their sessions on the Sessions page.
3. Terminals, logs and live streams they opened end with their session (checked every 10 seconds); a `kubectl` they already have is the cluster's to revoke.

## Where the audit trail is

`GET /api/v1/audit` (the audit page) shows this replica's file; the complete trail with several replicas is the stdout of every pod ([observability](./observability.md)).

## What this runbook does not cover (not verified)

Disaster recovery of the whole cluster, a Vault/OpenBao outage while restoring, and the behaviour of an alert under your Prometheus's own rules: the rules were checked with `promtool` for syntax, not run against live traffic.
