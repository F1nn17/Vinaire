#!/usr/bin/env bash
# How long the pod list served from the informer's copy can show old data, on a real cluster (Roadmap Phase 146; docs/security.md,
# property 60). One Vinaire replica, a person who may list pods cluster-wide, and:
#   1. the connections that are already open between Vinaire and the API server go silently dead (packets dropped both ways, new
#      connections work) - a pod is deleted and another created at that moment, and GET /api/v1/pods is asked every second;
#   2. everything between Vinaire and the API server goes silent - the same;
#   3. Vinaire's own ServiceAccount loses the right to list and watch pods (its ClusterRoleBinding is deleted) - a new pod is created
#      every 30 s for as long as a watch can live, and the time until GET /api/v1/pods shows it is taken.
# The figures are printed (and written to $PODCACHE_REPORT); the checks are upper bounds, not the figures.
#
# Run it only against a disposable k3d cluster (it writes iptables rules on the node). It touches nothing outside its namespace
# and the cluster-scoped objects of the chart release and one ClusterRoleBinding named chaos-pc-*.
#
#   IMAGE_REPO=vinaire IMAGE_TAG=chaos scripts/chaos-podcache.sh      (the image must be on the node)
#
# Needs: kubectl, helm, curl, docker.
set -uo pipefail
here="$(cd "$(dirname "$0")" && pwd)"
# shellcheck source=drill-lib.sh
. "$here/drill-lib.sh"

NS="${CHAOS_NS:-chaos-pc}"
REL=chaospc
IMAGE_REPO="${IMAGE_REPO:-vinaire}"
IMAGE_TAG="${IMAGE_TAG:-chaos}"
P=18401
REPORT="${PODCACHE_REPORT:-podcache-report.md}"
REVOKE_SECONDS="${REVOKE_SECONDS:-660}"   # longer than the longest watch client-go asks for (10 minutes)
CTX="${CONTEXT:-$(kubectl config current-context)}"
k() { kubectl --context "$CTX" "$@"; }
NODE="" RULES=() IPT=""

cut_off() { # removes every rule this script added
  local r
  for r in "${RULES[@]:-}"; do
    [ -n "$r" ] || continue
    # shellcheck disable=SC2086
    docker exec "$NODE" $r > /dev/null 2>&1
  done
  RULES=()
}
cleanup() {
  cut_off
  stop_forwards
  k delete clusterrolebinding chaos-pc-viewer --ignore-not-found > /dev/null 2>&1
  helm --kube-context "$CTX" uninstall "$REL" -n "$NS" > /dev/null 2>&1
  k delete namespace "$NS" --ignore-not-found --wait=false > /dev/null 2>&1
}
trap cleanup EXIT

say "install one replica into $NS"
k create namespace "$NS" > /dev/null 2>&1 || true
helm --kube-context "$CTX" upgrade --install "$REL" "$here/../charts/vinaire" -n "$NS" \
  --set image.repository="$IMAGE_REPO" --set image.tag="$IMAGE_TAG" --set image.pullPolicy=Never \
  --set replicaCount=1 --set authMode=token --set cookie.secure=false \
  --wait --timeout 240s > /dev/null || die "install failed"
k -n "$NS" create serviceaccount chaos-viewer > /dev/null
k create clusterrolebinding chaos-pc-viewer --clusterrole=view --serviceaccount="$NS:chaos-viewer" > /dev/null
TOKEN=$(k -n "$NS" create token chaos-viewer --duration=1h)
POD=$(k -n "$NS" get pods -l app.kubernetes.io/instance="$REL" -o jsonpath='{.items[0].metadata.name}')
NODE=$(k -n "$NS" get pod "$POD" -o jsonpath='{.spec.nodeName}')
POD_IP=$(k -n "$NS" get pod "$POD" -o jsonpath='{.status.podIP}')
API_IP=$(k get svc kubernetes -n default -o jsonpath='{.spec.clusterIP}')
NODE_IP=$(k get node "$NODE" -o jsonpath='{.status.addresses[?(@.type=="InternalIP")].address}')
IPT=$(docker exec "$NODE" sh -c 'for c in iptables iptables-legacy iptables-nft; do command -v $c > /dev/null 2>&1 && echo $c; done')
pf "$CTX" "$NS" "pod/$POD" $P 8080 || exit 1
COOKIE=$(login $P "$TOKEN"); [ -n "$COOKIE" ] || die "login failed"

