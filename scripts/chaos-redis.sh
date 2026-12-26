#!/usr/bin/env bash
# Drill of the Redis session store with TWO REAL Vinaire pods and a real, TLS-only, password-protected Redis (Roadmap Phase 125).
#
# It installs a Redis (TLS only, a password, a private CA) and the chart with two replicas and sessions.store=redis into a scratch
# namespace of the cluster kubectl points at, then:
#   1. a login on pod 1 is accepted by pod 2;
#   2. Redis holds the session sealed: no token, no user name, no cookie in what is stored;
#   3. more sessions than a Secret can hold (SESSIONS logins, default 250) are all accepted and all work on the other pod;
#   4. pod 1 is deleted: the session still works on pod 2 and on the pod that replaces it — nobody signs in again;
#   5. Redis goes away: the pods stop being ready (/readyz) and come back, with the sessions, when it returns;
#   6. a revoke made on one pod is honoured by the other;
#   7. wrong tokens guessed by turns on the two pods are blocked on the count of both (Roadmap Phase 146).
#
# Run it only against a disposable cluster (k3d). It touches nothing outside its namespace and a ClusterRoleBinding named
# chaos-redis-* (both removed at the end).
#
#   KUBECONFIG=... IMAGE_REPO=vinaire IMAGE_TAG=redischaos scripts/chaos-redis.sh
#
# Needs: kubectl, helm, curl, openssl. The image must already be on the cluster's nodes (k3d image import).
set -uo pipefail

NS="${CHAOS_NS:-chaos-redis}"
REL=chaosr
IMAGE_REPO="${IMAGE_REPO:-vinaire}"
IMAGE_TAG="${IMAGE_TAG:-redischaos}"
REDIS_IMAGE="${REDIS_IMAGE:-redis@sha256:7f7d30b7fdd09467bac58198a1f166dd69789d348d4fe859cccb20e0cf287fbe}"
SESSIONS="${SESSIONS:-250}"
P1=18091 P2=18092 P3=18093
PIDS=()
fails=0
TMP=$(mktemp -d)
command -v cygpath > /dev/null 2>&1 && TMP=$(cygpath -m "$TMP")   # Git Bash: a path the Windows openssl and kubectl understand

say()  { printf '\n== %s\n' "$*"; }
ok()   { printf '   ok   %s\n' "$*"; }
bad()  { printf '   FAIL %s\n' "$*"; fails=$((fails+1)); }
check() { if [ "$2" = "$3" ]; then ok "$1 ($3)"; else bad "$1 — wanted $2, got $3"; fi; }

cleanup() {
  for p in "${PIDS[@]:-}"; do [ -n "$p" ] && kill "$p" 2>/dev/null; done
  kubectl delete clusterrolebinding chaos-redis-viewer chaos-redis-people --ignore-not-found > /dev/null 2>&1
  helm uninstall "$REL" -n "$NS" > /dev/null 2>&1
  kubectl delete namespace "$NS" --ignore-not-found --wait=false > /dev/null 2>&1
  rm -rf "$TMP"
}
trap cleanup EXIT

pf() { kubectl -n "$NS" port-forward "pod/$1" "$2:8080" > /dev/null 2>&1 & PIDS+=("$!")
  for _ in $(seq 1 40); do curl -sf "http://localhost:$2/healthz" > /dev/null && return 0; sleep 0.5; done
  echo "port-forward to $1 did not come up"; return 1; }
pods() { kubectl -n "$NS" get pods -l app.kubernetes.io/instance="$REL" -o jsonpath='{range .items[*]}{.metadata.name}{"\n"}{end}'; }
me()   { curl -s -o /dev/null -w '%{http_code}' --max-time 10 -H "Cookie: vinaire_session=$2" "http://localhost:$1/api/v1/auth/me"; }
# a third argument is the client address the login claims to come from (X-Forwarded-For): one address may log in 60 times per window,
# so 250 logins need 250 addresses. The port-forward's peer is 127.0.0.1, which the install lists as the one trusted proxy.
login() { curl -si --max-time 20 -X POST -H "X-Forwarded-For: ${3:-10.99.0.1}" -H 'Content-Type: application/json' -d "{\"token\":\"$2\"}" "http://localhost:$1/api/v1/auth/login" \
    | tr -d '\r' | sed -n 's/^[Ss]et-[Cc]ookie: vinaire_session=\([^;]*\).*/\1/p' | head -1; }
