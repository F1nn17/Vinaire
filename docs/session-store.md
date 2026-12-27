# Where the sessions live

Vinaire keeps a signed-in person's session — their Kubernetes credential, sealed with the registry's key — in one of three places
(`sessions.store` in the chart, `SESSION_STORE` for the binary).

| Store | For | Holds | A login costs |
|---|---|---|---|
| `memory` | one replica, a trial | lost on a restart | nothing |
| `secret` | several replicas, up to a few dozen people at a time | about 200 sessions (a Kubernetes Secret is limited to 1 MiB) | one write to the Kubernetes API |
| `redis` | several replicas, many people | thousands (default 5000, at most 50 000) | one write to your Redis |

`auto` is `memory` for one replica and `secret` for more. It never picks `redis`: that is a Redis **you** run and name.

## Using a Redis

Vinaire does not install the Redis. Use one you already have, or install one from the Marketplace. Then:

```bash
kubectl -n vinaire create secret generic vinaire-redis --from-literal=password='<the password>'
# if the Redis's certificate comes from a private CA:
kubectl -n vinaire create secret generic vinaire-redis-ca --from-file=ca.crt=./ca.crt
```

```yaml
# values.yaml
replicaCount: 2
sessions:
  store: redis
  redis:
    addr: redis-master.redis.svc.cluster.local:6379
    passwordSecret: {name: vinaire-redis, key: password}
    caSecret: {name: vinaire-redis-ca, key: ca.crt}   # only for a private CA
    maxSessions: 5000
    egress:                       # with networkPolicy.enabled: say where the Redis is
      to:
        - namespaceSelector: {matchLabels: {kubernetes.io/metadata.name: redis}}
      port: 6379
```

Rules the chart and the binary keep:

- **TLS is the default.** `sessions.redis.tls: false` (`REDIS_ALLOW_INSECURE=true`) is for a development Redis; it is logged as a
  warning at every start. Verification is never skipped: a private CA goes in `caSecret`; `serverName` is the name the certificate
  is checked against when `addr` is an IP or an alias.
- **The password comes from a Secret**, never from `values.yaml`, and is never logged, audited or returned.
- **The sessions are sealed before they leave the pod**, with the same key as the registry (`CLUSTER_STORE_KEY` or the managed
  `vinaire-clusters-key`). Redis holds a hash `<keyPrefix>:sessions` whose fields are the SHA-256 of a session id and whose values
  are encrypted: a copy of the Redis (a dump, a replica, a backup) gives nobody a token or a cookie. The key is still needed, and
  `sessions.store: redis` refuses to start without one.
- **No silent fall back.** A Redis that cannot be reached or does not accept the password at start-up stops Vinaire; it never
  switches to memory or to the Secret, because another replica may hold the sessions elsewhere.
- **Revocation works as with the Secret**: a signed-out or revoked session is gone on the other replicas within about three seconds
  (their view is that old at most); `sessions.staleLimit` makes a replica that cannot read the Redis refuse every session past the
  limit, exactly as it does for the Secret.
- `/readyz` fails when the Redis cannot be read, so the Service takes that replica out.
- The cap (`maxSessions`) and the byte budget are checked inside the write, so two logins racing for the last place cannot both
  get it.

## A Redis user with ACLs

Every right Vinaire needs, in one line (run in `redis-cli` as an administrator of the Redis; it replaces the user's rules and
passwords):

```
ACL SETUSER vinaire reset on >CHANGE-ME ~vinaire:sessions* resetchannels +ping +exists +get +set +del +incr +incrby +pttl +pexpire +hget +hgetall +hset +hdel +multi +exec +watch +unwatch +eval +evalsha +wait +info
```

Put your password instead of `CHANGE-ME`; `vinaire` is `sessions.redis.username`, `vinaire:sessions*` covers the keys of the
default `keyPrefix`. With `db` other than 0 add `+select`.

On Redis 7.2 or newer you may also run `ACL SETUSER vinaire +client|setinfo`, so that the client library's attempt to report
its name is not refused into `ACL LOG`; Vinaire works without it. Redis 7.0 does not know this subcommand and refuses the
command.

**Versions.** CI takes the line from these documents, runs it on Redis 7.0.15 and 7.4.12 and runs the session store's tests
as that user (job `redis-acl`, `backend/internal/redisstore/acl_test.go`). Older versions are not checked, and the project
states no minimum Redis version.

Checked 2026-12-25 against Redis 7.4 with one replica, without TLS and without Sentinel: the session store's calls and its
real-Redis tests run under this user, and taking away any one command makes a call fail, except `unwatch`, whose refusal is
ignored by the client library. Not checked: an ACL user together with Sentinel, and the running application (only its store code).

## Sentinel: a failover without a change in Vinaire

