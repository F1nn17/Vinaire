# Observability: metrics, traces, logs and the audit trail

**English** · [Русский](./observability.ru.md)

| Signal | How | Default |
|---|---|---|
| Metrics | Prometheus endpoint of Vinaire itself on a separate port (`metrics.enabled`, `METRICS_ADDR`) | off |
| Traces | OpenTelemetry, OTLP/HTTP (`tracing.enabled`, `tracing.endpoint`) | off |
| Logs | structured JSON lines on stdout, one per request with `request_id` (and `trace_id` when traced) | on |
| Audit | every mutating action: a line on stdout and a file (`audit.persistence`), see [security](./security.md) | on |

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