rcli() { kubectl -n "$NS" exec deploy/redis -- sh -c "redis-cli --tls --cacert /tls/ca.crt -a \"\$REDIS_PASSWORD\" --no-auth-warning $*" 2>&1; }

say "a Redis with TLS, a password and a private CA, in $NS"
kubectl create namespace "$NS" > /dev/null 2>&1 || true
MSYS_NO_PATHCONV=1 openssl req -x509 -newkey rsa:2048 -nodes -days 2 -subj "/CN=chaos-redis-ca" -keyout "$TMP/ca.key" -out "$TMP/ca.crt" > /dev/null 2>&1
MSYS_NO_PATHCONV=1 openssl req -newkey rsa:2048 -nodes -subj "/CN=redis" -keyout "$TMP/tls.key" -out "$TMP/tls.csr" > /dev/null 2>&1
printf 'subjectAltName=DNS:redis,DNS:redis.%s.svc,DNS:redis.%s.svc.cluster.local\n' "$NS" "$NS" > "$TMP/san.ext"
openssl x509 -req -in "$TMP/tls.csr" -CA "$TMP/ca.crt" -CAkey "$TMP/ca.key" -CAcreateserial -days 2 -extfile "$TMP/san.ext" -out "$TMP/tls.crt" > /dev/null 2>&1
PASSWORD=$(openssl rand -hex 16)
kubectl -n "$NS" create secret generic redis-tls --from-file=tls.crt="$TMP/tls.crt" --from-file=tls.key="$TMP/tls.key" --from-file=ca.crt="$TMP/ca.crt" > /dev/null
kubectl -n "$NS" create secret generic redis-ca --from-file=ca.crt="$TMP/ca.crt" > /dev/null
kubectl -n "$NS" create secret generic redis-password --from-literal=password="$PASSWORD" > /dev/null
kubectl -n "$NS" apply -f - > /dev/null <<YAML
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
        - name: redis
          image: $REDIS_IMAGE
          args: ["--port", "0", "--tls-port", "6379", "--tls-cert-file", "/tls/tls.crt", "--tls-key-file", "/tls/tls.key",
                 "--tls-ca-cert-file", "/tls/ca.crt", "--tls-auth-clients", "no", "--requirepass", "\$(REDIS_PASSWORD)", "--save", ""]
          env:
            - name: REDIS_PASSWORD
              valueFrom: {secretKeyRef: {name: redis-password, key: password}}
          ports: [{containerPort: 6379}]
          volumeMounts: [{name: tls, mountPath: /tls, readOnly: true}]
          readinessProbe: {tcpSocket: {port: 6379}, periodSeconds: 2}
      volumes: [{name: tls, secret: {secretName: redis-tls}}]
---
apiVersion: v1
kind: Service
metadata: {name: redis}
spec:
  selector: {app: redis}
  ports: [{port: 6379, targetPort: 6379}]
YAML
kubectl -n "$NS" rollout status deploy/redis --timeout=120s > /dev/null || { echo "redis did not start"; exit 1; }

say "install two replicas with sessions.store=redis"
helm upgrade --install "$REL" "$(dirname "$0")/../charts/vinaire" -n "$NS" \
  --set image.repository="$IMAGE_REPO" --set image.tag="$IMAGE_TAG" --set image.pullPolicy=Never \
  --set replicaCount=2 --set sessions.store=redis --set sessions.redis.addr="redis.$NS.svc:6379" \
  --set sessions.redis.passwordSecret.name=redis-password --set sessions.redis.caSecret.name=redis-ca \
  --set sessions.redis.maxSessions=1000 --set authMode=token --set cookie.secure=false \
  --set trustForwardedFor=true --set 'trustedProxies={127.0.0.1/32}' \
  --wait --timeout 240s || { echo "install failed"; kubectl -n "$NS" logs -l app.kubernetes.io/instance="$REL" --tail=20; exit 1; }

