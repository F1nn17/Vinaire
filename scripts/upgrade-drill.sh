#!/usr/bin/env bash
# Upgrade and rollback of a RUNNING installation (Roadmap Phase 141; the chart-upgrade job of CI only checks that the objects can
# be upgraded). For each of the three latest releases: install the released image and chart with two replicas and the sessions in a
# Secret, sign in, add a managed cluster, save group rules (where the release has them); upgrade to this checkout; check that the
# same cookie still works, the cluster is in the list and the rules are the same; `helm rollback` to the old release and check
# again; upgrade once more and check that the rules are still there.
#
#   CLUSTER=vinaire-up IMAGE_REPO=vinaire IMAGE_TAG=ci [REMOTE_CLUSTER=vinaire-up-remote] scripts/upgrade-drill.sh [tag...]
#
# CLUSTER is a k3d cluster that already has the image of this checkout; REMOTE_CLUSTER a second k3d cluster on the same docker
# network (without it the cluster checks are skipped, unless REQUIRE_REMOTE=true). The released images are pulled from ghcr.io.
# Needs: kubectl, helm, curl, jq, git with the release tags.
set -uo pipefail
here="$(cd "$(dirname "$0")" && pwd)"
# shellcheck source=drill-lib.sh
. "$here/drill-lib.sh"
CLUSTER="${CLUSTER:?set CLUSTER to the name of the k3d cluster}"
REMOTE_CLUSTER="${REMOTE_CLUSTER:-}"
CTX="k3d-$CLUSTER"
IMAGE_REPO="${IMAGE_REPO:-vinaire}"
IMAGE_TAG="${IMAGE_TAG:-ci}"
OLD_REPO="${OLD_REPO:-ghcr.io/f1nn17/vinaire}"
P=18401
TMP=$(mktemp -d)
command -v cygpath > /dev/null 2>&1 && TMP=$(cygpath -m "$TMP")
trap 'stop_forwards; rm -rf "$TMP"' EXIT
[ "${REQUIRE_REMOTE:-}" = true ] && [ -z "$REMOTE_CLUSTER" ] && die "REQUIRE_REMOTE is set and there is no REMOTE_CLUSTER"

if [ "$#" -gt 0 ]; then TAGS="$*"; else
  # the three latest releases (no pre-releases)
  TAGS=$(git -C "$here/.." tag -l 'v[0-9]*' --sort=v:refname | grep -v -- '-' | tail -3 | tr '\n' ' ')
fi
[ -n "$TAGS" ] || die "no release tags (fetch them: git fetch --tags)"
echo "upgrading from: $TAGS"

RULES='{"rules":[{"group":"ops","role":"reader"},{"group":"devs","role":"viewer","namespaces":["default"]}]}'
k() { kubectl --context "$CTX" "$@"; }
h() { helm --kube-context "$CTX" "$@"; }

