# Performance and capacity

**English** · [Русский](./performance.ru.md)

What was measured, how to measure it again, and the limits that follow. Numbers are from one developer machine
(8 CPUs, 10 GiB, a single-node k3d cluster, Vinaire and the API server on the same host), so read them as a baseline and a
method, not as a promise for your hardware.

## The load test

`backend/cmd/vinaire-loadtest` drives a running Vinaire with N simultaneous people. It issues **GET requests only**, so it changes
nothing in a cluster.

```bash
cd backend && go run ./cmd/vinaire-loadtest -url http://localhost:8080 -users 200 -duration 60s \
  -paths '/api/v1/namespaces,/api/v1/nodes,/api/v1/pods,/api/v1/capacity,/api/v1/search?q=a'
# behind a sign-in: -cookie 'vinaire_session=…' (or LOADTEST_COOKIE; never printed)
```

It prints latency percentiles per path, requests per second and errors, and exits non-zero when there is any error or non-2xx
answer. `-json` gives the same as JSON for a pipeline.

## What the first measurement found

With 50 simultaneous people over seven read endpoints the first run served **3.4 requests/s with 28 transport errors; the median
list took 9 s and `capacity` 17 s**. The cause was not the code of a page: client-go limits every client to 5 requests per second
(burst 10) unless told otherwise, and Vinaire keeps one client per cluster — so the whole of Vinaire was a five-calls-a-second
client of its API server (the log said `client-side throttling`). Vinaire now sets its own limits (`KUBE_CLIENT_QPS`, default 100,
and `KUBE_CLIENT_BURST`, default 200; chart `kubeClient.qps` / `kubeClient.burst`).

| Same test, 60 s | requests/s | errors | p50 | p95 |
|---|---|---|---|---|
| 50 people, before | 3.4 | 28 | 3.3 s | 23.5 s |
| 50 people, after | 43.6 | 0 | 0.33 s | 2.3 s |
| 200 people, after | 41.6 | 0 | 1.8 s | 14.4 s |

Reading it honestly: after the fix nothing fails and 50 people get a sub-second median; at 200 people the throughput stays at about 42
requests/s, i.e. the host (Vinaire, the API server and the load generator share 8 CPUs) is the limit, and latency grows with the queue. The
slowest path is `search` (it queries many kinds, about 2 s alone); the live-list endpoints answer in tens of milliseconds.

## Reproduce

The data set was 3000 ConfigMaps in one namespace (cheap to create, and the list endpoint of "All resources" then returns a large page), a
single-node k3d cluster and Vinaire started with `AUTH_MODE=disabled` on the same machine. Sign-in modes add one session lookup per request.

## Not measured (do not infer it)

- **1000+ pods**, a multi-node cluster and Vinaire on separate hardware: the dev cluster has about ten pods. Run the tool against your own
  cluster before relying on a number.
- Live WebSocket updates under load (the informer cache is shared per cluster, each connection filters events as the person).
- Several replicas, and the shared sessions Secret's limits (200 sessions, 900 KiB).
- Token-mode and OIDC sign-in cost, exec/log streams, Helm installs.

Treat the capacity of your installation as "measure it with this tool", and tune `kubeClient.qps` to what your API server accepts.
