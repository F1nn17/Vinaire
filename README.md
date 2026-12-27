# Vinaire

[![CI](https://github.com/F1nn17/Vinaire/actions/workflows/ci.yml/badge.svg)](https://github.com/F1nn17/Vinaire/actions/workflows/ci.yml)
[![Security](https://github.com/F1nn17/Vinaire/actions/workflows/security.yml/badge.svg)](https://github.com/F1nn17/Vinaire/actions/workflows/security.yml)
[![Release](https://img.shields.io/github/v/release/F1nn17/Vinaire)](https://github.com/F1nn17/Vinaire/releases)
[![License](https://img.shields.io/badge/license-Apache%202.0-blue.svg)](./LICENSE)

**English** · [Русский](./README.ru.md)

Vinaire is a web UI for Kubernetes, built around **k3s** and homelab clusters and working with any
conformant cluster. One small image, no database: it talks to the cluster's own API as *you*, so
what you can do is decided by your real Kubernetes RBAC, not by a second permission system.

## What it does

- **See everything** — workloads (with pods, metrics and logs, a terminal and port-forward), nodes,
  storage, network (Services, node ports, load balancers, Ingress, Gateway API), ConfigMaps and
  Secrets (values only through an audited *reveal*), RBAC, events, a topology graph of the whole
  cluster, and a "what's wrong" security-checks page.
- **Install software** — a **Marketplace** over Helm charts with the checks that matter (what the chart will
  create, whether you may, a preview of the manifests, cancel with roll-back), guided setup for databases and
  common apps, and **install one instance from a publisher's image** (PostgreSQL, Redis, Keycloak, …) with every
  value explained.
- **Run what you installed** — an *Instances* page for what you installed from an image: backups (a dump or
  snapshots, now or on a schedule), restore into a new instance, a version upgrade with a way back, and a safe
  delete; dashboards that follow what the cluster holds (PostgreSQL, Redis, MinIO, Keycloak), with the exporter
  installed in one click.
- **Change things carefully** — a YAML editor with a server-side dry-run and a diff before anything is
  written, bulk actions with typed confirmation, node cordon/drain, role bindings. Every write is audited and
  made with *your* identity.
- **Many clusters, real sign-in** — register several clusters, sign in with a ServiceAccount token or through
  Keycloak/OIDC (it can set Keycloak up for you).
- **Safe by construction** — signed images with an SBOM and provenance, sealed credentials at rest, strict input
  validation, a CSP, rate limits; see [docs/security.md](./docs/security.md).

The interface is available in English and Russian.

## Quick start

On any cluster with `kubectl` and [Helm](https://helm.sh/docs/intro/install/):

```bash
helm upgrade --install vinaire oci://ghcr.io/f1nn17/charts/vinaire --version 1.10.0 \
  --namespace vinaire --create-namespace

kubectl -n vinaire port-forward svc/vinaire 8080:8080      # then open http://localhost:8080
```

Sign in with a ServiceAccount token — [how to create one](#two-different-serviceaccounts-dont-mix-them-up) takes
three commands. For an Ingress, HTTPS and OIDC see [Installation](#installation-helm) below.

### Check what you install

Every release image and the chart are signed (keyless, with cosign) and carry an SBOM and a provenance
attestation. To verify before you run:

```bash
cosign verify ghcr.io/f1nn17/vinaire:1.10.0 \
  --certificate-identity-regexp 'https://github.com/F1nn17/Vinaire/\.github/workflows/release\.yml@.*' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

[`scripts/verify-release.sh`](./scripts/verify-release.sh) does this for the image, the chart and the CI evidence of a release.
To have the cluster refuse anything but the signed image, see the example Kyverno policy in [deploy/policy](./deploy/policy/README.md).
Releases are made as described in [docs/releasing.md](./docs/releasing.md).

## Stack

- **Frontend** — [`/frontend`](./frontend): Next.js (App Router), React,
  TypeScript, Tailwind CSS. Dark theme by default, accent color `#8B5FBF`.
  Fonts: JetBrains Mono (headings/mono) + IBM Plex Sans (body), loaded via
  `next/font`.
- **Backend** — [`/backend`](./backend): Go, [client-go](https://github.com/kubernetes/client-go)
  for talking to the Kubernetes API, a small HTTP server (chi) serving
  REST/JSON to the frontend.

## Getting started

### Prerequisites

- Node.js 22+ and npm
- Go 1.27+
- A reachable Kubernetes cluster (a local [k3d](https://k3d.io/) cluster is
  the intended dev target) and a working `~/.kube/config`

### Run both at once (recommended)

From the repo root:

```bash
npm install   # one-time, installs the root orchestrator (concurrently)
npm run dev
```

This starts the Go backend (`:8080`) and the Next.js frontend (`:3100`)
together in one terminal, color-tagged `BACKEND` / `FRONTEND`, and stops both
on Ctrl+C. In VS Code, `dev` also shows up as a one-click ▶ entry in the NPM
Scripts sidebar (no extra setup needed) — that's the "one button" version.

> The frontend runs on port `3100`, not Next.js's default `3000` — pick a
> free port for your machine and adjust `-p` in `frontend/package.json` if
> `3100` collides with something local too.
>
> **Note (Windows):** this requires `go` to be on your `PATH`. If
> `npm run dev` fails with `'go' is not recognized`, add
> `C:\Program Files\Go\bin` (or wherever Go is installed) to your user PATH
> and open a new terminal.

### Backend only

```bash
cd backend
go run .
```

The server listens on `:8080` and, by default, accepts browser requests from its own origin only
(`CORS_ALLOWED_ORIGINS` is empty). `npm run dev` sets it for the dev frontend; when you start the backend alone for
`next dev` on `:3100`, set `CORS_ALLOWED_ORIGINS=http://localhost:3100` yourself. Check `GET /healthz` once it's running. If no
cluster is reachable it still boots (it just logs a warning) so you can work
on the frontend without a live cluster.

### Frontend only

```bash
cd frontend
npm install
npm run dev
```

Open [http://localhost:3100](http://localhost:3100).

> **Known issue:** on this Windows dev setup, Next.js 16's default Turbopack
> compiler panics while processing `globals.css` (`evaluate_webpack_loader` /
> "node process exited before we could connect to it"). `dev` and `build` are
> pinned to `--webpack` in `package.json` as a workaround. If you're on a
> platform where Turbopack works fine, feel free to drop the flag.

## Docker (single combined image)

For a prod/test deploy — not needed for day-to-day development, which still
uses `npm run dev` + `go run .` above:

```bash
docker build -t vinaire .
docker run -p 8080:8080 --env AUTH_MODE=disabled vinaire
```

One image, one process: the Go backend serves both the API and the
frontend's static export (`next build`'s `output: "export"`) from the same
port — no Node/npm in the final layer. See AGENTS.md's "Rendering model"
and "Authentication (Phase 10)" sections for how the pieces fit together,
and set `AUTH_MODE`/`OIDC_*` env vars for a real deployment instead of
`disabled`.

## Installation (Helm)

Running it for others? One page with the whole path (install, sign-in, rights, HA, backups, upgrade):
[docs/admin-guide.md](./docs/admin-guide.md).

For installing onto a real cluster rather than building from source. The Helm chart in
[`/charts/vinaire`](./charts/vinaire) packages the same single combined image as above and
creates **everything Vinaire needs** — the Deployment, Service, its own ServiceAccount and its
RBAC. You don't write a Deployment, a Service or a role by hand.

Pick the scenario that matches you, then read [the notes that apply to all of them](#things-every-install-needs-to-know).

| | Scenario | Image comes from | Sign-in | Reached over |
| --- | --- | --- | --- | --- |
| **1** | [Quick local trial — K3s / k3d / homelab](#scenario-1--quick-local-trial-k3s-k3d-homelab) | built on your machine, imported by hand | pasted token | plain HTTP |
| **2** | [Regular Kubernetes](#scenario-2--regular-kubernetes-registry-image--ingress--token) | a registry | pasted token | Ingress |
| **3** | [Production](#scenario-3--production-registry-https-oidc) | a registry, pinned version | OIDC | HTTPS Ingress |

### Scenario 1 — quick local trial (K3s, k3d, homelab)

**1. Build the image** (on your machine, in this repository):

```bash
docker build -t vinaire:latest .
```

**2. Get the image onto the cluster's node.** `vinaire:latest` isn't in any registry, so the
node has to be given it. Which command depends on where the cluster runs:

```bash
# k3d (the cluster runs in Docker on this machine)
k3d image import vinaire:latest -c <cluster-name>

# K3s on another machine (a homelab server): ship the image there and import it
docker save vinaire:latest -o vinaire.tar
scp vinaire.tar user@server:/tmp/vinaire.tar
ssh user@server 'sudo k3s ctr images import /tmp/vinaire.tar'
ssh user@server 'sudo k3s ctr images list | grep vinaire'     # confirm it's there
```

`k3d image import` only reaches a k3d cluster on *this* Docker — it does nothing for a
K3s server elsewhere. That's why the chart's `image.pullPolicy` defaults to `IfNotPresent`:
with `Always` the node would try to pull `vinaire:latest` from a registry, fail, and sit in
`ImagePullBackOff`. (`Never` also works for an imported image.)

**3. Install.** The chart ships a ready-made values file for exactly this case:

```bash
helm upgrade --install vinaire ./charts/vinaire \
  --namespace vinaire --create-namespace \
  -f ./charts/vinaire/examples/values-local.yaml

kubectl rollout status deployment/vinaire -n vinaire
kubectl get pods -n vinaire
kubectl get svc -n vinaire
```

[`examples/values-local.yaml`](./charts/vinaire/examples/values-local.yaml) uses the imported
image, `authMode: token`, an Ingress for Traefik (which K3s ships) on `vinaire.k3s.home`, and
**`cookie.secure: false`** (see [the cookie note](#why-you-bounce-back-to-the-login-screen-cookiesecure)).
Make the name resolve — add `<server-ip> vinaire.k3s.home` to your hosts file — and open
`http://vinaire.k3s.home`. No Ingress? `kubectl port-forward -n vinaire svc/vinaire 8080:8080`
and open `http://localhost:8080`.

> **On a K3s server, where is `kubectl`?** K3s keeps its kubeconfig at
> `/etc/rancher/k3s/k3s.yaml`, readable by root. As root, `export
> KUBECONFIG=/etc/rancher/k3s/k3s.yaml`, or prefix every command with `sudo k3s kubectl …`.
> The **Helm CLI is not bundled with K3s** — install it separately
> (<https://helm.sh/docs/intro/install/>), or run Helm from your own machine with that
> kubeconfig copied over.

**4. Log in** — see [Two different ServiceAccounts](#two-different-serviceaccounts-dont-mix-them-up).

### Forwarded apps on their own addresses (optional, experimental)

By default "Forward port" opens a pod's page under Vinaire's own address, sandboxed: the app gets no cookies and its WebSocket does
not work. With a wildcard domain each forwarded target gets an address of its own where they do:

1. DNS: a wildcard record `*.ports.example.net` pointing where Vinaire is.
2. TLS: a certificate for `*.ports.example.net` in a Secret (from a public CA this needs the DNS-01 challenge).
3. Values: `portForward.domain` and `portForward.tlsSecretName`, as in
   [`examples/values-port-forward-hosts.yaml`](./charts/vinaire/examples/values-port-forward-hosts.yaml).

**Experimental:** `portForward.domain` has not been verified in a real browser against a real wildcard Ingress, DNS and
certificate; its behaviour may still change. It needs https and sign-in. Use a registrable domain that nothing else uses: a forwarded app is untrusted, and on a subdomain of
Vinaire's own domain it receives the cookies other systems set for that domain. Turning it on renames Vinaire's session cookie to
`__Host-vinaire_session`, so everyone signs in again. Details: [the design](./docs/adr/port-forward-hosts.md).

### Scenario 2 — regular Kubernetes (registry image + Ingress + token)

Push the image to a registry the cluster can pull from, then point the chart at it and publish
it through your Ingress controller (the example uses Traefik; use `nginx` etc. as your cluster
has). The released chart and image are public on GitHub's registry:

```bash
helm upgrade --install vinaire oci://ghcr.io/f1nn17/charts/vinaire --version 1.10.0   --namespace vinaire --create-namespace   --set ingress.enabled=true --set ingress.className=traefik   --set 'ingress.hosts[0].host=vinaire.example.com'
```

To run a build of your own instead, push the image and use the chart from a checkout:

```bash
docker build -t <registry>/<owner>/vinaire:<version> .
docker push <registry>/<owner>/vinaire:<version>

helm upgrade --install vinaire ./charts/vinaire \
  --namespace vinaire --create-namespace \
  --set image.repository=<registry>/<owner>/vinaire \
  --set image.tag=<version> \
  --set ingress.enabled=true \
  --set ingress.className=traefik \
  --set 'ingress.hosts[0].host=vinaire.example.com' \
  --set 'ingress.tls[0].secretName=vinaire-tls' \
  --set 'ingress.tls[0].hosts[0]=vinaire.example.com'
```

Keep `cookie.secure` at its default (`true`) — the Ingress terminates TLS. A private registry
needs `imagePullSecrets`. Sign-in is by token, as in scenario 1.

### Scenario 3 — production (registry, HTTPS, OIDC)

Everything of scenario 2, plus real login through Keycloak (or another OIDC provider), the
OIDC client secret in a Secret you create yourself, and a NetworkPolicy. Start from
[`examples/values-production.yaml`](./charts/vinaire/examples/values-production.yaml), replace
the `<placeholders>`, and:

```bash
kubectl create namespace vinaire
kubectl create secret generic vinaire-oidc -n vinaire --from-literal=clientSecret='<client secret>'

helm upgrade --install vinaire ./charts/vinaire \
  --namespace vinaire \
  -f values-production.yaml
```

The cluster's own API server must **also** trust the OIDC issuer, or sign-in succeeds while every
cluster call returns 401 — Vinaire's *Settings → Справка → Вход по логину и паролю* walks through
it. Read [docs/security.md](./docs/security.md) before exposing this anywhere real.

### Things every install needs to know

#### Two different ServiceAccounts — don't mix them up

1. **Vinaire's own ServiceAccount** — created by the chart (named after the release). It
   only feeds the live-update watchers and is deliberately minimal. Leave it alone, and don't
   replace the Deployment's ServiceAccount with `default`.
2. **Yours** — the account whose *token you paste on the login screen*. Vinaire acts as that
   account, so the cluster's RBAC for it decides what you can do. Create one and bind the roles
   the chart provides (named `<fullname>-…`; for a release called `vinaire` that is `vinaire-…`):

```bash
kubectl create serviceaccount me -n vinaire

# look, don't touch: every page that only reads — no Secrets, no terminal, no port-forward, no changes
kubectl create clusterrolebinding me-vinaire-reader \
  --clusterrole=vinaire-reader --serviceaccount=vinaire:me

# OR use Vinaire fully — NOT read-only: browse + the fixed actions (restart, scale, logs, terminal,
# port-forward), reads Secrets, deletes pods and namespaces
kubectl create clusterrolebinding me-vinaire-viewer \
  --clusterrole=vinaire-viewer --serviceaccount=vinaire:me

# optional: backups, restore and version upgrades of what you installed from an image — in addition to viewer
kubectl create clusterrolebinding me-vinaire-lifecycle-admin \
  --clusterrole=vinaire-lifecycle-admin --serviceaccount=vinaire:me

# optional: install from the Marketplace / apply YAML — in addition to viewer
kubectl create clusterrolebinding me-vinaire-installer \
  --clusterrole=vinaire-installer --serviceaccount=vinaire:me

# optional: operate nodes — cordon, drain, labels, taints, delete (in addition to viewer)
kubectl create clusterrolebinding me-vinaire-node-admin \
  --clusterrole=vinaire-node-admin --serviceaccount=vinaire:me

# optional: manage access — bind roles, "what can X do?" (in addition to viewer)
kubectl create clusterrolebinding me-vinaire-rbac-admin \
  --clusterrole=vinaire-rbac-admin --serviceaccount=vinaire:me

# optional: change Vinaire's own settings (clusters, GitOps) — NOT cluster admin, see below
kubectl create clusterrolebinding me-vinaire-admin \
  --clusterrole=vinaire-admin --serviceaccount=vinaire:me

kubectl create token me -n vinaire --duration=1h      # paste this into the login screen
```

The roles do different things. `-reader` only looks; `-viewer` is the working role (reads Secrets, opens a terminal,
restarts and deletes — **not read-only**); `-installer`, `-node-admin`, `-rbac-admin` and `-lifecycle-admin` each add one
kind of action to `-viewer`; and **`-admin` is not cluster admin**: it only lets you
change Vinaire's own configuration (the registry of clusters, GitOps) and to read the audit log, and grants nothing
inside Kubernetes, so it is always *in addition to* `-viewer`. `-installer` gives create /
update / delete on the namespaced kinds Helm charts usually contain; a chart that also creates
ClusterRoles or CRDs needs more, which Vinaire tells you *before* it starts installing (add
the rights with `rbac.installer.extraRules`).

Check that the rights are what you think:

```bash
kubectl auth can-i list pods --as=system:serviceaccount:vinaire:me --all-namespaces        # yes
kubectl auth can-i create clusterrolebindings --as=system:serviceaccount:vinaire:me        # no
```

> **`-viewer` includes read access to Secrets.** Vinaire's UI shows only a Secret's metadata
> until you use the explicit, audited *reveal* action — but at the Kubernetes API level the
> account can `get`/`list` them (and Helm keeps each release as a Secret, which is part of why
> the role needs them). If an account must *not* be able to read Secrets, don't bind it to
> `-viewer`: give it a role of your own without them.

#### Sign-in modes (`authMode`)

| `authMode` | What it is | Use it for |
| --- | --- | --- |
| `token` *(default)* | Paste a ServiceAccount token on the login screen | Trials, homelabs, small teams |
| `oidc` | Real login through Keycloak / any OIDC provider | **Production** |
| `disabled` | No login at all; every request runs with Vinaire's own ServiceAccount, which then gets the broad permissions | A disposable local cluster only — anyone who can reach the URL can act. It does **not** mean "use the default ServiceAccount's rights" |

Never recommend `cluster-admin` for everyday use. An unknown value (`authMode: tokens`) is
rejected by the chart's `values.schema.json` with a message naming the allowed ones.

#### Why you bounce back to the login screen (`cookie.secure`)

The session cookie is marked `Secure` by default. A browser keeps a `Secure` cookie only for a
page served over **HTTPS** (Chrome and Firefox also accept it on `http://localhost`), so over
plain HTTP at any other address sign-in does not work: Vinaire refuses it as a cross-site request
and says the page was opened over http. The default is right for HTTPS — leave it. For a **local, HTTP-only trial**:

```bash
helm upgrade --install vinaire ./charts/vinaire … --set cookie.secure=false
```

> ⚠️ With `cookie.secure=false` the session cookie also travels unencrypted — anyone on the
> network path can read it. Never do this on a shared or real cluster.

#### Keycloak sign-in on a home server without HTTPS (`keycloak.allowHttpPrivateNetwork`)

Setting up sign-in through Keycloak (Settings → Sign-in) needs HTTPS by default: Vinaire talks to a Keycloak, and
accepts its administrator's password, over TLS only. A home server on a private network usually has no
certificate. For exactly that case the operator can allow plain HTTP — **only on a private network**:

```bash
helm upgrade vinaire oci://ghcr.io/f1nn17/charts/vinaire --namespace vinaire --reuse-values \
  --set keycloak.allowHttpPrivateNetwork=true \
  --set cookie.secure=false
```

(or the same two keys in your values file; without Helm set the environment variables
`OIDC_ALLOW_HTTP_PRIVATE_NETWORK=true` and `COOKIE_SECURE=false`). Then Keycloak may be an `http://` address, and
the administrator's password may be sent over HTTP, but only when the address is RFC 1918 (`10.x`, `172.16–31.x`,
`192.168.x`), `100.64.0.0/10` (NetBird, Tailscale) or IPv6 unique-local — checked on the address the connection
really goes to, so an `http://` name that resolves to a public address is still refused. `cookie.secure=false` is needed
because a browser does not keep a `Secure` cookie over HTTP (see above).

> ⚠️ On a private network the traffic is still readable by anyone on that network. On the internet use HTTPS.
> Off by default; only the operator can turn it on — no request can.

Signing in then needs **nothing changed in the cluster**: Kubernetes' API server accepts an OIDC issuer over HTTPS
only, so Vinaire does not ask it to trust Keycloak. It verifies the sign-in itself and gives each person a
ServiceAccount of their own in the namespace `<release>-vinaire-users` (chart value `keycloak.userNamespace`; keep other
ServiceAccounts out of it) and a short-lived token for it. Kubernetes RBAC then decides everything, exactly as with a
pasted token — and a new account has **no rights** until you bind a role to it. For the first administrator, after they
have signed in once:

```bash
kubectl create clusterrolebinding shiraku-admin --clusterrole=cluster-admin \
  --serviceaccount=<release>-vinaire-users:oidc-shiraku
```

The name is `oidc-` plus the user name (the user menu shows it); later roles can be bound from Vinaire's Access control
page. If Keycloak is down nothing in the cluster is affected — only new sign-ins wait, and pasting a token still works.
Keycloak groups can become rights in two ways ([docs/sso.md](docs/sso.md#groups-and-rights)): with an API server that trusts the provider, bind a `Group` subject as usual; with the ServiceAccount mode, install with `groupRoles.enabled=true` and write rules "group → `reader`/`viewer`" in Settings → Sign-in (owner's decision of 2026-12-16, [docs/decisions.md](docs/decisions.md)) — Vinaire then binds only those two roles of the chart, to the person who signed in, and removes them when the person leaves the group (at the next renewal).

Connecting a company's own single sign-on (SAML/LDAP through Keycloak, or an OIDC provider directly, with what the API server must trust): [docs/sso.md](./docs/sso.md).

Operating it: [performance and the load test](./docs/performance.md) (measured numbers and what is not measured), [backing up and restoring Vinaire's own state and key](./docs/key-backup.md), [metrics, traces and sending the audit trail to a SIEM](./docs/observability.md), [a runbook for incidents](./docs/runbook.md), [installing without internet access](./docs/air-gapped.md), [versions and support](./docs/support-policy.md); alerts and a Grafana dashboard ship with the chart (`metrics.prometheusRule`, `charts/vinaire/examples/grafana-dashboard.json`).

The Keycloak sign-in page can look like Vinaire's own: the wizard offers a login theme (`vinaire`) — mounted
automatically in a Keycloak that Vinaire installed, a zip or a ConfigMap to download for another one. A session is
renewed while Keycloak still vouches for the person (the credential lasts `sessionTokenTTL`, the session
`sessionMaxTTL`), so someone disabled in Keycloak loses access within one credential lifetime. The running version
of Vinaire is shown in the user menu and at the top of Settings.

#### SSH terminal on the nodes (`nodeTerminal`, off by default)

`--set nodeTerminal.enabled=true` adds **Node terminal** to the Nodes page: an SSH shell on a node of the cluster. You type the SSH
login each time (it is not stored) and confirm the server's key. **What you may do there is what that SSH account may do on the
machine — not your rights in the cluster**, so an account with `sudo` or an admin kubeconfig can do anything. Only addresses the
cluster's Node objects name can be reached, only by someone who may create nodes, only over HTTPS; opening and closing are audited,
typed commands are not. With `networkPolicy.enabled` also set `networkPolicy.allowSSH=true`.

The node-address rule guards against a mistake; it is **not a boundary**, because whoever creates a Node object writes its addresses.
For a boundary list the nodes' networks: `--set 'nodeTerminal.allowedCIDRs={10.0.0.0/24}'`.

#### Behind a reverse proxy that ends TLS (`trustedProxies`)

When TLS ends at your ingress controller or reverse proxy, Vinaire itself sees plain HTTP. It believes the proxy's
`X-Forwarded-Proto: https` **only from an address you name**, because any client that can reach Vinaire directly could send
that header too. The default is nobody, so a **password, a token or an SSH key sent through such a proxy is refused**
("may only be sent over HTTPS") until you list the proxy — the refusal tells you which address Vinaire saw. **Signing in with a
pasted token is affected too** (since 1.5.0): over plain HTTP it answers `400` unless it arrives over TLS, from a listed proxy or from
loopback. A home server reached over plain HTTP with no TLS anywhere can opt out for the token sign-in only with `auth.allowInsecureTokenLogin=true`
(env `AUTH_ALLOW_INSECURE_TOKEN_LOGIN`; `charts/vinaire/examples/values-local.yaml` sets it) — anyone who can sniff the network reads the token, so use it
only on a trusted home network. It does not relax any other credential route.

**For enterprise installs** (all off by default; `charts/vinaire/examples/values-enterprise.yaml` sets the first two):
`configMaxStaleness` (env `CONFIG_MAX_STALENESS`; with more than one replica it is `auto` — 2 minutes or four sync intervals — unless you set it, `"0"` switches it off; the enterprise example sets `2m`) bounds how long a replica may keep running Settings it could not refresh — past it the
replica leaves the Service (`/readyz` answers 503) and refuses *new* sign-ins until a refresh succeeds (existing sessions are limited by
`sessions.staleLimit`). The same bound applies to **a cluster whose saved credentials were replaced elsewhere** and could not be applied on this replica: it runs on the old ones for at most that long, then is dropped on this replica — that cluster only — until the saved details can be applied. Readiness says whether a replica gets traffic; it is not an authorization check: a stream that is already open ends with its session (and is re-checked every ten seconds), not with the cluster being dropped. If an administrator turns pasted-token sign-in off, it **stays off on every replica, even one that cannot reach Keycloak**
(the sign-in page says so); the emergency way in is `auth.breakGlassTokenLogin=true` (`AUTH_BREAK_GLASS_TOKEN_LOGIN`, logged as an error, listed in
Settings → Security) — set it only while you fix Keycloak. `metrics.enabled=true` opens a **second port** (9090) that serves `GET /metrics` for Prometheus
with **no sign-in** (fixed metric names and route patterns only — no user, namespace, object name or address); with `networkPolicy.enabled` name the
scraper in `metrics.networkPolicy.from`, otherwise nobody can reach it; `metrics.serviceMonitor.enabled` adds a ServiceMonitor when the
prometheus-operator CRD exists. Before a release the maintainer runs the full CI on the release commit (see `docs/releasing.md`).

```yaml
trustedProxies:
  - 10.42.0.15/32        # the address the proxy connects to Vinaire FROM, not its public name
```

List the proxy's own address (a `/32`, or a small subnet nobody else is in) — not a whole pod network or a private `/16`:
every address in the list can claim https. The proxy must overwrite `X-Forwarded-Proto`, not pass the client's value through.
Settings → Security warns about wide ranges, and — with `cookie.secure=false` or no sign-in — when it sees an `https` page arrive as
plain http, which means a proxy is missing from the list (per replica, since its start). Without Helm: `TRUSTED_PROXIES=10.42.0.15/32`. `0.0.0.0/0` is refused at start.

#### Keeping the master key outside the cluster

By default the key that seals Vinaire's store lives in a Secret next to the data. If you run HashiCorp Vault or
OpenBao, keep it there instead: `keyProvider.type: vault` (create the Transit key first —
`vault secrets enable transit && vault write -f transit/keys/vinaire`) stores only the key *wrapped* by Vault, so
reading the Secrets of Vinaire's namespace is not enough to open the registry. An existing install is migrated on
the first start; Vinaire refuses to start when Vault is unreachable. See `charts/vinaire/values.yaml`.

#### More than one replica

`replicaCount: 2` (or more) keeps sessions sealed in a Secret shared by all replicas
(`sessions.store: auto` picks that; `memory` is refused with several replicas), elects one replica for the
GitOps poller, sets client-IP affinity on the Service and adds a PodDisruptionBudget. It needs
`rbac.clusterManagement.create: true` and an encryption key (`CLUSTER_STORE_KEY`, or the managed
`vinaire-clusters-key`). Settings → Sign-in lists the signed-in sessions and can end them.

A Secret holds about 200 sessions. For more people, `sessions.store: redis` keeps the sessions — still sealed — in a Redis you run
(`sessions.redis.addr`, or the Sentinels, the password from a Secret, TLS by default): see [docs/session-store.md](./docs/session-store.md).
The whole profile — three replicas spread over the nodes, Sentinel, NetworkPolicy, metrics and alerts — is
[`charts/vinaire/examples/values-ha.yaml`](./charts/vinaire/examples/values-ha.yaml); how to upgrade and roll back is in the [runbook](./docs/runbook.md#upgrading-and-rolling-back).

A replica that cannot reach the Kubernetes API keeps admitting the sessions it last saw, so a session revoked meanwhile on
another replica is honoured there until the API is back. Where a revoke must hold even through an outage, set
`sessions.staleLimit` (for example `1m`): past it that replica refuses every session until it can read the Secret again
(nobody is deleted; the price is that a longer outage signs everyone out of that replica). The failure drills with two real pods are
`scripts/chaos-ha.sh` (sessions) and `scripts/chaos-keycloak.sh` (a real Keycloak: the renewal of a session while one pod is cut off).
The limit counts from a replica's last successful read of the sessions, which an idle replica makes only when a request arrives — so
a replica that has had no traffic for longer than the limit refuses everyone if the API is down at that moment.

#### Upgrading

`helm upgrade --install` is the same command for a first install and every upgrade; what each release changes is in
[CHANGELOG.md](./CHANGELOG.md). `--reuse-values` keeps the values you set earlier and works across versions: upgrading
*to* 1.3.1 or later fills in whatever a release made before it doesn't have (a value added later) from the chart's own
defaults, and never replaces one you set. Upgrading to **1.3.0** with it failed with
`nil pointer evaluating interface {}.create` — for that one step use `--reset-then-reuse-values` (or pass your values file
with `-f`). Releases are checked by CI by upgrading earlier ones with `--reuse-values`.

#### Before upgrading from 1.9.0

For 1.10.0; what it brings, the security fixes first, is in the [changelog](./CHANGELOG.md). Check these seven before you upgrade.

1. **A Redis user with ACLs needs more rights** (`sessions.store: redis`). New since 1.9.0: `DEL`, `PTTL`, `PEXPIRE`, `WAIT` and `INFO`.
   Vinaire still starts without them, but it can't count failed logins together for all replicas, and ending a session or signing
   out is reported as not confirmed by a replica. Run this **before** the upgrade, in `redis-cli` as an administrator of the Redis
   (the line replaces the user's rules and passwords, so put your password instead of `CHANGE-ME`):

   ```
   ACL SETUSER vinaire reset on >CHANGE-ME ~vinaire:sessions* resetchannels +ping +exists +get +set +del +incr +incrby +pttl +pexpire +hget +hgetall +hset +hdel +multi +exec +watch +unwatch +eval +evalsha +wait +info
   ```

   `vinaire` is the user in `sessions.redis.username`, and `vinaire:sessions*` covers the keys of the default
   `sessions.redis.keyPrefix` (`vinaire`): change both to yours. With `sessions.redis.db` other than 0 add `+select`.
   CI runs this line on Redis 7.0 and 7.4. On Redis 7.2 or newer you may also run `ACL SETUSER vinaire +client|setinfo`, so that
   the client library's attempt to report its name is not refused into `ACL LOG`; Vinaire works without it (7.0 does not know
   this subcommand and refuses the command). If your
   Redis keeps users in a file, save it (`ACL SAVE`, or edit the file). A Sentinel's own users are not covered by this line.
2. **The default memory limit is now 1Gi** (was 512Mi), and `--reuse-values` keeps the old 512Mi. To take the new one add
   `--set resources.limits.memory=1Gi` (or set it in your values file). Clusters near 5000 pods need more, see
   [docs/performance.md](./docs/performance.md).
3. **Helm 4 and `audit.persistence`:** switching `audit.persistence.enabled` on in a running release can fail with
   `spec.strategy.rollingUpdate: Forbidden`. Run the same command with `--server-side=false` (one replica only):

   ```bash
   helm upgrade vinaire oci://ghcr.io/f1nn17/charts/vinaire --namespace vinaire --reset-then-reuse-values \
     --set replicaCount=1 --set audit.persistence.enabled=true --server-side=false
   ```
4. **Buttons and fields look different.** Their colour, size and weight now follow their style: a **Delete** button is red,
   some text is smaller or bolder, and buttons that were never drawn in some tables (for example **Remove** on Clusters) appear.
5. **Scripts that delete or shrink StatefulSets may now get `409`.** Where volume claims would be deleted (retention policy
   `whenDeleted` or `whenScaled: Delete`), delete, scale, YAML update, Helm uninstall/upgrade/rollback and GitOps "Sync now"
   need `"confirmClaimDeletion": true` in the request. A role that may delete or scale StatefulSets should also have `get`
   on them: without it an unconfirmed delete or scale is `403`. A confirmed one is decided by the right to delete or scale
   alone, by design.
   Details in the [changelog](./CHANGELOG.md).
6. **Who has to sign in again.** With sessions kept in memory (the default with one replica) every upgrade restarts the pod
   and everyone signs in again. With sessions in Redis or in the shared Secret they stay signed in, unless you also set
   `portForward.domain` (experimental): the session cookie is then renamed to `__Host-vinaire_session`, everyone signs in
   again, and scripts that send `vinaire_session` must send the new name.
7. **An installation with `cookie.secure: true` (the default) opened over plain http now gets `403`** at sign-in, with the
   reason (before, the sign-in did not hold). Open it over https; `cookie.secure: false` is for a local trial without TLS
   only. `kubectl port-forward` to `localhost` works as before. If TLS ends at a proxy, name it in `trustedProxies`.

**Upgrading to 1.7.0 — one thing to check if you run more than one replica** (full list in the [changelog](./CHANGELOG.md)). (1) With `replicaCount > 1` and `configMaxStaleness` unset, the limit is now `auto` (2 minutes, or four `configSyncInterval`s): a replica that cannot read or apply the saved settings for that long leaves the Service (`/readyz` 503) and refuses new sign-ins until it can; set `configMaxStaleness: "0"` to keep the old behaviour. With one replica nothing changes. (2) With the limit on, a cluster whose saved credentials were replaced elsewhere and could not be applied on a replica is dropped on that replica after the limit (that cluster only). (3) Audit records now carry `subject` and `kubernetesUser` next to the name; the audit page filters by it. (4) New, optional: `oidc.usernameClaim` and `oidc.offlineAccess` for a company's own OIDC provider (the name falls back to `name`, then `email`, when there is no `preferred_username`) — see [docs/sso.md](./docs/sso.md).

**Upgrading to 1.9.0 — nothing you have to do; two things to know** (full list in the [changelog](./CHANGELOG.md)). (1) Group rights (`groupRoles.enabled`, off by default) now come with a `ValidatingAdmissionPolicy` on Kubernetes 1.30+ (`groupRoles.admissionPolicy: auto`); on an older cluster, or in a render without a cluster (`helm template`), it is skipped and Settings → Security warns — see [docs/air-gapped.md](docs/air-gapped.md#rendering-the-chart-offline). (2) With `SESSION_STORE=redis` the first start adds three small counter keys next to the sessions hash and rebuilds them by itself; nothing to do.

**Upgrading to 1.8.0 — nothing to change** (full list in the [changelog](./CHANGELOG.md)). Open terminals, log and live streams now end within about 10 seconds when their cluster is removed from the registry (including by the strict revoke bound), and CI now fails on unformatted Go code.

**Upgrading to 1.6.0 — nothing you have to do; four things to know** (full list in the [changelog](./CHANGELOG.md)). (1) A disabled "paste a token" sign-in now stays disabled even on a replica that cannot reach Keycloak (it answers 403); the emergency way in is `auth.breakGlassTokenLogin` (off by default, logged as an error). (2) New, off by default: `configMaxStaleness` (a replica that could not refresh its settings for longer leaves the Service and refuses new sign-ins; `examples/values-enterprise.yaml` sets `2m`) and `metrics.enabled` (Prometheus metrics of Vinaire itself on a separate port, optional ServiceMonitor). (3) With more than one replica, a slow Kubernetes API no longer blocks the add/remove cluster handlers. (4) Releases are now gated on a full verification run of the exact commit and built as one image that is scanned, pushed, signed and verified by digest; BuildKit's own registry SBOM/provenance were replaced by the signed CycloneDX SBOM and GitHub's provenance attestation.

**Upgrading to 1.5.2 — four things to check** (full list in the [changelog](./CHANGELOG.md)). (1) With more than one replica, a change made in Settings (clusters, Keycloak sign-in, GitOps) now reaches every replica within `configSyncInterval` (5s). (2) A homelab behind an **http** Ingress: pasted-token sign-in needs `auth.allowInsecureTokenLogin: true` (set in `examples/values-local.yaml`; off by default; token sign-in only). (3) `authMode: disabled` with an Ingress or a NodePort/LoadBalancer Service, and `cookie.sameSite: none`, are refused by the chart unless you confirm them (`auth.iUnderstandNoAuthentication`, `cookie.allowSameSiteNone`). (4) The readiness probe is now `/readyz` and there is a `startupProbe`; nothing to set. Optional: `egressAllow` restricts where GitOps and Keycloak requests may go.

**Upgrading to 1.5.1** changes no setting: it fixes two replicas that started at the same moment generating different store keys (a person signed in on one pod got `401` on the other). If you run more than one replica, upgrade; if a pod already reports unreadable sessions, restart it after the upgrade.

**Upgrading to 1.5.0 — six things to check** (the full list is in the [changelog](./CHANGELOG.md)). (1) Behind an ingress or a reverse proxy,
signing in with a token now needs a secure transport like every other credential: set `trustedProxies` to your proxy (or terminate TLS in
Vinaire), otherwise the sign-in answers `400`. (2) A cluster you added **without a CA certificate** is now verified against the system
roots: with a self-signed certificate it stops connecting until you add the CA (or, on a throwaway setup, set `CLUSTER_ALLOW_INSECURE_TLS=true`
through `extraEnv`). (3) If you set `PROMETHEUS_URL` / `ALERTMANAGER_URL`, people need the right `get` on `metrics.vinaire.io` — the chart's
`-viewer` and `-reader` roles have it, a role of your own needs the rule. (4) The chart's `-rbac-admin` role may now `bind` only `-reader` and
`-viewer`; hand out `-installer` / `-admin` with `kubectl` (granting them cluster-wide is cluster-admin-equivalent). (5) The backend accepts
browser requests from its own origin only by default (`CORS_ALLOWED_ORIGINS` is empty); the development setup sets it for you. (6) A session now
belongs to the cluster that accepted its token, and a terminal closes after 15 minutes without input or 4 hours (`EXEC_IDLE_TIMEOUT`,
`EXEC_MAX_LIFETIME`; `0` turns a limit off). For more than one replica see `charts/vinaire/examples/values-enterprise.yaml`.

**Upgrading to 1.4.2 — nothing you have to do.** Defaults are unchanged. If you run more than one replica (`sessions.store: secret`)
you may now set `sessions.staleLimit` (see above): a replica cut off from the Kubernetes API then refuses sessions past that limit instead
of admitting the last ones it saw. A value the backend would refuse (`5s`, `60sec`) is now stopped by Helm, and a mistyped
`SESSION_STALE_LIMIT` stops Vinaire from starting instead of being read as "no limit".

**Upgrading to 1.4.1 — two things to check.** (1) If you set `trustForwardedFor: true`, also name your proxy under
`trustedProxies`: `X-Forwarded-For` is now believed only from the listed proxies, and with the list empty it is ignored (failed
logins are then counted by the proxy's address, shared by everybody; Settings → Security → "This installation" warns). (2) If
you use `networkPolicy.enabled` together with `keycloak.allowHttpPrivateNetwork`, the chart now also opens TCP port 80 to the
private ranges 10/8, 172.16/12 and 192.168/16 — all of them, not only Keycloak; `networkPolicy.httpKeycloakEgress: false` and
`networkPolicy.extraEgress` make it stricter. Settings → Sign-in also gained a button that brings Vinaire's look to Keycloak's
sign-in page in one step.

**Upgrading to 1.4.0 — one thing to check.** If TLS ends at your ingress or reverse proxy, a password, token or SSH key
sent through it is refused until you add the proxy under `trustedProxies`
([Behind a reverse proxy that ends TLS](#behind-a-reverse-proxy-that-ends-tls-trustedproxies)); the refusal names the
address to list. Everything else (a direct TLS connection, signing in with a pasted token) works as before.

See `charts/vinaire/values.yaml` for every option — most notably `authMode`, `ingress`,
`cookie`, `networkPolicy`, and `rbac.extraRules` for read access to the CRDs your own cluster
has (Custom Resources; see Vinaire's Settings → Справка once logged in).

### Troubleshooting

| Symptom | Likely cause and what to do |
| --- | --- |
| `ImagePullBackOff` on the Vinaire pod | The node doesn't have `vinaire:latest`. Import it (see scenario 1) and check `sudo k3s ctr images list \| grep vinaire`; make sure `image.pullPolicy` is `IfNotPresent`/`Never`, and the tag in `kubectl describe pod` is the one you imported. |
| `clusterrole "vinaire-viewer" not found` when binding | Vinaire was deployed without the chart (a hand-written Deployment), so the roles were never created. Install it with `helm upgrade --install` — the chart creates them. |
| Sign-in fails with "this page was opened over http, but Vinaire is set up for https" | `cookie.secure` is `true` but you're on plain HTTP — use HTTPS, or `--set cookie.secure=false` for a local trial. |
| After entering a token you're sent back to the login screen | (1) `cookie.secure` is `true` but the browser does not keep the cookie — use HTTPS; (2) `authMode` isn't `token`; (3) the token expired (`--duration`). |
| Setting up Keycloak sign-in says the URL must be https / the password may only be sent over HTTPS | You are on a home server without a certificate: allow plain HTTP **on a private network** — see [Keycloak sign-in on a home server without HTTPS](#keycloak-sign-in-on-a-home-server-without-https-keycloakallowhttpprivatenetwork). |
| Entering a password, a token or an SSH key fails with "may only be sent over HTTPS" although the address is https | TLS ends at a reverse proxy and Vinaire doesn't know to believe it: list the proxy under `trustedProxies` — the message names the address Vinaire saw (see [Behind a reverse proxy that ends TLS](#behind-a-reverse-proxy-that-ends-tls-trustedproxies)). |
| `pods is forbidden` / `403` everywhere | The account whose token you pasted has no rights. Check with `kubectl auth can-i … --as=system:serviceaccount:<ns>:<name>` and make sure the **viewer** role is bound to *your* ServiceAccount, not to Vinaire's own. |
| Marketplace install: "you don't have the permissions this chart needs" | Bind `-installer` (in addition to `-viewer`). Note `-admin` grants no cluster rights. |
| The Ingress answers 404 / doesn't resolve | `ingress.className` must match your controller (`kubectl get ingressclass`); the host must resolve to it (hosts file / DNS). |
| Helm says `values don't meet the specifications of the schema` | A value has the wrong type or isn't an allowed choice (e.g. `authMode: tokens`); the message names the key and the allowed values. |

## Security

Read [docs/security.md](./docs/security.md) ([по-русски](./docs/security.ru.md)) before putting Vinaire anywhere real (and, for a reviewer, [docs/security-review.md](./docs/security-review.md)): a short
threat model, the properties that were verified (and how to verify them again), and the risks
that remain. In short:

- **Don't expose Vinaire directly to the internet.** Reach it over a VPN (WireGuard, NetBird,
  Tailscale). If it must be public, only behind HTTPS with a real certificate (cert-manager).
- **Vinaire is a single point with access to every cluster registered in it** — treat it like a
  bastion host, and keep `CLUSTER_STORE_KEY` out of the repository and the image.
- Almost everything runs as the signed-in user, so the cluster's own RBAC decides; the roles in
  the chart (`reader`, `viewer`, `installer`, `node-admin`, `rbac-admin`, `lifecycle-admin`, `admin`) are created unbound — bind them deliberately.
- The `Security` workflow (govulncheck, gosec, npm audit, gitleaks, Trivy, an OWASP ZAP
  baseline and browser checks of the CSP) runs on every pull request and weekly.

## Repository layout

```text
.
├── frontend/     Next.js app
├── backend/      Go HTTP server + Kubernetes client
├── charts/       Helm chart for installing onto a real cluster
├── docs/         Security (threat model, verified properties, review package), decisions, releasing, route list
├── keycloak/     A throwaway dev Keycloak, and the `vinaire` login theme for Keycloak's sign-in page
├── scripts/      Release preparation and verification
├── .github/      CI, security and release workflows, the pinned versions of the tools they install
├── package.json  Root orchestrator (`npm run dev` runs both at once)
├── AGENTS.md     Conventions & architecture rules for AI coding agents (and the rules for docs)
├── ROADMAP.md    The phase plan, what is done and what was decided against
└── CHANGELOG.md
```

## License

Licensed under the [Apache License 2.0](./LICENSE) ([unofficial Russian translation](./LICENSE.ru.md), for reference only). See [NOTICE](./NOTICE) for third-party components (including the bundled fonts, under the SIL Open Font License).