for tag in $TAGS; do
  ver=${tag#v}
  NS="up-${ver//./-}"
  REL="up-${ver//./-}"
  DEPLOY="$REL-vinaire"
  say "from $tag"
  rm -rf "$TMP/chart"; mkdir -p "$TMP/chart"
  git -C "$here/.." archive "$tag" charts/vinaire | tar -x -C "$TMP/chart" || die "git archive $tag"
  has_groups=no; grep -q '^groupRoles:' "$TMP/chart/charts/vinaire/values.yaml" && has_groups=yes
  docker pull -q "$OLD_REPO:$ver" > /dev/null || die "cannot pull $OLD_REPO:$ver"
  load_image "$OLD_REPO:$ver" "$CLUSTER" || die "import $ver"
  cat > "$TMP/values.yaml" <<YAML
replicaCount: 2
authMode: token
cookie: {secure: false}
sessions: {store: secret}
extraEnv: [{name: SESSION_TOKEN_ALL_CLUSTERS, value: "true"}]
image: {repository: $OLD_REPO, tag: "$ver", pullPolicy: IfNotPresent}
YAML
  [ $has_groups = yes ] && printf 'groupRoles: {enabled: true}\n' >> "$TMP/values.yaml"
  rollout() {
    k -n "$NS" rollout status "deploy/$DEPLOY" --timeout=240s > /dev/null 2>&1 \
      || { k -n "$NS" get pods; k -n "$NS" logs "deploy/$DEPLOY" --tail=30; die "$1: the rollout did not finish"; }
    # the old pods are gone, so that the port-forward below reaches the new version
    wait_status 2 120 sh -c "kubectl --context $CTX -n $NS get pods -l app.kubernetes.io/instance=$REL --no-headers 2>/dev/null | grep -c ." > /dev/null
    stop_forwards
    pf "$CTX" "$NS" "deploy/$DEPLOY" $P 8080 || die "$1: port-forward"
  }
  version_of() { k -n "$NS" get deploy "$DEPLOY" -o jsonpath='{.spec.template.spec.containers[0].image}'; }
  h install "$REL" "$TMP/chart/charts/vinaire" -n "$NS" --create-namespace -f "$TMP/values.yaml" --wait --timeout 300s > "$TMP/helm.log" 2>&1 \
    || { cat "$TMP/helm.log"; k -n "$NS" logs "deploy/$DEPLOY" --tail=30; die "install $tag"; }
  rollout "install $tag"
  TOKEN=$(admin_token "$CTX" "$NS" drill-admin)
  OLD_COOKIE=$(login $P "$TOKEN"); [ -n "$OLD_COOKIE" ] || die "sign-in on $tag failed"
  check "signed in on $tag" 200 "$(me $P "$OLD_COOKIE")"
  clusters() { body_of $P "$1" GET /api/v1/clusters | jq -r '.. | objects | .name? // empty' | tr -d '\r' | sort | tr '\n' ' '; }
  if [ -n "$REMOTE_CLUSTER" ]; then
    REMOTE_TOKEN=$(admin_token "k3d-$REMOTE_CLUSTER" default "drill-$NS")
    check "a managed cluster is added on $tag" 200 "$(add_cluster $P "$OLD_COOKIE" managed "$REMOTE_CLUSTER" "k3d-$CLUSTER" "$REMOTE_TOKEN")"
  else
    echo "   (no REMOTE_CLUSTER: the cluster checks are skipped)"
  fi
  CLUSTERS_BEFORE=$(clusters "$OLD_COOKIE")
  rules() { body_of $P "$1" GET /api/v1/auth/group-roles | jq -cS '.rules' | tr -d '\r'; }
  put_rules() { status_of $P "$1" PUT /api/v1/auth/group-roles -H 'Content-Type: application/json' -d "$RULES"; }
  if [ $has_groups = yes ]; then
    check "group rules are saved on $tag" 200 "$(put_rules "$OLD_COOKIE")"
    RULES_BEFORE=$(rules "$OLD_COOKIE")
  fi

  say "from $tag: upgrade to this checkout"
  h upgrade "$REL" "$here/../charts/vinaire" -n "$NS" --reuse-values \
    --set image.repository="$IMAGE_REPO" --set image.tag="$IMAGE_TAG" --set image.pullPolicy=Never --set groupRoles.enabled=true \
    --wait --timeout 300s > "$TMP/helm.log" 2>&1 || { cat "$TMP/helm.log"; die "upgrade from $tag"; }
  rollout "upgrade from $tag"
  check "the new image runs" "$IMAGE_REPO:$IMAGE_TAG" "$(version_of)"
  check "the session of $tag still works after the upgrade" 200 "$(wait_status 200 30 me $P "$OLD_COOKIE")"
  check "the registry is the same" "$CLUSTERS_BEFORE" "$(clusters "$OLD_COOKIE")"
  if [ $has_groups = yes ]; then
    check "the group rules are the same" "$RULES_BEFORE" "$(rules "$OLD_COOKIE")"
  else
    check "group rules can be saved after the upgrade" 200 "$(put_rules "$OLD_COOKIE")"
    RULES_BEFORE=$(rules "$OLD_COOKIE")
  fi
  NEW_COOKIE=$(login $P "$TOKEN"); [ -n "$NEW_COOKIE" ] || bad "no sign-in after the upgrade"

  say "from $tag: helm rollback to it"
  h rollback "$REL" 1 -n "$NS" --wait --timeout 300s > "$TMP/helm.log" 2>&1 || { cat "$TMP/helm.log"; die "rollback to $tag"; }
  rollout "rollback to $tag"
  check "the old image runs again" "$OLD_REPO:$ver" "$(version_of)"
  check "the session of $tag works after the rollback" 200 "$(wait_status 200 30 me $P "$OLD_COOKIE")"
  check "a session made by the new version works on $tag" 200 "$(wait_status 200 30 me $P "$NEW_COOKIE")"
  check "the registry is the same" "$CLUSTERS_BEFORE" "$(clusters "$OLD_COOKIE")"
  if [ $has_groups = yes ]; then
    check "$tag reads the group rules" "$RULES_BEFORE" "$(rules "$OLD_COOKIE")"
  fi
  check "the sealed group rules are still in the Secret" yes "$([ -n "$(k -n "$NS" get secret vinaire-clusters -o jsonpath='{.data.doc-group-roles}')" ] && echo yes || echo no)"

  say "from $tag: upgrade again"
  h upgrade "$REL" "$here/../charts/vinaire" -n "$NS" --reuse-values \
    --set image.repository="$IMAGE_REPO" --set image.tag="$IMAGE_TAG" --set image.pullPolicy=Never --set groupRoles.enabled=true \
    --wait --timeout 300s > "$TMP/helm.log" 2>&1 || { cat "$TMP/helm.log"; die "second upgrade from $tag"; }
  rollout "second upgrade from $tag"
  check "the session still works" 200 "$(wait_status 200 30 me $P "$OLD_COOKIE")"
  check "the group rules survived the round trip" "$RULES_BEFORE" "$(rules "$OLD_COOKIE")"

  stop_forwards
  h uninstall "$REL" -n "$NS" > /dev/null 2>&1
  k delete clusterrolebinding "drill-$NS-drill-admin" --ignore-not-found > /dev/null 2>&1
  [ -n "$REMOTE_CLUSTER" ] && kubectl --context "k3d-$REMOTE_CLUSTER" delete clusterrolebinding "drill-default-drill-$NS" --ignore-not-found > /dev/null 2>&1
  k delete namespace "$NS" --wait=false > /dev/null 2>&1
done
finish
