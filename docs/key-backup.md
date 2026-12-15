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

## Rotating the key

`CLUSTER_STORE_KEY` takes a list (`new,old`): the first seals, the rest only open; a read re-seals old data. Remove the old one after every replica has re-sealed
(see `keyring.go`). Take a new backup of the key when you rotate.

## Not verified

The in-cluster Secret path is covered by the unit tests with a fake clientset, not by a drill on a real cluster, and a Vault/OpenBao outage during a restore is
simulated, not run. Do a restore into a scratch namespace once, before you need it.
