# Administrator guide

One page: what to do, in order, and where the details are. Русская версия: [admin-guide.ru.md](./admin-guide.ru.md).

## 1. Install

```bash
helm upgrade --install vinaire oci://ghcr.io/f1nn17/charts/vinaire \
  --namespace vinaire --create-namespace \
  --set ingress.enabled=true --set ingress.className=traefik \
  --set 'ingress.hosts[0].host=vinaire.example.com'
kubectl rollout status deployment/vinaire -n vinaire
```

Serve it over HTTPS and name the proxy that ends TLS in `trustedProxies`, or credentials are refused. Scenarios (local
trial, registry, production) and what every install needs: [README](../README.md#installation-helm). Without internet access:
[air-gapped.md](./air-gapped.md). Check the image and chart before installing: [README](../README.md#check-what-you-install).

For HTTPS on that Ingress, with your certificate in `tls.crt` and `tls.key`:

```bash
kubectl create secret tls vinaire-tls -n vinaire --cert=tls.crt --key=tls.key
# the address your proxy connects to Vinaire from; with k3s's Traefik:
PROXY=$(kubectl get pod -n kube-system -l app.kubernetes.io/name=traefik -o jsonpath='{.items[0].status.podIP}')
helm upgrade vinaire oci://ghcr.io/f1nn17/charts/vinaire --namespace vinaire --reset-then-reuse-values \
  --set 'ingress.tls[0].secretName=vinaire-tls' --set 'ingress.tls[0].hosts[0]=vinaire.example.com' \
  --set "trustedProxies[0]=$PROXY/32"
kubectl rollout status deployment/vinaire -n vinaire
```

The pod's address changes when the proxy is replaced: for a lasting setup name a small subnet nobody else is in
([README](../README.md#behind-a-reverse-proxy-that-ends-tls-trustedproxies)).

## 2. Sign-in

| You have | Use | Where |
|---|---|---|
| Nothing yet | paste a ServiceAccount token (the default) | [README](../README.md#things-every-install-needs-to-know) |
| Keycloak, or none and you want one | Settings → Sign-in: the wizard | [sso.md](./sso.md) |
| Your own OIDC provider | `authMode: oidc` (the API server must trust it too) | [sso.md](./sso.md) |

## 3. Rights

Vinaire acts as the person signed in; the cluster's RBAC decides. The chart creates these ClusterRoles and binds none of
them to people (names are for a release called `vinaire`):

| Role | For |
|---|---|
| `vinaire-reader` | looking only: no Secrets, no terminal, no changes |
| `vinaire-viewer` | everyday work; **not read-only** (Secrets, terminal, restart, delete) |
| `vinaire-installer`, `vinaire-node-admin`, `vinaire-rbac-admin`, `vinaire-lifecycle-admin` | one kind of action each, **in addition to** viewer |
| `vinaire-admin` | Vinaire's own settings and the audit log; not cluster admin, **in addition to** viewer |

```bash
kubectl create serviceaccount me -n vinaire
kubectl create clusterrolebinding me-vinaire-viewer --clusterrole=vinaire-viewer --serviceaccount=vinaire:me
kubectl create clusterrolebinding me-vinaire-admin --clusterrole=vinaire-admin --serviceaccount=vinaire:me
kubectl create token me -n vinaire --duration=1h
```

Groups from the provider: [sso.md](./sso.md#groups-and-rights). What each right opens: [security.md](./security.md#granting-administrators).

## 4. High availability

Set `replicaCount: 2` or more: sessions are then sealed in a shared Secret (about 200), or in a Redis you run for more
(`sessions.store: redis`). Set `sessions.staleLimit` if a revoke must hold while the Kubernetes API is down. Most limits are
counted per replica, and each replica keeps its own audit file: collect the pods' logs.
[README](../README.md#more-than-one-replica), [session-store.md](./session-store.md) (the table of limits),
[observability.md](./observability.md) (metrics, alerts, SIEM), [performance.md](./performance.md).

```bash
helm upgrade vinaire oci://ghcr.io/f1nn17/charts/vinaire --namespace vinaire --reset-then-reuse-values --set replicaCount=2
```

## 5. Backups

- **Vinaire's own state** (cluster registry, sign-in settings, GitOps sources and the key that seals them): back up the data
  *and* the key, and try a restore: [key-backup.md](./key-backup.md).
- **The audit trail**: `audit.persistence.enabled=true` (one replica) or ship the logs:
  [security.md](./security.md#keeping-the-audit-log).

  ```bash
  helm upgrade vinaire oci://ghcr.io/f1nn17/charts/vinaire --namespace vinaire --reset-then-reuse-values \
    --set replicaCount=1 --set audit.persistence.enabled=true
  ```

  With Helm 4, switching this on in a running release fails (`spec.strategy.rollingUpdate: Forbidden`): run the
  same command with `--server-side=false`.

- **Applications installed from an image** (PostgreSQL, MySQL, MariaDB, Redis, Valkey): dumps and snapshots from the
  application's page, with `vinaire-lifecycle-admin`. S3 targets are set by you in `backup.targets`. Dumps are not encrypted.

## 6. Upgrade

```bash
helm upgrade vinaire oci://ghcr.io/f1nn17/charts/vinaire --namespace vinaire --reset-then-reuse-values
```

Read the [changelog](../CHANGELOG.md) and the [upgrade notes](../README.md#upgrading) first, then open Settings → Security:
the group "This installation" says where the setup is weak. Which versions get fixes: [support-policy.md](./support-policy.md).

## When something is wrong

[runbook.md](./runbook.md). Security model and residual risks: [security.md](./security.md), [threat-model.md](./threat-model.md).
