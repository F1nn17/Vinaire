#!/usr/bin/env bash
# The HA profile (charts/vinaire/examples/values-ha.yaml) on a real cluster of three nodes (Roadmap Phase 141).
#
# It puts a Redis with a replica and three Sentinels (TLS, passwords, a private CA) into the namespace `redis`, installs Vinaire
# into `vinaire` with values-ha.yaml (only the image and the cookie flag overridden, plus the Sentinels' password), then:
#   1. three replicas on three different nodes; PodDisruptionBudget, NetworkPolicy, ServiceMonitor and PrometheusRule exist;
#   2. the metrics port reports readiness and the node terminal's slots;
#   3. the NetworkPolicy is enforced: a pod outside the allowed namespaces cannot reach Vinaire, one in ingress-nginx can;
#   4. a login on one replica works on the others;
#   5. a node is drained: sessions keep working and the replica comes back;
#   6. the Redis primary goes away: Sentinel promotes the replica, the same session works, new logins work (the time is printed),
#      and the old primary rejoins as a replica; a session signed out just before stays dead;
#   7. the primary stays up but loses the Sentinels (an iptables rule on the k3d node): the replica is promoted, no Vinaire replica
#      stays on the old primary, sign-in and sign-out work (Roadmap Phase 146);
#   8. the cut heals: the old primary rejoins as a replica.
#
# Run it only against a disposable k3d cluster with two agents (it installs stub CRDs and drains a node).
#
#   k3d cluster create vinaire-ha --agents 2 --no-lb && k3d image import vinaire:ha -c vinaire-ha
#   CONTEXT=k3d-vinaire-ha IMAGE_REPO=vinaire IMAGE_TAG=ha scripts/ha-profile-drill.sh
#
# Needs: kubectl, helm, curl, openssl, jq, docker (step 7).
set -uo pipefail
here="$(cd "$(dirname "$0")" && pwd)"
# shellcheck source=drill-lib.sh
. "$here/drill-lib.sh"

CTX="${CONTEXT:?set CONTEXT to the disposable cluster kube context}"
IMAGE_REPO="${IMAGE_REPO:-vinaire}"
IMAGE_TAG="${IMAGE_TAG:-ha}"
REDIS_IMAGE="${REDIS_IMAGE:-redis@sha256:7f7d30b7fdd09467bac58198a1f166dd69789d348d4fe859cccb20e0cf287fbe}"
NS=vinaire
RNS=redis
REL=vinaire
P1=18201 P2=18202 P3=18203 PM=18204
TMP=$(mktemp -d)
command -v cygpath > /dev/null 2>&1 && TMP=$(cygpath -m "$TMP")
k() { kubectl --context "$CTX" "$@"; }
h() { helm --kube-context "$CTX" "$@"; }
trap 'stop_forwards; rm -rf "$TMP"' EXIT

say "stub CRDs for the alerts and the ServiceMonitor (only so that the chart creates them)"
for kind in PrometheusRule:prometheusrules ServiceMonitor:servicemonitors; do
  k apply -f - > /dev/null <<YAML
apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata: {name: ${kind#*:}.monitoring.coreos.com}
spec:
  group: monitoring.coreos.com
  scope: Namespaced
  names: {kind: ${kind%:*}, plural: ${kind#*:}, singular: $(echo "${kind%:*}" | tr 'A-Z' 'a-z')}
  versions:
    - name: v1
      served: true
      storage: true
      schema: {openAPIV3Schema: {type: object, x-kubernetes-preserve-unknown-fields: true}}
YAML
done
k wait --for=condition=Established crd/prometheusrules.monitoring.coreos.com crd/servicemonitors.monitoring.coreos.com --timeout=60s > /dev/null

say "Redis: a primary, a replica and three Sentinels, TLS and a password"
k create namespace $RNS > /dev/null 2>&1; k create namespace $NS > /dev/null 2>&1
MSYS_NO_PATHCONV=1 openssl req -x509 -newkey rsa:2048 -nodes -days 2 -subj "/CN=drill-redis-ca" -keyout "$TMP/ca.key" -out "$TMP/ca.crt" > /dev/null 2>&1
MSYS_NO_PATHCONV=1 openssl req -newkey rsa:2048 -nodes -subj "/CN=redis" -keyout "$TMP/tls.key" -out "$TMP/tls.csr" > /dev/null 2>&1
printf 'subjectAltName=DNS:redis-0.%s.svc,DNS:redis-1.%s.svc,DNS:*.sentinel.%s.svc\n' $RNS $RNS $RNS > "$TMP/san.ext"
openssl x509 -req -in "$TMP/tls.csr" -CA "$TMP/ca.crt" -CAkey "$TMP/ca.key" -CAcreateserial -days 2 -extfile "$TMP/san.ext" -out "$TMP/tls.crt" > /dev/null 2>&1 || die "openssl"
PASSWORD=$(openssl rand -hex 16)
k -n $RNS create secret generic redis-tls --from-file=tls.crt="$TMP/tls.crt" --from-file=tls.key="$TMP/tls.key" --from-file=ca.crt="$TMP/ca.crt" > /dev/null
k -n $RNS create secret generic redis-password --from-literal=password="$PASSWORD" > /dev/null
k -n $NS create secret generic vinaire-redis --from-literal=password="$PASSWORD" > /dev/null
k -n $NS create secret generic vinaire-redis-ca --from-file=ca.crt="$TMP/ca.crt" > /dev/null

# Redis and the Sentinels stay on the server node, so that draining an agent takes down only a Vinaire replica.
NODESEL='nodeSelector: {node-role.kubernetes.io/control-plane: "true"}'
TLS='--port 0 --tls-port 6379 --tls-cert-file /tls/tls.crt --tls-key-file /tls/tls.key --tls-ca-cert-file /tls/ca.crt --tls-auth-clients no --tls-replication yes'
for i in 0 1; do
  k apply -n $RNS -f - > /dev/null <<YAML
apiVersion: apps/v1
kind: Deployment
metadata: {name: redis-$i}
spec:
  replicas: 1
  strategy: {type: Recreate}
  selector: {matchLabels: {app: redis, instance: "$i"}}
  template:
    metadata: {labels: {app: redis, instance: "$i"}}
    spec:
      $NODESEL
      containers:
        - name: redis
          image: $REDIS_IMAGE
          command: ["sh", "-c"]
          args:
            - |
              # ask a Sentinel who the primary is, so that a returning old primary does not come back as a second one
              master=\$(redis-cli --tls --cacert /tls/ca.crt -a "\$PW" --no-auth-warning -h sentinel-0.sentinel.$RNS.svc -p 26379 sentinel get-master-addr-by-name mymaster 2>/dev/null | head -1)
              of=""
              case "\$master" in
                ""|*ERR*) [ $i = 1 ] && of="--replicaof redis-0.$RNS.svc 6379" ;;
                redis-$i.$RNS.svc) ;;
                *) of="--replicaof \$master 6379" ;;
              esac
              exec redis-server $TLS --requirepass "\$PW" --masterauth "\$PW" --replica-announce-ip redis-$i.$RNS.svc \\
                --min-replicas-to-write 0 --save '' \$of
          env: [{name: PW, valueFrom: {secretKeyRef: {name: redis-password, key: password}}}]
          volumeMounts: [{name: tls, mountPath: /tls, readOnly: true}]
          readinessProbe: {tcpSocket: {port: 6379}, periodSeconds: 2}
      volumes: [{name: tls, secret: {secretName: redis-tls}}]
---
apiVersion: v1
kind: Service
metadata: {name: redis-$i}
spec:
  publishNotReadyAddresses: true
  selector: {app: redis, instance: "$i"}
  ports: [{port: 6379}]
YAML
done
k apply -n $RNS -f - > /dev/null <<YAML
apiVersion: v1
kind: Service
metadata: {name: sentinel}
spec:
  clusterIP: None
  publishNotReadyAddresses: true
  selector: {app: sentinel}
  ports: [{port: 26379}]
---
apiVersion: apps/v1
kind: StatefulSet
metadata: {name: sentinel}
spec:
  serviceName: sentinel
  replicas: 3
  podManagementPolicy: Parallel
  selector: {matchLabels: {app: sentinel}}
  template:
    metadata: {labels: {app: sentinel}}
    spec:
      $NODESEL
      containers:
        - name: sentinel
          image: $REDIS_IMAGE
          command: ["sh", "-c"]
          args:
            - |
              cat > /data/sentinel.conf <<CONF
              port 0
              tls-port 26379
              tls-cert-file /tls/tls.crt
              tls-key-file /tls/tls.key
              tls-ca-cert-file /tls/ca.crt
              tls-auth-clients no
              tls-replication yes
              dir /data
              requirepass \$PW
              sentinel resolve-hostnames yes
              sentinel announce-hostnames yes
              sentinel announce-ip \$(hostname).sentinel.$RNS.svc
              sentinel announce-port 26379
              sentinel monitor mymaster redis-0.$RNS.svc 6379 2
              sentinel auth-pass mymaster \$PW
              sentinel sentinel-pass \$PW
              sentinel down-after-milliseconds mymaster 5000
              sentinel failover-timeout mymaster 15000
              CONF
              exec redis-sentinel /data/sentinel.conf
          env: [{name: PW, valueFrom: {secretKeyRef: {name: redis-password, key: password}}}]
          volumeMounts: [{name: tls, mountPath: /tls, readOnly: true}, {name: data, mountPath: /data}]
          readinessProbe: {tcpSocket: {port: 26379}, periodSeconds: 2}
      volumes: [{name: tls, secret: {secretName: redis-tls}}, {name: data, emptyDir: {}}]
YAML
# the primary must be up before the Sentinels look for it, and the replica joins it
k -n $RNS rollout status deploy/redis-0 --timeout=180s > /dev/null || die "redis-0 did not start"
k -n $RNS rollout status deploy/redis-1 --timeout=180s > /dev/null || die "redis-1 did not start"
k -n $RNS rollout status statefulset/sentinel --timeout=180s > /dev/null || die "the Sentinels did not start"
rcli() { k -n $RNS exec "$1" -- sh -c "redis-cli --tls --cacert /tls/ca.crt -a \"\$PW\" --no-auth-warning $2" 2>&1 | tr -d '\r'; }
primary() { rcli sentinel-0 "-p 26379 sentinel get-master-addr-by-name mymaster" | head -1; }
slaves() { rcli sentinel-0 "-p 26379 sentinel replicas mymaster" | grep -c '^name$'; }
check "Sentinel names redis-0 as the primary" "redis-0.$RNS.svc" "$(primary)"
# setup, not a property of Vinaire: on a busy runner the Sentinels have learned of the replica later than a minute
check "the replica is known to the Sentinel" 1 "$(wait_status 1 180 slaves)"

say "install Vinaire with values-ha.yaml"
h upgrade --install $REL "$here/../charts/vinaire" -n $NS -f "$here/../charts/vinaire/examples/values-ha.yaml" \
  --set image.repository="$IMAGE_REPO" --set image.tag="$IMAGE_TAG" --set image.pullPolicy=Never \
  --set cookie.secure=false --set sessions.redis.sentinel.passwordSecret.name=vinaire-redis \
  --wait --timeout 300s > "$TMP/helm.log" 2>&1 || { cat "$TMP/helm.log"; k -n $NS get pods -o wide; k -n $NS logs -l app.kubernetes.io/instance=$REL --tail=20; die "install failed"; }

say "1. spread and protection"
pods() { k -n $NS get pods -l app.kubernetes.io/instance=$REL --field-selector=status.phase=Running -o jsonpath='{range .items[*]}{.metadata.name} {.spec.nodeName}{"\n"}{end}'; }
check "replicas running" 3 "$(pods | grep -c .)"
check "replicas on different nodes" 3 "$(pods | awk '{print $2}' | sort -u | grep -c .)"
for o in pdb/$REL networkpolicy/$REL prometheusrules.monitoring.coreos.com/$REL servicemonitors.monitoring.coreos.com/$REL; do
  k -n $NS get "$o" > /dev/null 2>&1 && ok "$o exists" || bad "$o is missing"
done
check "a disruption budget of at least one" 1 "$(k -n $NS get pdb $REL -o jsonpath='{.spec.minAvailable}')"

say "2. metrics"
mapfile -t PODS < <(pods | awk '{print $1}')
pf "$CTX" $NS "pod/${PODS[0]}" $PM 9090 || exit 1
METRICS=$(curl -s "http://localhost:$PM/metrics")
echo "$METRICS" | grep -q '^vinaire_readyz_ok 1' && ok "vinaire_readyz_ok 1" || bad "no ready metric"
echo "$METRICS" | grep -q '^vinaire_node_terminal_slots 5' && ok "node terminal slots 5" || bad "no node terminal slots"
echo "$METRICS" | grep -q '^vinaire_node_terminal_refusals_total{reason="limit-total"} 0' && ok "refusal series start at zero" || bad "no refusal series"

say "3. the NetworkPolicy is enforced"
k create namespace ingress-nginx > /dev/null 2>&1
# The probe runs where Redis already runs: its image is there, and nothing is pulled from Docker Hub, whose anonymous limit
# (429) failed this step.
# The Redis pods belong to Deployments, so they are found by label: there is no pod named redis-0.
REDIS_NODE=$(k -n $RNS get pod -l app=redis,instance=0 -o jsonpath='{.items[0].spec.nodeName}')
[ -n "$REDIS_NODE" ] || die "no node found for redis-0"
ON_REDIS_NODE="{\"apiVersion\":\"v1\",\"spec\":{\"nodeName\":\"$REDIS_NODE\"}}"
probe() { # probe <namespace> - "reached" or "blocked" (redis-cli gets an HTTP error from Vinaire, or cannot connect at all)
  # Not `kubectl run --rm -i`: it gives the pod one minute to start (an image pull can take longer) and, attached, can lose
  # the output of a short command. An empty answer prints the pod's events, so that the next failure says why.
  k -n "$1" delete pod np-probe --ignore-not-found > /dev/null 2>&1
  k -n "$1" run np-probe --restart=Never --image="$REDIS_IMAGE" --overrides="$ON_REDIS_NODE" --command -- \
    sh -c "sleep 8; timeout 8 redis-cli -h $REL.$NS.svc -p 8080 ping >/tmp/o 2>&1; grep -qiE 'http|protocol|reset|closed' /tmp/o && echo reached || echo blocked" > /dev/null
  for _ in $(seq 1 90); do
    case "$(k -n "$1" get pod np-probe -o jsonpath='{.status.phase}')" in Succeeded|Failed) break ;; esac
    sleep 2
  done
  answer=$(k -n "$1" logs np-probe 2>&1 | grep -xE 'reached|blocked' | head -1)
  [ -n "$answer" ] || k -n "$1" describe pod np-probe 2>&1 | tail -20 >&2
  k -n "$1" delete pod np-probe --wait=false > /dev/null 2>&1
  echo "$answer"
}
check "from default (not allowed)" blocked "$(probe default)"
check "from ingress-nginx (allowed)" reached "$(probe ingress-nginx)"

