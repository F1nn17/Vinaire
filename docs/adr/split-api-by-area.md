# ADR: `internal/api` is split by area

[Русский](./split-api-by-area.ru.md)

Status: accepted; two areas moved (backups, nodes), the others follow one at a time. 2026-12-25, Roadmap Phases 149 and 156.

## Context

`internal/api` holds every REST handler on one `Handler` type whose fields are everything any of them needs. Any handler can
reach any field, a test needs the whole of it, the package may import almost every other package, and its statement coverage
is one number in which a well-tested area pays for an untested one.

## Decision

An area becomes a package `internal/api/<area>` with its own `Handler`, which holds only that area's configuration and a
`Host` interface: what it needs of the API it is part of.

- **An area never imports `internal/api`**; `api` imports the area and adapts itself to its `Host` (`backups_host.go`).
  `backend/architecture_test.go` lists what each area may import.
- **A `Host` gives out only the caller's clients.** No registry, no session store and no clientset of Vinaire's own reach an
  area, so "use the caller's `rest.Config`" holds by what the area can touch, not by review.
- **An area declares its own `Host`** with the methods it uses, not a shared one: the list says what the area depends on.
  When two areas need the same methods, they are moved to one small interface then, not in advance.
- **Routes stay in `backend/router.go`**, wired to the area's handlers (`workloadsHandler.Backups().Create`); paths,
  middleware and `docs/api-routes.md` do not change.
- A move changes no behaviour. It comes with the area's own tests and its own coverage minimum in
  `.github/coverage-baseline.json`.

## The areas, in order

| Area | Files today | What its `Host` will also need | State |
|---|---|---|---|
| Backups and restore | `backups.go`, `backups_restore.go` | nothing more | moved (`internal/api/backups`) |
| Nodes | `nodes.go`, `node_actions.go`, `provision*.go`, `node_terminal.go` | the cluster as the caller, the secure-transport rule, rate limiters, the owner of a run | moved (`internal/api/nodes`) |
| Helm | `catalog.go`, `instances.go`, `instance_upgrade.go`, `logging.go`'s plan | the caller's `rest.Config`, install jobs' owner | not moved |
| Clusters | `clusters.go`, `clusters_ssh.go`, `configsync.go` | `requireVinaireRight`, the registry and its lock | not moved |
| Sign-in | `keycloak*.go`, `sessions.go`, `grouproles.go`, `backchannel.go` | `requireVinaireRight`, the settings documents, the authentication manager | not moved |

The response helpers are a leaf package, `internal/api/respond`, which an area calls itself, so a `Host` carries no
`JSON`, `Error` or `K8sError`. `internal/api` keeps short names for them (`responses.go`).

What moving the nodes showed:

- **A `Host` doesn't hand out the registry entry**, which carries Vinaire's own clientsets: the nodes' `Host` answers with a
  `Cluster` interface (the caller's clientset and metrics client, the type, the API address).
- **The node terminal's REST half belongs to the area** (it lists Node addresses and asks for `create nodes`); the socket
  stays in `internal/stream`. The gate the socket asks stays in `api` (`nodes_host.go`), because it names the entry a
  stream is bound to.
- **The secure-transport rule stays in `api`** (`transport.go`): clusters, GitOps and sign-in use it too.
- **Adding a cluster over SSH** (`clusters_ssh.go`, the Clusters area) imports `nodes` for how a request names a machine
  and for the `create nodes` check. When that area moves, those go to a package both import.
- `NodeMetrics` (`resource_metrics.go`) stays with the other metrics handlers.

## Alternatives

- **Split files, keep one package.** Costs nothing and changes nothing: the dependencies stay invisible.
- **Pass `*api.Handler` to the area.** The area would import `api` and reach everything; it would be a directory, not a
  boundary.
- **Move everything at once.** A change nobody can review, over code other branches are in.
