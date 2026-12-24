#!/usr/bin/env bash
# Writes docs/ci-status.md: how the checks of main stand (Roadmap Phase 137). Run weekly by .github/workflows/ci-status.yml,
# which opens a pull request with the result.
#
#   ci-status.sh [out.md]          GH_TOKEN for gh; repository from $GITHUB_REPOSITORY or EVIDENCE_REPO
set -euo pipefail

out="${1:-docs/ci-status.md}"
repo="${EVIDENCE_REPO:-${GITHUB_REPOSITORY:?set GITHUB_REPOSITORY}}"
root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
sha=$(gh api "repos/$repo/commits/main" --jq .sha)

# alert_table <triage file>: reads "number tool rule path" lines and prints one row per decision and rule
alert_table() {
  awk -F'\t' '
    FNR == NR {
      if ($0 ~ /^#/ || NF < 3) next
      n = split($1, parts, ",")
      for (i = 1; i <= n; i++) {
        m = split(parts[i], r, "-")
        for (a = r[1] + 0; a <= r[m] + 0; a++) { decision[a] = $2; reason[a] = $3 }
      }
      next
    }
    NF >= 3 {
      a = $1 + 0
      d = (a in decision) ? decision[a] : "not triaged"
      why = (a in reason) ? reason[a] : ""
      key = $2 " | " $3 " | " d " | " why
      if (!(key in seen)) { order[++k] = key; seen[key] = "#" $1 } else seen[key] = seen[key] " #" $1
      total++
    }
    END {
      if (!total) { print "None open."; exit }
      print "| Tool | Rule | Decision | Reason | Alerts |"
      print "|---|---|---|---|---|"
      for (i = 1; i <= k; i++) print "| " order[i] " | " seen[order[i]] " |"
    }' "$1" -
}

{
  echo "# CI status"
  echo
  echo "Written by a weekly workflow ([ci-status.yml](../.github/workflows/ci-status.yml)); don't edit by hand. A snapshot, not a"
  echo "live view: the Actions tab is the source."
  echo
  echo "- Date: $(date -u +%Y-%m-%d)"
  echo "- Head of main: \`$sha\`"
  echo "- Coverage baseline (CI fails on a drop of more than 0.5 points): $(jq -r '"Go \(.go)% of statements, frontend logic \(.frontend)% of lines, screens \(.screens)% of lines"' "$root/.github/coverage-baseline.json" | tr -d '\r')"
  echo
  echo "## Newest run of each workflow on main"
  echo
  echo "| Workflow | Result | Date | Commit | Run |"
  echo "|---|---|---|---|---|"
  for wf in ci.yml security.yml codeql.yml scorecard.yml mutation.yml image-policy.yml release.yml; do
    # a workflow that does not exist on main yet answers 404: that is "no run", not a failure of this script
    line=$(gh api "repos/$repo/actions/workflows/$wf/runs?branch=main&status=completed&per_page=1" \
      --jq '.workflow_runs[0] | select(.) | "\(.conclusion)\t\(.created_at[0:10])\t\(.head_sha[0:7])\t\(.html_url)"' 2> /dev/null) || line=""
    if [ -z "$line" ]; then
      echo "| $wf | no run | | | |"
    else
      IFS=$'\t' read -r conclusion date short url <<< "$line"
      echo "| $wf | $conclusion | $date | \`$short\` | [run]($url) |"
    fi
  done

  echo
  echo "## Open code scanning alerts"
  echo
  echo "Decisions are kept by alert number in [alert-triage.tsv](../.github/alert-triage.tsv). Nothing is dismissed by this"
  echo "file: dismissing an alert on GitHub is the owner's action."
  echo
  # the token may not be allowed to read the alerts, or there may be none yet: say so, don't fail the report
  if alerts=$(gh api --paginate "repos/$repo/code-scanning/alerts?state=open&per_page=100" \
    --jq '.[] | "\(.number)\t\(.tool.name)\t\(.rule.id)\t\(.most_recent_instance.location.path)"' 2> /dev/null); then
    printf '%s\n' "$alerts" | tr -d '\r' | alert_table "$root/.github/alert-triage.tsv"
  else
    echo "Not available: the alerts could not be read."
  fi
} > "$out"
echo "wrote $out"
