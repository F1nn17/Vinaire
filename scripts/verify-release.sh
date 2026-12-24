#!/usr/bin/env bash
# Verify a published release (Roadmap Phase 65): the signatures of the image and of the Helm chart, the
# signature of the CI evidence archive and that the commit named inside it is the commit of the tag
# (Roadmap Phase 143), and that the chart installs. Needs cosign, helm, curl, git, tar and jq and (for
# the install check) kubectl pointing at a throwaway cluster.
#
#   scripts/verify-release.sh 1.0.0                 # signatures + `helm template`
#   scripts/verify-release.sh 1.0.0 --install       # ... and a real install into a namespace, removed afterwards
#   scripts/verify-release.sh 1.9.0 --without-evidence   # a release made before CI evidence was attached:
#                                                        # everything else is checked, the evidence is NOT
#
# Override the repository with REPO=owner/name (default F1nn17/Vinaire).
set -euo pipefail

usage="usage: $0 <version> [--install] [--without-evidence]"
version="${1:-}"
install=false
evidence=true
if [ -z "$version" ]; then echo "$usage" >&2; exit 2; fi
shift
for flag in "$@"; do
  case "$flag" in
    --install) install=true ;;
    --without-evidence) evidence=false ;;
    *) echo "$usage" >&2; exit 2 ;;
  esac
done

repo="${REPO:-F1nn17/Vinaire}"
owner="${repo%%/*}"
owner_lc="$(echo "$owner" | tr '[:upper:]' '[:lower:]')"
name_lc="$(echo "${repo##*/}" | tr '[:upper:]' '[:lower:]')"
image="ghcr.io/${owner_lc}/${name_lc}:${version}"
chart="oci://ghcr.io/${owner_lc}/charts/vinaire"
identity="https://github.com/${repo}/\.github/workflows/release\.yml@.*"
issuer="https://token.actions.githubusercontent.com"

tools="cosign helm"
if $evidence; then tools="$tools curl git tar jq"; fi
for tool in $tools; do
  command -v "$tool" >/dev/null || { echo "$tool is needed" >&2; exit 1; }
done

echo "== image signature: $image"
cosign verify "$image" --certificate-identity-regexp "$identity" --certificate-oidc-issuer "$issuer" >/dev/null
echo "   ok"

echo "== image SBOM attestation"
cosign verify-attestation "$image" --type cyclonedx \
  --certificate-identity-regexp "$identity" --certificate-oidc-issuer "$issuer" >/dev/null
echo "   ok"

echo "== chart signature: $chart:$version"
digest=$(helm pull "$chart" --version "$version" --destination /tmp 2>&1 | sed -n 's/^Digest: //p')
if [ -z "$digest" ]; then echo "   could not read the chart digest" >&2; exit 1; fi
cosign verify "${chart#oci://}@${digest}" --certificate-identity-regexp "$identity" --certificate-oidc-issuer "$issuer" >/dev/null
echo "   ok ($digest)"

echo "== the chart renders and points at the signed image"
rendered=$(helm template vinaire "$chart" --version "$version" --namespace vinaire)
echo "$rendered" | grep -q "image: .*${name_lc}:${version}" \
  || { echo "   the chart does not use ${image}" >&2; exit 1; }
echo "   ok"

if $evidence; then
  file="vinaire-${version}-ci-evidence.tar.gz"
  echo "== CI evidence: $file"
  work=$(mktemp -d)
  # relative names inside $work: tar reads "C:/..." as a remote host. set -e again: a subshell followed by || loses it
  set +e
  (
    set -e
    cd "$work"
    for f in "$file" "$file.sigstore.json"; do
      curl -fsSL --proto '=https' -o "$f" "https://github.com/${repo}/releases/download/v${version}/$f" \
        || { echo "   release v${version} has no $f (a release made before the evidence was attached: --without-evidence)" >&2; exit 1; }
    done
    cosign verify-blob "$file" --bundle "$file.sigstore.json" \
      --certificate-identity-regexp "^https://github\.com/${repo}/\.github/workflows/release\.yml@refs/(heads/main|tags/v[^/]+)\$" \
      --certificate-oidc-issuer "$issuer" > /dev/null
    echo "   signature ok"
    # the peeled line (^{}) is the commit of an annotated tag; a lightweight tag has only the other one
    tagsha=$(git ls-remote "https://github.com/${repo}.git" "refs/tags/v${version}" "refs/tags/v${version}^{}" \
      | awk '{ if ($2 ~ /\^\{\}$/) peeled = $1; else plain = $1 } END { print (peeled != "" ? peeled : plain) }')
    [ -n "$tagsha" ] || { echo "   there is no tag v${version}" >&2; exit 1; }
    tar -xzf "$file" ci-evidence/SHA ci-evidence/results.json
    sha=$(tr -d '\r\n' < ci-evidence/SHA)
    commit=$(jq -r .commit ci-evidence/results.json | tr -d '\r')
    { [ "$sha" = "$tagsha" ] && [ "$commit" = "$tagsha" ]; } \
      || { echo "   the evidence is for commit $sha (results.json: $commit), the tag v${version} is $tagsha" >&2; exit 1; }
    echo "   ok (commit $tagsha, full verification: $(jq -r .fullVerification ci-evidence/results.json | tr -d '\r'))"
  )
  rc=$?
  set -e
  rm -rf "$work"
  [ "$rc" = 0 ] || exit 1
else
  echo "== CI evidence: NOT verified (--without-evidence)"
fi

if $install; then
  ns="vinaire-verify-$$"
  echo "== installing into namespace $ns (removed afterwards)"
  trap 'helm uninstall vinaire -n "$ns" >/dev/null 2>&1 || true; kubectl delete ns "$ns" --wait=false >/dev/null 2>&1 || true' EXIT
  helm install vinaire "$chart" --version "$version" --namespace "$ns" --create-namespace --wait --timeout 3m
  kubectl -n "$ns" get pods
  echo "   ok"
fi

echo "release $version verified"