Instead of `addr`, name the Sentinels and the name they know the primary by. Vinaire asks them where the primary is and follows a
failover by itself (go-redis' failover client):

```yaml
sessions:
  store: redis
  redis:
    sentinel:
      addrs: [sentinel-0.sentinel.redis.svc:26379, sentinel-1.sentinel.redis.svc:26379, sentinel-2.sentinel.redis.svc:26379]
      master: mymaster
      passwordSecret: {name: vinaire-redis, key: password}   # only if the Sentinels ask for one
    passwordSecret: {name: vinaire-redis, key: password}
    caSecret: {name: vinaire-redis-ca, key: ca.crt}
```

The binary reads `REDIS_SENTINEL_ADDRS`, `REDIS_SENTINEL_MASTER` and `REDIS_SENTINEL_PASSWORD`; `REDIS_ADDR` and the Sentinels
together are refused. TLS, the password, the CA and `serverName` apply to the primary and the Sentinels alike, so **the certificate
must cover the names they announce**: run Redis and Sentinel with host names (`replica-announce-ip <dns name>`, `sentinel
resolve-hostnames yes`, `sentinel announce-hostnames yes`), or give one name to check in `serverName`. With `networkPolicy.enabled`,
`sessions.redis.egress.to` must select the Sentinels' pods too; the chart opens both ports.

**What a failover can lose.** Redis replication is asynchronous: a write the old primary had accepted and not yet sent to the
replica is gone. A lost login means signing in again. A lost **revocation or logout means that session works again** until it
expires. The ended session is no longer in the list, so after a failover that you care about, check the list (Settings → Sign-in)
and end a session that came back, or disable the person at the provider.
`min-replicas-to-write 1` and `min-replicas-max-lag` on the Redis narrow the window; they do not close it (below).

**Vinaire waits for the replicas when it ends a session.** A revocation, a sign-out and a back-channel logout are followed by
`WAIT` (2 s) for every connected replica. When they do not all answer, the session is still ended on the primary, but the
answer is *revoked, but not confirmed by a replica* instead of done (a back-channel logout answers `200` and the audit record
says it). The same when a Redis that had a replica has none now, or does not answer `INFO replication`. Without replicas
nothing changes. A Redis ACL user needs `WAIT`, `INFO` and `EVAL` for this; [every right Vinaire needs](#a-redis-user-with-acls).
A back-channel logout that ends several sessions removes them all first and waits once for the group; a sign-in at the person's session limit ends the oldest session without waiting.

After such an answer, treat the session as able to return after a failover. `scripts/ha-profile-drill.sh` runs this with a primary, a replica and three Sentinels: the primary is taken away, the
same session keeps working and new sign-ins work again (the time is printed by the CI job).

### How often a revocation is lost, measured

Measured 2026-12-25 with the wait (the same drill, 5 trials per row, Docker Desktop on a laptop): healthy replica and a
replica 500 ms behind, with and without the setting, every revocation was confirmed and none was lost; with the link cut,
none was confirmed (the accepted ones were lost, as reported).

The table below is the measurement of 2026-12-24, before the wait: what the failover itself does.

A session is revoked and the primary is killed with SIGKILL right after the acknowledgement; the replica is promoted and asked for
the session. 20 trials per row, two Redis 7.4 containers on a CI runner, `min-replicas-max-lag 3` (`TestDrillRevokeThenFailover`,
job `ha-redis`, 2026-12-24):

| When the revoke was made | `min-replicas-to-write 0` | `min-replicas-to-write 1` |
|---|---|---|
| replica healthy, on the same host | lost 0 of 20 | lost 0 of 20 |
| replica 500 ms behind | lost 20 of 20 | lost 20 of 20 |
| link to the replica cut 0.5 s before | lost 20 of 20 | lost 20 of 20 |
| link to the replica cut 6 s before (past max-lag) | lost 20 of 20 | refused 20 of 20 (the administrator is told), none lost |

So a healthy replica rarely loses anything, and a replica that lags when the primary dies loses it every time. The setting bounds the
loss to the writes of the last `min-replicas-max-lag` seconds (Redis' default is 10); inside that window it changes nothing.

**Its price.** With no replica answering, `min-replicas-to-write 1` makes Redis refuse every write: new sign-ins, revocations and
sign-outs fail (measured: login and revoke refused; with `0` both are accepted), while sessions already signed in keep being read.
Renewals of Keycloak sign-ins are writes too, so they stop (follows from the rule; not measured). With **one** replica, the node
Sentinel promotes has no replica until the old primary returns: the setting then stops sign-in after exactly the failover it is meant
to survive.

**Recommendation.** With a primary and **two** replicas: `min-replicas-to-write 1`, `min-replicas-max-lag` 10 or less. With a primary
and one replica: leave it at `0` if signing in must survive the loss of a node, and after a failover check the list and end a session that came back; set it
to `1` only if a returning revoked session is worse than no sign-in until the second node is back.

The same drill, on a cluster with Sentinel (`scripts/ha-profile-drill.sh`), also cuts a live primary off from the Sentinels only:
the replica was promoted 6 s later, all three Vinaire replicas had left the old primary by then, nothing was written to it
afterwards, and sign-in and sign-out worked on each replica.

[`examples/values-ha.yaml`](../charts/vinaire/examples/values-ha.yaml) is the whole profile with Sentinel. Why it sets
`sessions.staleLimit: 5m`: [ADR](./adr/session-stale-limit.md).

## What it costs, and the limits

- A login or a renewal does **not** read the sessions: one Lua script checks the count and the byte budget against two counters kept
  next to the hash (`<prefix>:sessions:count`, `:bytes`) and writes, in one round trip, whatever the number of sessions. The counters are
  a cache of what the hash holds: when they say "full" the exact path reads the hash and counts only live sessions (so expired ones the
  janitor has not removed yet never refuse a login), and that path also puts the counters right; a missing counter is rebuilt from the hash.
  A Vinaire older than this release that still runs during a rolling upgrade writes without the counters, which can only make them
  wrong for a while — never a stored session beyond the limit that matters, because the exact path decides at the limit.
- Every replica asks for the version of the hash (`:ver`, bumped by every write) every few seconds and reads the hash only when it
  moved; a session is a few KiB each replica keeps in memory, so 5000 sessions are a few tens of MiB per replica. That is why the limit
  is a setting and not unbounded. The version is read together with the hash in one transaction.
- Measured on a laptop against a local Redis 7 (`TestRealRedisTwoThousandSessionsLoginAndRenewUnderLoad`): 2000 logins and 2000
  renewals by 50 parallel clients took about 0.7 s and none was refused; the earlier read-everything-under-WATCH code refused almost all
  of them with "the sessions kept changing" at the same load. A real network and a real Redis will be slower — measure yours.
- Redis is a single point for sign-in: while it is down nobody new can sign in and `/readyz` is 503. Run it with persistence and
  a replica and Sentinel (above) if sign-in matters. A Redis that **loses** its data signs everyone out — their
  cookies are refused, never admitted — and they sign in again.
- Redis Cluster is not supported: the scripts touch several keys at once. Use one Redis, or a primary with replicas and Sentinel.
- Not measured: a Redis over a slow link; `scripts/chaos-redis.sh` drills the behaviour with two pods and `SESSIONS` (250 by default;
  set it higher to try more) logins, not the load. The scripts need Redis 2.6+ and one node (they touch several keys at once).

Drill: `scripts/chaos-redis.sh` installs a TLS-only, password-protected Redis and two replicas into a scratch namespace and checks
the properties above (login on one pod, accepted by the other; nothing readable in Redis; more sessions than a Secret holds; a pod
deleted; Redis gone and back; a logout honoured by the other pod; wrong tokens guessed by turns on the two pods blocked on the count
of both — the first guess on the other pod right after the block may still be evaluated, until that pod has read it).

## Limits and counters: shared or per replica

With several replicas a limit kept in one process's memory is a limit **per replica**: behind a load balancer a person can
get up to as many times more as there are replicas. This is every limit and counter Vinaire keeps.

| What | Limit | `secret` store | `redis` store |
|---|---|---|---|
| Sessions in all | 200 (Secret), `maxSessions` (Redis) | shared, checked inside the write | shared, checked inside the write |
| Sessions of one person | 10, the oldest is ended | shared, best effort | shared, best effort |
| Failed logins | 5 per token, 20 per address in 10 min | counted **per replica**; a block is shared | **counted together**, with expiry; a block is shared |
| Successful logins | 30 per token, 60 per address in 10 min | per replica | per replica |
| Renewal of a Keycloak session | one at a time | shared (lease) | shared (lease) |
| Changes (write rate) | 1 a second per person, bursts of 5 | per replica | per replica |
| SSH host-key probe (Add node) | 5, then one every 6 s per person | per replica | per replica |
| Opening a node terminal | 5, then one every 6 s per person | per replica | per replica |
| Node terminals open | 2 per person, 5 in all | per replica | per replica |
| Volume measurements | one per claim, 2 in all; a claim that took too long waits 10 min | per replica | per replica |
| Forwarded-port requests | 32 at once | per replica | per replica |
| Back-channel logout requests | per source address and in all | per replica | per replica |
| Used logout tokens (`jti`) | each once | per replica | per replica |
| Marketplace installs | 64 in all, 4 per person | per replica; a job is seen only on the replica that runs it | the same |
| SSH provisioning runs | 2 at once | per replica; the same | the same |
| Requests Vinaire sends a cluster | the Kubernetes client's rate limit | per replica | per replica |

With the `memory` store there is one replica, so "per replica" and "in all" are the same.

Why the rest stays per replica: these bound what one process does (goroutines, connections, `du` and SSH sessions it holds),
or slow a single person down, and sharing them would put a write to the store in front of each request. A replayed logout
token is accepted only within its 5-minute window, and can only end sessions of the person it names.

### Failed logins counted together (Redis)

Each failed login is counted in `<keyPrefix>:sessions:fail:<hash>` (of the address, and of the token), which expires after
10 minutes. At the limit the name is blocked (1 minute, doubling to 15) and the block is shared like any other. A successful
login drops the counts. The keys hold a hash, never a token; a hash of an IP address can be guessed by trying addresses, so
treat the Redis as holding them. If the Redis cannot be asked, nothing changes: each replica counts and blocks by itself, and a
login waits at most a second for the answer. An ACL user needs `INCR`, `PTTL`, `PEXPIRE`, `SET`, `DEL` on the key prefix
for this ([the whole list](#a-redis-user-with-acls)).
