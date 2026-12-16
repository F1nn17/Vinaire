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

## What it costs, and the limits

- Every replica reads the whole hash every few seconds, so a session is a few KiB each replica reads and keeps in memory;
  5000 sessions are a few tens of MiB per replica. That is why the limit is a setting and not unbounded.
- Redis is a single point for sign-in: while it is down nobody new can sign in and `/readyz` is 503. Run it with persistence and
  a replica and a failover (Sentinel, your Redis chart's replication) if sign-in matters. A Redis that **loses** its data signs everyone out — their
  cookies are refused, never admitted — and they sign in again.
- Vinaire talks to one Redis node (a Sentinel or Cluster address is not followed). Point it at the primary's Service.
- Not measured: a Redis under thousands of simultaneous logins over a slow link; `scripts/chaos-redis.sh` drills the behaviour with two
  pods and 250 sessions, not the load.

Drill: `scripts/chaos-redis.sh` installs a TLS-only, password-protected Redis and two replicas into a scratch namespace and checks
the properties above (login on one pod, accepted by the other; nothing readable in Redis; more sessions than a Secret holds; a pod
deleted; Redis gone and back; a logout honoured by the other pod).
