# Observability: metrics, traces, logs and the audit trail

**English** · [Русский](./observability.ru.md)

| Signal | How | Default |
|---|---|---|
| Metrics | Prometheus endpoint of Vinaire itself on a separate port (`metrics.enabled`, `METRICS_ADDR`) | off |
| Traces | OpenTelemetry, OTLP/HTTP (`tracing.enabled`, `tracing.endpoint`) | off |
| Logs | structured JSON lines on stdout, one per request with `request_id` (and `trace_id` when traced) | on |
| Audit | every mutating action: a line on stdout and a file (`audit.persistence`), see [security](./security.md) | on |

## Node terminal and alerts

With the metrics on, Vinaire exports `vinaire_node_terminals_open` and `vinaire_node_terminal_slots` (per replica),
`vinaire_node_terminal_refusals_total{reason}` and `vinaire_node_terminal_closed_total{reason}` (closed by the guard). The reasons come from fixed lists —
never an address, a user or the SSH server's words — and every series starts at zero. The chart's alerts (`metrics.prometheusRule`) are explained in the
[runbook](./runbook.md); each has a `promtool` test in which it fires and one in which it stays silent (`scripts/test-alerts.sh`).

## Recovered panics

`vinaire_panics_recovered_total{where}` counts the recovered panics: of a request (`where="request"`), and of a goroutine outside a
request, which before would have ended the process (`where` is a fixed word: `search`, `gitops`, `helm-install`, …; all of them are in
`backend/internal/safego`). Any increase is a bug worth reporting; the log line "recovered from a panic" has the place, the
type of the panic value and the stack, never the value (except Go's own runtime errors). For a request it also has the
request id and the matched route pattern.

## Forwarded apps

With `portForward.domain` set, `vinaire_port_forward_grants` is the number of forwarded apps opened on hosts of their own and not
yet ended. It has no labels. With shared sessions every replica reports the same total: take the maximum, not the sum.

## Live updates

`vinaire_search_queue_wait_seconds{limit}` is how long a list of the search waited for a slot (`person`: the person's own four,
`total`: the sixteen of everybody), and `vinaire_search_unsearched_total{kind}` counts the kinds an answer did not include
because it was out of time.

`vinaire_stream_clients` is the number of live-update sockets on the replica; `vinaire_stream_events_total{stage}` says what happened to the events, so
that "the page did not change" has an answer: `broadcast` (events from the cluster's informers), `queued` (copies put into a socket's buffer), `dropped`
(a socket was too slow and its buffer was full), `discarded` (queued copies thrown away because the page was told to reload instead), `resync` (those
"reload" messages), `refused` (the person may not list that kind there, or the access check went unanswered), `sent` and `send_failed`. A steadily
rising `dropped` means pages are reloading their lists rather than following changes: more replicas, or fewer changes per second. It is never a silent
loss — after a drop or an unanswered check the page fetches its list again, at most once per 10 s per socket
(`TestASlowClientIsToldToReloadInsteadOfSilentlyMissingEvents`).

## Traces

Set `tracing.enabled: true` and `tracing.endpoint` (a collector's OTLP/HTTP base URL, e.g. `http://otel-collector.observability:4318`).
One span per request: method, **matched route pattern** (never the URL, so no pod name or query), status code, request id.
Headers, cookies, bodies and tokens are never recorded (`TestASpanCarriesTheRouteNotTheURLOrAnySecret`). A `traceparent` from your Ingress is
continued (`TestAnIncomingTraceparentIsContinued`), `tracing.sampleRatio` (default 0.1) bounds the volume, and the access log line carries
`trace_id`, which is what joins a slow request in the log to its trace. With `networkPolicy.enabled` the collector must be allowed under
`egressAllow` — the chart never opens egress by itself.

Not verified: an end-to-end export to a real collector; spans cover the HTTP request, not the individual Kubernetes API calls behind it.

## Sending the audit trail to a SIEM

Every audited action is both written to the audit file and logged as a line `audited action` on stdout. With several replicas each keeps its own file, so
**the complete trail is the stdout of every pod**:

- ship container logs with your usual agent (Fluent Bit, Vector, Promtail, the cloud's agent) and filter on `msg="audited action"`;
- each record carries the display name, the stable `subject` and the `kubernetesUser` (see [security](./security.md), row 44) — key on `subject`;
- keep retention in the log system, not in the pod: the pod's file is a convenience.

Example Fluent Bit filter: `[FILTER] Name grep  Match kube.*vinaire*  Regex log audited action`.

Not verified: a specific SIEM product's ingestion; the shape of the lines is the contract.

## Tamper evidence of the audit file

Each record in the audit file carries `seq`, `prev` (the previous record's hash) and `hash`. Set `AUDIT_CHAIN_KEY` (at least 16 characters; chart: `extraEnv` with a `secretKeyRef`)
to make the chain an HMAC: without the key nobody who can edit the file can recompute it. Without a key the chain still catches a careless edit, not a determined one.

- In the UI: Audit → **Verify integrity**; the API is `GET /api/v1/audit/verify` (right `get` on `audit.vinaire.io`). It names the first record that does not fit.
- Offline: `AUDIT_CHAIN_KEY=… vinaire-audit-verify audit.log.2.gz audit.log.1.gz audit.log` (oldest first; prints JSON; exit 0 only if the chain is intact).
- Each replica has its own file and chain; records written before the feature are reported as *legacy* and are not failures.
- Records cut off the very end of a file leave no trace in the file: the stdout line `audit chain seq=… hash=…` in your SIEM is how you notice.

Not verified: behaviour with a key rotated mid-trail (a changed key makes older records unverifiable; keep the old key with the old files).
