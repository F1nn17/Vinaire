# Signing in through a company's single sign-on

[По-русски](./sso.ru.md)

Vinaire speaks **OpenID Connect (OIDC)**. It does not speak SAML or LDAP itself. A company's SSO is connected one of two ways; pick by
what you control.

| | A. Through Keycloak (Vinaire's own wizard) | B. Your OIDC provider directly (`authMode: oidc`) |
|---|---|---|
| Works with | anything Keycloak can federate: SAML, LDAP / Active Directory, another OIDC provider | an OIDC provider you already run: Entra ID, Okta, Google, Dex, … |
| Kubernetes API server must trust the provider | **no** — Vinaire hands each person a ServiceAccount token | **yes** — the cluster receives the ID token itself |
| Provider may be plain http | yes, on a private network (`keycloak.allowHttpPrivateNetwork`) | no — the API server only accepts an `https` issuer |
| Groups become rights | not by Vinaire (decision, see [decisions.md](./decisions.md)); bind roles per person | yes, through the API server's own `--oidc-groups-claim` |
| Session renewal while the person stays enabled | yes (refresh token) | only with `oidc.offlineAccess: true` and a provider that then issues a refresh token; otherwise a session lasts as long as the ID token |
| Who sets it up | an administrator, in Settings → Sign-in | the operator, in the chart values and the API server's flags |

## A. Through Keycloak

Run a Keycloak (or use the one Vinaire can install from Settings → Sign-in), set up the sign-in from Vinaire's Settings, and in the Keycloak
realm add your company's SSO under **Identity providers** (SAML v2, OpenID Connect or User federation → LDAP). People sign in at the
company's page; Keycloak vouches for them to Vinaire. Everything after that is Vinaire's Keycloak sign-in: see the README's section on
signing in through Keycloak. Nothing about the API server needs to change.

## B. Your own OIDC provider, directly

1. **Register Vinaire as a client** at the provider: a confidential client, Authorization Code flow with PKCE, redirect URI
   `https://<vinaire-host>/api/v1/auth/oidc/callback`. Vinaire asks for the scopes `openid profile email`.
2. **Set the chart values** (the secret may come from an existing Secret, `oidc.existingSecret`):

   ```yaml
   authMode: oidc
   oidc:
     issuerURL: https://sso.example.com/realms/corp   # must serve /.well-known/openid-configuration
     clientID: vinaire
     clientSecret: "…"                                  # or oidc.existingSecret
     redirectURL: https://vinaire.example.com/api/v1/auth/oidc/callback
     usernameClaim: ""                                  # optional, see below
     offlineAccess: false                               # optional, see below
   ```

   **Renewing a session.** With `oidc.offlineAccess: true` (`OIDC_OFFLINE_ACCESS`) Vinaire also asks for the scope `offline_access`. Dex, Entra ID and
   Okta issue a refresh token only for it; with one, a session lasts up to the maximum session time and its ID token is renewed in the background while the
   provider still vouches for the person (a disabled person, or a revoked session at the provider, ends the Vinaire session at the next renewal; a provider
   that cannot be reached is tolerated for an hour). The API server must still trust the issuer, and the ID token's lifetime is what the cluster sees.
   Off by default: a provider that does not know the scope may refuse the sign-in, and some providers keep an offline token alive after the person's
   single-sign-on session ends — disabling the person at the provider is what ends it.

   **The name shown for a person** (user menu, audit log — never an identity; that is issuer + subject, which the audit log records next to the name as `subject`, so two people with the same name stay apart) is the claim named by
   `oidc.usernameClaim` (`OIDC_USERNAME_CLAIM`), else `preferred_username` (Keycloak), else `name` (Dex), else `email`. Set it when none of
   those is the name you want, for example `upn` or a namespaced claim such as `https://example.com/name`. It is cleaned (no control
   characters, at most 128 characters) and a value that is not a plain claim name stops the pod at start.

   **A private certificate authority.** If the issuer's certificate is signed by your own CA, Vinaire has to trust it too — `--oidc-ca-file`
   below is only the API server's. Put the CA in a ConfigMap in Vinaire's namespace (`kubectl -n vinaire create configmap idp-ca
   --from-file=ca.pem`) and add to the values:

   ```yaml
   extraVolumes:
     - {name: idp-ca, configMap: {name: idp-ca}}
   extraVolumeMounts:
     - {name: idp-ca, mountPath: /etc/vinaire/idp-ca, readOnly: true}
   extraEnv:
     - {name: SSL_CERT_FILE, value: /etc/vinaire/idp-ca/ca.pem}
   ```

3. **Make the Kubernetes API server trust the same issuer.** Vinaire sends the person's ID token to the cluster as their bearer token, so the
   cluster must accept it. On a cluster you run (kubeadm, k3s) these are the API server's flags:

   ```text
   --oidc-issuer-url=https://sso.example.com/realms/corp
   --oidc-client-id=vinaire
   --oidc-username-claim=email        # or another claim that is unique and stable
   --oidc-username-prefix=oidc:
   --oidc-groups-claim=groups         # if the provider puts groups in the ID token
   --oidc-groups-prefix=oidc:
   ```

   (k3s: `kube-apiserver-arg` in `/etc/rancher/k3s/config.yaml`.) The issuer must be `https` with a certificate the API server trusts
   (`--oidc-ca-file` for a private CA). A managed cluster (EKS, GKE, AKS) has its own way to register an OIDC provider; follow the
   provider's documentation. `client-id` must equal the ID token's audience — Vinaire's client ID.
4. **Bind rights** to the people or the groups as you would for any Kubernetes OIDC user, for example
   `kubectl create clusterrolebinding … --user='oidc:alice@example.com'` or `--group='oidc:platform-admins'`. Without a binding a person
   signs in and every cluster call answers `403`. If the API server does **not** trust the issuer they answer `401` and the UI signs the person out.

### When the API server cannot be reconfigured

Direct mode needs flags on the API server and an `https` issuer (step 3). Where that is not possible — a managed or someone else's cluster, an issuer on plain
http — put a Keycloak in between (section A): it can take your company's SSO as an identity provider (OIDC, SAML, LDAP), and Vinaire hands each person a
ServiceAccount token, so the cluster has nothing to trust. The price is that Keycloak groups do not become rights: bind roles per person.

## Signing out at the provider ends the Vinaire session (back-channel logout)

In the Keycloak setup (Settings → Sign-in) tick **End Vinaire sessions when the person signs out of Keycloak**. Setup then stores
`https://<vinaire>/api/v1/auth/oidc/backchannel-logout` as the client's *Backchannel logout URL* with *session required*. From then on, when a
person signs out of Keycloak, is disabled, or has the session ended in the admin console, Keycloak calls that address and Vinaire ends the
person's sessions on every replica within seconds; without it that happens at the next renewal (30 minutes by default).

- Keycloak must be able to reach Vinaire's **public** address (through your ingress); an address that only works inside the cluster is not reachable from a Keycloak outside it.
- **Let only Keycloak reach that path.** It needs no session, so anything that can reach it can send it junk; each source address has its own rate limit (so a flood from one address does not use up the allowance of the address Keycloak calls from — behind an ingress the source is the client only when the ingress is named in `trustedProxies`), and the whole process has a higher ceiling, but the real control is at the ingress: allow `/api/v1/auth/oidc/backchannel-logout` only from Keycloak's address (for ingress-nginx, a second Ingress for that one path with `nginx.ingress.kubernetes.io/whitelist-source-range: <Keycloak's address>/32`). Not verified against a real ingress controller here.
- If the sessions' store is down when Keycloak calls, Vinaire answers 503 and Keycloak's retry with the same token is accepted (the token is used up only once the sessions are really ended).
- Other providers: register the same URL as the client's back-channel logout URI and send `sid` in the logout token. Not verified against anything but Keycloak's behaviour as documented.
- Sessions made before this feature carry no provider session id; a token naming a `sid` and a `sub` ends them by `sub`, a token naming only a `sid` leaves them to the next renewal.

## Groups and rights

What a person may do is always decided by Kubernetes RBAC. How a provider's group reaches it depends on the way people sign in — there are two
mechanisms, and you can use either.

**1. The API server trusts the provider (section B, `authMode: oidc`).** This is how Headlamp works too: the ID token goes to the API server,
which reads the groups itself (`--oidc-groups-claim=groups`, and `--oidc-groups-prefix=oidc:` so they cannot collide with built-in groups).
Give the group rights with an ordinary binding, and everyone in the group has them the next time they sign in:

```bash
kubectl create clusterrolebinding platform-admins-view --clusterrole=view --group='oidc:platform-admins'
# or one of the chart's roles, for example the read-only one:
kubectl create clusterrolebinding platform-readers --clusterrole=<fullname>-reader --group='oidc:platform-readers'
```

Dex and Okta put groups in the token only when the scope `groups` is asked for: set `oidc.extraScopes: [groups]` (`OIDC_EXTRA_SCOPES`; Keycloak needs none).
A provider with a private certificate authority needs it mounted for Vinaire too (`extraVolumes`, `extraVolumeMounts` and `extraEnv: SSL_CERT_FILE`, see `values.yaml`).
Vinaire does nothing here beyond passing the token on. `scripts/e2e-oidc-groups.sh` (the CI job `oidc-groups`) runs exactly this against a k3d
cluster whose API server trusts a Dex over https.

**2. Through Keycloak with a ServiceAccount per person (section A) — Vinaire maps groups to roles** (owner's decision of 2026-12-16, which replaces the
decision of 2026-10-24 that Vinaire never would; [decisions.md](./decisions.md)). A ServiceAccount token carries no groups, so here Vinaire itself
keeps each person's RoleBindings in line with their groups. It is off by default:

1. Install with `groupRoles.enabled=true` (needs `keycloak.serviceAccountSignIn` and an encrypted settings store). This gives Vinaire's own
   identity one new right: to create and delete RoleBindings and ClusterRoleBindings — and to **bind only `<fullname>-reader` and
   `<fullname>-viewer`** (the `bind` verb is limited by name, so Kubernetes refuses anything else). Vinaire never creates or edits a Role.
2. Make Keycloak put the groups into the ID token: tick "Put the person's Keycloak groups into the ID token" in the Keycloak setup (it adds a
   *group membership* mapper to Vinaire's client, claim `groups`, no leading `/`), or add that mapper yourself. `groupRoles.claim` /
   `OIDC_GROUPS_CLAIM` names another claim.
3. Settings → Sign-in → **Groups and roles**: add rules "group → `reader` or `viewer`, cluster-wide or in these namespaces" and save
   (`PUT /api/v1/auth/group-roles`, right `update` on `auth.vinaire.io`; the rules are sealed in the settings store and audited as `group-roles-update`).

What happens: at every sign-in and at every renewal that brought a fresh ID token, Vinaire reads the person's groups from the token it just
verified and makes the bindings **for that person's account** match the rules: it creates the missing ones and deletes the ones that no longer apply
(a group left, a rule removed). Its own bindings carry `app.kubernetes.io/managed-by: vinaire` and `vinaire.io/group-role-for`; anything else —
a binding you made with `kubectl`, a lookalike — is never touched. Every change is audited as `group-roles-applied` (added/removed, never a token).

Things to know:

- **How fast a change applies.** A rule change reaches every replica within a few seconds and applies to a person at their next sign-in or renewal.
  A person taken out of a group at the provider loses the role at their next renewal — at most one credential lifetime (30 minutes by default).
  A person disabled at the provider loses the session at the same renewal.
- **A failure closes, never opens.** If the bindings cannot be read or written, the sign-in (or the renewal) is refused with an error rather than
  completed with rights that may be out of date.
- **`viewer` is not read-only** (it reads Secrets and opens a shell); `reader` is. Anything wider (`installer`, `admin`, `cluster-admin`) is
  never mapped from a group: bind those per person on the Access control page or with `kubectl`.
- **Who can grant rights now.** Whoever can change group membership at the provider can give a person `reader` or `viewer` in the namespaces the rules name
  — and only those. That is the cost of this mechanism; restrict who administers groups at the provider, and prefer namespace rules to cluster-wide ones.
- **What limits Vinaire's own delete right.** Kubernetes RBAC cannot restrict `delete` to objects with a label or a name prefix, so Vinaire's identity
  may delete *any* binding as far as RBAC goes (creating is bounded by the escalation check). On Kubernetes 1.30+ the chart therefore also installs a
  `ValidatingAdmissionPolicy` (`groupRoles.admissionPolicy: auto`) that lets that one ServiceAccount create or delete only bindings named `vinaire-gr-*`
  that carry `app.kubernetes.io/managed-by=vinaire` and `vinaire.io/group-role-for`. On an older cluster, or with `admissionPolicy: false`, the guard is
  Vinaire's code alone and Settings → Security warns (`inst-grouproles-no-policy`): enforce the same rule with Kyverno or Gatekeeper, or accept that a
  compromised Vinaire could remove any binding in that cluster. `admissionPolicy: true` makes the install fail where the API is missing. **Rendering without a cluster** (`helm template`, Kustomize `helmCharts`, a GitOps pipeline)
  knows no APIs, so `auto` would silently skip the policy, and `helm template` prints no warning (NOTES.txt is shown only by `helm install`/`upgrade`): pass the API to the render, or set `true` so that a render without it fails. Per tool (Kustomize `apiVersions`, Argo CD, Flux): [air-gapped.md](air-gapped.md#rendering-the-chart-offline).
  `helm template vinaire charts/vinaire -n vinaire --set groupRoles.enabled=true --set keycloak.serviceAccountSignIn.enabled=true --api-versions admissionregistration.k8s.io/v1/ValidatingAdmissionPolicy`
- Switching `groupRoles.enabled` off stops new changes; it does not remove bindings already made (list them with
  `kubectl get clusterrolebindings,rolebindings -A -l vinaire.io/group-role-for`).
- Groups are not mapped in `apiserver` identity mode — there mechanism 1 applies.

Without mechanism 2 the older ways still work: bind a role to a person's account `oidc-<name>` (Access control), or one binding to the group
`system:serviceaccounts:<users-namespace>` for a role every provisioned person may have.

Verified: the broker's reconcile (create, idempotent second sign-in, leaving a group, removing a rule, foreign and lookalike bindings, a failure refusing the
sign-in, provider text never reaching a name or label — with two fuzz targets), the claim reading, the rules API and its right checks, the Keycloak
mapper step, and that sign-in and renewal hand the groups to the broker (unit tests). End to end on a real cluster (run on 2026-12-16 on k3d, and in CI as the jobs `oidc-groups` for
mechanism 1 and `keycloak-groups` for mechanism 2): mechanism 1 with an API server started with `--oidc-*` flags against Dex over https with a private CA —
no binding gives 403, a binding to `oidc:authors` gives the `view` role through Vinaire (and still not Secrets), a binding to the group without the prefix gives
nothing, removing the binding takes the right away; mechanism 2 with Keycloak 26 — groups and the mapper created by the setup, two rules, the person's bindings
created at sign-in, one removed after the person left a group, the rest removed with the rule, a binding made by hand untouched, and Kubernetes refusing
Vinaire's own identity when it tries to bind `cluster-admin`. The first run of mechanism 1 found that Vinaire did not ask Dex for the scope `groups`
(hence `oidc.extraScopes`). Not verified here: a Keycloak older than 24 or other than the one in CI; Okta/Entra group claims (they
may send group IDs, not names — write the IDs as the group in the rule).

## What was verified, and what was not

Checked on 2026-12-11 against **Dex v2.41.1** (one static user) with a Vinaire built from `main`, `AUTH_MODE=oidc`, the issuer on plain
`http://localhost` (this only works in direct mode on a development machine; use https for anything real):

- Sign-in works end to end: discovery, the Dex login page, the code exchange, the ID token verified, a session cookie issued.
- A cluster call right after that answered `401 Unauthorized`, as it should when the API server has not been told about the issuer.
- With Dex, `GET /api/v1/auth/me` returned an **empty user name**: Vinaire then read only `preferred_username`, which Dex does not send. That
  is fixed (the fallbacks above, and `oidc.usernameClaim`); a unit test signs in against a provider that sends only `name`, only `email` or a
  custom claim. Not re-run against Dex itself after the fix.

Not verified: the API server actually accepting an issuer (the positive path of step 3), Entra ID, Okta, SAML or LDAP through Keycloak,
the background renewal against a real provider (it is covered by a test with a signing fake), Google (it asks for a refresh token another way, `access_type=offline`, which Vinaire
does not send). With `oidc.offlineAccess` on, Dex accepted the scope and the sign-in worked.
