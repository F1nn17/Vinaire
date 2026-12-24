# Performance and capacity

**English** · [Русский](./performance.ru.md)

What was measured, on what, how to measure it again, and the limits that follow. Decision and capacity figures per replica:
[decisions.md](./decisions.md#capacity-per-replica-adr-roadmap-phase-140).

**Hardware of every figure below unless it says otherwise:** one GitHub-hosted runner (4 vCPU AMD EPYC 7763, 16 GiB) that
runs the Kubernetes API server (single-node k3d), Vinaire **and** the load generator. They compete for the same four CPUs, so
these are a floor and a way to compare versions, not what your hardware will give. The data is 200 namespaces, 50 fake nodes
and fake pods ([KWOK](https://kwok.sigs.k8s.io/): real API objects, no containers); every virtual person signs in with a
ServiceAccount token of its own and pauses about a second between requests. The paths: namespaces, nodes, pods, capacity, a
search that matches and a search that matches nothing.

## The bench

| Piece | What it does |
|---|---|
| `backend/cmd/vinaire-loadtest` | N people, GET only. `-tokens-file` (each person signs in), `-forwarded-for`, `-websockets N`, `-think`, `-json`; `compare` judges two sets of reports |
| `scripts/perf/seed.sh` | fake nodes, pods, namespaces and ServiceAccounts in a **disposable** cluster (`CONTEXT` is required) |
| `scripts/perf/run.sh` | the scenarios `s50`, `s200`, `ws` (200 people and 200 open live-update sockets) against a running Vinaire |
| `scripts/perf/local.sh` | starts a Vinaire binary per scenario and records its peak memory and CPU time |
| `scripts/perf/ha.sh` | the chart with 1 and 3 replicas, sessions in the Secret and in Redis, one pod deleted mid-run |
| `scripts/perf/compare.sh` | this commit against the baseline commit, on one machine |

### On separate hardware

**Not measured: there was no such hardware.** To do it, use three machines (or node pools) and a cluster you can throw away —
`seed.sh` creates fake nodes and thousands of objects and must never see a cluster anyone uses.

```bash
# 1. from any machine, against the disposable cluster
CONTEXT=perf PODS=5000 scripts/perf/seed.sh
CONTEXT=perf scripts/perf/seed.sh tokens 200 tokens.txt      # secrets: delete the file afterwards
# 2. Vinaire: install the chart on its own nodes, with TLS; put the generator's address in trustedProxies and set
#    trustForwardedFor=true (else one address may sign in 60 times per window)
# 3. on the generator machine
go build -o loadtest ./backend/cmd/vinaire-loadtest
scripts/perf/run.sh ./loadtest https://vinaire.example tokens.txt out/
python3 scripts/perf/summary.py s50=out/s50.json s200=out/s200.json ws=out/ws.json
```

Record the three machines' CPU and memory, the API server's version and the round-trip times next to the figures.

## Results (Roadmap Phase 140)

### Before and after, 1000 pods

Medians of three alternating runs of 60 s each, the commit before this work (`00df2b5`) and this one, same runner:

| Scenario | | requests/s | p50 | p95 | errors |
|---|---|---|---|---|---|
| 50 people | before | 23.5 | 0.52 s | 4.4 s | 0 |
| 50 people | after | 38.1 | 0.10 s | 1.1 s | 0 |
| 200 people | before | 24.4 | 2.6 s | 20 s | 2 in one run |
| 200 people | after | 57.0 | 1.2 s | 8.9 s | 0 |

Two later runs of the same job (on runners with other CPU models) agree: p95 at 50 people 5.0 → 1.2 s and 3.5 → 1.0 s, at 200
people 23 → 9.9 s and 18 → 8.8 s; requests/s at 200 people 23 → 51 and 28 → 63.

### 1000 and 5000 pods, one Vinaire process

CI run [51534495938](https://github.com/F1nn17/Vinaire/actions/runs/51534495938) (this runner: 4 vCPU AMD EPYC 9V74, 16 GiB),
60 s per scenario. In `ws` the script also restarts one Deployment a second, so the sockets have something to carry.

| pods, scenario | requests/s | p50 | p95 | p99 | errors | peak RSS |
|---|---|---|---|---|---|---|
| 1000, 50 people | 39 | 0.11 s | 0.9 s | 1.3 s | 0 | 498 MiB |
| 1000, 200 people | 71 | 0.76 s | 7.3 s | 8.3 s | 0 | 640 MiB |
| 1000, 200 people + 200 sockets | 41 | 1.4 s | 14.5 s | 18.8 s | 0 | 535 MiB |
| 5000, 50 people | 17 | 1.8 s | 3.3 s | 3.7 s | 0 | 1768 MiB |
| 5000, 200 people | 17 | 4.0 s | 24 s | 28 s | 60 | 2265 MiB |
| 5000, 200 people + 200 sockets | 17 | 3.7 s | 14 s | 30 s | 123 | 1926 MiB |

The errors at 5000 pods are searches that match nothing running past the client's 30 s: **at 5000 pods this runner does not carry
200 people**. All 200 sockets stayed open in both sizes; at 1000 pods they received 373,196 events, at 5000 only 200 in all —
**why is not known** (the churn script itself may have stalled on the loaded API server); do not read it as "live updates work
at 5000 pods". Sign-in by token (memory sessions) had a p95 of 10–25 ms.

### Replicas and session stores (the chart, 1000 pods, 200 people)

Same run. Every replica runs on the same four CPUs, so this shows what replicas do to **correctness and availability**, not how
throughput scales. Session affinity was turned off for the bench.

| sessions, replicas | requests/s | p50 | p95 | p99 | errors | sign-in p95 |
|---|---|---|---|---|---|---|
| Secret, 1 | 66 | 0.8 s | 7.6 s | 10.7 s | 0 | 0.48 s |
| Secret, 1, pod deleted | 67 | 1.1 s | 8.0 s | 10.0 s | 603 + 9 non-2xx | 0.49 s |
| Secret, 3 | 59 | 1.1 s | 8.4 s | 13.0 s | 0 | 1.2 s |
| Secret, 3, one pod deleted | 64 | 1.0 s | 7.7 s | 9.8 s | 0 | 1.0 s |
| Redis, 1 | 62 | 0.9 s | 8.8 s | 10.3 s | 0 | 0.02 s |
| Redis, 1, pod deleted | 67 | 1.0 s | 6.3 s | 10.3 s | 429 + 10 non-2xx | 0.02 s |
| Redis, 3 | 64 | 1.0 s | 7.5 s | 11.3 s | 0 | 0.03 s |
| Redis, 3, one pod deleted | 64 | 1.0 s | 8.1 s | 10.9 s | 0 | 0.02 s |

With one replica, deleting it is a short outage (the errors); with three, nobody noticed. 200 people signing in at once wait
about a second with the Secret (every login writes the same object) and a few milliseconds with Redis. Peak memory was not
recorded for the in-cluster runs.

## Why p95 was high, and what remains

Profiles (CPU, block, mutex) of 200 people, taken on a developer machine shared with other work (noisy timings; the shares of
CPU are what counts):

- **The Overview capacity figure listed pods once per node**, and the API server scans every pod for each such list: with 50
  nodes it timed out. One list now.
- **The Nodes page asked for each node's metrics separately** (and logged a warning for each on a cluster without
  metrics-server). One list now.
- **Search listed ten kinds in full, one after another, on every keystroke.** It now asks for metadata only (names; no specs,
  no Secret data) and keeps the names for 10 s **per identity** — see [security.md](./security.md) (property 57).
- **Vinaire's client for its own Secrets was held to client-go's 5 requests/s**, and simultaneous logins with shared sessions
  refused each other: most of 200 sign-ins got `503`.
- **Live updates** asked the cluster about each namespace separately and replayed every object every ten minutes.

What was left was work proportional to the cluster: the pod list, the namespace list (which counts pods) and capacity each
fetched **every pod**, for every person, every time. In the profile that was decoding the lists (about a third of CPU),
decompressing them (over a tenth) and collecting the garbage (about a quarter). No lock stood out.

**Pod lists from the shared informers** (owner's decision of 2026-12-24, [security.md](./security.md) property 60) take that
work away: the lists come from the copy the live updates already keep, after an access review as the caller. Measured by
the regression job on one shared CI runner, 1000 pods, median of three runs each, before → after:

| Load | requests/s | p50 | p95 | errors | CPU | peak RSS |
|---|---|---|---|---|---|---|
| 50 people | 37 → 43 | 97 → 9 ms | 1.1 → 0.68 s | 0 → 0 | about 59 → 18 s | 445–589 → 295–399 MiB |
| 200 people | 53 → 142 | 1.5 s → 38 ms | 9.7 → 2.0 s | 0 → 0 | about 81 → 53 s | 617–699 → 356–379 MiB |

One report run with 5000 pods (another runner than the earlier table, so compare with care): 50 people p95 0.86 s, 200 people
47 requests/s with p95 15 s and no errors, peak RSS about 990 MiB. The tables above this section were measured **before**
this change. Still fetched from the API server by each person: everything that is not a pod list, the node list in capacity
among it.

## Targets

For one replica on hardware like the above, with 1000 pods (what was measured, rounded to leave a margin):

| Load | p50 | p95 | errors |
|---|---|---|---|
| 50 people | ≤ 0.3 s | ≤ 2 s | 0 |
| 200 people | ≤ 2 s | ≤ 12 s | 0 |

These targets were set before the pod lists moved to the informers (above) and are left as they are until the full set of
scenarios has been repeated more than once.

## The nightly check

`.github/workflows/perf.yml` fails when this commit is more than **20 % worse** than the commit in `scripts/perf/baseline-ref`
(p50, p95, requests/s; any new failures). Shared runners differ from one another and from night to night by more than 20 %,
so no stored number is used: both commits are built in the same job, measured on the same runner in turns (base, head, three
times each), and the **medians** are compared; latency differences under 50 ms are ignored. It can still be wrong in both
directions on a noisy runner; re-run before believing a red one. Move the baseline only in a reviewed change.

## The first measurement (Roadmap Phase 121)

With 50 people the first run ever served **3.4 requests/s with 28 transport errors; the median list took 9 s**, because
client-go limits a client to 5 requests per second unless told otherwise. Vinaire now sets its own limits (`KUBE_CLIENT_QPS`,
default 100, and `KUBE_CLIENT_BURST`, default 200; chart `kubeClient.qps` / `kubeClient.burst`).

## Not measured (do not infer it)

- Generator, Vinaire and API server on **separate machines**; a real multi-node cluster with running pods.
- **OIDC / Keycloak sign-in** under load; exec and log streams; Helm installs.
- Several clusters registered at once.
- A real load balancer or ingress in front of several replicas (the bench uses a node port without session affinity).
- Redis with TLS under load (the bench's Redis is plain).
