#!/usr/bin/env bash
# "Not worse than the baseline by more than 20 %" (Roadmap Phase 140). The baseline is not a number written down
# somewhere: shared CI runners differ from each other and from one night to the next by far more than 20 %. It is
# a COMMIT (scripts/perf/baseline-ref), built here and measured on the same machine, taking turns with the code
# under test (base, head, base, head, ...); the medians of ROUNDS runs are compared.
#
#   KUBECONFIG=... scripts/perf/compare.sh <tokens-file> <out-dir>
#
# Move the baseline on purpose, in a reviewed change, when a slowdown is accepted or to lock in a gain.
set -euo pipefail

tokens=$(realpath "$1") out=$(mkdir -p "$2" && realpath "$2")
here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/../.." && pwd)
ROUNDS=${ROUNDS:-3}
TOLERANCE=${TOLERANCE:-20}
SCENARIOS=${SCENARIOS:-s50 s200}
ref=$(grep -v '^#' "$here/baseline-ref" | head -1)

git -C "$root" worktree add --detach --force "$out/base-src" "$ref" >/dev/null
trap 'git -C "$root" worktree remove --force "$out/base-src" >/dev/null 2>&1 || true' EXIT
(cd "$out/base-src/backend" && go build -o "$out/vinaire-base" .)
(cd "$root/backend" && go build -o "$out/vinaire-head" . && go build -o "$out/loadtest" ./cmd/vinaire-loadtest)

for i in $(seq 1 "$ROUNDS"); do
  for side in base head; do
    # shellcheck disable=SC2086
    "$here/local.sh" "$out/vinaire-$side" "$out/loadtest" "$tokens" "$out/$side-$i" $SCENARIOS
  done
done

for s in $SCENARIOS; do
  base= head=
  for i in $(seq 1 "$ROUNDS"); do
    base+="$out/base-$i/$s.json," head+="$out/head-$i/$s.json,"
  done
  echo "== $s: baseline ${ref:0:12} against this commit (median of $ROUNDS)"
  "$out/loadtest" compare -base "$base" -head "$head" -tolerance "$TOLERANCE" || echo "failed: $s"
done | tee "$out/verdict.txt"

table=()
for s in $SCENARIOS; do
  for i in $(seq 1 "$ROUNDS"); do table+=("base-$s-$i=$out/base-$i/$s.json" "head-$s-$i=$out/head-$i/$s.json"); done
done
python3 "$here/summary.py" "${table[@]}" >"$out/summary.md"
! grep -q '^failed:' "$out/verdict.txt"
