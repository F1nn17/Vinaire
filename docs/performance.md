# Performance and capacity

**English** · [Русский](./performance.ru.md)

What was measured, on what, how to measure it again, and the limits that follow. Decision and capacity figures per replica:
[decisions.md](./decisions.md#capacity-per-replica-adr-roadmap-phase-140).

**Hardware of every figure below:** one GitHub-hosted runner (4 vCPU, 16 GiB; the CPU model differs from runner to runner and
is named with each set) that
runs the Kubernetes API server (single-node k3d), Vinaire **and** the load generator. They compete for the same four CPUs, so
these are a floor and a way to compare versions, not what your hardware will give. The data is 200 namespaces, 50 fake nodes
and fake pods ([KWOK](https://kwok.sigs.k8s.io/): real API objects, no containers); every virtual person signs in with a
ServiceAccount token of its own and pauses about a second between requests. The paths: namespaces, nodes, pods, capacity, a
search that matches and a search that matches nothing. The load tool gives a request 30 s; one that takes longer counts as an error
and is **not** in the percentiles.

## The bench

| Piece | What it does |
|---|---|
| `backend/cmd/vinaire-loadtest` | N people, GET only. `-tokens-file` (each person signs in), `-forwarded-for`, `-websockets N`, `-logs N`, `-exec N`, `-pods`, `-clusters`, `-think`, `-json`; `LOADTEST_OIDC` signs in through a provider; `compare` judges two sets of reports |
| `scripts/perf/seed.sh` | fake nodes, pods, namespaces and ServiceAccounts in a **disposable** cluster (`CONTEXT` is required); `seed.sh real` adds a few running pods for logs and terminals |
| `scripts/perf/run.sh` | the scenarios `s50`, `s200`, `ws` (200 people and 200 open live-update sockets) against a running Vinaire |
| `scripts/perf/local.sh` | starts a Vinaire binary per scenario and records its peak memory and CPU time |
| `scripts/perf/ha.sh` | the chart with 1 and 3 replicas, sessions in the Secret, in Redis and in Redis over TLS, one pod deleted mid-run |
| `scripts/perf/extra.sh` | logs and pod terminals, 1/3/5 registered clusters, sign-in through a Keycloak |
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

## Results (Roadmap Phase 144)

Three runs of the whole set on the same code (CI run [51586493490](https://github.com/F1nn17/Vinaire/actions/runs/51586493490); the third run's replica step failed once
on a connection reset during sign-in and was run again). Median of the three, range in brackets. The runners of the first and third
run had an AMD EPYC 7763, the second an EPYC 9V45, which is visibly faster.

### 1000 and 5000 pods, one Vinaire process

In the "sockets" rows the script also restarts one Deployment a second, so the sockets have something to carry.

| pods, scenario | requests/s | p50 | p95 | errors | peak RSS |
|---|---|---|---|---|---|
| 1000, 50 people | 43 | 10 ms | 0.76 s (0.61–0.79) | 0 | 330–362 MiB |
| 1000, 200 people | 160 | 27 ms | 0.90 s (0.68–1.09) | 0 | 351–436 MiB |
| 1000, 200 people + 200 sockets | 66 (60–156) | 0.25 s | 10.8 s (0.9–11.8) | 0 | 390–403 MiB |
| 5000, 50 people | 41 | 78 ms | 0.80 s (0.80–0.86) | 0 | 440–472 MiB |
| 5000, 200 people | 49 (48–70) | 0.52 s | 12.9 s (10.1–13.5) | 0 | 826–1005 MiB |
| 5000, 200 people + 200 sockets | 22 (21–31) | 0.58 s | 19.5 s (17.3–21.2) | 161, 0, 170 | 798–854 MiB |

The errors in the last row are searches that match nothing running past the 30 s of the load tool, on the two slower runners. They are
not in that row's percentiles, so read its p95 as "worse than this". **At 5000 pods with constantly changing objects this hardware
does not carry 200 people who search.** 1005 MiB of the chart's default 1Gi limit is very little headroom.

### Replicas and session stores (the chart, 1000 pods, 200 people)

Every replica runs on the same four CPUs, so this shows what replicas do to **correctness and availability**, not how throughput
scales. Session affinity was off.

| sessions, replicas | requests/s | p95 | errors, three runs | sign-in p95 |
|---|---|---|---|---|
| Secret, 1 | 156 | 0.90 s | 0 | 0.58 s |
| Secret, 1, pod deleted | 84 | 3.1 s | 428, 392, 504 | 0.58 s |
| Secret, 3 | 107 | 4.3 s | 0 | 1.5 s |
| Secret, 3, one pod deleted | 109 | 3.9 s | 0 (7 non-2xx in one run) | 1.7 s |
| Redis, 1 | 145 | 2.1 s | 0 | 16 ms |
| Redis, 1, pod deleted | 126 | 3.6 s | 417, 267, 282 (6–16 non-2xx) | 19 ms |
| Redis, 3 | 112 | 4.0 s | 0 | 26 ms |
| Redis, 3, one pod deleted | 122 | 3.1 s | 0 | 27 ms |
| Redis with TLS, 1 | 153 | 1.5 s | 0 | 20 ms |
| Redis with TLS, 1, pod deleted | 125 | 3.5 s | 464, 1035, 606 (up to 14 non-2xx) | 18 ms |
| Redis with TLS, 3 | 118 | 3.2 s | 0 | 26 ms |
| Redis with TLS, 3, one pod deleted | 125 | 3.5 s | 7, 0, 0 (1 non-2xx in one run) | 26 ms |

With one replica, deleting it is a short outage. With three it was not noticed apart from a handful of requests in the runs named
above. 200 people signing in (ten at a time) wait 0.6–1.7 s with the Secret, where every login writes the same object, and tens of
milliseconds with Redis. TLS to Redis made no difference that stands out from the spread. In one attempt, before the step was run
again, one of 200 sign-ins against three replicas with the Secret failed with a connection reset; the cause was not established.

### Logs and terminals, several clusters, OIDC sign-in

Vinaire as a single process, 1000 pods, CI run [51586493490](https://github.com/F1nn17/Vinaire/actions/runs/51586493490), runners EPYC 9V74, 9V45 and 7763.

| scenario | requests/s | p50 | p95 | errors | peak RSS |
|---|---|---|---|---|---|
| 50 people reading | 44 | 6 ms | 0.64 s | 0 | 353–417 MiB |
| the same, plus 50 followed logs and 20 terminals | 43 | 11 ms | 0.65 s | 0 | 289–418 MiB |
| 200 people, 1 cluster | 155 | 21 ms | 1.1 s (0.9–1.4) | 0 | 349–389 MiB |
| 200 people, 3 clusters | 124 | 70 ms | 3.7 s (2.8–3.9) | 0 | 453–471 MiB |
| 200 people, 5 clusters | 115 | 95 ms | 3.9 s (3.5–6.9) | 0 | 510–528 MiB |

- **Logs:** all 50 opened and stayed open; the first line arrived with a p50 of 0.31–0.56 s. **Terminals:** all 20 opened; about 1200
  commands a run, none unanswered, p95 of an answer 3–5 ms. The pods write little, so this measures open streams, not a flood of log
  lines.
- **Clusters:** the registered clusters are aliases of **one** API server (separate kubeconfig contexts), so this is what Vinaire
  itself pays per cluster (informers, clients); it is not what separate API servers would add.
- **OIDC:** 200 people signed in through a Keycloak 26 container (development mode, plain http on the loopback), all succeeded. The
  whole sign-in had a p95 of 0.51–0.65 s, most of it in Keycloak (p95 0.35–0.65 s); Vinaire's callback was 53–100 ms and its
  redirect under 2 ms. Reading `/auth/me` afterwards: p95 9–25 ms.

## Search from the informers (audit 11, U-2, 2026-12-25)

**Another machine than the figures above: do not compare the two sets.** AMD Ryzen 7 5700X, Windows 11 with Docker Desktop (the
VM: 8 CPUs, 9.7 GiB). The k3s node and the container with Vinaire and the load generator were both pinned to CPUs 0–3; other,
unrelated containers ran in the same VM and were not pinned. The same data and scripts as above (`seed.sh`, `local.sh`,
`CHURN=1` for the sockets). "Before" is `main` at 54774f5, "after" this change; three runs each, taking turns. Median, the range
of p95 in brackets.

### 5000 pods

| scenario | requests/s | p50 | p95 | errors, three runs | peak RSS | partial searches |
|---|---|---|---|---|---|---|
| 50 people, before | 35 | 95 ms | 1.50 s (1.18–4.48) | 0, 0, 0 | 489–775 MiB | — |
| 50 people, after | 42 | 23 ms | 0.58 s (0.51–0.65) | 0, 0, 0 | 338–371 MiB | none |
| 200 people, before | 38 | 0.52 s | 21.9 s (16.3–21.9) | 0, 1, 0 | 781–865 MiB | — |
| 200 people, after | 142 | 99 ms | **1.55 s (0.81–2.19)** | 0, 0, 0 | 327–451 MiB | 0–2 % |
| 200 people + 200 sockets, before | 24 | 0.73 s | 16.7 s (14.8–25.2) | 172, 199, 48 | 838–951 MiB | — |
| 200 people + 200 sockets, after | 86 | 0.89 s | **2.61 s (2.51–2.91)** | 0, 0, 0 | 423–432 MiB | 20–36 % |

**The target (5000 pods, 200 people, p95 at most 3 s, no errors) was met in all three runs, with and without sockets. With
sockets and constant restarts it is met partly by giving less:** a fifth to a third of the searches answered at the 2.5 s budget
without PersistentVolumeClaims, ConfigMaps, Secrets or Ingresses, and said so. "Partial searches" is the highest
`vinaire_search_unsearched_total` of one kind divided by the search requests.

What holds it back: those four kinds are still listed as each person, at most 16 lists at once over everybody, so under load they
queue. Serving them from a cache is excluded (Secrets and ConfigMaps) or not decided; more slots trade the API server's time for
Vinaire's users.

### 1000 pods

| scenario | requests/s, before → after | p95 before | p95 after | errors before | errors after |
|---|---|---|---|---|---|
| 50 people | 39 → 42 | 1.07 s (0.95–1.16) | 0.54 s (0.50–2.70) | 0, 0, 0 | 0, 0, 41 |
| 200 people | 89 → 132 | 8.2 s (4.6–9.0) | 2.50 s (2.50–3.21) | 0, 0, 0 | 0, 0, 0 |
| 200 people + 200 sockets | 58 → 95 | 10.9 s (6.2–17.9) | 3.79 s (3.42–5.37) | 0, 0, 140 | 0, 0, 200 |

**The third round was disturbed on both sides** (after: the API server stopped answering, no restart was accepted during the
sockets run and the errors are on the other paths too; the cause was not established). Partial searches here: 0–6 % at 50 and
4–23 % at 200 (the disturbed round: more). These runs were slower than the 5000-pod ones on some paths, which were measured later
on a new cluster; the machine was not quiet, so compare before with after and not one size with the other.

One earlier 5000-pod set was thrown away: a restart loop left over from an aborted run kept restarting Deployments under it
(`local.sh` stops that loop only when the scenario succeeds).

## A full search answers at once (audit 13, W-2, 2026-12-25)

AMD Ryzen 7 5700X, Windows 11 with Docker Desktop (the VM: 8 CPUs, 9.7 GiB). A new single-node k3d cluster (k3s v1.35.5) and
the container with Vinaire and the load generator, both pinned to CPUs 0–3; other containers ran in the same VM, mostly idle,
and were not pinned. 5000 pods, the same scripts (`seed.sh`, `local.sh` with `CHURN=1`). "Before" is `main` at 9a62b02, "after"
this change; three runs each, taking turns. Do not compare with the sets above: another cluster, another day.

All six paths of the mix together. Median, the range of the three runs in brackets.

| scenario | requests/s | p50 | p95 | errors, three runs | peak RSS |
|---|---|---|---|---|---|
| 50 people, before | 41 (2–44) | 94 ms | 0.46 s (0.44–25.4) | 0, 0, 46 | 367–1418 MiB |
| 50 people, after | 42 (40–43) | 80 ms | 0.44 s (0.35–0.73) | 0, 0, 0 | 287–441 MiB |
| 200 people, before | 147 (95–163) | 144 ms | 1.13 s (0.83–2.52) | 0, 0, 0 | 320–377 MiB |
| 200 people, after | 146 (110–165) | 121 ms | 1.32 s (0.56–2.53) | 0, 0, 0 | 344–415 MiB |
| 200 people + 200 sockets, before | 91 (84–102) | 0.72 s | 2.54 s (2.51–2.73) | 0, 0, 0 | 404–441 MiB |
| 200 people + 200 sockets, after | 100 (93–119) | 0.39 s | 3.17 s (2.50–3.84) | 0, 0, 0 | 448–492 MiB |

The two searches apart, medians of three runs, before → after. `web-19` fills the 50 results with pods; `no-such-object`
matches nothing.

| scenario | `web-19` p50 | `web-19` p95 | `no-such-object` p50 | `no-such-object` p95 | partial searches |
|---|---|---|---|---|---|
| 50 people | 91 → 2 ms | 357 → 13 ms | 2 → 91 ms | 16 → 538 ms | 0, 0, 113 % → 0, 0, 0 % |
| 200 people | 109 → 3 ms | 2.28 s → 66 ms | 4 → 99 ms | 0.43 → 2.52 s | 0, 0, 25 % → 1, 7, 20 % |
| 200 people + 200 sockets | 2.50 s → 4 ms | 2.54 s → 136 ms | 0.93 → 2.50 s | 2.53 → 2.57 s | 23, 24, 28 % → 24, 32, 26 % |

- **The search that is full is much faster.** It no longer waits for the four lists.
- **The search that matches little pays for it.** In this mix each person sends the two searches one after the other. Before, the
  full one asked for the four lists and the other found them in the 10 s cache; now it asks for them itself. Partial answers of
  such searches became more frequent at 200 people. (The explanation follows from the code and the p50; it was not measured apart.)
- **Over all paths together there is no clear difference** beyond the spread between runs.
- The third round was disturbed: the first scenario before the change served 2 requests/s with 46 errors (partial searches are
  "the highest count of one kind divided by the search requests", so it can pass 100 %), and the churn of the sockets run after
  the change got 11 restarts through. The cause was not established.

## Live updates under load

Roadmap Phase 140 saw only 200 events reach 200 sockets at 5000 pods. Counting at every step
(`vinaire_stream_events_total{stage}`, [observability.md](./observability.md)) separated the causes:

- **The load script.** The 5000-pod step of the workflow never switched the restarts on (`CHURN=1`), so there was one stray event to
  deliver, 200 times. With restarts, 370,000–610,000 events arrive.
- **Vinaire did lose events**, apart from that: a socket's buffer held 32 events and what did not fit was thrown away without a word.
  The buffer now holds 1024, and a socket that still falls behind is told to read the list again (`resync`, at most once in 10 s).

Before and after on one runner (EPYC 9V74, CI run [51586493031](https://github.com/F1nn17/Vinaire/actions/runs/51586493031), 5000 pods, 200 people and 200 sockets, two
alternating runs each; "before" is the code with the counters and the old hub):

| run | from the informers | queued for sockets | dropped | sent | received | restarts |
|---|---|---|---|---|---|---|
| before 1 | 8054 | 505,463 | **3345** | 505,416 | 505,361 | 41 |
| before 2 | 8651 | 470,864 | **377** | 470,864 | 470,864 | 40 |
| after 1 | 8586 | 502,851 | 0 | 502,639 | 502,477 | 42 |
| after 2 | 8879 | 489,883 | 0 | 489,883 | 489,883 | 41 |

The small differences between queued, sent and received are events still on their way when the run ended. Two earlier runs dropped
580–2506 events with the old hub at 5000 pods, none at 1000. No run of the new code needed a `resync`: that path is covered by the unit
tests, not by a load run.

## Where the time goes at 5000 pods

CPU, block and mutex profiles of 200 people, same CI run (EPYC 9V74), 30 s each. **The p95 is the search.** In the full mix the search
that matches nothing had a p95 of 13.7 s and the matching one 5.1 s; every other path stayed under 0.75 s (the pod list, from the
informers: 114 ms).

- Each search lists the metadata of several kinds. At most 16 such lists run at once, over all people; the rest wait. The API server
  answered a list in 0.05–0.5 s on average, so the wait is in Vinaire's queue.
- Of Vinaire's CPU samples, filling the search cache was 38 % in the mix and 66 % with only the no-match search; unpacking the API
  server's gzip was 13–21 % (part of it inside that), garbage collection 14–22 %.
- Sorting the pod list built a string at every comparison: 14.7 % of CPU samples. It no longer does (8.4 %); in the one pair of runs
  that compared them p95 went from 13.8 to 10.8 s, in an earlier pair it did not move.
- **Tried, not taken:** 64 lists at once instead of 16 lowered the mix's p95 from 10.8 to 7.8 s (in two earlier runs by 40–49 %) and
  made the API server three to four times slower to answer a pod list, with about 300 MiB more memory in Vinaire. This trades the
  cluster's API server for Vinaire's users and is a question for the owner, as are serving names for the search from the informers (a
  new cache) and asking the API server not to compress.

## Why p95 was high before Roadmap Phase 140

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
fetched **every pod**, for every person, every time.

**Pod lists from the shared informers** (owner's decision of 2026-12-24, [security.md](./security.md) property 60) take that
work away: the lists come from the copy the live updates already keep, after an access review as the caller. Measured by
the regression job on one shared CI runner, 1000 pods, median of three runs each, before → after:

| Load | requests/s | p50 | p95 | errors | CPU | peak RSS |
|---|---|---|---|---|---|---|
| 50 people | 37 → 43 | 97 → 9 ms | 1.1 → 0.68 s | 0 → 0 | about 59 → 18 s | 445–589 → 295–399 MiB |
| 200 people | 53 → 142 | 1.5 s → 38 ms | 9.7 → 2.0 s | 0 → 0 | about 81 → 53 s | 617–699 → 356–379 MiB |

Still fetched from the API server by each person: everything that is not a pod list, the node and namespace lists among it
(measured and left as they are: [decisions.md](./decisions.md), draft ADR of Phase 144).

## Targets

For **one replica** on hardware like the above (rounded from what was measured, with a margin for a slower runner):

| pods | load | p50 | p95 | errors |
|---|---|---|---|---|
| 1000 | 50 people | ≤ 0.1 s | ≤ 1.5 s | 0 |
| 1000 | 200 people | ≤ 0.2 s | ≤ 2 s | 0 |
| 1000 | 200 people, 200 sockets, a restart a second | ≤ 0.5 s | ≤ 15 s | 0, nothing dropped |
| 5000 | 50 people | ≤ 0.2 s | ≤ 2 s | 0 |
| 5000 | 200 people | ≤ 1 s | ≤ 20 s | 0 |

There is **no target** for 5000 pods with 200 open sockets and constant changes: on the runner above searches timed out there
before the search used the informers (not measured again on that runner). These are figures to
judge a change by; no automatic check enforces them (the nightly check below compares with a baseline commit).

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

- Generator, Vinaire and API server on **separate machines**, with 1 and 3 replicas: there are no such machines (see above).
- A real multi-node cluster with running pods; several separate API servers behind one Vinaire.
- Helm installs under load; a heavy stream of log lines; OIDC against a provider on another machine or over TLS.
- A real load balancer or ingress in front of several replicas (the bench uses a node port without session affinity).
