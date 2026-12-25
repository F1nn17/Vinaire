# Backing up and restoring Vinaire's own state

**English** · [Русский](./key-backup.ru.md)

Vinaire keeps its own state — the registry of clusters, the Keycloak sign-in settings, GitOps sources — **sealed with AES-256-GCM**.
The data is useless without its key and the key is useless without the data, so a backup has to cover both, and they should not
travel together to the same place.

## Where the pieces are

| Install | Sealed data | The key |
|---|---|---|
| In a cluster | Secret `vinaire-clusters` (and the other documents) in Vinaire's namespace | `CLUSTER_STORE_KEY`, else Secret `vinaire-clusters-key`; with `KEY_PROVIDER=vault` only a *wrapped* copy, the unwrapping key stays in Vault/OpenBao |
| Home server (`VINAIRE_DATA_DIR`) | the data files in that directory | `store.key` (0600) in the same directory, or `CLUSTER_STORE_KEY` |

## What to back up

1. **The data**: `kubectl -n <ns> get secret vinaire-clusters -o yaml` (a home server: the whole data directory).
   The Secret appears only once something has been saved (a cluster, sign-in settings, GitOps); a fresh install has only the key.
2. **The key, somewhere else**: a secrets manager, a sealed offline copy. With Vault/OpenBao, back up the Transit key's own backup/export
   policy instead — losing it makes the wrapped key unrecoverable.
3. Nothing else is needed for the registry. Sessions are not worth restoring (people sign in again), and the audit log is shipped to your log system
   (see [observability](./observability.md)).

## What a restore gives, and what it refuses

These statements are tests (`backend/internal/clusters/restore_drill_test.go`), not intentions:

- the **whole data directory** restored on a new machine brings the registry back;
- the **data without its key** is never read as an empty registry — Vinaire fails rather than start blank and overwrite your clusters on the next save;
- the **data plus the key from `CLUSTER_STORE_KEY`** (kept in a secrets manager) is enough, with no key file;
- with a key provider, a store is not opened without it and never falls back to a new key (`TestFileStoreKeyIsOnlyKeptWrappedWithAProvider`).

## Restore steps

1. Install Vinaire (same chart version or newer) **without** letting it create a key first: set `CLUSTER_STORE_KEY` (or restore the key Secret) *before* the first start.
2. Restore the data Secret (`kubectl apply -f` the saved YAML after removing `resourceVersion`/`uid`) or the data directory.
3. Start Vinaire; `GET /readyz` is 200 and the Settings page lists the clusters. If the log says the store cannot be opened, the key is not the one that sealed the data.

## Losing the whole cluster

A new cluster gets the same Vinaire back from the two Secrets, restored **before** the chart is installed:

1. Keep a copy of `vinaire-clusters` (data) and of `vinaire-clusters-key` (or `CLUSTER_STORE_KEY`) somewhere else, without `resourceVersion`,
   `uid` and `ownerReferences`.
2. In the new cluster: create the namespace, `kubectl apply -f` both, then `helm install` with your values.
3. Sign in (sessions are not restored; sign-in settings and the clusters are). Clusters and GitOps sources come back with their credentials —
   except a source that applies to the **lost** cluster: its ServiceAccount token belonged to that cluster, so add the source again with a new one.
   Your Keycloak configuration is read from the restored data; if the new cluster has no users' namespace yet, the chart creates it, and
   RoleBindings you made for people in the old cluster have to be made again.

`scripts/recovery-drill.sh` does exactly this weekly in CI (the workflow `Recovery drill`): a cluster with Vinaire and a second cluster it manages
with a GitOps source; the first is deleted, a new one is created, the two Secrets restored, the chart installed; it then signs in, lists the
clusters and waits until a commit made while Vinaire was down is applied to the managed cluster. The job's summary has the time of each step.
Measured in CI on 2026-12-24 (seconds since the cluster was deleted, the image already built): new cluster 20, chart ready with the restored Secrets 29,
signed in and clusters listed 30, the missed commit applied 30. It is the floor of a tiny k3d setup, not of your cluster: noticing the loss, fetching
the backup and building machines are not in it.

### With the key in Vault/OpenBao (`keyProvider.type: vault`)

Back up the same two Secrets: `vinaire-clusters-key` then holds only the wrapped key and the provider's name, so it opens nothing
without the Transit key. Two things differ in the recovery:

- **Point Vault's Kubernetes auth at the new cluster before `helm install`.** The new cluster has another address, another CA and
  other tokens, so Vault refuses the login until `auth/<mount>/config` names them:
  `vault write auth/kubernetes/config kubernetes_host=https://<new API>:6443 kubernetes_ca_cert=@<new CA> token_reviewer_jwt=<token of a
  ServiceAccount bound to system:auth-delegator>`. The role (bound to Vinaire's ServiceAccount name and namespace) stays. With
  `auth: token` there is nothing to point, but the token's Secret has to be created again.
- **Vault has to be reachable and unsealed.** Without it Vinaire waits, then exits; it never makes a new key, and the Secret is not
  changed.

The weekly drill runs both ways (`KEY_PROVIDER=vault` uses an OpenBao server with TLS outside the lost cluster), and in the Vault
run also seals the server and checks the sentence above.

## Rotating the key

`CLUSTER_STORE_KEY` takes a list (`new,old`): the first seals, the rest only open; a read re-seals old data. Remove the old one after every replica has re-sealed
(see `keyring.go`). Take a new backup of the key when you rotate.

## Not verified

The drill seals the server after the restore, not during it; a Vault cluster that is itself lost, Vault Enterprise namespaces and
`auth: token` are not drilled; and it runs on single-node k3d clusters. Do a restore into a scratch namespace once,
before you need it.