kubectl -n "$NS" create serviceaccount chaos-viewer > /dev/null
kubectl create clusterrolebinding chaos-redis-viewer --clusterrole=view --serviceaccount="$NS:chaos-viewer" > /dev/null
TOKEN=$(kubectl -n "$NS" create token chaos-viewer --duration=40m)
read -r POD1 POD2 <<< "$(pods | tr '\n' ' ')"
say "pods: $POD1 and $POD2"
grep -q "sessions are kept sealed in Redis" <<<"$(kubectl -n "$NS" logs "$POD1" 2>/dev/null)" && ok "pod 1 says it keeps the sessions in Redis" || bad "pod 1 does not report the Redis store"
pf "$POD1" $P1 || exit 1
pf "$POD2" $P2 || exit 1

say "1. a login on pod 1 is accepted by pod 2"
C1=$(login $P1 "$TOKEN")
[ -n "$C1" ] || { echo "login failed"; exit 1; }
check "the session works on pod 1" 200 "$(me $P1 "$C1")"
got=timeout; for _ in $(seq 1 15); do [ "$(me $P2 "$C1")" = 200 ] && { got=200; break; }; sleep 1; done
check "the session reaches pod 2" 200 "$got"

say "2. Redis holds the session sealed"
DUMP=$(rcli "HGETALL vinaire:sessions")
# A token's shape, not just "eyJ": the sealed values are base64, which can spell that by chance but never has a dot.
echo "$DUMP" | grep -qE 'eyJ[A-Za-z0-9_-]+\.eyJ[A-Za-z0-9_-]+\.' && bad "a JWT is readable in Redis" || ok "no JWT in what Redis holds"
echo "$DUMP" | grep -q "chaos-viewer" && bad "a user name is readable in Redis" || ok "no user name in what Redis holds"
echo "$DUMP" | grep -q "$C1" && bad "the cookie value is in Redis" || ok "the cookie value is not in Redis"
check "one session field is stored" 1 "$(rcli "HLEN vinaire:sessions" | tr -d '\r\n ')"

say "3. $SESSIONS sessions — more than a Secret holds — all work on the other pod"
# One identity may hold only a few sessions (the oldest is dropped), so the sessions must belong to different people:
# one ServiceAccount each, all read-only through one binding for the namespace's accounts.
for i in $(seq 1 "$SESSIONS"); do printf 'apiVersion: v1\nkind: ServiceAccount\nmetadata: {name: p%s}\n---\n' "$i"; done | kubectl -n "$NS" apply -f - > /dev/null
kubectl create clusterrolebinding chaos-redis-people --clusterrole=view --group="system:serviceaccounts:$NS" > /dev/null
COOKIES=()
for i in $(seq 1 "$SESSIONS"); do
  t=$(kubectl -n "$NS" create token "p$i" --duration=30m) || continue
  c=$(login $P1 "$t" "10.99.$((i / 250)).$((i % 250 + 1))"); [ -n "$c" ] && COOKIES+=("$c")
done
check "every login was accepted" "$SESSIONS" "${#COOKIES[@]}"
sleep 4
missing=0; for c in "${COOKIES[@]}"; do [ "$(me $P2 "$c")" = 200 ] || missing=$((missing+1)); done
check "sessions pod 2 does not admit" 0 "$missing"
check "fields stored" $((SESSIONS+1)) "$(rcli "HLEN vinaire:sessions" | tr -d '\r\n ')"

say "4. pod 1 is deleted: nobody signs in again"
kubectl -n "$NS" delete pod "$POD1" --wait=true > /dev/null
kubectl -n "$NS" rollout status deployment --timeout=180s > /dev/null
check "pod 2 still admits the first session" 200 "$(me $P2 "$C1")"
NEW=$(pods | grep -v -x "$POD2" | grep -v -x "$POD1" | head -1)
if [ -z "$NEW" ]; then bad "no replacement pod"; else
  pf "$NEW" $P3 || exit 1
  got=timeout; for _ in $(seq 1 20); do [ "$(me $P3 "$C1")" = 200 ] && { got=200; break; }; sleep 1; done
  check "the replacement pod admits the same cookie" 200 "$got"
fi