marker() { k -n "$NS" run "$1" --image=rancher/mirrored-pause:3.6 --restart=Never > /dev/null || die "create pod $1"; }
unmark() { k -n "$NS" delete pod "$1" --grace-period=0 --force > /dev/null 2>&1; }
# look <old> <new> - one request: "stale" (200 with the deleted pod or without the new one), "fresh" (200 and right) or the status
look() {
  local out code
  out=$(curl -s --max-time 20 -w '\n%{http_code}' -H "Cookie: vinaire_session=$COOKIE" "http://localhost:$P/api/v1/pods?namespace=$NS")
  code=$(printf '%s' "$out" | tail -n 1)
  [ "$code" = 200 ] || { echo "$code"; return; }
  if printf '%s' "$out" | grep -q "\"$1\"" || ! printf '%s' "$out" | grep -q "\"$2\""; then echo stale; else echo fresh; fi
}
# watch_after_cut <old> <new> <seconds> - asks every second after the cut until three fresh answers in a row
watch_after_cut() {
  local start=$SECONDS got t trace="" fresh=0
  LAST_STALE=-1 FIRST_ERROR=-1 FIRST_FRESH=-1
  while [ $((SECONDS-start)) -lt "$3" ]; do
    t=$((SECONDS-start)); got=$(look "$1" "$2"); trace="$trace ${t}s:$got"
    case "$got" in
      stale) LAST_STALE=$((SECONDS-start)); fresh=0 ;;
      fresh) [ "$FIRST_FRESH" = -1 ] && FIRST_FRESH=$t; fresh=$((fresh+1)); [ $fresh -ge 3 ] && break ;;
      *) [ "$FIRST_ERROR" = -1 ] && FIRST_ERROR=$t; fresh=0 ;;
    esac
    sleep 1
  done
  echo "   timeline:$trace"
}
drop() { # drop <chain> <match...> - a raw-table DROP with every iptables front-end the node has, remembered for cut_off
  local chain=$1 c n=0; shift
  for c in $IPT; do
    if docker exec "$NODE" "$c" -t raw -I "$chain" 1 "$@" -j DROP > /dev/null 2>&1; then
      RULES+=("$c -t raw -D $chain $* -j DROP"); n=$((n+1))
    fi
  done
  [ "$n" -gt 0 ] || die "could not add an iptables rule on $NODE"
}
# the local ports of the pod's established connections to the API server, read in its network namespace
api_ports() {
  local id pid
  id=$(docker exec "$NODE" crictl ps -q --label "io.kubernetes.pod.name=$POD" | head -1)
  pid=$(docker exec "$NODE" crictl inspect -o go-template --template '{{.info.pid}}' "$id")
  # state 01 is established; the remote port is 443 (the Service) - column 3 is "address:port" in hex
  docker exec "$NODE" sh -c "cat /proc/$pid/net/tcp /proc/$pid/net/tcp6" | awk '$4=="01" { split($3,r,":"); split($2,l,":"); if (r[2]=="01BB" || r[2]=="192B") print l[2] }' \
    | while read -r hex; do echo $((16#$hex)); done
}

warm() { # warm <marker> - the pod is in the list, so the informer works and the access answer is remembered
  marker "$1"
  local got=""
  for _ in $(seq 1 30); do got=$(look nothing-like-this "$1"); [ "$got" = fresh ] && return 0; sleep 1; done
  die "the list does not show $1: $got"
}

say "1. the open connections to the API server go silently dead"
sleep 35   # past the settle time of anything that failed at start-up
warm before-one
PORTS=$(api_ports)
[ -n "$PORTS" ] || die "no established connection to the API server found"
echo "   connections to the API server from the pod: $(echo $PORTS | wc -w)"
for port in $PORTS; do
  drop PREROUTING -p tcp -s "$POD_IP" --sport "$port"
  drop OUTPUT -p tcp -d "$POD_IP" --dport "$port"
done
unmark before-one; marker after-one
watch_after_cut before-one after-one 240
A_STALE=$LAST_STALE A_ERROR=$FIRST_ERROR A_FRESH=$FIRST_FRESH
[ "$A_FRESH" != -1 ] && ok "the list is right again ${A_FRESH}s after the cut" || bad "the list was not right again within 240s"
[ "$A_STALE" -le 120 ] && ok "old data was last shown ${A_STALE}s after the cut" || bad "old data was still shown ${A_STALE}s after the cut"
cut_off
unmark after-one

say "2. everything between Vinaire and the API server goes silent"
sleep 45
warm before-two
for d in $API_IP $NODE_IP; do drop PREROUTING -s "$POD_IP" -d "$d"; done
drop OUTPUT -p tcp -d "$POD_IP" --sport 6443
drop PREROUTING -p tcp -d "$POD_IP" --sport 6443
unmark before-two; marker after-two
watch_after_cut before-two after-two 120
B_STALE=$LAST_STALE B_ERROR=$FIRST_ERROR
[ "$B_STALE" -le 20 ] && ok "old data was last shown ${B_STALE}s after the cut (then errors, first at ${B_ERROR}s)" || bad "old data was still shown ${B_STALE}s after a total cut"
cut_off
back=$(wait_status fresh 120 look before-two after-two)
check "the list is right again after the cut is lifted" fresh "$back"
unmark after-two

say "3. Vinaire's own ServiceAccount may no longer list or watch pods"
sleep 45
warm before-three
SA=$(k -n "$NS" get pod "$POD" -o jsonpath='{.spec.serviceAccountName}')
check "Vinaire may list pods now" yes "$(k auth can-i list pods --all-namespaces --as="system:serviceaccount:$NS:$SA" 2>/dev/null)"
k delete clusterrolebinding -l app.kubernetes.io/instance="$REL" > /dev/null || die "delete the binding"
check "and not any more" no "$(k auth can-i list pods --all-namespaces --as="system:serviceaccount:$NS:$SA" 2>/dev/null)"
start=$SECONDS prev=before-three i=0 worst=0 wrong=0 refused_at=-1
while [ $((SECONDS-start)) -lt "$REVOKE_SECONDS" ]; do
  i=$((i+1)); new="after-three-$i"
  unmark "$prev"; marker "$new"
  made=$SECONDS got=""
  while [ $((SECONDS-made)) -lt 60 ]; do got=$(look "$prev" "$new"); [ "$got" = fresh ] && break; sleep 1; done
  took=$((SECONDS-made))
  [ "$got" = fresh ] || { wrong=$((wrong+1)); echo "   at $((SECONDS-start))s the list still says: $got"; }
  [ "$took" -gt "$worst" ] && worst=$took
  if [ "$refused_at" = -1 ] && grep -q 'pods is forbidden' <<<"$(k -n "$NS" logs "$POD" 2>&1)"; then
    refused_at=$((SECONDS-start)); echo "   the informer was refused ${refused_at}s after the right was taken away"
  fi
  prev=$new
  sleep 30
done
[ "$refused_at" != -1 ] && ok "the watch ended and was refused (noticed at ${refused_at}s)" || bad "the informer was never refused in ${REVOKE_SECONDS}s"
check "lists that were not right within 60 s" 0 "$wrong"
ok "slowest new pod to appear: ${worst}s ($i pods)"

say "result"
{
  echo "## The pod list from the informer's copy: how old can it be"
  echo
  echo "| What happened | Old data last shown | First error | Right again |"
  echo "|---|---|---|---|"
  echo "| the open connections to the API server go silently dead | ${A_STALE}s | ${A_ERROR}s | ${A_FRESH}s |"
  echo "| all traffic to the API server goes silent | ${B_STALE}s | ${B_ERROR}s | after the cut is lifted |"
  echo "| Vinaire's ServiceAccount loses list and watch of pods | slowest new pod shown after ${worst}s; informer refused at ${refused_at}s | - | - |"
  echo
  echo "-1 means never. One replica on a single-node k3d; $((i)) pods created in scenario 3 over ${REVOKE_SECONDS}s."
} | tee "$REPORT"
[ -n "${GITHUB_STEP_SUMMARY:-}" ] && cat "$REPORT" >> "$GITHUB_STEP_SUMMARY"
[ "$fails" -gt 0 ] && k -n "$NS" logs "$POD" --tail=60 | cut -c1-300
finish
