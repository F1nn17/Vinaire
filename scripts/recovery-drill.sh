#!/usr/bin/env bash
# Recovery from the loss of the cluster Vinaire runs in (Roadmap Phase 141; docs/key-backup.md).
#
# It creates a k3d cluster for Vinaire and a second one that Vinaire manages, adds the second to Vinaire's registry, sets up a
# native GitOps source that applies to it from a git server over https (a private CA), backs up the two Secrets
# (vinaire-clusters and vinaire-clusters-key), DELETES Vinaire's cluster, creates a new one, restores the Secrets before the
# install and checks: sign-in, the list of clusters, the GitOps source syncing a NEW commit to the managed cluster. The time of
# each step is printed and written to $RECOVERY_REPORT (and the CI job summary).
#
# A source that applies to the cluster that was lost would need a new ServiceAccount token: the restored one belonged to the old
# cluster. That is why the drill's source applies to the managed cluster.
#
#   IMAGE_REPO=vinaire IMAGE_TAG=recovery scripts/recovery-drill.sh    (the image must exist in the local Docker)
#
# Needs: docker, k3d, kubectl, helm, curl, openssl, jq, git. It creates and deletes the clusters vinaire-dr and vinaire-dr-remote.
set -uo pipefail
here="$(cd "$(dirname "$0")" && pwd)"
# shellcheck source=drill-lib.sh
. "$here/drill-lib.sh"

IMAGE_REPO="${IMAGE_REPO:-vinaire}"
IMAGE_TAG="${IMAGE_TAG:-recovery}"
GIT_IMAGE="${GIT_IMAGE:-python:3.12@sha256:6a5147c10864953ec4f0bfb231392018cf6eef451f6226a1355f8009864d4a31}"
MAIN=vinaire-dr
REMOTE=vinaire-dr-remote
NET=k3d-$MAIN
NS=vinaire
P=18301
GITC=vinaire-dr-git
REPORT="${RECOVERY_REPORT:-recovery-report.md}"
TMP=$(mktemp -d)
command -v cygpath > /dev/null 2>&1 && TMP=$(cygpath -m "$TMP")
export KUBECONFIG="$TMP/kubeconfig"
cleanup() {
  stop_forwards
  docker rm -f "$GITC" > /dev/null 2>&1
  k3d cluster delete "$MAIN" "$REMOTE" > /dev/null 2>&1
  rm -rf "$TMP"
}
trap cleanup EXIT

new_cluster() { # new_cluster <name> [extra k3d args]
  local name=$1; shift
  k3d cluster create "$name" --agents 0 --no-lb --wait --timeout 180s --kubeconfig-update-default "$@" > "$TMP/k3d-$name.log" 2>&1 || { cat "$TMP/k3d-$name.log"; die "cluster $name"; }
  load_image "$IMAGE_REPO:$IMAGE_TAG" "$name" || die "image import"
  "$here/../.github/scripts/wait-for-cluster.sh" > /dev/null 2>&1 || true
}
install_vinaire() { # install_vinaire <values file>
  helm --kube-context "k3d-$MAIN" upgrade --install vinaire "$here/../charts/vinaire" -n $NS -f "$1" --wait --timeout 240s > "$TMP/helm.log" 2>&1 \
    || { cat "$TMP/helm.log"; kubectl --context "k3d-$MAIN" -n $NS logs deploy/vinaire --tail=30; die "install failed"; }
}
sign_in() { # sets COOKIE with a new cluster-admin ServiceAccount of the current main cluster
  TOKEN=$(admin_token "k3d-$MAIN" default drill-admin)
  stop_forwards
  pf "k3d-$MAIN" $NS deploy/vinaire $P 8080 || die "port-forward"
  COOKIE=$(login $P "$TOKEN")
}
remote_cm() { kubectl --context "k3d-$REMOTE" -n drill-apps get configmap drill -o jsonpath='{.data.version}' 2>/dev/null; }

# ---- the cluster that will be lost, and the one it manages ----
say "two clusters"
docker image inspect "$IMAGE_REPO:$IMAGE_TAG" > /dev/null 2>&1 || die "build the image first: docker build -t $IMAGE_REPO:$IMAGE_TAG ."
new_cluster $MAIN
k3d cluster create $REMOTE --agents 0 --no-lb --wait --timeout 180s --network $NET --kubeconfig-update-default > "$TMP/k3d-remote.log" 2>&1 || { cat "$TMP/k3d-remote.log"; die "remote cluster"; }
kubectl --context "k3d-$REMOTE" wait --for=condition=Ready nodes --all --timeout=120s > /dev/null || die "remote not ready"

