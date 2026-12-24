#!/usr/bin/env bash
# Shared helpers of the drills (Roadmap Phase 141). Sourced, not run.
fails=0
PIDS=()
say()  { printf '\n== %s\n' "$*"; }
ok()   { printf '   ok   %s\n' "$*"; }
bad()  { printf '   FAIL %s\n' "$*"; fails=$((fails+1)); }
check() { if [ "$2" = "$3" ]; then ok "$1 ($3)"; else bad "$1 - wanted $2, got $3"; fi; }
die()  { echo "FATAL: $*" >&2; exit 1; }
stop_forwards() { for p in "${PIDS[@]:-}"; do [ -n "$p" ] && kill "$p" 2>/dev/null; done; PIDS=(); }

# pf <context> <namespace> <target> <local port> <pod port> - forwards a port and waits for /healthz (port 8080 targets) or /metrics
pf() {
  kubectl --context "$1" -n "$2" port-forward "$3" "$4:$5" > /dev/null 2>&1 &
  PIDS+=("$!")
  local path=/healthz; [ "$5" = 9090 ] && path=/metrics
  for _ in $(seq 1 60); do curl -sf "http://localhost:$4$path" > /dev/null && return 0; sleep 0.5; done
  echo "port-forward to $3 did not come up" >&2; return 1
}

# login <port> <token> - prints the session cookie
login() {
  curl -si --max-time 30 -X POST -H "Origin: http://localhost:$1" -H 'Content-Type: application/json' -d "{\"token\":\"$2\"}" "http://localhost:$1/api/v1/auth/login" \
    | tr -d '\r' | sed -n 's/^[Ss]et-[Cc]ookie: vinaire_session=\([^;]*\).*/\1/p' | head -1
}
# api <port> <cookie> <method> <path> [curl args...] - prints the body, then the status on the last line
api() {
  local port=$1 cookie=$2 method=$3 path=$4; shift 4
  curl -s --max-time 60 -w '\n%{http_code}' -X "$method" -H "Origin: http://localhost:$port" -H "Cookie: vinaire_session=$cookie" "$@" "http://localhost:$port$path"
}
status_of() { api "$@" | tail -1; }
body_of()   { api "$@" | sed '$d'; }
me() { status_of "$1" "$2" GET /api/v1/auth/me; }
# wait_status <want> <seconds> <command...> - polls until the command prints the status; prints the last one
wait_status() {
  local want=$1 limit=$2 got="" start=$SECONDS; shift 2
  while :; do
    got=$("$@"); [ "$got" = "$want" ] && break
    [ $((SECONDS-start)) -ge "$limit" ] && break
    sleep 1
  done
  printf %s "$got"
}
admin_token() { # admin_token <context> <namespace> <name> - a cluster-admin ServiceAccount token
  kubectl --context "$1" -n "$2" create serviceaccount "$3" > /dev/null 2>&1
  kubectl --context "$1" create clusterrolebinding "drill-$2-$3" --clusterrole=cluster-admin --serviceaccount="$2:$3" > /dev/null 2>&1
  kubectl --context "$1" -n "$2" create token "$3" --duration=12h
}
# the address of a k3d cluster's server on a docker network, and its CA (base64)
node_ip() { docker inspect -f "{{(index .NetworkSettings.Networks \"$2\").IPAddress}}" "k3d-$1-server-0"; }
cluster_ca() { kubectl config view --raw --minify --context "k3d-$1" -o jsonpath='{.clusters[0].cluster.certificate-authority-data}'; }
# add_cluster <port> <cookie> <name> <cluster> <network> <token> - prints the HTTP status
add_cluster() {
  local ip ca body; ip=$(node_ip "$4" "$5"); ca=$(cluster_ca "$4" | base64 -d)
  body=$(jq -n --arg n "$3" --arg s "https://$ip:6443" --arg t "$6" --arg c "$ca" '{name:$n, server:$s, token:$t, caData:$c}')
  status_of "$1" "$2" POST /api/v1/clusters -H 'Content-Type: application/json' --data-binary "$body"
}
# load_image <image> <cluster> - puts a local image on the cluster's single server node (k3d image import can hang)
load_image() { docker save "$1" | docker exec -i "k3d-$2-server-0" ctr -n k8s.io images import - > /dev/null; }
finish() {
  echo
  if [ "$fails" -gt 0 ]; then echo "$fails check(s) FAILED"; exit 1; fi
  echo "all checks passed"
}
