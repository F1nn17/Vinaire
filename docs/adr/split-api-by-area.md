# ADR: `internal/api` is split by area

[Русский](./split-api-by-area.ru.md)

Status: accepted for the first area (backups); the others follow one at a time. 2026-12-25, Roadmap Phase 149.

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
| Nodes | `nodes.go`, `node_actions.go`, `provision*.go`, `node_terminal.go` | permission checks, the secure-transport rule, rate limiters | not moved |
| Helm | `catalog.go`, `instances.go`, `instance_upgrade.go`, `logging.go`'s plan | the caller's `rest.Config`, install jobs' owner | not moved |
| Clusters | `clusters.go`, `clusters_ssh.go`, `configsync.go` | `requireVinaireRight`, the registry and its lock | not moved |
| Sign-in | `keycloak*.go`, `sessions.go`, `grouproles.go`, `backchannel.go` | `requireVinaireRight`, the settings documents, the authentication manager | not moved |

Before the second area, the response helpers (`respond.go`) move to a leaf package both can import, so a `Host` no longer
carries `JSON`, `Error` and `K8sError`. It was not done with the first one, because `respond.go` was being changed on another
branch.

## Alternatives

- **Split files, keep one package.** Costs nothing and changes nothing: the dependencies stay invisible.
- **Pass `*api.Handler` to the area.** The area would import `api` and reach everything; it would be a directory, not a
  boundary.
- **Move everything at once.** A change nobody can review, over code other branches are in.
