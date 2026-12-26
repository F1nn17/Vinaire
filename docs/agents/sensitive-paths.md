# Port-forward, SSH provisioning and the node terminal

Part of [AGENTS.md](../../AGENTS.md): the text here is a rule, exactly as if it stood there. Read it before you change what it describes.
Words like "above" refer to the order these texts had in AGENTS.md before Roadmap Phase 145.

## Port-forward proxy (Phase 26) — not a write, but a new access path

`/proxy/{cluster}/{namespace}/{pod}/{port}/…` (or `{https:port}`) is an
authenticated reverse **HTTP** proxy into a pod, opened from Pod detail's
"Forward port" button in a new tab. It is outside the write list above
because it mutates nothing in the cluster, but it does reach inside a pod,
so its guard rails live in `internal/api/portforward.go` and
`internal/k8s/portforward.go` — keep them when touching it:

- Reaches the pod through the Kubernetes `pods/portforward` subresource with
  the **caller's own** identity (real RBAC decides; an ungranted caller gets a
  403). No OS port is opened on the server — the SPDY stream is dialed
  directly and used as the HTTP transport's `net.Conn`.
- Keep-alives are off, so each connection is tied to the request that needed
  it: closing the tab cancels the request and tears the connection down.
  Concurrency is capped, and `k8s.ActivePortForwardConns` is the gauge the
  tests read to prove nothing leaks.
- A request that stays open — upgraded (WebSocket), event stream, download, long poll, upload — **ends with the session
  and with the registry entry it was opened on** (Roadmap Phase 165): the request runs under `stream.Guard` (wired into
  `api.Handler.Guard` by `main`, since `api` doesn't import `stream`; without it the proxy refuses). Cancelling the context
  is not enough: the taken-over client connection is closed and read/write deadlines are set (`cuttable`), and a response
  cut mid-body is aborted, never finished. Audited `portforward-ended` with the reason. No idle or lifetime limit. The guard
  also re-asks the caller's `create pods/portforward` on the pod every 10 s (Roadmap Phase 171, `internal/stream/rights.go`).
- **The pod's interim (1xx) answers are never passed on** (Roadmap Phase 168): `httputil.ReverseProxy` would send them
  with the pod's headers, past `ModifyResponse`, and clear the headers Vinaire had set. The transport gets a context
  without the `httptrace` hook that does it; a new transport or wrapper must keep that.
- The proxied page is served from Vinaire's own origin, so it is sandboxed:
  `Content-Security-Policy: sandbox` (opaque origin — it can't use the user's
  Vinaire session or API), the session `Cookie`/`Authorization` are **never**
  forwarded to the pod, and the pod's `Set-Cookie` is dropped (it could
  overwrite Vinaire's own cookie). Don't relax these to make a pod UI "just
  work" — apps that need cookies/localStorage or root-relative asset paths
  are a known, documented limitation.
- The pod's `Clear-Site-Data` is removed from headers and trailers (it would clear Vinaire's cookies too), and
  `Origin: null` with `Sec-Fetch-Site: same-site` is refused for writes and upgrades under `/proxy/`.
- Each distinct (user, pod, port) reach is audited as `portforward` (deduped
  per minute — a page load is many requests). "User" is the stable identity
  (`Session.OwnerKey`), never the display name, which may be empty or shared.

## Forwarded apps on hosts of their own (Phase 170) — [ADR](../adr/port-forward-hosts.md)

`internal/forwardhost` (pure), `internal/api/portforward_hosts.go`, `internal/authn/forwards.go`, `hostcookies.go`,
`forward_hosts.go`. Off unless `PORTFORWARD_DOMAIN`; needs `cookie.secure` and sign-in. Everything under "Port-forward proxy"
above applies (both ways in go through `proxyToPod`), except that the page is not sandboxed because it is another origin.
Keep:

- A request whose `Host` is under the domain goes to `ServePortForwardHost` and nothing else, before every header, Origin rule,
  CORS and route of Vinaire's. Only `r.Host` decides; never a forwarded header. Never `allow-same-origin` on `/proxy/`.
- A host is entered only with the single-use, one-minute code, posted in a body (never a URL), bound to session, target and the
  requesting `Origin`. Codes and grants are stored under a hash, sealed in a shared store; the session id never reaches the browser
  on an app's host; neither value is logged or audited.
