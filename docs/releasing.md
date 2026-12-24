# Releasing

[По-русски](./releasing.ru.md)

A release is one version number that appears in three places and has to agree: the chart's `version`
and `appVersion` (`charts/vinaire/Chart.yaml`), a `## [x.y.z]` section of `CHANGELOG.md`, and the git tag
`vx.y.z`. The **Release** workflow (`.github/workflows/release.yml`) checks that they agree, builds the image,
pushes it and the chart to GitHub's registry, signs both with cosign (keyless), attaches an SBOM and a
provenance attestation, and creates the tag and the GitHub Release — all in one run, so there is nothing to
forget and no tag to push by hand.

## Making a release

1. **Prepare** — on a branch, run the script with the new version:

   ```bash
   git switch -c release/v1.0.1
   scripts/release-prepare.sh 1.0.1
   git commit -am "release: v1.0.1"
   git push -u origin release/v1.0.1
   ```

   It sets `version` and `appVersion` in the chart and turns `## [Unreleased]` of the changelog into
   `## [1.0.1] - <today>` (with a fresh empty `[Unreleased]` above it), and moves the version named in the README's
   install and verify commands (`README.md`, `README.ru.md`; not for a pre-release) to the one being cut. It refuses an empty
   `[Unreleased]` — there would be nothing to release.
2. **Review and merge** the pull request. The checks (CI, Security) must pass; `main` is protected.
3. **Verify the merge commit in full** — Actions → **CI** → *Run workflow*, branch `main`, `sha` = the full 40-character id of
   the commit at the head of `main` (`git rev-parse origin/main`); or
   `gh workflow run ci.yml --ref main -f sha=$(git rev-parse origin/main)`. This runs what a push to `main` skips — integration +
   e2e on k3d, the Keycloak browser test, the Helm upgrade from earlier releases and both HA chaos drills — and ends with one job,
   **Full verification passed**, that succeeds only if every one of them did. It takes roughly half an hour.
4. **Release** — Actions → **Release** → *Run workflow*, branch `main`, version `1.0.1`; or
   `gh workflow run release.yml --ref main -f version=1.0.1`. Do not merge anything else into `main` between steps 3 and 4: the
   evidence belongs to one commit, and the release is of the head of `main`.

The workflow refuses to run from any other branch, for a version that is not the chart's, for a version
without a changelog section, and for a tag that already exists (a released version is never replaced). The
release notes are the changelog section, and a version with a suffix (`1.1.0-rc.1`) is published as a
pre-release.

**The gate.** Before anything is built, the first job (`gate`) checks that the commit being released is reachable from
`main` and that the **Security** and **CI** workflows have concluded `success` for exactly that commit (their runs on the push
to `main`; jobs that only run on pull requests were green on the merged PR). A run still in progress is waited for, up to 30
minutes; a missing run, a failure or a timeout stops the release before anything is published (fail closed). So after merging
the release pull request, **wait for Security and CI on `main` to finish** (or just start the release — it waits, but a red
check fails it and you must fix `main` and run it again). There is no input to skip the gate; an emergency release is a fix on
`main` first. A tag pushed by hand is held to the same rules.

**Full verification (the second half of the gate).** The push runs above prove little about the merge commit itself, because the
the expensive CI jobs run on pull requests only. So, by default, the gate also requires a **manual run of `ci.yml` for exactly
this commit** (step 3): `.github/scripts/verify-gate.sh` finds it through the API by workflow and `head_sha`, takes the newest such
run, and requires the run *and* its job **Full verification passed** to be `completed`/`success`. A run still going is waited for
(up to 30 minutes); no run for this commit (a run for another commit never counts), a run that failed, was cancelled or skipped, a
missing or skipped summary job, or the timeout fails the release with a message that says which — start the run for that commit
first. The run itself refuses a `sha` that is not the head of the branch it was started on or is not reachable from `main`
(`guard` job) — which is why it is started on `main` and not from a side branch.

**`fullVerification=false`** (a checkbox of the Release workflow, `-f fullVerification=false` on the CLI) skips only this second
half. It is an explicit, logged exception: the gate prints a `::warning::`, the run's summary says so, and the GitHub Release's
notes carry the line *Published without full verification*. Everything else (commit on `main`, Security and CI green, Trivy,
signing) still applies. A tag pushed by hand has no such input and is always held to full verification.

**What the release job does with the image.** It is built **once** into the local Docker daemon and scanned with Trivy
(fixable HIGH/CRITICAL fail the release) **before** anything is pushed; `docker push` then pushes that same image, and its
digest is read from the registry's answer **once** and used for the signature, the CycloneDX SBOM, the attestations and the
release notes. A step then runs `cosign verify` and `cosign verify-attestation --type cyclonedx` against that digest (and
`cosign verify` for the chart) with the signer's identity pinned **exactly** to this workflow file at the ref it runs from
(`https://github.com/<owner>/<repo>/.github/workflows/release.yml@refs/heads/main`) and GitHub's OIDC issuer — if a signature or
attestation does not verify, the release fails before the GitHub Release and the tag are created. (A locally loaded build cannot
carry BuildKit's own SBOM/provenance attestations; the signed SBOM and GitHub's build-provenance attestation cover the pushed digest.)