say "4. a login on one replica works on the others"
TOKEN=$(admin_token "$CTX" $NS drill-admin)
pf "$CTX" $NS "pod/${PODS[0]}" $P1 8080 || exit 1
pf "$CTX" $NS "pod/${PODS[1]}" $P2 8080 || exit 1
pf "$CTX" $NS "pod/${PODS[2]}" $P3 8080 || exit 1
C=$(login $P1 "$TOKEN"); [ -n "$C" ] || die "login failed"
for p in $P1 $P2 $P3; do check "session on port $p" 200 "$(wait_status 200 15 me $p "$C")"; done

say "5. a node is drained"
NODE=$(pods | awk '$2 ~ /agent/ {print $2; exit}'); VICTIM=$(pods | awk -v n="$NODE" '$2==n {print $1; exit}')
SURVIVOR_PORT=""
for i in 0 1 2; do [ "${PODS[$i]}" != "$VICTIM" ] && SURVIVOR_PORT=$((18201+i)) && break; done
echo "   draining $NODE (holds $VICTIM)"
start=$SECONDS
k drain "$NODE" --ignore-daemonsets --delete-emptydir-data --force --timeout=180s > "$TMP/drain.log" 2>&1 || { cat "$TMP/drain.log"; bad "drain failed"; }
check "the session still works during the drain" 200 "$(me $SURVIVOR_PORT "$C")"
k -n $NS rollout status deploy/$REL --timeout=240s > /dev/null || bad "the replacement did not become ready"
check "replicas after the drain" 3 "$(pods | grep -c .)"
echo "   drain and replacement took $((SECONDS-start))s"
k uncordon "$NODE" > /dev/null

