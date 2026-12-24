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

{
  echo "# CI status"
  echo
  echo "Written by a weekly workflow ([ci-status.yml](../.github/workflows/ci-status.yml)); don't edit by hand. A snapshot, not a"
  echo "live view: the Actions tab is the source."
  echo
  echo "- Date: $(date -u +%Y-%m-%d)"
  echo "- Head of main: \`$sha\`"
  echo "- Coverage baseline (CI fails on a drop of more than 0.5 points): $(jq -r '"Go \(.go)% of statements, frontend logic \(.frontend)% of lines"' "$root/.github/coverage-baseline.json" | tr -d '\r')"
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
} > "$out"
echo "wrote $out"
