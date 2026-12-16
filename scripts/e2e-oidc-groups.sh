#!/usr/bin/env bash
# Groups through an API server that trusts the provider (direct OIDC, docs/sso.md mechanism 1; Roadmap Phase 127) — the way Headlamp works.
#
# A NEW disposable k3d cluster is created whose API server is started with --oidc-* flags pointing at a Dex over https (a private CA
# made here; Dex's "mock" connector puts the group `authors` in every ID token). Vinaire is installed with authMode=oidc, and:
#   * a person signs in through Vinaire; with no binding at all the cluster refuses everything (403);
#   * a binding to the Group `oidc:authors` (the API server's prefix) gives the group the built-in `view` role: the person
#     lists pods through Vinaire (200) but still cannot read Secrets (403) — the rights are exactly the binding's;
#   * a binding to `authors` WITHOUT the prefix gives nothing (the prefix keeps provider groups apart from built-in ones);
#   * removing the binding takes the right away at once (403).
# Vinaire itself does nothing but pass the ID token on: it creates no binding.
#
# Takes about 3 minutes. Creates the cluster `e2e-oidc`, a docker network, a Dex container, and removes them at the end.
#
#   IMAGE_REPO=vinaire IMAGE_TAG=groups scripts/e2e-oidc-groups.sh
#
# Needs: k3d, kubectl, helm, curl, docker, openssl. The Vinaire image must exist locally (it is imported into the new cluster).
set -uo pipefail

CLUSTER=e2e-oidc
CTX="k3d-$CLUSTER"
NET=e2e-oidc-net
DEX_IP=172.31.250.10
DEX_NAME=e2e-oidc-dex
DEX_IMAGE="${DEX_IMAGE:-ghcr.io/dexidp/dex:v2.41.1}"
CURL_IMAGE="${CURL_IMAGE:-curlimages/curl:8.12.1}"
IMAGE_REPO="${IMAGE_REPO:-vinaire}"
IMAGE_TAG="${IMAGE_TAG:-groups}"
NS=vinaire
REL=oidcg
PORT=18094
ISSUER="https://$DEX_IP:5556/dex"
PF_PID=""
fails=0
WORK=$(mktemp -d)
winpath() { if command -v cygpath > /dev/null 2>&1; then cygpath -m "$1"; else printf %s "$1"; fi; }
WWORK=$(winpath "$WORK")

say()  { printf '\n== %s\n' "$*"; }
ok()   { printf '   ok   %s\n' "$*"; }
bad()  { printf '   FAIL %s\n' "$*"; fails=$((fails+1)); }
check() { if [ "$2" = "$3" ]; then ok "$1 ($3)"; else bad "$1 — wanted $2, got $3"; fi; }
k() { kubectl --context "$CTX" "$@"; }

cleanup() {
  [ -n "$PF_PID" ] && kill "$PF_PID" 2>/dev/null
  k3d cluster delete "$CLUSTER" > /dev/null 2>&1
  docker rm -f "$DEX_NAME" > /dev/null 2>&1
  docker network rm "$NET" > /dev/null 2>&1
  rm -rf "$WORK"
}
trap cleanup EXIT
cleanup_before() { k3d cluster delete "$CLUSTER" > /dev/null 2>&1; docker rm -f "$DEX_NAME" > /dev/null 2>&1; docker network rm "$NET" > /dev/null 2>&1; }
cleanup_before