say "6. the Redis primary goes away"
stop_forwards
mapfile -t PODS < <(pods | awk '{print $1}')
pf "$CTX" $NS "pod/${PODS[0]}" $P1 8080 || exit 1
pf "$CTX" $NS "pod/${PODS[1]}" $P2 8080 || exit 1
check "the session works before the failover" 200 "$(me $P1 "$C")"
# Roadmap Phase 146: a session ended just before the primary is taken away must stay ended (how often it does not when the replica
# lags is measured by internal/redisstore TestDrillRevokeThenFailover)
OUT=$(login $P1 "$TOKEN"); [ -n "$OUT" ] || die "login failed"
sleep 3   # let the replica catch up
check "a second session, about to be ended" 200 "$(wait_status 200 15 me $P2 "$OUT")"
check "it is signed out" 200 "$(status_of $P1 "$OUT" POST /api/v1/auth/logout)"
start=$SECONDS
k -n $RNS scale deploy/redis-0 --replicas=0 > /dev/null
check "Sentinel promotes redis-1" "redis-1.$RNS.svc" "$(wait_status "redis-1.$RNS.svc" 90 primary)"
new_login() { [ -n "$(login $P2 "$TOKEN")" ] && echo yes || echo no; }
check "a new login works after the failover" yes "$(wait_status yes 90 new_login)"
echo "   sign-in was back $((SECONDS-start))s after the primary was taken away"
check "the old session still works (it was replicated)" 200 "$(wait_status 200 30 me $P1 "$C")"
check "…on the other replica too" 200 "$(wait_status 200 30 me $P2 "$C")"
check "the signed-out session stays dead on the promoted primary" 401 "$(me $P2 "$OUT")"
k -n $RNS scale deploy/redis-0 --replicas=1 > /dev/null
k -n $RNS rollout status deploy/redis-0 --timeout=120s > /dev/null || bad "redis-0 did not come back"
role() { rcli deploy/redis-0 "info replication" | sed -n 's/^role://p'; }
check "the returning redis-0 is a replica" slave "$(wait_status slave 60 role)"
check "the session still works" 200 "$(me $P1 "$C")"

