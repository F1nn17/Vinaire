#!/usr/bin/env bash
# The example admission policy (deploy/policy) against a real cluster (Roadmap Phase 137): a NEW disposable k3d cluster with
# Kyverno, and pods created with --dry-run=server (admission runs, nothing is started):
#   * the released, signed image is admitted and pinned to its digest;
#   * an unsigned copy of the very same image, in a registry made for this test, is refused - by a copy of the policy that
#     differs only in the image name, so it is the SIGNATURE that refuses it;
#   * another image is refused;
#   * the signed image is refused when the policy expects another signer (the identity is really checked).
# Needs the internet: the image and its signature on ghcr.io, and Sigstore.
#
#   scripts/e2e-image-policy.sh [version]      default: the newest v* tag of this checkout
# Needs: k3d, kubectl, docker, curl, sha256sum, git. K3D_CLUSTER names the cluster (default e2e-policy).
set -uo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
. "$ROOT/.github/tool-versions.env"
KYVERNO_VERSION=$(printf %s "$KYVERNO_VERSION" | tr -d '\r')
KYVERNO_SHA256_INSTALL=$(printf %s "$KYVERNO_SHA256_INSTALL" | tr -d '\r')
CLUSTER="${K3D_CLUSTER:-e2e-policy}"
CTX="k3d-$CLUSTER"
REG="$CLUSTER-registry"
REG_IMAGE="registry:2.8.3@sha256:a3d8aaa63ed8681a604f1dea0aa03f100d5895b6a58ace528858a7b332415373"
REG_PORT="${REG_PORT:-15137}"
IMAGE=ghcr.io/f1nn17/vinaire
VERSION="${1:-$(git -C "$ROOT" tag -l 'v[0-9]*' --sort=-v:refname | grep -v -- - | head -1 | sed 's/^v//')}"
WORK=$(mktemp -d)
fails=0

k() { kubectl --context "$CTX" "$@"; }
die() { echo "FAIL: $*"; exit 1; }
ok()  { printf '   ok   %s\n' "$*"; }
bad() { printf '   FAIL %s\n' "$*"; fails=$((fails+1)); }

cleanup() {
  docker rm -f "$REG" > /dev/null 2>&1
  docker rmi "localhost:$REG_PORT/vinaire:unsigned" > /dev/null 2>&1
  k3d cluster delete "$CLUSTER" > /dev/null 2>&1
  rm -rf "$WORK"
}
trap cleanup EXIT
[ -n "$VERSION" ] || die "no version: pass one, or fetch the tags"
docker rm -f "$REG" > /dev/null 2>&1
k3d cluster delete "$CLUSTER" > /dev/null 2>&1

echo "== a cluster with Kyverno $KYVERNO_VERSION"
curl -fsSL --retry 5 --retry-all-errors -o "$WORK/kyverno.yaml" \
  "https://github.com/kyverno/kyverno/releases/download/v$KYVERNO_VERSION/install.yaml" || die "no Kyverno manifest"
echo "$KYVERNO_SHA256_INSTALL  $WORK/kyverno.yaml" | sha256sum -c - > /dev/null || die "the Kyverno manifest does not match the pinned sha256"
k3d cluster create "$CLUSTER" --agents 0 --no-lb --wait --timeout 180s --kubeconfig-switch-context=false > /dev/null || die "no cluster"
for _ in $(seq 1 60); do k get --raw /readyz > /dev/null 2>&1 && break; sleep 2; done
apply_input() { local f="$1"; command -v cygpath > /dev/null 2>&1 && f=$(cygpath -m "$f"); printf %s "$f"; }
k apply --server-side -f "$(apply_input "$WORK/kyverno.yaml")" > /dev/null || die "Kyverno did not apply"
k -n kyverno rollout status deployment/kyverno-admission-controller --timeout=240s || { k -n kyverno get pods; die "Kyverno did not start"; }
k create namespace vinaire > /dev/null

echo "== an unsigned copy of $IMAGE:$VERSION"
docker run -d --name "$REG" --network "k3d-$CLUSTER" -p "127.0.0.1:$REG_PORT:5000" "$REG_IMAGE" > /dev/null || die "no registry"
REG_IP=$(docker inspect "$REG" -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}')
docker pull -q "$IMAGE:$VERSION" > /dev/null || die "could not pull $IMAGE:$VERSION"
docker tag "$IMAGE:$VERSION" "localhost:$REG_PORT/vinaire:unsigned"
docker push -q "localhost:$REG_PORT/vinaire:unsigned" > /dev/null || die "could not push the unsigned copy"

POLICY="$ROOT/deploy/policy/kyverno-vinaire-image.yaml"
use() { # use <sed expression...> : replace the policy with a variant of the example
  k delete imagevalidatingpolicy --all > /dev/null 2>&1
  sed "$@" "$POLICY" > "$WORK/policy.yaml"
  k apply -f "$(apply_input "$WORK/policy.yaml")" > /dev/null || die "the policy did not apply"
  for _ in $(seq 1 60); do
    k get validatingwebhookconfigurations -o yaml | grep -q "vinaire-signed-image\|/ivpol" && break; sleep 2
  done
  sleep 10
}
try() { # try <image> → the admission's answer
  k -n vinaire run policy-probe --image="$1" --dry-run=server -o jsonpath='{.spec.containers[0].image}' 2>&1
}
expect_admitted() { # expect_admitted <what> <image>
  local out
  for _ in 1 2 3; do out=$(try "$2") && break; sleep 10; done
  case "$out" in
    *"@sha256:"*) ok "$1 is admitted as $out" ;;
    *) bad "$1 should be admitted with its digest: $out" ;;
  esac
}
expect_refused() { # expect_refused <what> <image> <text the refusal must carry>
  local out
  if out=$(try "$2"); then bad "$1 was admitted: $out"; return; fi
  if printf '%s' "$out" | grep -qi -- "$3"; then ok "$1 is refused: $(printf '%s' "$out" | tail -1 | cut -c1-220)"
  else bad "$1 was refused, but not for '$3': $out"; fi
}

echo "== the policy as shipped"
use -e 's/^/&/'
expect_admitted "the signed image $VERSION" "$IMAGE:$VERSION"
expect_refused "another image" "nginx:1.29-alpine" "may run in"

echo "== the same policy looking at the test registry"
use -e "s#ghcr.io/f1nn17/vinaire#$REG_IP:5000/vinaire#g" -e 's#^  failurePolicy: Fail#  failurePolicy: Fail\n  credentials:\n    allowInsecureRegistry: true#'
expect_refused "the unsigned copy" "$REG_IP:5000/vinaire:unsigned" "not signed"

echo "== the same policy expecting another signer"
use -e 's#F1nn17/Vinaire/#someone-else/Vinaire/#'
expect_refused "the signed image under another identity" "$IMAGE:$VERSION" "not signed"

[ "$fails" = 0 ] || { echo "== kyverno"; k -n kyverno logs deployment/kyverno-admission-controller --tail=60; exit 1; }
echo "all checks passed"
