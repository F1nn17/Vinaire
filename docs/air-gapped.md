# Installing without access to the internet

**English** · [Русский](./air-gapped.ru.md)

Vinaire itself needs no outside network to run: it talks to the clusters you register, and to your identity provider if you use one. What reaches out is a handful of **optional features**.
This page says what to mirror and what to expect to be off. It was written from the code and the chart; a run in a really isolated network was **not verified** (the test cluster has internet).

## What to mirror

| What | Where it comes from | What to do |
|---|---|---|
| The image | `ghcr.io/f1nn17/vinaire:<version>` | copy it to your registry (`crane copy` / `skopeo copy`, by digest), set `image.repository`, `image.tag`, and `imagePullSecrets` if the registry needs one |
| The chart | `oci://ghcr.io/f1nn17/charts/vinaire` | `helm pull` it once on a connected machine, carry the `.tgz` in, `helm install vinaire ./vinaire-<version>.tgz`; or `helm push` it to your OCI registry |
| Their signatures | cosign (keyless) | verify **before** you copy (`scripts/verify-release.sh <version>`), then keep the digest you verified; copying by digest keeps it |

## What is optional and reaches out

- **The Marketplace** reads chart repositories from `catalog.json` / `CATALOG_CONFIG` (https only). Point `CATALOG_CONFIG` (through `extraEnv`) at a catalog that lists **your internal** repositories or OCI registry; the charts it installs
  also pull their own images, which you must mirror. Without a reachable repository the Marketplace is empty, nothing else breaks.
- **"Install from an image"** names publishers' official images (Docker Hub, quay.io); the **tag list** (`/api/v1/images/tags`) reads those two registries. Without access the tag list is unavailable; images must be present in your
  registry under the same names or the pods will not pull.
- **Cluster provisioning** (kubeadm/k3s over SSH) downloads packages and manifests from the internet (pkgs.k8s.io, registry.k8s.io, the k3s installer); not usable offline.
- **Keycloak setup wizard** works against a Keycloak you can reach, including one inside the network; the chart's NetworkPolicy never opens egress to a public address — allow what you need through `egressAllow`.
- **Traces** go to the collector you name (`tracing.endpoint`), which may well be inside.

## What a restricted network needs from you

- Your own CA: put it in the trust of Vinaire's pod if your Keycloak, collector or registry uses it (a registered cluster carries its CA in its own entry).
- DNS for the Kubernetes API (`kubernetes.default.svc`) and for your identity provider.
- A Prometheus that can reach the metrics port, if you use the alerts (`metrics.prometheusRule`).

## Rendering the chart offline

`helm template` without a cluster knows no APIs. With `groupRoles.enabled` the chart decides about its `ValidatingAdmissionPolicy` by the API list, so an offline render in `auto` mode skips it. **`helm template` warns about nothing** (it does not print NOTES.txt); NOTES.txt warns only on `helm install` / `helm upgrade`, and after the install Settings → Security does (`inst-grouproles-no-policy`). Give the render the API, or set `groupRoles.admissionPolicy=true` so it fails instead:

```bash
helm template vinaire charts/vinaire -n vinaire --set groupRoles.enabled=true --set keycloak.serviceAccountSignIn.enabled=true --api-versions admissionregistration.k8s.io/v1/ValidatingAdmissionPolicy
```

Other tools that render the chart:

- **Kustomize `helmCharts`** — the entry has an `apiVersions` list, passed to Helm as `--api-versions` (checked in Kustomize's source, `api/types/helmchartargs.go`):

  ```yaml
  helmCharts:
    - name: vinaire
      releaseName: vinaire
      namespace: vinaire
      apiVersions:
        - admissionregistration.k8s.io/v1/ValidatingAdmissionPolicy
      valuesInline:
        groupRoles: {enabled: true}
        keycloak: {serviceAccountSignIn: {enabled: true}}
  ```

- **Argo CD** — by default it renders with the target cluster's API versions (its Helm source can override them with `apiVersions`), so nothing needs to be passed.
- **Flux `HelmRelease`** — helm-controller runs Helm against the cluster, so the cluster's own API list is used and no flag is needed. Not verified: the exact place in helm-controller where the API list is read.

## Not verified

A full install in a network with no route to the internet, and what each optional feature shows when its host is unreachable (the code returns an error for it; the page text was not reviewed for every case).