say "7. the primary stays up but is cut off from the Sentinels (Roadmap Phase 146)"
# Now redis-1 is the primary and redis-0 its replica. Nothing between Vinaire and redis-1, or between the two Redis, is touched:
# only the Sentinels stop hearing redis-1, promote redis-0 and tell their clients. A replica of Vinaire that stayed on redis-1
# would keep reading and writing a primary that is about to be thrown away.
stop_forwards
mapfile -t PODS < <(pods | awk '{print $1}')
pf "$CTX" $NS "pod/${PODS[0]}" $P1 8080 || exit 1
pf "$CTX" $NS "pod/${PODS[1]}" $P2 8080 || exit 1
pf "$CTX" $NS "pod/${PODS[2]}" $P3 8080 || exit 1
online() { rcli deploy/redis-1 "info replication" | grep -c 'state=online'; }
check "the primary has its replica back" 1 "$(wait_status 1 60 online)"
sleep 35   # Sentinel does not start another failover of the same name within twice failover-timeout
BEFORE=$(login $P1 "$TOKEN"); [ -n "$BEFORE" ] || die "login failed"
vinaire_ips=$(k -n $NS get pods -l app.kubernetes.io/instance=$REL --field-selector=status.phase=Running -o jsonpath='{range .items[*]}{.status.podIP}{"\n"}{end}')
on_redis() { # on_redis <deploy> - connections of Vinaire's pods to that Redis
  rcli "deploy/$1" "client list" | grep -c -F "$(printf '%s\n' $vinaire_ips | sed 's/.*/addr=&:/')"
}
NODE=$(k -n $RNS get pod -l app=redis,instance=1 -o jsonpath='{.items[0].spec.nodeName}')
OLD_IP=$(k -n $RNS get pod -l app=redis,instance=1 -o jsonpath='{.items[0].status.podIP}')
OLD_VIP=$(k -n $RNS get service redis-1 -o jsonpath='{.spec.clusterIP}')
SENTINEL_IPS=$(k -n $RNS get pods -l app=sentinel -o jsonpath='{range .items[*]}{.status.podIP}{" "}{end}')
[ "$(on_redis redis-1)" -gt 0 ] && ok "Vinaire is connected to redis-1" || bad "no connection of Vinaire to redis-1 is visible"
IPT=$(docker exec "$NODE" sh -c 'for c in iptables iptables-legacy iptables-nft; do command -v $c > /dev/null 2>&1 && echo $c; done')
rules() { # rules <-I|-D>
  local c s
  for c in $IPT; do for s in $SENTINEL_IPS; do
    docker exec "$NODE" $c -t raw "$1" PREROUTING -s "$s" -d "$OLD_IP" -j DROP > /dev/null 2>&1
    docker exec "$NODE" $c -t raw "$1" PREROUTING -s "$s" -d "$OLD_VIP" -j DROP > /dev/null 2>&1
    docker exec "$NODE" $c -t raw "$1" PREROUTING -s "$OLD_IP" -d "$s" -j DROP > /dev/null 2>&1
  done; done
}
trap 'rules -D; stop_forwards; rm -rf "$TMP"' EXIT
rules -I
start=$SECONDS
check "Sentinel promotes redis-0 although redis-1 is alive" "redis-0.$RNS.svc" "$(wait_status "redis-0.$RNS.svc" 90 primary)"
echo "   promoted $((SECONDS-start))s after the cut"
role1() { rcli deploy/redis-1 "info replication" | sed -n 's/^role://p'; }
check "redis-1 is still running and still believes it is the primary" master "$(role1)"
check "no replica of Vinaire stays connected to redis-1" 0 "$(wait_status 0 60 on_redis redis-1)"
echo "   Vinaire had left redis-1 $((SECONDS-start))s after the cut"
moved() { [ "$(on_redis redis-0)" -gt 0 ] && echo yes || echo no; }
check "Vinaire is connected to redis-0" yes "$(wait_status yes 30 moved)"
old_ver=$(rcli deploy/redis-1 "get vinaire:sessions:ver")
new_session() { AFTER=$(login $P1 "$TOKEN"); [ -n "$AFTER" ]; }
new_session && ok "a new login works after the failover" || bad "no new login after the failover"
for p in $P1 $P2 $P3; do check "that session on port $p" 200 "$(wait_status 200 15 me $p "$AFTER")"; done
check "the session from before the cut still works" 200 "$(me $P2 "$BEFORE")"
check "signing out on another replica works" 200 "$(status_of $P2 "$AFTER" POST /api/v1/auth/logout)"
for p in $P1 $P2 $P3; do check "the signed-out session is dead on port $p" 401 "$(wait_status 401 15 me $p "$AFTER")"; done
check "nothing was written to the old primary after the switch" "$old_ver" "$(rcli deploy/redis-1 "get vinaire:sessions:ver")"

say "8. the cut heals"
rules -D
check "redis-1 becomes a replica" slave "$(wait_status slave 90 role1)"
check "the session from before the cut still works" 200 "$(me $P1 "$BEFORE")"
check "the signed-out session stays dead" 401 "$(me $P3 "$AFTER")"

if [ "$fails" -gt 0 ]; then
  for p in $(pods | awk '{print $1}'); do printf '\n---- %s\n' "$p"; k -n $NS logs "$p" --tail=40 2>&1 | cut -c1-300; done
  k -n $RNS get pods -o wide
  rcli sentinel-0 "-p 26379 sentinel master mymaster" | head -40
fi
finish
