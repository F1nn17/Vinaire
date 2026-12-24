#!/usr/bin/env bash
# The scenarios the reads do not cover (Roadmap Phase 144), against a Vinaire binary on this machine: logs and pod
# terminals, several registered clusters, and sign-in through a Keycloak. Disposable cluster only, already seeded
# (seed.sh, its tokens, and "seed.sh real" for the logs and terminals). KUBECONFIG must point at it.
#
#   scripts/perf/extra.sh <vinaire-binary> <loadtest-binary> <tokens-file> <out-dir> [logs-exec|clusters|oidc ...]
#
# - logs-exec: 50 people reading as usual, each also following a log (50) and 20 of them typing in a terminal.
# - clusters: 1, 3 and 5 registered clusters. They are aliases of the SAME cluster (separate kubeconfig contexts), so
#   what it shows is what Vinaire itself pays per cluster (informers, clients), not what separate API servers add.
# - oidc: 200 people (users made here) sign in through a Keycloak (a container started here, development mode, dev realm of this
#   repository, over plain http on the loopback; the bench's own switches) and then read their identity.
set -euo pipefail

server=$1 lt=$2 tokens=$3 out=$4
shift 4
[ $# -gt 0 ] || set -- logs-exec clusters oidc
here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/../.." && pwd)
mkdir -p "$out"
table=()

for scenario in "$@"; do
  case $scenario in
    logs-exec)
      pods=$(kubectl -n perf-real get pods -l app=talker -o jsonpath='{range .items[*]}perf-real/{.metadata.name},{end}')
      EXTRA_ARGS="-logs 50 -exec 20 -pods ${pods%,}" "$here/local.sh" "$server" "$lt" "$tokens" "$out/logs-exec" s50
      table+=("logs-exec-s50=$out/logs-exec/s50.json")
      "$here/local.sh" "$server" "$lt" "$tokens" "$out/logs-exec-base" s50
      table+=("reads-only-s50=$out/logs-exec-base/s50.json")
      ;;
    clusters)
      base=$(kubectl config current-context)
      cfg=$out/clusters.kubeconfig
      kubectl config view --raw --minify --flatten >"$cfg"
      chmod 600 "$cfg"
      cluster=$(kubectl --kubeconfig "$cfg" config view -o jsonpath='{.contexts[0].context.cluster}')
      user=$(kubectl --kubeconfig "$cfg" config view -o jsonpath='{.contexts[0].context.user}')
      names=$base
      for i in 2 3 4 5; do
        kubectl --kubeconfig "$cfg" config set-context "copy-$i" --cluster="$cluster" --user="$user" >/dev/null
      done
      for n in 1 3 5; do
        names=$base
        for i in $(seq 2 "$n"); do names=$names,copy-$i; done
        # the people's tokens are good for every copy (it is one cluster): the operator's switch for that
        CLUSTER_CONTEXTS=$names SESSION_TOKEN_ALL_CLUSTERS=true KUBECONFIG=$cfg EXTRA_ARGS="-clusters $names" \
          "$here/local.sh" "$server" "$lt" "$tokens" "$out/clusters-$n" s200
        table+=("clusters-$n-s200=$out/clusters-$n/s200.json")
      done
      rm -f "$cfg"
      ;;
    oidc)
      kc=vinaire-perf-keycloak
      docker rm -f "$kc" >/dev/null 2>&1 || true
      docker run -d --name "$kc" -p 127.0.0.1:8180:8080 -e KEYCLOAK_ADMIN=admin -e KEYCLOAK_ADMIN_PASSWORD=admin \
        -v "$root/keycloak/realm-export.json:/opt/keycloak/data/import/realm-export.json:ro" \
        quay.io/keycloak/keycloak:26.0@sha256:09a381c715ab0b111835b70f2905955274843a219c6f27efb348e4d9f4086858 start-dev --import-realm >/dev/null
      issuer=http://localhost:8180/realms/vinaire-dev
      for _ in $(seq 1 90); do curl -sf "$issuer/.well-known/openid-configuration" >/dev/null && break; sleep 2; done
      curl -sf "$issuer/.well-known/openid-configuration" >/dev/null || { echo "Keycloak did not come up" >&2; docker logs "$kc" | tail -30 >&2; exit 1; }
      # one Keycloak user per person (Vinaire keeps at most 10 sessions of one identity), made through the admin API
      # of this throwaway Keycloak; the passwords are development ones
      admin=$(curl -sf -d grant_type=password -d client_id=admin-cli -d username=admin -d password=admin \
        http://localhost:8180/realms/master/protocol/openid-connect/token | python3 -c 'import json,sys; print(json.load(sys.stdin)["access_token"])')
      for i in $(seq 1 200); do
        curl -sf -o /dev/null -H "Authorization: Bearer $admin" -H 'Content-Type: application/json' http://localhost:8180/admin/realms/vinaire-dev/users \
          -d "{\"username\":\"perf-$i\",\"enabled\":true,\"emailVerified\":true,\"email\":\"perf-$i@example.invalid\",\"firstName\":\"Perf\",\"lastName\":\"Person\",\"credentials\":[{\"type\":\"password\",\"value\":\"perf\",\"temporary\":false}]}"
        # the admin token lives a minute
        [ $((i % 50)) != 0 ] || admin=$(curl -sf -d grant_type=password -d client_id=admin-cli -d username=admin -d password=admin \
          http://localhost:8180/realms/master/protocol/openid-connect/token | python3 -c 'import json,sys; print(json.load(sys.stdin)["access_token"])')
      done
      LOADTEST_OIDC=perf-%d:perf HOST=localhost PORT=8080 AUTH_MODE=oidc OIDC_ALLOW_INSECURE=true \
        OIDC_ISSUER_URL=$issuer OIDC_CLIENT_ID=vinaire-frontend OIDC_CLIENT_SECRET=vinaire-frontend-dev-secret \
        OIDC_REDIRECT_URL=http://localhost:8080/api/v1/auth/oidc/callback PATHS=/api/v1/auth/me \
        "$here/local.sh" "$server" "$lt" "$tokens" "$out/oidc" s200
      table+=("oidc-s200=$out/oidc/s200.json")
      docker rm -f "$kc" >/dev/null
      ;;
    *) echo "unknown scenario $scenario" >&2; exit 2 ;;
  esac
done
python3 "$here/summary.py" "${table[@]}" | tee "$out/summary.md"