- Vinaire's cookies carry `__Host-` and are read only when exactly one; a new cookie of Vinaire's starts with `vinaire` (the pod
  can neither set nor receive such a name) and is read through `Manager.cookie`.
- Another origin only navigates (`forwardhost.RequestAllowed`); service workers are refused; the pod's `Set-Cookie` loses
  `Domain`; `Clear-Site-Data` is dropped.

## Node provisioning over SSH (Phase 30) — the most sensitive path

The Nodes page's "Add node" takes SSH credentials from the browser, logs into
a server outside the cluster and runs the k3s installer there **as root**.
It is not a Kubernetes write, but it is the highest-risk thing Vinaire does —
a compromised Vinaire could use it to run code on any machine whose
credentials a user types in. Code: `internal/provision` (SSH, `ClusterProvisioner`,
k3s provider, jobs), `internal/api/nodes/provision.go`, `internal/api/machine` (how a request names a machine, the `create nodes` check),
`internal/api/clusteradmin/ssh.go` (a cluster over SSH), `internal/api/transport.go` (the HTTPS rule),
`internal/stream/provision.go`.
Keep every one of these rules when touching it:

- **Credentials never leave memory and never reach a log.** They arrive in a
  POST body (never a URL/query string, so not in access logs), are wrapped in
  `provision.Secret` (prints as `[REDACTED]` through `fmt`, `slog` and JSON),
  are scrubbed from every line that is stored or streamed (`Redactor`, which
  also learns the join token mid-run), are never written to disk and never go
  into the audit trail. A unit test asserts the `Secret` formatting; re-run
  the "grep the backend log for the password/token" check after any change.
- **HTTPS only.** `requireSecureTransport` refuses the request unless it's TLS,
  a proxy **named in `TRUSTED_PROXIES`** (default: nobody — the header of any other client is ignored, Roadmap Phase 96;
  `internal/trustedproxy`) says `X-Forwarded-Proto: https`, or it's loopback-to-loopback (local
  dev). `PROVISION_ALLOW_INSECURE=true` is the explicit opt-out for a dev
  cluster — never set it on a real deployment.
- **Host key pinning, no `InsecureIgnoreHostKey`.** `POST
  /nodes/provision/hostkey` fetches the server's fingerprint (key exchange
  only, no auth); the UI makes the user confirm it; the run's SSH callback
  compares against that exact fingerprint and aborts the handshake — before
  any credential is sent — on a mismatch (`TestDialRefusesWrongHostKey…`).
- **Who may do this is the caller's own Kubernetes RBAC:** `requireNodeCreate`
  runs a `SelfSubjectAccessReview` for `create` on `nodes`. There is no
  Vinaire-level permission check, same as everywhere else.
- **The target can't be Vinaire itself or the cloud's metadata service:**
  `ValidateTarget` refuses loopback, link-local (169.254.169.254), unspecified
  and multicast addresses (private ranges are allowed — that's where nodes
  live) and dials the address it resolved, so DNS can't change underneath it.
- **Nothing the user types reaches the remote shell unchecked:** every field
  is validated against a strict pattern *and* single-quoted into the install
  script, which travels over stdin (so the join token is never in a process
  listing). The installer is downloaded to a file first so a failed download
  can't masquerade as success.
- Every run is audited as `provision-node` / `provision-node-succeeded|failed`
  with host, user, auth *type* (never the secret), job id and result. Jobs are
  scoped to the identity that started them (`Session.OwnerKey`), capped at two
  concurrent, and forgotten 15 minutes after they end.

`ClusterProvisioner` also declares `PreflightControlPlane`,
`InstallControlPlane` and `FetchKubeconfig`, which Phase 34 uses to **create a
new single-server k3s cluster** (installed with `--tls-san <address>` and
refused if `/etc/rancher/k3s` exists or port 6443 is taken) or to **import** an
existing one by reading its admin kubeconfig over SSH. That kubeconfig is
returned as a `Secret` and never logged.

