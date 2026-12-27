# ADR: forwarded apps on hosts of their own

**English** · [Русский](./port-forward-hosts.ru.md)

Status: **accepted** (Roadmap Phase 170). The owner decided on 2026-12-26: a separate host, one name per forwarded target, opt-in.
The feature is **experimental** until it has been verified in a real browser against a real wildcard Ingress, DNS and certificate.

## The problem

A forwarded page is served from Vinaire's own origin, so it is sandboxed (`Content-Security-Policy: sandbox`, an opaque origin).
The browser therefore sends no cookie with the page's own requests: the app cannot keep a sign-in, and its WebSocket gets `401`
(`403` with `SameSite=None`). Adding `allow-same-origin` would give a pod's script the person's Vinaire session, so it is never added.

## The design

With `PORTFORWARD_DOMAIN` (chart `portForward.domain`) set, each target is served on `https://<label>.<domain>`. With nothing
configured nothing changes. The `/proxy/…` path stays as it was.

**Routing.** The `Host` header alone decides (never `X-Forwarded-Host` or `Forwarded`). Every name under the domain is handed to the
proxy before any of Vinaire's headers, Origin rules, CORS or routes: no API, no UI, no `/proxy/`. A name that is not exactly
`<label>.<domain>` gets `404`. An ingress that rewrites `Host` breaks the feature; it does not open the API to the app's origin,
because Vinaire's cookie is not sent there.

**Label.** 160 bits of HMAC-SHA-256 over (person, cluster, namespace, pod, scheme, port), base32. The key is random and lives with the
sessions (sealed in the shared Secret or Redis; in memory otherwise), so every replica makes the same label. The name says nothing
about the target. It is per person as well as per target, so two people using one browser do not share an app's stored data. It is not
a secret: access needs the cookie.

**Signing in to the host.**

1. `POST /api/v1/port-forwards` on the main host: a session, the Origin guard, the write rate limit, an `https://` `Origin`, and the
   cluster's "yes" to `create pods/portforward` on that pod, asked as the caller (no: `403`; no answer: `503`). It returns
   the host's address and a random code, good once, for one minute, bound to the session, the target and that `Origin`.
2. The page opens a blank tab, cuts its `opener`, and submits a form from it to `/_vinaire/handoff`. The code is in the body: in no
   address, history or log. The tab's referrer policy is relaxed to `origin` so that the form carries a real `Origin`.
3. The app's host checks the label and the `Origin`, redeems the code (once across replicas: a version-checked write) and sets
   `__Host-vinaire_forward` (`Secure`, `HttpOnly`, `SameSite=Lax`, no `Domain`). The cookie is a random value; the session id stays in
   the store, sealed, and never reaches the browser on that host. The answer is a page that starts a new navigation to `/`, not a
   redirect: a redirect would be held to Vinaire's `form-action`, which breaks an app that sends people to its identity provider.

The main pages' CSP gains `form-action 'self' https://*.<domain>`: the one relaxation, and only when configured.

**Codes and grants end with their session** (Roadmap Phase 174). Sign-out, revocation, back-channel logout and eviction remove
them right after the session, in one request, best effort: the session is already gone, so a failure changes no answer. What is
left (that, or a sign-in to the host that was under way) admits nobody, and is removed before a new one would be refused and by
the janitor. One person holds at most 32 codes and 32 grants over all sessions, and one session 16 of each; the oldest makes way.
In the sessions' Secret they have 96 KiB of their own (about two hundred entries), which sign-ins do not count and cannot lose to
them; in Redis, 2 KiB per allowed session. `vinaire_port_forward_grants` counts the grants, without labels.

**Each request** finds the grant, checks that its label is the `Host`'s, loads the session (with the same renewal as on the main host)
and goes through the same code as `/proxy/`: the caller's own credential and RBAC, the guard (ends with the session, the cluster and the caller's `create pods/portforward`, re-asked every 10 s),
the concurrency cap, `portforward` / `portforward-ended` in the audit log, no `1xx`, no connection left into the pod,
no `Access-Control-Allow-Credentials` from the pod.

**Another origin.** `SameSite` does not separate these hosts from each other. So a request whose `Sec-Fetch-Site` is `same-site` or
`cross-site` is refused unless it is a top-level `GET` navigation; without fetch metadata the `Origin` must be absent or the host's
own. Service workers are refused: one would stand between the browser and the next handoff.

**What passes.** To the pod: the app's cookies and `Authorization`, `Host` = the public name (so the app's own Origin check holds),
`X-Forwarded-Proto: https`. Never a cookie whose name is Vinaire's. To the browser: the pod's cookies without `Domain`; a cookie with no
name or one of Vinaire's names is dropped; `Clear-Site-Data` is dropped (under `/proxy/` too, trailers included).

**Vinaire's own cookies** become `__Host-vinaire_session` and `__Host-vinaire_oidc_pending`, and are read only when there is exactly
one: an app on a sibling name can set `Domain=` cookies, but not `__Host-` ones. Everyone signs in once more when the feature is turned
on or off. `Origin: null` from a `same-site` page is refused on `/proxy/`, with the feature on or off.

**Refused at startup** (and by the chart): `COOKIE_SECURE=false`, `AUTH_MODE=disabled`, an address of Vinaire's under the domain.

## What the operator provides

A wildcard DNS record, a wildcard certificate, an ingress that sends `*.<domain>` to Vinaire with `Host` unchanged, and preferably a
registrable domain that nothing else uses.

## What remains

- **On a sibling subdomain** (`ports.example.com` beside `vinaire.example.com`) the apps are the same site as everything on
  `example.com`. Any cookie another system sets with `Domain=example.com` is sent to the app's host and forwarded to the pod. An app can
  set `Domain=example.com` cookies that Vinaire and its neighbours receive (junk, or so many that requests are refused). Use a separate
  registrable domain.
- **Between apps**: an app's script can set a cookie with `Domain=<domain>` that other apps receive, unless the domain is on the Public
  Suffix List. It cannot set or read Vinaire's forward cookie.
- A browser without fetch metadata lets another page of the site make plain `GET`s to an app. A very old one may send a nameless cookie
  that reads as a `__Host-` one.
- An app's own cookies and storage stay in the browser after sign-out of Vinaire; nothing reaches the app without a live session.
- Apps that hold many connections share the 32 slots of the proxy.
- The share for codes and grants is still shared by everyone: several people, each at their limit, can fill it, and others are then
  told `503` until entries end.