say "a git server over https with a private CA"
MSYS_NO_PATHCONV=1 openssl req -x509 -newkey rsa:2048 -nodes -days 2 -subj "/CN=drill-git-ca" -keyout "$TMP/ca.key" -out "$TMP/ca.crt" > /dev/null 2>&1
MSYS_NO_PATHCONV=1 openssl req -newkey rsa:2048 -nodes -subj "/CN=git" -keyout "$TMP/tls.key" -out "$TMP/tls.csr" > /dev/null 2>&1
mkdir -p "$TMP/work" "$TMP/srv"
git -C "$TMP/work" init -q -b main
git -C "$TMP/work" config user.email drill@example.invalid
git -C "$TMP/work" config user.name drill
commit() { # commit <version>
  printf 'apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: drill\ndata:\n  version: "%s"\n' "$1" > "$TMP/work/configmap.yaml"
  git -C "$TMP/work" add -A && git -C "$TMP/work" commit -qm "$1" || die "git commit"
}
publish() { git -C "$TMP/work" push -q -f "$TMP/srv/repo.git" main && docker cp "$TMP/srv/." "$GITC:/srv/" > /dev/null || die "publish"; }
commit v1
git init -q --bare -b main "$TMP/srv/repo.git"
git -C "$TMP/work" push -q "$TMP/srv/repo.git" main || die "push"
docker create --name "$GITC" --network $NET "$GIT_IMAGE" sh -c 'while [ ! -f /srv/tls.key ]; do sleep 1; done; git config --global --add safe.directory "*" && exec python3 /srv/git-server.py /srv /srv/tls.crt /srv/tls.key' > /dev/null || die "git container"
docker start "$GITC" > /dev/null; sleep 1
GIT_IP=$(docker inspect -f "{{(index .NetworkSettings.Networks \"$NET\").IPAddress}}" "$GITC")
[ -n "$GIT_IP" ] || { docker logs "$GITC"; die "no address for the git server"; }
printf 'subjectAltName=IP:%s\n' "$GIT_IP" > "$TMP/san.ext"
openssl x509 -req -in "$TMP/tls.csr" -CA "$TMP/ca.crt" -CAkey "$TMP/ca.key" -CAcreateserial -days 2 -extfile "$TMP/san.ext" -out "$TMP/tls.crt" > /dev/null 2>&1 || die "openssl"
cp "$here/drill/git-server.py" "$TMP/tls.crt" "$TMP/tls.key" "$TMP/srv/"
docker cp "$TMP/srv/." "$GITC:/srv/" > /dev/null || die "copy to the git server"
REPO="https://$GIT_IP:8443/repo.git"

say "install Vinaire, add the managed cluster and a GitOps source"
kubectl --context "k3d-$MAIN" create namespace $NS > /dev/null
cat > "$TMP/values.yaml" <<YAML
image: {repository: $IMAGE_REPO, tag: "$IMAGE_TAG", pullPolicy: Never}
authMode: token
cookie: {secure: false}
# the drill's operator configuration: the git server's private CA, and one session token for every cluster (a GitOps source of
# another cluster is added by the administrator of this one)
extraEnv:
  - {name: SSL_CERT_FILE, value: /etc/drill/ca.crt}
  - {name: SESSION_TOKEN_ALL_CLUSTERS, value: "true"}
extraVolumes: [{name: drill-ca, configMap: {name: drill-ca}}]
extraVolumeMounts: [{name: drill-ca, mountPath: /etc/drill, readOnly: true}]
YAML
kubectl --context "k3d-$MAIN" -n $NS create configmap drill-ca --from-file=ca.crt="$TMP/ca.crt" > /dev/null
install_vinaire "$TMP/values.yaml"

kubectl --context "k3d-$REMOTE" create namespace drill-apps > /dev/null
REMOTE_TOKEN=$(admin_token "k3d-$REMOTE" default drill-remote-admin)
kubectl --context "k3d-$REMOTE" -n drill-apps create serviceaccount drill-gitops > /dev/null
kubectl --context "k3d-$REMOTE" -n drill-apps create rolebinding drill-gitops --clusterrole=edit --serviceaccount=drill-apps:drill-gitops > /dev/null
APPLY_TOKEN=$(kubectl --context "k3d-$REMOTE" -n drill-apps create token drill-gitops --duration=12h)