say "a private CA and a certificate for Dex ($DEX_IP)"
export MSYS_NO_PATHCONV=1
openssl req -x509 -newkey rsa:2048 -nodes -days 2 -subj "/CN=e2e-oidc-ca" -keyout "$WWORK/ca.key" -out "$WWORK/ca.pem" > /dev/null 2>&1 || { echo "openssl failed"; exit 1; }
openssl req -newkey rsa:2048 -nodes -subj "/CN=dex" -keyout "$WWORK/dex.key" -out "$WWORK/dex.csr" > /dev/null 2>&1
printf 'subjectAltName=IP:%s\nextendedKeyUsage=serverAuth\n' "$DEX_IP" > "$WORK/ext.cnf"
openssl x509 -req -in "$WWORK/dex.csr" -CA "$WWORK/ca.pem" -CAkey "$WWORK/ca.key" -CAcreateserial -days 2 -extfile "$WWORK/ext.cnf" -out "$WWORK/dex.pem" > /dev/null 2>&1 || { echo "signing failed"; exit 1; }
# Dex runs as another user in its container: what it reads must be readable by anyone (a throwaway key, valid two days)
chmod 755 "$WORK"; chmod 644 "$WORK"/*
cat > "$WORK/dex.yaml" <<YAML
issuer: $ISSUER
storage: {type: memory}
web:
  https: 0.0.0.0:5556
  tlsCert: /etc/dex/tls/dex.pem
  tlsKey: /etc/dex/tls/dex.key
oauth2:
  skipApprovalScreen: true
connectors:
  - type: mockCallback
    id: mock
    name: Example
staticClients:
  - id: vinaire
    name: Vinaire
    secret: e2e-oidc-client-secret
    redirectURIs: ["http://localhost:$PORT/api/v1/auth/oidc/callback"]
YAML

chmod 644 "$WORK/dex.yaml"
say "Dex on its own network, then a cluster whose API server trusts it"
docker network create --subnet 172.31.250.0/24 "$NET" > /dev/null || { echo "network"; exit 1; }
docker run -d --name "$DEX_NAME" --network "$NET" --ip "$DEX_IP" -v "$WWORK:/etc/dex/tls:ro" -v "$WWORK/dex.yaml:/etc/dex/config.yaml:ro" \
  "$DEX_IMAGE" dex serve /etc/dex/config.yaml > /dev/null || { echo "could not start Dex"; exit 1; }
k3d cluster create "$CLUSTER" --network "$NET" --agents 0 --wait --timeout 240s --kubeconfig-switch-context=false \
  --volume "$WWORK/ca.pem:/etc/oidc/ca.pem@server:0" \
  --k3s-arg "--kube-apiserver-arg=oidc-issuer-url=$ISSUER@server:0" \
  --k3s-arg "--kube-apiserver-arg=oidc-client-id=vinaire@server:0" \
  --k3s-arg "--kube-apiserver-arg=oidc-ca-file=/etc/oidc/ca.pem@server:0" \
  --k3s-arg "--kube-apiserver-arg=oidc-username-claim=email@server:0" \
  --k3s-arg "--kube-apiserver-arg=oidc-username-prefix=oidc:@server:0" \
  --k3s-arg "--kube-apiserver-arg=oidc-groups-claim=groups@server:0" \
  --k3s-arg "--kube-apiserver-arg=oidc-groups-prefix=oidc:@server:0" > /dev/null 2>&1 || { echo "could not create the cluster"; exit 1; }
for _ in $(seq 1 60); do k get nodes > /dev/null 2>&1 && break; sleep 2; done
k3d image import "$IMAGE_REPO:$IMAGE_TAG" -c "$CLUSTER" > /dev/null 2>&1 || { echo "could not import the image"; exit 1; }
for _ in $(seq 1 60); do docker run --rm --network "$NET" -v "$WWORK/ca.pem:/ca.pem:ro" "$CURL_IMAGE" -sf --cacert /ca.pem "$ISSUER/.well-known/openid-configuration" > /dev/null 2>&1 && break; sleep 2; done
check "Dex answers over https with the private CA" 200 "$(docker run --rm --network "$NET" -v "$WWORK/ca.pem:/ca.pem:ro" "$CURL_IMAGE" -s -o /dev/null -w '%{http_code}' --cacert /ca.pem "$ISSUER/.well-known/openid-configuration")"

say "install Vinaire (authMode=oidc; the private CA is mounted with extraVolumes)"
k create namespace "$NS" > /dev/null
k -n "$NS" create configmap idp-ca --from-file=ca.pem="$WWORK/ca.pem" > /dev/null
helm --kube-context "$CTX" upgrade --install "$REL" "$(dirname "$0")/../charts/vinaire" -n "$NS" \
  --set image.repository="$IMAGE_REPO" --set image.tag="$IMAGE_TAG" --set image.pullPolicy=Never \
  --set authMode=oidc --set cookie.secure=false \
  --set oidc.issuerURL="$ISSUER" --set oidc.clientID=vinaire --set oidc.clientSecret=e2e-oidc-client-secret \
  --set 'oidc.extraScopes={groups}' \
  --set oidc.redirectURL="http://localhost:$PORT/api/v1/auth/oidc/callback" \
  --set 'extraVolumes[0].name=idp-ca' --set 'extraVolumes[0].configMap.name=idp-ca' \
  --set 'extraVolumeMounts[0].name=idp-ca' --set 'extraVolumeMounts[0].mountPath=/etc/vinaire/idp-ca' --set 'extraVolumeMounts[0].readOnly=true' \
  --set 'extraEnv[0].name=SSL_CERT_FILE' --set 'extraEnv[0].value=/etc/vinaire/idp-ca/ca.pem' \
  --wait --timeout 240s > /dev/null || { echo "install failed"; k -n "$NS" logs deploy/"$REL-vinaire" 2>&1 | tail -20; exit 1; }
POD=$(k -n "$NS" get pods -l app.kubernetes.io/instance="$REL" -o jsonpath='{.items[0].metadata.name}')
k -n "$NS" port-forward --address 0.0.0.0 "pod/$POD" "$PORT:8080" > /dev/null 2>&1 &
PF_PID=$!
for _ in $(seq 1 40); do curl -sf "http://localhost:$PORT/healthz" > /dev/null && break; sleep 0.5; done
BASE="http://localhost:$PORT"

# a browser's walk: Vinaire -> Dex (mock connector signs in without a form) -> Vinaire's callback; curl runs on the network that sees Dex
LOGIN='
jar=/tmp/jar; base="$1"; port="$2"
curl -s -o /dev/null --cacert /ca.pem --connect-to "localhost:$port:host.docker.internal:$port" -c $jar -b $jar -L "$base/api/v1/auth/oidc/login"
grep vinaire_session $jar | awk "{print \$NF}"'
signin() { docker run --rm --network "$NET" --add-host=host.docker.internal:host-gateway -v "$WWORK/ca.pem:/ca.pem:ro" --entrypoint sh "$CURL_IMAGE" -c "$LOGIN" sh "$BASE" "$PORT"; }
code() { curl -s -o /dev/null -w '%{http_code}' --max-time 20 -H "Cookie: vinaire_session=$1" "$BASE$2"; }
wait_code() { local c; for _ in $(seq 1 20); do c=$(code "$1" "$2"); [ "$c" = "$3" ] && break; sleep 1; done; printf %s "$c"; }

say "1. a person signs in through Vinaire; no binding yet"
COOKIE=$(signin)
[ -n "$COOKIE" ] || { echo "sign-in failed"; k -n "$NS" logs "$POD" 2>&1 | tail -15; exit 1; }
ok "a session was issued"
check "no binding: the cluster refuses the call" 403 "$(code "$COOKIE" /api/v1/pods)"

say "2. a binding to the group without the API server's prefix gives nothing"
k create clusterrolebinding e2e-authors-noprefix --clusterrole=view --group=authors > /dev/null
sleep 2
check "the unprefixed group is not the provider's group" 403 "$(code "$COOKIE" /api/v1/pods)"

say "3. a binding to oidc:authors gives the group the built-in view role — through Vinaire"
k create clusterrolebinding e2e-authors-view --clusterrole=view --group='oidc:authors' > /dev/null
check "the person lists pods" 200 "$(wait_code "$COOKIE" /api/v1/pods 200)"
check "view does not include Secrets: still refused" 403 "$(code "$COOKIE" /api/v1/secrets)"
check "Vinaire created no binding of its own" 0 "$(k get clusterrolebinding,rolebinding -A -l vinaire.io/group-role-for -o name | wc -l | tr -d ' ')"

say "4. removing the binding takes the right away at once"
k delete clusterrolebinding e2e-authors-view > /dev/null
check "the call is refused again" 403 "$(wait_code "$COOKIE" /api/v1/pods 403)"

echo
if [ "$fails" -eq 0 ]; then echo "ALL CHECKS PASSED"; else echo "$fails CHECK(S) FAILED"; exit 1; fi
