#!/usr/bin/env bash
# Runs scenarios against a Vinaire binary started on this machine (Linux), recording its peak memory and CPU time.
#
#   scripts/perf/local.sh <vinaire-binary> <loadtest-binary> <tokens-file> <out-dir> [scenario ...]
#
# KUBECONFIG must point at the disposable, seeded cluster (current context). Every scenario gets a fresh process.
# With CHURN=1 the ws scenario also restarts one seeded Deployment a second, so the sockets have events to carry;
# <out-dir>/ws.churn says how many restarts were accepted. <scenario>.metrics is what Vinaire counted (the live-update
# figures among it), scraped just before it is stopped.
set -euo pipefail

server=$1 lt=$2 tokens=$3 out=$4
shift 4
[ $# -gt 0 ] || set -- s50 s200 ws
here=$(cd "$(dirname "$0")" && pwd)
port=${PORT:-18080}
url=http://${HOST:-127.0.0.1}:$port
mkdir -p "$out"
pid=
trap '[ -z "$pid" ] || kill "$pid" 2>/dev/null || true' EXIT

for s in "$@"; do
  # plain http on the loopback of the bench machine: these two switches are for the bench only
  env PORT="$port" AUTH_MODE="${AUTH_MODE:-token}" AUTH_ALLOW_INSECURE_TOKEN_LOGIN=true COOKIE_SECURE=false \
    TRUSTED_PROXIES=127.0.0.1 TRUST_FORWARDED_FOR=true LOG_LEVEL=warn METRICS_ADDR="127.0.0.1:${METRICS_PORT:-19090}" \
    "$server" >"$out/$s.server.log" 2>&1 &
  pid=$!
  for _ in $(seq 1 60); do curl -sf "$url/readyz" >/dev/null && break; sleep 1; done
  curl -sf "$url/readyz" >/dev/null || { echo "Vinaire did not become ready" >&2; tail -20 "$out/$s.server.log" >&2; exit 1; }
  sleep 5 # the informers' first sync
  churn=
  if [ "${CHURN:-}" = 1 ] && [ "$s" = ws ]; then
    : >"$out/$s.churn"
    (i=0; while true; do
      i=$((i % 200 + 1))
      if kubectl -n "perf-$i" rollout restart "deployment/web-$i" >/dev/null 2>&1; then echo ok; else echo failed; fi >>"$out/$s.churn"
      sleep 1
    done) &
    churn=$!
  fi
  "$here/run.sh" "$lt" "$url" "$tokens" "$out" "$s"
  [ -z "$churn" ] || kill "$churn" 2>/dev/null || true
  sleep 3 # what was already on its way through the server
  curl -sf "http://127.0.0.1:${METRICS_PORT:-19090}/metrics" >"$out/$s.metrics" || true
  if [ -r "/proc/$pid/status" ]; then
    printf 'rss_mib=%s\ncpu_s=%s\n' \
      "$(awk '/^VmHWM/ {printf "%d", $2/1024}' "/proc/$pid/status")" \
      "$(awk -v hz="$(getconf CLK_TCK)" '{printf "%d", ($14+$15)/hz}' "/proc/$pid/stat")" >"$out/$s.json.server"
  fi
  kill "$pid"
  wait "$pid" 2>/dev/null || true
  pid=
done