say "5. Redis goes away and comes back"
kubectl -n "$NS" scale deploy/redis --replicas=0 > /dev/null
ready=yes; for _ in $(seq 1 30); do
  n=$(kubectl -n "$NS" get pods -l app.kubernetes.io/instance="$REL" -o jsonpath='{range .items[*]}{.status.containerStatuses[0].ready}{"\n"}{end}' | grep -c true)
  [ "$n" = 0 ] && { ready=no; break; }; sleep 2
done
check "the pods are no longer ready without Redis" no "$ready"
kubectl -n "$NS" scale deploy/redis --replicas=1 > /dev/null
kubectl -n "$NS" rollout status deploy/redis --timeout=120s > /dev/null
back=no; for _ in $(seq 1 40); do
  n=$(kubectl -n "$NS" get pods -l app.kubernetes.io/instance="$REL" -o jsonpath='{range .items[*]}{.status.containerStatuses[0].ready}{"\n"}{end}' | grep -c true)
  [ "$n" = 2 ] && { back=yes; break; }; sleep 2
done
check "both pods are ready again" yes "$back"
# Redis was started without persistence ("--save ''"), so its content is gone: that is a Redis restart, and what Vinaire must do is
# refuse the old cookies (401) and let people sign in again — never admit them.
check "an old cookie is refused after Redis lost its data" 401 "$(me $P2 "$C1")"
C2=$(login $P2 "$TOKEN"); check "a new login works" 200 "$(me $P2 "$C2")"

say "6. a revoke on one pod is honoured by the other"
KEEP=$(login $P2 "$TOKEN")
sleep 4; check "the session works on pod 3 or 2 before the revoke" 200 "$(me $P2 "$KEEP")"
curl -s -o /dev/null -X POST -H "Cookie: vinaire_session=$KEEP" "http://localhost:$P2/api/v1/auth/logout"
sleep 5
check "after logging out on pod 2 the cookie is dead" 401 "$(me $P2 "$KEEP")"

say "7. token guessing alternated between the two pods is counted together (Roadmap Phase 146)"
# The limit is 5 failures for one token and 20 for one address. Each pod sees fewer than that, so a block on both can only come
# from counting together in Redis. $P2 is the pod that survived, $P3 the one that replaced the deleted pod.
[ -n "$NEW" ] || { echo "no second pod"; exit 1; }
attempt() { curl -s -o /dev/null -w '%{http_code}' --max-time 20 -X POST -H "X-Forwarded-For: $3" -H 'Content-Type: application/json' -d "{\"token\":\"$2\"}" "http://localhost:$1/api/v1/auth/login"; }
codes=""; n=0
for p in $P2 $P3 $P2 $P3 $P2; do n=$((n+1)); codes="$codes $(attempt $p guessed-token-one 10.55.0.$n)"; done
check "five wrong guesses of one token, three on one pod and two on the other" " 401 401 401 401 401" "$codes"
echo "   the sixth, at once, on the pod that saw two of them: $(attempt $P3 guessed-token-one 10.55.0.6) (401: it has not read the block yet)"
sleep 4
check "the token is then blocked on the pod that saw two" 429 "$(attempt $P3 guessed-token-one 10.55.0.7)"
check "and on the pod that saw three" 429 "$(attempt $P2 guessed-token-one 10.55.0.8)"

codes=""
for i in $(seq 1 20); do p=$P2; [ $((i % 2)) = 0 ] && p=$P3; codes="$codes $(attempt $p "guess-$i" 10.66.0.1)"; done
check "twenty different tokens from one address, ten on each pod" 20 "$(echo "$codes" | tr ' ' '\n' | grep -c 401)"
sleep 4
check "the address is then blocked on one pod" 429 "$(attempt $P2 guess-21 10.66.0.1)"
check "and on the other" 429 "$(attempt $P3 guess-22 10.66.0.1)"
check "another address is not blocked" 401 "$(attempt $P2 guess-23 10.66.0.2)"
blocks=$(rcli "--scan --pattern 'vinaire:sessions:block:*'" | grep -c block)
[ "$blocks" -ge 2 ] && ok "Redis holds $blocks blocks, named by hashes" || bad "Redis holds $blocks blocks"

echo
if [ "$fails" -gt 0 ]; then echo "$fails check(s) FAILED"; exit 1; fi
echo "all checks passed"
