# ADR: `sessions.staleLimit` in the high-availability profile

**English** · [Русский](./session-stale-limit.ru.md)

Status: **accepted** — the owner decided on 2026-12-24 to keep `staleLimit: 5m` in
[`values-ha.yaml`](../../charts/vinaire/examples/values-ha.yaml). The chart's own default stays empty.

## The question

A replica keeps its last view of the shared sessions. When it cannot read the store (Redis or the Secret), should it go on admitting
the sessions it knows, or refuse them after a while? While it cannot read, a session revoked through another replica is unknown to it.

## The two options

| | A. `staleLimit: 5m` (chosen) | B. no limit (`staleLimit: ""`) |
|---|---|---|
| A replica cut off from the store | admits what it knows for 5 minutes, then answers 401 until a read succeeds | admits what it knows for as long as the cut lasts |
| A session revoked during the cut | honoured there for at most about 5 minutes | honoured there until the cut ends or the session expires |
| Open terminals, log streams and live updates on that replica | closed about 10 s after the limit | stay open for as long as the session lives |
| Afterwards | nothing is deleted: the same cookie works again after the first successful read | the same |

## What the limit does not cost, and what it does

`/readyz` fails as soon as a replica cannot read the sessions (both stores), and the chart's readiness probe uses it. So a replica
that cannot read the store stops getting **new** requests through the Service within the probe's failure time, **with either option**. When
the store is down for every replica, the Service has no endpoint left and Vinaire cannot be reached through it — option B does not
change that. What option B keeps alive is what does not go through the Service's endpoints any more: connections that are already open
(a terminal, a log stream, the live updates), a `kubectl port-forward` to a pod, and an ingress that keeps sending to a not-ready pod.

So the price of option A in the HA profile is small: in an outage longer than 5 minutes, open streams on the affected replicas end and a
client that still reaches such a replica is sent to the sign-in page. The price of option B is that the revoke bound is gone for those
same connections: an administrator who revokes a session during an outage cannot say when it stops working.

## Decision

Option A. The limit is what makes "revoke" a statement with a time in it, and the availability it costs is mostly availability the
readiness probe has already taken away.

## How it was checked

- `scripts/chaos-ha.sh` (CI, job `ha-chaos`): two real pods, one cut off from the Kubernetes API with a 20 s limit — the revoked and
  then every session are refused past the limit, and the surviving one works again after the cut without a new login. It drills the
  Secret store; the limit is the same code for Redis.
- `scripts/chaos-redis.sh` (CI, job `ha-redis`): with Redis gone the pods stop being ready.
- Not verified: an outage longer than 5 minutes against a real Redis with the limit of the profile; how a particular ingress
  controller treats open connections to a pod that stopped being ready.
