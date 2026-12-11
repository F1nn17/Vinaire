#!/usr/bin/env bash
# The release gate's check that FULL VERIFICATION ran for exactly this commit (VAI-08).
#
#   verify-gate.sh <40-hex commit sha>
#
# Full verification is a run of ci.yml started by hand (workflow_dispatch) on the commit: it runs the jobs that a push to
# main skips (integration + e2e, Keycloak browser, chart upgrade, both HA drills) and ends with one job, named
# "Full verification passed", that succeeds only if all of them did. This script finds that run through the API by
# workflow + head_sha and decides:
#
#   pass     the NEWEST dispatch run of the workflow for this exact sha is completed/success AND its job
#            "Full verification passed" is completed/success
#   fail     no such run (it must be started first), a run for another sha (never matched), a run that is
#            failure / cancelled / skipped / anything but success, a summary job missing or not success
#   wait     a run still queued or in progress: polled every GATE_POLL_SECONDS up to GATE_TIMEOUT_SECONDS, then fail
#
# Exit status: 0 pass, 1 fail (including the timeout). Environment:
#   GATE_REPO              owner/name (default: $GITHUB_REPOSITORY); the token comes from GH_TOKEN (gh)
#   GATE_WORKFLOW          workflow file (default ci.yml)
#   GATE_JOB_NAME          the summary job (default "Full verification passed")
#   GATE_TIMEOUT_SECONDS   default 1800; GATE_POLL_SECONDS default 30
#   GATE_FIXTURE_DIR       tests only: read runs.json (array of runs) and jobs.json (array of jobs) from here
#                          instead of the API
set -uo pipefail

sha="${1:-}"
workflow="${GATE_WORKFLOW:-ci.yml}"
jobname="${GATE_JOB_NAME:-Full verification passed}"
timeout="${GATE_TIMEOUT_SECONDS:-1800}"
poll="${GATE_POLL_SECONDS:-30}"
repo="${GATE_REPO:-${GITHUB_REPOSITORY:-}}"
fix="${GATE_FIXTURE_DIR:-}"

err() { echo "::error::$*"; }

if ! printf '%s' "$sha" | grep -Eq '^[0-9a-f]{40}$'; then
  err "usage: verify-gate.sh <full 40-character commit sha>"
  exit 1
fi
command -v jq > /dev/null || { err "jq is required"; exit 1; }

fetch_runs() {
  if [ -n "$fix" ]; then cat "$fix/runs.json"; return; fi
  gh api --paginate "repos/$repo/actions/workflows/$workflow/runs?head_sha=$sha&event=workflow_dispatch&per_page=100" \
    --jq '[.workflow_runs[]]' | jq -s 'add // []'
}
fetch_jobs() { # fetch_jobs run_id
  if [ -n "$fix" ]; then cat "$fix/jobs.json"; return; fi
  gh api --paginate "repos/$repo/actions/runs/$1/jobs?per_page=100" --jq '[.jobs[]]' | jq -s 'add // []'
}

hint="run the workflow first: gh workflow run $workflow --ref main -f sha=$sha (Actions -> CI -> Run workflow), wait for it to pass, then release again, or release with fullVerification=false (an explicit, logged exception)"
deadline=$(( $(date +%s) + timeout ))

while :; do
  runs=$(fetch_runs) || { err "could not list the runs of $workflow for $sha"; exit 1; }
  # Only runs of exactly this commit, started by hand. The API filters by head_sha too, but the decision does not rely on it.
  newest=$(printf '%s' "$runs" | jq -c --arg sha "$sha" --arg wf ".github/workflows/$workflow" '
    [ .[] | select(.head_sha == $sha and .event == "workflow_dispatch" and ((.path // "") | startswith($wf))) ]
    | sort_by(.created_at) | last // empty')
  if [ -z "$newest" ]; then
    err "no full-verification run of $workflow exists for $sha - $hint"
    exit 1
  fi
  id=$(printf '%s' "$newest" | jq -r '.id')
  status=$(printf '%s' "$newest" | jq -r '.status')
  conclusion=$(printf '%s' "$newest" | jq -r '.conclusion // "none"')
  url=$(printf '%s' "$newest" | jq -r '.html_url')

  if [ "$status" != "completed" ]; then
    echo "full verification: $status ($url)"
    if [ "$(date +%s)" -ge "$deadline" ]; then
      err "full verification for $sha did not finish within ${timeout}s: $url"
      exit 1
    fi
    sleep "$poll"
    continue
  fi
  if [ "$conclusion" != "success" ]; then
    err "full verification concluded '$conclusion' for $sha: $url - fix it and run it again ($hint)"
    exit 1
  fi

  jobs=$(fetch_jobs "$id") || { err "could not list the jobs of run $id"; exit 1; }
  job=$(printf '%s' "$jobs" | jq -c --argjson id "$id" --arg n "$jobname" '
    [ .[] | select(.name == $n and (.run_id // $id) == $id) ] | last // empty')
  if [ -z "$job" ]; then
    err "run $id has no job named '$jobname' - $url"
    exit 1
  fi
  jstatus=$(printf '%s' "$job" | jq -r '.status')
  jconclusion=$(printf '%s' "$job" | jq -r '.conclusion // "none"')
  if [ "$jstatus" != "completed" ] || [ "$jconclusion" != "success" ]; then
    err "job '$jobname' is $jstatus/$jconclusion in run $id for $sha: $url"
    exit 1
  fi
  echo "full verification: '$jobname' succeeded for $sha ($url)"
  exit 0
done
