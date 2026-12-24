#!/usr/bin/env bash
# The load-test scenarios (Roadmap Phase 140) against a running Vinaire. It only reads.
#
#   scripts/perf/run.sh <loadtest-binary> <url[,url...]> <tokens-file> <out-dir> [scenario ...]
#
# Scenarios: s50 (50 people), s200 (200 people), ws (200 people with 200 open WebSockets). Each person signs in
# with its own token (token i for person i) and pauses THINK (default 1s, 50-150 % of it) between requests.
# Vinaire must run with TRUST_FORWARDED_FOR=true and list this machine in TRUSTED_PROXIES: every person claims an address of its own, else the sign-in
# limit per address stops the run at 60 people. EXTRA_ARGS are passed to the load tool (logs, exec, clusters).
set -euo pipefail

lt=$1 url=$2 tokens=$3 out=$4
shift 4
[ $# -gt 0 ] || set -- s50 s200 ws
DURATION=${DURATION:-60s}
THINK=${THINK:-1s}
PATHS=${PATHS:-/api/v1/namespaces,/api/v1/nodes,/api/v1/pods,/api/v1/capacity,/api/v1/search?q=web-19,/api/v1/search?q=no-such-object}
mkdir -p "$out"
for s in "$@"; do
  case $s in
    s50) args="-users 50" ;;
    s200) args="-users 200" ;;
    ws) args="-users 200 -websockets 200" ;;
    *) echo "unknown scenario $s" >&2; exit 2 ;;
  esac
  # errors make the tool exit 1: the report still counts, the judge decides
  # shellcheck disable=SC2086
  "$lt" -url "$url" -tokens-file "$tokens" -forwarded-for -duration "$DURATION" -think "$THINK" -paths "$PATHS" $args ${EXTRA_ARGS:-} -json >"$out/$s.json" || true
  [ -s "$out/$s.json" ] || { echo "$s: no report" >&2; exit 1; }
done
