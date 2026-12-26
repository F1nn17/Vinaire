# Repository structure

Part of [AGENTS.md](../../AGENTS.md).

```text
.
├── frontend/               Next.js (App Router) + TypeScript + Tailwind CSS
│   └── src/app/            Pages, layouts, route handlers
├── backend/                Go module: github.com/f1nn17/vinaire/backend
│   ├── main.go             HTTP server (chi), route wiring, graceful shutdown
│   ├── internal/config/    env-driven config (PORT, KUBECONFIG, CORS, OIDC,
│   │                       CLUSTER_CONTEXTS)
│   ├── internal/k8s/       client-go clientset + listers, read-only except
│   │                       Phase 9's Deployment restart/delete/rollback
│   ├── internal/authn/     sessions + token/oidc/disabled auth modes
│   │                       (Phase 10) — see the section above
│   ├── internal/clusters/  per-kubeconfig-context client registry (Phase 11)
│   ├── internal/api/       HTTP handlers: response shaping, status/color logic
│   │   ├── respond/        the REST answers: JSON, errors, client-go errors as statuses
│   │   ├── backups/        an area split off, over a narrow Host (docs/adr/split-api-by-area.md)
│   │   ├── nodes/          another: node pages and actions, SSH add/reset, the node terminal's REST half
│   │   ├── catalog/        another: Helm catalog, releases, install jobs, installed instances
│   │   ├── clusteradmin/   another: the cluster registry, SSH import/create
│   │   ├── signin/         another: Keycloak sign-in, groups as rights, sessions, back-channel logout
│   │   └── machine/        what nodes and clusteradmin share about a machine reached over SSH
│   ├── internal/safego/    recovery of panics: goroutines and the router's middleware
│   └── internal/stream/    informers + WebSocket fan-out for live updates
├── keycloak/               Throwaway dev-only Keycloak (docker-compose) for
│                           local OIDC login — see its README
├── charts/vinaire/         Helm chart for installing onto a real cluster
│                           (Phase 21) — Deployment/Service/ServiceAccount/
│                           ClusterRole templates for the same combined
│                           image as the repo-root Dockerfile
├── docs/                   Security (properties, threat model, review package), decisions, releasing, the route list
├── scripts/                Release preparation and verification
├── package.json            Root orchestrator only (`npm run dev` = both apps)
├── ROADMAP.md              The phase plan: what is done, what was decided against
├── CHANGELOG.md            Keep a Changelog format
└── .github/                CI/Security/Release workflows, scripts, and tool-versions.env (every tool CI installs, pinned)
```