sign_in; [ -n "$COOKIE" ] || die "sign-in failed"
check "the managed cluster is added" 200 "$(add_cluster $P "$COOKIE" managed $REMOTE $NET "$REMOTE_TOKEN")"
check "GitOps native mode on it" 200 "$(status_of $P "$COOKIE" PUT /api/v1/gitops/mode -H 'X-Cluster: managed' -H 'Content-Type: application/json' -d '{"mode":"native"}')"
SRC=$(jq -n --arg url "$REPO" --arg t "$APPLY_TOKEN" '{name:"drill",repoURL:$url,revision:"main",namespace:"drill-apps",autoSync:true,intervalSeconds:30,applyToken:$t}')
resp=$(api $P "$COOKIE" POST /api/v1/gitops/sources -H 'X-Cluster: managed' -H 'Content-Type: application/json' --data-binary "$SRC")
check "the GitOps source is added" 201 "$(echo "$resp" | tail -1)"
[ "$(echo "$resp" | tail -1)" = 201 ] || { echo "$resp" | head -5; kubectl --context "k3d-$MAIN" -n $NS logs deploy/vinaire --tail=20; die "no source"; }
check "it synced the first commit" v1 "$(wait_status v1 90 remote_cm)"

say "back up the two Secrets"
backup() { kubectl --context "k3d-$MAIN" -n $NS get secret "$1" -o json | jq 'del(.metadata.resourceVersion,.metadata.uid,.metadata.creationTimestamp,.metadata.ownerReferences,.metadata.managedFields)' > "$TMP/backup-$1.json"; }
backup vinaire-clusters; backup vinaire-clusters-key
check "the data backup holds the registry and the GitOps document" 2 "$(jq '.data | keys | map(select(. == "clusters.json" or . == "doc-gitops")) | length' "$TMP/backup-vinaire-clusters.json" | tr -d '\r')"
grep -q "$REMOTE_TOKEN" "$TMP/backup-vinaire-clusters.json" && bad "a cluster token is readable in the backup" || ok "no readable cluster token in the data backup"

# ---- the loss ----
say "Vinaire's cluster is lost"
commit v2; publish   # a change made while Vinaire is gone
stop_forwards
START=$SECONDS
T() { echo $((SECONDS-START)); }
k3d cluster delete $MAIN > /dev/null 2>&1 || die "delete"

say "recovery"
new_cluster $MAIN
T_CLUSTER=$(T)
kubectl --context "k3d-$MAIN" create namespace $NS > /dev/null
kubectl --context "k3d-$MAIN" -n $NS create configmap drill-ca --from-file=ca.crt="$TMP/ca.crt" > /dev/null
# BEFORE the install: Vinaire must never start without the key and create a new one over the data
for f in "$TMP"/backup-*.json; do kubectl --context "k3d-$MAIN" -n $NS apply -f "$f" > /dev/null || die "restore $f"; done
install_vinaire "$TMP/values.yaml"
T_READY=$(T)
sign_in
check "sign-in on the new cluster" yes "$([ -n "$COOKIE" ] && echo yes || echo no)"
T_LOGIN=$(T)
CLUSTERS=$(body_of $P "$COOKIE" GET /api/v1/clusters)
check "the managed cluster is in the list" managed "$(echo "$CLUSTERS" | jq -r '.. | objects | select(.name? == "managed") | .name' | tr -d '\r' | head -1)"
T_LIST=$(T)
check "the managed cluster answers with its stored credential (GitOps applies the commit made while Vinaire was down)" v2 "$(wait_status v2 180 remote_cm)"
T_SYNC=$(T)
check "the source says Synced" Synced "$(wait_status Synced 60 sh -c "curl -s -H 'X-Cluster: managed' -H 'Cookie: vinaire_session=$COOKIE' http://localhost:$P/api/v1/gitops | jq -r '.sources[0].status.phase' | tr -d '\r'")"

{
  echo "## Recovery drill: Vinaire's cluster lost and rebuilt"
  echo
  echo "| Step (seconds since the cluster was deleted) | |"
  echo "|---|---|"
  echo "| new cluster with the image | $T_CLUSTER |"
  echo "| Secrets restored, chart installed and ready | $T_READY |"
  echo "| signed in | $T_LOGIN |"
  echo "| list of clusters shows the managed one | $T_LIST |"
  echo "| GitOps applied a new commit to the managed cluster | $T_SYNC |"
  echo
  echo "Failed checks: $fails. The cluster is a single-node k3d on the runner; a real cluster takes longer to create."
} | tee "$REPORT"
[ -n "${GITHUB_STEP_SUMMARY:-}" ] && cat "$REPORT" >> "$GITHUB_STEP_SUMMARY"
finish
