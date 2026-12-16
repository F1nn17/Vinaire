# Versions, fixes and support

**English** · [Русский](./support-policy.ru.md)

This is what the project commits to, written down so an installation can plan. It is the policy of a small project, not a vendor's SLA.

- **Versions**: `MAJOR.MINOR.PATCH`. A minor release adds things and may change a default (the upgrade notes in the README say so, one section per release); a patch release only fixes.
  The chart's version and the image's version are the same number.
- **What gets fixes**: the **latest minor release** receives security and bug fixes. Older releases are not patched: upgrade (every release is an upgrade note in the README and an entry in the changelog).
- **Security reports**: privately, see [SECURITY.md](../SECURITY.md). Reports are acknowledged and handled in the order of their impact; no time is promised that a one-person project cannot keep.
- **Every release is verifiable**: image and chart are signed (cosign, keyless), carry an SBOM and a provenance attestation; `scripts/verify-release.sh <version>` checks them (a recent cosign, v3, is needed).
  A release is cut only from a commit that passed the full verification run (see [releasing](./releasing.md)).
- **Upgrades**: `helm upgrade` from the previous release is the supported path; the CI runs an upgrade with `--reuse-values` from the previous chart. A change that needs the operator to do something is in the README's "Upgrading to x.y.z" note.
- **Deprecation**: a setting is kept working for at least one minor release after the note that replaces it; removals are named in the changelog's `Removed`/`Changed` section.
- **What is not promised**: a response time, backports to old minors, support for a Kubernetes version older than the one CI runs against, or behaviour of a configuration that is not in the chart's documented values.
