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
# With KEY_PROVIDER=vault (Roadmap Phase 146) the store's key is kept only wrapped by a Transit key of an OpenBao server that
# runs outside the lost cluster, and Vinaire signs in to it with its ServiceAccount (Vault's Kubernetes auth). The new cluster
# has another CA and other tokens, so that auth has to be pointed at it before the chart is installed; the drill does it, and
# then also seals the server to check that Vinaire neither starts nor makes a new key without it.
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
KEY_PROVIDER="${KEY_PROVIDER:-local}"
VAULT_IMAGE="${VAULT_IMAGE:-openbao/openbao@sha256:595c83b42614a4d2b044608e4593c05b019c5db25bc9c185d8fff3ac96c03ddd}"
VAULTC=vinaire-dr-vault
case "$KEY_PROVIDER" in local|vault) ;; *) die "KEY_PROVIDER must be local or vault" ;; esac
TMP=$(mktemp -d)
command -v cygpath > /dev/null 2>&1 && TMP=$(cygpath -m "$TMP")
export KUBECONFIG="$TMP/kubeconfig"
cleanup() {
  stop_forwards
  docker rm -f "$GITC" "$VAULTC" > /dev/null 2>&1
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

bao() { docker exec -e BAO_ADDR=https://127.0.0.1:8200 -e BAO_SKIP_VERIFY=true -e BAO_TOKEN="${BAO_ROOT:-}" "$VAULTC" bao "$@"; }
# point the Transit server's Kubernetes auth at the cluster Vinaire now runs in: its address, its CA, a reviewer's token
vault_trusts_cluster() {
  local reviewer
  kubectl --context "k3d-$MAIN" create namespace vault-auth > /dev/null
  kubectl --context "k3d-$MAIN" -n vault-auth create serviceaccount reviewer > /dev/null
  kubectl --context "k3d-$MAIN" create clusterrolebinding drill-vault-reviewer --clusterrole=system:auth-delegator --serviceaccount=vault-auth:reviewer > /dev/null
  reviewer=$(kubectl --context "k3d-$MAIN" -n vault-auth create token reviewer --duration=12h)
  cluster_ca $MAIN | base64 -d > "$TMP/cluster-ca.crt"
  MSYS_NO_PATHCONV=1 docker cp "$TMP/cluster-ca.crt" "$VAULTC:/tmp/cluster-ca.crt" > /dev/null || die "copy the cluster CA"
  MSYS_NO_PATHCONV=1 bao write auth/kubernetes/config "kubernetes_host=https://$(node_ip $MAIN $NET):6443" kubernetes_ca_cert=@/tmp/cluster-ca.crt \
    "token_reviewer_jwt=$reviewer" > /dev/null || die "configure Vault's Kubernetes auth"
}

if [ "$KEY_PROVIDER" = vault ]; then
  say "an OpenBao server with a Transit key, outside both clusters"
  printf '%s\n' 'storage "file" { path = "/openbao/file" }' 'ui = false' \
    'listener "tcp" { address = "0.0.0.0:8200"' 'tls_cert_file = "/openbao/config/tls.crt"' 'tls_key_file = "/openbao/config/tls.key" }' > "$TMP/bao.hcl"
  MSYS_NO_PATHCONV=1 docker create --name "$VAULTC" --network $NET --entrypoint sh "$VAULT_IMAGE" \
    -c 'while [ ! -f /openbao/config/ready ]; do sleep 1; done; exec bao server -config=/openbao/config/bao.hcl' > /dev/null || die "vault container"
  docker start "$VAULTC" > /dev/null; sleep 1
  VAULT_IP=$(docker inspect -f "{{(index .NetworkSettings.Networks \"$NET\").IPAddress}}" "$VAULTC")
  [ -n "$VAULT_IP" ] || { docker logs "$VAULTC"; die "no address for the Vault server"; }
  mkdir -p "$TMP/bao"
  MSYS_NO_PATHCONV=1 openssl req -newkey rsa:2048 -nodes -subj "/CN=vault" -keyout "$TMP/bao/tls.key" -out "$TMP/bao.csr" > /dev/null 2>&1
  printf 'subjectAltName=IP:%s,IP:127.0.0.1\n' "$VAULT_IP" > "$TMP/bao-san.ext"
  openssl x509 -req -in "$TMP/bao.csr" -CA "$TMP/ca.crt" -CAkey "$TMP/ca.key" -CAcreateserial -days 2 -extfile "$TMP/bao-san.ext" -out "$TMP/bao/tls.crt" > /dev/null 2>&1 || die "openssl"
  cp "$TMP/bao.hcl" "$TMP/bao/bao.hcl"; chmod 644 "$TMP"/bao/*; : > "$TMP/bao/ready"
  MSYS_NO_PATHCONV=1 docker cp "$TMP/bao/." "$VAULTC:/openbao/config/" > /dev/null || die "copy to the Vault server"
  for _ in $(seq 1 60); do bao status > /dev/null 2>&1; [ $? != 1 ] && break; sleep 1; done
  INIT=$(bao operator init -key-shares=1 -key-threshold=1 -format=json) || { docker logs "$VAULTC"; die "init"; }
  UNSEAL=$(echo "$INIT" | jq -r '.unseal_keys_b64[0]' | tr -d '\r'); BAO_ROOT=$(echo "$INIT" | jq -r .root_token | tr -d '\r'); INIT=""
  unseal() { bao operator unseal "$UNSEAL" > /dev/null || die "unseal"; }
  unseal
  bao secrets enable transit > /dev/null || die "transit"
  bao write -f transit/keys/vinaire > /dev/null || die "transit key"
  bao auth enable kubernetes > /dev/null || die "kubernetes auth"
  printf '%s\n' 'path "transit/encrypt/vinaire" { capabilities = ["update"] }' 'path "transit/decrypt/vinaire" { capabilities = ["update"] }' \
    'path "transit/rewrap/vinaire" { capabilities = ["update"] }' | docker exec -i -e BAO_ADDR=https://127.0.0.1:8200 -e BAO_SKIP_VERIFY=true -e BAO_TOKEN="$BAO_ROOT" "$VAULTC" bao policy write vinaire - > /dev/null || die "policy"
  bao write auth/kubernetes/role/vinaire bound_service_account_names=vinaire bound_service_account_namespaces=$NS policies=vinaire ttl=1h > /dev/null || die "role"
fi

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
if [ "$KEY_PROVIDER" = vault ]; then
  printf 'keyProvider: {type: vault, vault: {addr: "https://%s:8200", auth: kubernetes, kubernetesRole: vinaire}}\n' "$VAULT_IP" >> "$TMP/values.yaml"
  vault_trusts_cluster
fi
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
key_fields() { jq -r '.data | keys | join(",")' "$TMP/backup-vinaire-clusters-key.json" | tr -d '\r'; }
if [ "$KEY_PROVIDER" = vault ]; then
  check "the key backup holds only the wrapped key" provider,wrapped "$(key_fields)"
  WRAPPED=$(jq -r .data.wrapped "$TMP/backup-vinaire-clusters-key.json" | tr -d '\r')
  case "$(echo "$WRAPPED" | base64 -d)" in vault:v*) ok "it is a Transit ciphertext" ;; *) bad "not a Transit ciphertext" ;; esac
else
  check "the key backup holds the key" key "$(key_fields)"
fi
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
[ "$KEY_PROVIDER" = vault ] && vault_trusts_cluster   # the new cluster has a new CA: without this Vinaire cannot sign in to Vault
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

if [ "$KEY_PROVIDER" = vault ]; then
  say "without the Vault server Vinaire does not start, and makes no new key"
  wrapped_now() { kubectl --context "k3d-$MAIN" -n $NS get secret vinaire-clusters-key -o jsonpath='{.data.wrapped}'; }
  BEFORE_KEY=$(wrapped_now)
  stop_forwards
  bao operator seal > /dev/null || die "seal"
  kubectl --context "k3d-$MAIN" -n $NS delete pod -l app.kubernetes.io/instance=vinaire > /dev/null
  failed() { grep -qE "waiting for the key provider|unwrap the store key" <<<"$(kubectl --context "k3d-$MAIN" -n $NS logs -l app.kubernetes.io/instance=vinaire --tail=40 --prefix=false 2>/dev/null)" && echo yes || echo no; }
  check "the new pod says it cannot unwrap the store key" yes "$(wait_status yes 90 failed)"
  check "no replica is ready" "" "$(kubectl --context "k3d-$MAIN" -n $NS get deploy vinaire -o jsonpath='{.status.readyReplicas}')"
  check "the stored key is what it was" "$BEFORE_KEY" "$(wrapped_now)"
  unseal
  kubectl --context "k3d-$MAIN" -n $NS delete pod -l app.kubernetes.io/instance=vinaire > /dev/null
  kubectl --context "k3d-$MAIN" -n $NS rollout status deploy/vinaire --timeout=180s > /dev/null || bad "Vinaire did not start after the unseal"
  sign_in
  check "after the unseal the managed cluster is in the list again" managed "$(body_of $P "$COOKIE" GET /api/v1/clusters | jq -r '.. | objects | select(.name? == "managed") | .name' | tr -d '\r' | head -1)"
fi

{
  echo "## Recovery drill: Vinaire's cluster lost and rebuilt (key provider: $KEY_PROVIDER)"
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
