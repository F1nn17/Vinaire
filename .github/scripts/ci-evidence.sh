#!/usr/bin/env bash
# The evidence a release carries (Roadmap Phase 137): what the required CI jobs concluded for exactly the released commit,
# the coverage measured there, and the commit itself. The Release workflow's gate collects it before anything is built,
# the publishing job signs the archive with cosign and attaches it to the GitHub Release.
#
#   ci-evidence.sh <40-hex sha> <out.tar.gz>
#
# Exit 1 (and no archive) when a required run is missing or one of its jobs did not succeed, or the coverage is missing.
# Environment:
#   EVIDENCE_REPO          owner/name (default $GITHUB_REPOSITORY); the token comes from GH_TOKEN (gh)
#   FULL_VERIFICATION      "skipped" when the release was asked for without it; anything else requires it
#   EVIDENCE_FIXTURE_DIR   tests only: runs.json, jobs-<run id>.json and coverage.txt instead of the API
set -euo pipefail

sha="${1:-}"
out="${2:-}"
repo="${EVIDENCE_REPO:-${GITHUB_REPOSITORY:-}}"
fix="${EVIDENCE_FIXTURE_DIR:-}"
full="${FULL_VERIFICATION:-required}"

die() { echo "::error::$*"; exit 1; }
printf '%s' "$sha" | grep -Eq '^[0-9a-f]{40}$' || die "usage: ci-evidence.sh <full 40-character commit sha> <out.tar.gz>"
[ -n "$out" ] || die "usage: ci-evidence.sh <sha> <out.tar.gz>"
command -v jq > /dev/null || die "jq is required"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
dir="$work/ci-evidence"
mkdir -p "$dir"

if [ -n "$fix" ]; then
  cp "$fix/runs.json" "$work/runs.json"
else
  gh api --paginate "repos/$repo/actions/runs?head_sha=$sha&per_page=100" --jq '[.workflow_runs[]]' | jq -s 'add // []' > "$work/runs.json"
fi

: > "$work/runs.ndjson"
collect() { # collect <workflow file> <event> <required: yes|no>
  local run id jobs bad
  run=$(jq -c --arg sha "$sha" --arg wf ".github/workflows/$1" --arg ev "$2" '
    [ .[] | select(.head_sha == $sha and .event == $ev and ((.path // "") | startswith($wf))) ] | sort_by(.created_at) | last // empty' "$work/runs.json")
  if [ -z "$run" ]; then
    [ "$3" = yes ] && die "no $2 run of $1 for $sha"
    return 0
  fi
  id=$(printf '%s' "$run" | jq -r .id)
  if [ -n "$fix" ]; then
    jobs=$(cat "$fix/jobs-$id.json")
  else
    jobs=$(gh api --paginate "repos/$repo/actions/runs/$id/jobs?per_page=100" --jq '[.jobs[]]' | jq -s 'add // []')
  fi
  if [ "$3" = yes ]; then
    [ "$(printf '%s' "$run" | jq -r '.conclusion // "none"')" = success ] || die "$1 ($2) did not succeed for $sha"
    bad=$(printf '%s' "$jobs" | jq -r '[.[] | select(.conclusion != "success" and .conclusion != "skipped") | .name] | join(", ")')
    [ -z "$bad" ] || die "$1 ($2): these jobs did not succeed: $bad"
    [ "$(printf '%s' "$jobs" | jq '[.[] | select(.conclusion == "success")] | length')" -gt 0 ] || die "$1 ($2): no job succeeded"
  fi
  printf '%s' "$jobs" | jq -c --argjson run "$run" --arg wf "$1" --arg ev "$2" '
    {workflow: $wf, event: $ev, runId: $run.id, url: $run.html_url, conclusion: $run.conclusion,
     jobs: [ .[] | {name, conclusion, url: .html_url} ]}' >> "$work/runs.ndjson"
  if [ "$1" = ci.yml ] && [ "$2" = push ]; then coverage_run=$id; fi
}

coverage_run=""
collect ci.yml push yes
collect security.yml push yes
if [ "$full" = skipped ]; then collect ci.yml workflow_dispatch no; else collect ci.yml workflow_dispatch yes; fi
collect codeql.yml push no

if [ -n "$fix" ]; then
  cp "$fix/coverage.txt" "$dir/coverage.txt" 2> /dev/null || die "no coverage in the CI run"
else
  gh run download "$coverage_run" --repo "$repo" --name coverage --dir "$dir" || die "no coverage artifact in CI run $coverage_run"
  [ -f "$dir/coverage.txt" ] || die "the coverage artifact of run $coverage_run has no coverage.txt"
fi

jq -s --arg sha "$sha" --arg repo "$repo" --arg full "$full" --arg at "$(date -u +%Y-%m-%dT%H:%M:%SZ)" \
  '{repository: $repo, commit: $sha, collectedAt: $at, fullVerification: (if $full == "skipped" then "skipped" else "passed" end), runs: .}' \
  "$work/runs.ndjson" > "$dir/results.json"
printf '%s\n' "$sha" > "$dir/SHA"

tar -C "$work" -czf "$out" ci-evidence
echo "CI evidence for $sha: $(jq '[.runs[].jobs[]] | length' "$dir/results.json") jobs -> $out"