**kubeadm provider (Phase 35, `internal/provision/kubeadm*.go`)** — upstream
Kubernetes on Debian/Ubuntu behind the same interface: preflight (OS, CPU/RAM,
ports, reachability of `pkgs.k8s.io`/`registry.k8s.io`, leftovers of a previous
install), prepare (swap off, kernel modules/sysctls, containerd with
`SystemdCgroup`, held kubelet/kubeadm/kubectl packages), `kubeadm init` with the
CNI's own pod CIDR, join and reset. Rules to keep: what may be installed —
Kubernetes minors and CNI manifests **with pinned versions** — comes only from
`kubeadm.json` (or the file named by `KUBEADM_CONFIG`), validated at startup:
manifests must be https URLs carrying their pinned tag, never "latest"; a worker
accepts only the exact `kubeadm join <host>:<port> --token … --discovery-token-ca-cert-hash …`
shape (no control-plane flags) and the command is **rebuilt from its parsed,
single-quoted parts** rather than run as pasted; kubeadm's own output is scrubbed
of the bootstrap token, CA hash and certificate key (`scrubKubeadm`) — they let
anyone with a route to the API add a node for 24h; a new node is refused if its
hostname/product_uuid collides with an existing node or its clock is more than
90s off. **Reset** (`POST /api/v1/nodes/reset`) is destructive: it needs the SSH
login again, a fresh host-key confirmation and the server address typed out
(`confirmHost`, re-checked server-side), and is audited as `provision-reset*`.

**Local discovery (Phase 34)** — `GET /api/v1/clusters/discover` — reads the
kubeconfig files the Vinaire process can already open (`$KUBECONFIG`,
`~/.kube/config`, `/etc/rancher/k3s/k3s.yaml`, `DISCOVERY_KUBECONFIG_PATHS`) and
nothing else. It is read-only and **never escalates**: no `sudo`, no chmod, no
Docker socket (k3d/kind are found through their kubeconfig contexts). A
candidate is added by its *id* from a fresh scan, never by a client-supplied
path, and only that one context's credentials are extracted. It returns names,
URLs, types and "is cluster-admin" — never a credential — and reports itself
unavailable when Vinaire runs as a pod.

## Node terminal (Phase 135) — a shell on the cluster's machines

Owner's decision of 2026-12-23. `internal/stream/node_terminal.go`, `internal/api/nodes/terminal.go`, `internal/provision/shell.go`,
`app/(shell)/nodes/terminal`. `GET /api/v1/nodes/terminal` (status and node addresses), `POST .../terminal/hostkey`, and the WebSocket
`.../terminal/session`. The shell has **the SSH account's rights, not the caller's Kubernetes rights** — say so wherever it is offered.
Rules to keep:
- **Off by default** (`NODE_TERMINAL_ENABLED`, chart `nodeTerminal.enabled`); `requireSecureTransport` and `requireNodeCreate` on the
  host-key probe and on the socket; rate limited; at most 2 per person and 5 in all.
- **Only an address a Node object of the selected cluster names** can be reached (`nodeTerminalAddress`), then `ValidateTarget`, the SSH
  port list and, when set, `NODE_TERMINAL_ALLOWED_CIDRS` (checked on the IP dialed; an entry that isn't a CIDR is fatal at start). Never
  accept an arbitrary host: that would make Vinaire a jump host. The node-address rule guards against a mistake and is **not a boundary**
  (whoever creates a Node writes its addresses) — say so; the CIDR list is the boundary.
- **Ending a session ends SSH first** (`context.AfterFunc` → `Shell.Close`, then the socket), whatever the browser is doing; every WebSocket
  write has a deadline (`wsWriter`, `writeJSON`); connecting is bounded (`provision.handshake`: `ssh.NewClientConn` takes no context) and
  the socket is read while connecting. A failure is audited with a reason from `provision.FailureReason`'s fixed list, never server text.
- The login is the **first message on the socket** (never the URL), wrapped in `provision.Secret`, never stored, logged or audited; the host
  key the person confirmed is pinned (no `InsecureIgnoreHostKey`); no `sudo` is added.
- The session ends with the Vinaire session, on idle and at the maximum lifetime (`EXEC_IDLE_TIMEOUT`, `EXEC_MAX_LIFETIME`), or when its
  cluster is removed (the stream guard), or when the caller loses `create` or `list` on `nodes` (re-asked every 10 s, `rights.go`). Audited `node-terminal`, `node-terminal-failed`, `node-terminal-ended` (host, user, auth type,
  duration). **What is typed is not recorded** — a documented gap, not something to half-do.
