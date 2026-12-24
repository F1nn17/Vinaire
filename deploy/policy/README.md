# Example admission policy: only the signed Vinaire image

[`kyverno-vinaire-image.yaml`](./kyverno-vinaire-image.yaml) is a [Kyverno](https://kyverno.io/) `ImageValidatingPolicy`. In the
namespace `vinaire` it admits a pod only if every container's image is `ghcr.io/f1nn17/vinaire` **and** carries a cosign signature
made by this repository's Release workflow (run from `main` or from a version tag). The tag is replaced by the verified digest.

It is an example, not part of the chart: Vinaire does not install an admission controller.

Before applying it:

- Install Kyverno (the policy was checked with the version pinned as `KYVERNO_VERSION` in
  [`.github/tool-versions.env`](../../.github/tool-versions.env); older releases don't have this kind).
- Change the namespace in `namespaceSelector` if Vinaire is installed elsewhere. Everything that runs in that namespace must be
  Vinaire: a sidecar, a Redis or a Keycloak next to it would be refused.
- A mirrored or air-gapped registry: change the image name in the two `validations`, and make sure the signatures were copied too
  (`cosign copy`). The cluster must reach Sigstore's transparency log (`rekor.sigstore.dev`) and its trust root; a cluster with no
  way out needs its own trust configuration, which this example does not cover.
- The policy fails closed (`failurePolicy: Fail`): while Kyverno or Sigstore is unreachable, new Vinaire pods are not admitted.
  To try it without blocking anything, set `validationActions: [Audit]`.

```bash
kubectl apply -f deploy/policy/kyverno-vinaire-image.yaml
```

Checked by [`scripts/e2e-image-policy.sh`](../../scripts/e2e-image-policy.sh) (the `Image policy` workflow, weekly): the released
image is admitted; an unsigned copy of it, another image, and the signed image under another expected signer are refused.
