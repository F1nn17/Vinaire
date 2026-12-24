#!/usr/bin/env bash
# The load test against Vinaire installed by the chart (Roadmap Phase 140): 1 and 3 replicas, sessions in the
# Secret or in Redis, and one pod deleted in the middle of a run.
#
#   IMAGE_REPO=vinaire IMAGE_TAG=perf CONTEXT=... scripts/perf/ha.sh <loadtest-binary> <tokens-file> <out-dir>
#
# Only for a disposable cluster whose node port NODE_PORT (default 30080) is reachable at NODE_URL, with the image
# already on the nodes. STORES (default "secret redis redis-tls"): "redis" is a plain Redis, "redis-tls" one that only
# speaks TLS, with a certificate made here for this run (Vinaire verifies it against that CA). Neither has a password.
set -euo pipefail

: "${CONTEXT:?set CONTEXT to the kube context of a disposable cluster}"
lt=$1 tokens=$2 out=$3
here=$(cd "$(dirname "$0")" && pwd)
NS=perf-vinaire
NODE_PORT=${NODE_PORT:-30080}
NODE_URL=${NODE_URL:-http://127.0.0.1:$NODE_PORT}
REDIS_IMAGE=${REDIS_IMAGE:-redis@sha256:7f7d30b7fdd09467bac58198a1f166dd69789d348d4fe859cccb20e0cf287fbe}
DURATION=${DURATION:-60s}
export DURATION
mkdir -p "$out"
k() { kubectl --context "$CONTEXT" "$@"; }
h() { helm --kube-context "$CONTEXT" "$@"; }

k create namespace "$NS" >/dev/null 2>&1 || true
k -n "$NS" apply -f - >/dev/null <<YAML
apiVersion: apps/v1
kind: Deployment
metadata: {name: redis}
spec:
  replicas: 1
  selector: {matchLabels: {app: redis}}
  template:
    metadata: {labels: {app: redis}}
    spec:
      containers:
        - {name: redis, image: "$REDIS_IMAGE", args: ["--save", ""], ports: [{containerPort: 6379}]}
---
apiVersion: v1
kind: Service
metadata: {name: redis}
spec: {selector: {app: redis}, ports: [{port: 6379}]}
YAML
k -n "$NS" rollout status deploy/redis --timeout=120s >/dev/null

# a CA and a certificate for this run only
certs=$(mktemp -d)
trap 'rm -rf "$certs"' EXIT
openssl req -x509 -newkey rsa:2048 -nodes -days 2 -subj /CN=perf-ca -keyout "$certs/ca.key" -out "$certs/ca.crt" 2>/dev/null
openssl req -newkey rsa:2048 -nodes -subj /CN=redis-tls -keyout "$certs/tls.key" -out "$certs/tls.csr" 2>/dev/null
printf 'subjectAltName=DNS:redis-tls.%s.svc\nextendedKeyUsage=serverAuth\n' "$NS" >"$certs/ext"
openssl x509 -req -in "$certs/tls.csr" -CA "$certs/ca.crt" -CAkey "$certs/ca.key" -CAcreateserial -days 2 -extfile "$certs/ext" -out "$certs/tls.crt" 2>/dev/null
k -n "$NS" delete secret perf-redis-tls --ignore-not-found >/dev/null
k -n "$NS" create secret generic perf-redis-tls --from-file=ca.crt="$certs/ca.crt" --from-file=tls.crt="$certs/tls.crt" --from-file=tls.key="$certs/tls.key" >/dev/null
k -n "$NS" apply -f - >/dev/null <<YAML
apiVersion: apps/v1
kind: Deployment
metadata: {name: redis-tls}
spec:
  replicas: 1
  selector: {matchLabels: {app: redis-tls}}
  template:
    metadata: {labels: {app: redis-tls}}
    spec:
      containers:
        - name: redis
          image: "$REDIS_IMAGE"
          args: ["--save", "", "--port", "0", "--tls-port", "6379", "--tls-auth-clients", "no",
                 "--tls-cert-file", "/tls/tls.crt", "--tls-key-file", "/tls/tls.key", "--tls-ca-cert-file", "/tls/ca.crt"]
          ports: [{containerPort: 6379}]
          volumeMounts: [{name: tls, mountPath: /tls, readOnly: true}]
      volumes: [{name: tls, secret: {secretName: perf-redis-tls}}]
---
apiVersion: v1
kind: Service
metadata: {name: redis-tls}
spec: {selector: {app: redis-tls}, ports: [{port: 6379}]}
YAML
k -n "$NS" rollout status deploy/redis-tls --timeout=120s >/dev/null

table=()
failed=0
for store in ${STORES:-secret redis redis-tls}; do
  # what differs between the stores, as chart values
  case $store in
    redis-tls) backend=redis; extra=(--set sessions.redis.addr="redis-tls.$NS.svc:6379" --set sessions.redis.tls=true --set sessions.redis.caSecret.name=perf-redis-tls) ;;
    *) backend=$store; extra=(--set sessions.redis.addr="redis.$NS.svc:6379" --set sessions.redis.tls=false) ;;
  esac
  for replicas in 1 3; do
    name=$store-$replicas
    h uninstall perf -n "$NS" --wait >/dev/null 2>&1 || true
    k -n "$NS" delete secret vinaire-sessions --ignore-not-found >/dev/null
    h install perf "$here/../../charts/vinaire" -n "$NS" --wait --timeout 240s \
      --set image.repository="${IMAGE_REPO:-vinaire}" --set image.tag="${IMAGE_TAG:-perf}" --set image.pullPolicy=Never \
      --set replicaCount="$replicas" --set sessions.store="$backend" "${extra[@]}" \
      --set authMode=token --set cookie.secure=false --set auth.allowInsecureTokenLogin=true \
      --set trustForwardedFor=true --set 'trustedProxies={10.0.0.0/8,172.16.0.0/12,192.168.0.0/16}' \
      --set resources.limits.cpu=2 --set resources.limits.memory=1Gi >/dev/null
    svc=$(k -n "$NS" get svc -l app.kubernetes.io/instance=perf -o jsonpath='{.items[0].metadata.name}')
    # without affinity: the whole load comes from one address and would otherwise land on one replica
    k -n "$NS" patch svc "$svc" --type=merge -p "{\"spec\":{\"type\":\"NodePort\",\"sessionAffinity\":\"None\"}}" >/dev/null
    k -n "$NS" patch svc "$svc" --type=json -p "[{\"op\":\"replace\",\"path\":\"/spec/ports/0/nodePort\",\"value\":$NODE_PORT}]" >/dev/null
    for _ in $(seq 1 60); do curl -sf "$NODE_URL/readyz" >/dev/null && break; sleep 1; done
    sleep 5

    if ! "$here/run.sh" "$lt" "$NODE_URL" "$tokens" "$out/$name" s200; then
      echo "== $name: the run failed; the pods' warnings:"
      k -n "$NS" logs -l app.kubernetes.io/instance=perf --tail=2000 | grep -E "level=(WARN|ERROR)" | tail -20 || true
      failed=1
      continue
    fi
    table+=("$name=$out/$name/s200.json")

    # the same load again, one pod deleted a third of the way through
    # its people sign in afresh: the Secret holds 200 sessions, so the first run's are cleared away
    k -n "$NS" delete secret vinaire-sessions --ignore-not-found >/dev/null
    sleep 5
    (sleep $((${DURATION%s} / 3)); k -n "$NS" delete "$(k -n "$NS" get pods -l app.kubernetes.io/instance=perf -o name | head -1)" --wait=false >/dev/null) &
    killer=$!
    if "$here/run.sh" "$lt" "$NODE_URL" "$tokens" "$out/$name-kill" s200; then
      table+=("$name-one-pod-deleted=$out/$name-kill/s200.json")
    else
      failed=1 # with one replica, deleting it can leave nothing to sign in to
    fi
    wait "$killer"
    k -n "$NS" rollout status deploy -l app.kubernetes.io/instance=perf --timeout=180s >/dev/null
  done
done
h uninstall perf -n "$NS" >/dev/null 2>&1 || true
python3 "$here/summary.py" "${table[@]}" | tee "$out/summary.md"
exit "$failed"