Why one workflow instead of "tag, and a tag starts the release": a tag created by the default
`GITHUB_TOKEN` does **not** start other workflows. Creating the tag in the release workflow itself needs no
extra token or GitHub App. Pushing a `v*` tag by hand still works and does the same.

## What guards the version

- **The chart's defaults and `--reuse-values`.** Helm replaces the new chart's defaults with the old release's values when an
  upgrade uses `--reuse-values`, so every template first fills in the keys that are *absent* from the release's values
  (`vinaire.defaults`, from `charts/vinaire/files/defaults.yaml`). That file is an exact copy of `values.yaml`: **when you change
  `values.yaml`, copy it** (`cp charts/vinaire/values.yaml charts/vinaire/files/defaults.yaml`); a test fails if they differ.
  The `chart-upgrade` job of CI installs the oldest and the latest earlier release and upgrades each with `--reuse-values`.
- **The tools CI installs** (k3d, Helm, govulncheck, gosec) are pinned in `.github/tool-versions.env`, k3d and Helm with the
  sha256 of the binary; to update one, change the version (and the hash) there — see the file's header.

## CI evidence attached to a release

The gate also collects what the required jobs concluded for the released commit (CI and Security on the push to `main`, the
full-verification run, CodeQL when it ran), the coverage measured there and the commit id, **before anything is built**
([`ci-evidence.sh`](../.github/scripts/ci-evidence.sh)); a required job that did not succeed, a missing run or missing coverage
stops the release. The publishing job signs that archive with the same keyless identity, verifies it and attaches it to the
GitHub Release. The coverage is the `coverage` artifact of the CI run, kept 90 days: to release an older commit, run CI for it again.

```bash
cosign verify-blob vinaire-<version>-ci-evidence.tar.gz \
  --bundle vinaire-<version>-ci-evidence.tar.gz.sigstore.json \
  --certificate-identity https://github.com/F1nn17/Vinaire/.github/workflows/release.yml@refs/heads/main \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

`scripts/verify-release.sh` does this and also checks that the commit named in the archive is the commit of the tag.

The same steps without a release: `release-rehearsal.yml` (on a pull request that touches it or `ci-evidence.sh`, or by hand)
collects the evidence of a commit on `main`, signs and verifies it, and checks that a changed archive and its own signature are
refused. It has no right to publish anything.

## Coverage, mutation tests and the weekly report

- **Coverage** (`coverage` job of CI): Go statements, the lines of `frontend/src/lib` and, as a figure of their own, the lines of
  the screens that the component tests run (`src/app` and `src/components`) must not fall more than 0.5 points below
  `.github/coverage-baseline.json`. The security packages (`api`, `authn`, `clusters`, `gitops`, `oidcbroker`, `stream`) each have
  their own minimum there; the job prints a table per package. When a number rises, raise the baseline
  (`node frontend/scripts/coverage.mjs go|frontend|screens <report> --update`) with the value **CI** printed; a run on another
  machine gives slightly different numbers.
- **Mutation tests** (`mutation.yml`, weekly) for `authn`, `oidcbroker`, `stream` and `provision`; each package's minimum efficacy is
  in `.github/mutation-thresholds.env` (a measured run minus 2), which also lists the surviving mutants of `authn` and
  `oidcbroker` that cannot be killed, and why. It is not part of the release gate.
- **[ci-status.md](./ci-status.md)** is rewritten weekly by `ci-status.yml`, which opens a pull request. That needs *Allow GitHub
  Actions to create and approve pull requests* (Settings → Actions → General).

## Checking a release

```bash
scripts/verify-release.sh <version>             # signatures of image, chart and CI evidence, SBOM, the chart renders
scripts/verify-release.sh <version> --install   # ... and installs it into a throwaway namespace
```

A release made before the CI evidence was attached is checked with `--without-evidence`; the script then says that the evidence
was not verified.

## The first release (1.0.0) — checklist for opening the repository

Done in the repository already: the version is `1.0.0` everywhere, the changelog has its `[1.0.0]` section, the
release workflow, the verification script, `SECURITY.md` and `CONTRIBUTING.md`, the README, a full-history secret
scan (gitleaks: no findings) and a Go module path that matches the repository (`github.com/f1nn17/vinaire`).

On GitHub, in this order:

1. **Protect `main`** — Settings → Rules → Rulesets → new branch ruleset on `main`: require a pull request,
   require the status checks (the jobs of *CI* and *Security*), block force pushes and deletion.
2. **Allow the workflow to write packages** — Settings → Actions → General → Workflow permissions: *Read and write*
   (the release job also asks for `packages: write` itself).
3. **Make the repository public** — Settings → General → Danger zone → *Change visibility*. Turn on *Private
   vulnerability reporting* (Settings → Code security) — `SECURITY.md` points people to it.
4. **Release** — run the workflow as above with version `1.0.0`. (The first run creates the tag `v1.0.0`.)
5. **Make the packages public** — ghcr.io packages start private: your profile → Packages → `vinaire` and
   `charts/vinaire` → Package settings → *Change visibility* → Public. Until then, nobody else can pull them.
6. **Verify from a clean machine** — `scripts/verify-release.sh 1.0.0 --install --without-evidence` (or the README's quick start on a
   throwaway cluster).
7. Optionally: add a repository description and topics (`kubernetes`, `k3s`, `dashboard`, `helm`), and pin the
   release.
