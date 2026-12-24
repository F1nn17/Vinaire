#!/usr/bin/env bash
# Tests of the chart's alert rules (Roadmap Phase 141): renders the PrometheusRule, then `promtool check rules` and
# `promtool test rules` with scripts/alerts/alerts_test.yaml, where every alert has a case in which it fires and one in which it
# stays silent. The annotations are dropped before testing (they are static text; the test is about when an alert fires).
#
#   scripts/test-alerts.sh [promtool command]
#
# Needs: helm, awk and promtool (.github/scripts/install-tools.sh helm promtool). A different command may be given, e.g.
# "docker run --rm -v $PWD:/w -w /w --entrypoint promtool prom/prometheus".
set -euo pipefail
here="$(cd "$(dirname "$0")" && pwd)"
promtool="${1:-promtool}"
out="$here/alerts/.rules.yaml"
trap 'rm -f "$out"' EXIT

helm template vinaire "$here/../charts/vinaire" -n vinaire \
  --api-versions monitoring.coreos.com/v1 --set metrics.enabled=true --set metrics.prometheusRule.enabled=true \
  --show-only templates/prometheusrule.yaml \
  | tr -d '\r' \
  | awk '
      /^spec:/ {spec=1; next}
      !spec {next}
      skip && match($0, /[^ ]/) && RSTART > skip {next}
      {skip=0}
      /^ *annotations:/ {skip=index($0, "a"); next}
      {sub(/^  /, ""); print}
    ' > "$out"
grep -q 'alert: ' "$out" || { echo "no alert rules were rendered" >&2; exit 1; }

cd "$here/alerts"
$promtool check rules .rules.yaml
$promtool test rules alerts_test.yaml
