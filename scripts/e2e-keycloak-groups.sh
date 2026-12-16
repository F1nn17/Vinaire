#!/usr/bin/env bash
# Groups become rights, through a REAL Keycloak and a REAL cluster (Roadmap Phase 127, mechanism 2 of docs/sso.md):
#
#   Vinaire is installed with groupRoles.enabled; the Keycloak setup adds the group-membership mapper; an administrator saves two
#   rules (group ops -> reader cluster-wide, group devs -> viewer in one namespace); a person who belongs to both signs in
#   (no browser: the sign-in form is walked with curl):
#     * the cluster has a ClusterRoleBinding and a RoleBinding for the person's own ServiceAccount, nothing else, and the person
#       can list pods cluster-wide;
#     * a binding made by hand for the same account is never touched;
#   the person is taken out of ops at Keycloak and signs in again:
#     * the ClusterRoleBinding is gone, the RoleBinding stays, the cluster-wide call is now refused (403);
#   an administrator drops the rule for devs: the next sign-in removes the RoleBinding too;
#   and Vinaire's own identity cannot bind anything else (it is refused when it tries to bind cluster-admin).
#
# Takes about 4 minutes. Disposable k3d cluster only; the script starts a Keycloak container on the cluster's docker network and
# removes it, its namespace and its bindings at the end.
#
#   IMAGE_REPO=vinaire IMAGE_TAG=groups scripts/e2e-keycloak-groups.sh
#
# Needs: kubectl, helm, curl, docker. The Vinaire image must already be on the cluster's node (k3d image import).
set -uo pipefail

NS="${E2E_NS:-e2e-groups}"
REL=grp
FULL="$REL-vinaire"
IMAGE_REPO="${IMAGE_REPO:-vinaire}"
IMAGE_TAG="${IMAGE_TAG:-groups}"
KC_IMAGE="${KC_IMAGE:-quay.io/keycloak/keycloak:26.0@sha256:09a381c715ab0b111835b70f2905955274843a219c6f27efb348e4d9f4086858}"
CURL_IMAGE="${CURL_IMAGE:-curlimages/curl:8.12.1}"
KC_NAME=e2e-groups-keycloak
KC_ADMIN_PASSWORD="e2e-groups-admin-pw"
REALM=vinaire-groups
PERSON=group-person
PERSON_PASSWORD="Group-person-pw-1"
SCOPED_NS=e2e-groups-apps
PORT=18093
PF_PID=""
fails=0

say()  { printf '\n== %s\n' "$*"; }
ok()   { printf '   ok   %s\n' "$*"; }
bad()  { printf '   FAIL %s\n' "$*"; fails=$((fails+1)); }
check() { if [ "$2" = "$3" ]; then ok "$1 ($3)"; else bad "$1 — wanted $2, got $3"; fi; }

cleanup() {
  [ -n "$PF_PID" ] && kill "$PF_PID" 2>/dev/null
  kubectl delete clusterrolebinding e2e-groups-admin --ignore-not-found > /dev/null 2>&1
  kubectl delete rolebinding e2e-by-hand -n default --ignore-not-found > /dev/null 2>&1
  # bindings Vinaire made are cluster-scoped objects: deleting the namespaces does not remove them
  kubectl delete clusterrolebinding -l vinaire.io/group-role-for --ignore-not-found > /dev/null 2>&1
  helm uninstall "$REL" -n "$NS" > /dev/null 2>&1
  kubectl delete namespace "$NS" "$SCOPED_NS" --ignore-not-found --wait=false > /dev/null 2>&1
  docker rm -f "$KC_NAME" > /dev/null 2>&1
}
trap cleanup EXIT

kubectl delete clusterrolebinding -l vinaire.io/group-role-for --ignore-not-found > /dev/null 2>&1   # leftovers of an earlier run
NODE=$(kubectl get nodes -o jsonpath='{.items[0].metadata.name}')
NET=$(docker inspect -f '{{range $k,$v := .NetworkSettings.Networks}}{{$k}} {{end}}' "$NODE" | awk '{print $1}')
dcurl() { docker run --rm --network "$NET" --add-host=host.docker.internal:host-gateway "$CURL_IMAGE" "$@"; }

say "start Keycloak next to the cluster"
docker run -d --name "$KC_NAME" --network "$NET" -e KEYCLOAK_ADMIN=admin -e KEYCLOAK_ADMIN_PASSWORD="$KC_ADMIN_PASSWORD" \
  "$KC_IMAGE" start-dev > /dev/null || { echo "could not start Keycloak"; exit 1; }
KC_IP=$(docker inspect -f "{{(index .NetworkSettings.Networks \"$NET\").IPAddress}}" "$KC_NAME")
KC="http://$KC_IP:8080"
echo "   Keycloak at $KC (network $NET)"
for _ in $(seq 1 100); do dcurl -sf "$KC/realms/master" > /dev/null 2>&1 && break; sleep 3; done
dcurl -sf "$KC/realms/master" > /dev/null || { docker logs "$KC_NAME" | tail -30; echo "Keycloak did not come up"; exit 1; }

say "install Vinaire with groupRoles.enabled into $NS"
kubectl create namespace "$NS" > /dev/null 2>&1 || true
kubectl create namespace "$SCOPED_NS" > /dev/null 2>&1 || true
helm upgrade --install "$REL" "$(dirname "$0")/../charts/vinaire" -n "$NS" \
  --set image.repository="$IMAGE_REPO" --set image.tag="$IMAGE_TAG" --set image.pullPolicy=Never \
  --set authMode=token --set cookie.secure=false --set keycloak.allowHttpPrivateNetwork=true \
  --set groupRoles.enabled=true \
  --wait --timeout 240s > /dev/null || { echo "install failed"; exit 1; }

kubectl -n "$NS" create serviceaccount e2e-admin > /dev/null
kubectl create clusterrolebinding e2e-groups-admin --clusterrole=cluster-admin --serviceaccount="$NS:e2e-admin" > /dev/null
ADMIN_TOKEN=$(kubectl -n "$NS" create token e2e-admin --duration=60m)
POD=$(kubectl -n "$NS" get pods -l app.kubernetes.io/instance="$REL" -o jsonpath='{.items[0].metadata.name}')
kubectl -n "$NS" port-forward --address 0.0.0.0 "pod/$POD" "$PORT:8080" > /dev/null 2>&1 &
PF_PID=$!
for _ in $(seq 1 40); do curl -sf "http://localhost:$PORT/healthz" > /dev/null && break; sleep 0.5; done
BASE="http://localhost:$PORT"

adm() { curl -s --max-time 60 -w '\n%{http_code}' -H "Origin: $BASE" -H "Cookie: vinaire_session=$ADMIN" "$@"; }
ADMIN=$(curl -si --max-time 20 -X POST -H 'Content-Type: application/json' -d "{\"token\":\"$ADMIN_TOKEN\"}" "$BASE/api/v1/auth/login" \
  | tr -d '\r' | sed -n 's/^[Ss]et-[Cc]ookie: vinaire_session=\([^;]*\).*/\1/p' | head -1)
[ -n "$ADMIN" ] || { echo "administrator login failed"; exit 1; }

say "1. Keycloak sign-in is set up with the groups mapper"
body=$(printf '{"keycloakUrl":"%s","adminUser":"admin","adminPassword":"%s","realm":"%s","user":"%s","userEmail":"%s@example.com","userPassword":"%s","userChangePassword":false,"allowTokenLogin":true,"identityMode":"serviceaccount","groupsMapper":true}' \
  "$KC" "$KC_ADMIN_PASSWORD" "$REALM" "$PERSON" "$PERSON" "$PERSON_PASSWORD")
resp=$(adm -X POST -H 'Content-Type: application/json' -d "$body" "$BASE/api/v1/auth/keycloak/setup")
check "the Keycloak setup" 200 "$(echo "$resp" | tail -1)"
[ "$(echo "$resp" | tail -1)" = 200 ] || { echo "$resp" | head -c 800; exit 1; }
case "$resp" in *"Groups in the ID token"*) ok "the setup reports the groups mapper";; *) bad "no groups mapper step in the setup";; esac
check "the rules are available" true "$(adm "$BASE/api/v1/auth/group-roles" | head -1 | sed -n 's/.*"available":\(true\|false\).*/\1/p')"

# Keycloak's master-realm tokens live a minute, so each admin call takes a fresh one
kc_token() { dcurl -s -d "client_id=admin-cli&grant_type=password&username=admin&password=$KC_ADMIN_PASSWORD" "$KC/realms/master/protocol/openid-connect/token" | sed -n 's/.*"access_token":"\([^"]*\)".*/\1/p'; }
[ -n "$(kc_token)" ] || { echo "no Keycloak admin token"; exit 1; }
kca() { dcurl -s -H "Authorization: Bearer $(kc_token)" -H 'Content-Type: application/json' "$@"; }
uid=$(kca "$KC/admin/realms/$REALM/users?username=$PERSON&exact=true" | sed -n 's/.*"id":"\([^"]*\)".*/\1/p' | head -1)
check "the person is complete (name set)" 204 "$(kca -o /dev/null -w '%{http_code}' -X PUT \
  -d "{\"firstName\":\"Group\",\"lastName\":\"Person\",\"email\":\"$PERSON@example.com\",\"emailVerified\":true,\"requiredActions\":[]}" "$KC/admin/realms/$REALM/users/$uid")"
for g in ops devs; do
  check "group $g created" 201 "$(kca -o /dev/null -w '%{http_code}' -X POST -d "{\"name\":\"$g\"}" "$KC/admin/realms/$REALM/groups")"
done
gid() { kca "$KC/admin/realms/$REALM/groups?search=$1&exact=true" | sed -n 's/.*"id":"\([^"]*\)".*/\1/p' | head -1; }
OPS=$(gid ops); DEVS=$(gid devs)
for g in "$OPS" "$DEVS"; do
  check "the person joined a group" 204 "$(kca -o /dev/null -w '%{http_code}' -X PUT "$KC/admin/realms/$REALM/users/$uid/groups/$g")"
done

say "2. rules: ops -> reader (cluster-wide), devs -> viewer in $SCOPED_NS; anything wider is refused"
check "cluster-admin is refused as a role" 400 "$(adm -X PUT -H 'Content-Type: application/json' -d '{"rules":[{"group":"ops","role":"cluster-admin"}]}' "$BASE/api/v1/auth/group-roles" | tail -1)"
check "the rules are saved" 200 "$(adm -X PUT -H 'Content-Type: application/json' \
  -d "{\"rules\":[{\"group\":\"ops\",\"role\":\"reader\"},{\"group\":\"devs\",\"role\":\"viewer\",\"namespaces\":[\"$SCOPED_NS\"]}]}" "$BASE/api/v1/auth/group-roles" | tail -1)"

LOGIN='
jar=/tmp/jar; base="$1"; port="$4"
c() { curl -s --connect-to "localhost:$port:host.docker.internal:$port" -c $jar -b $jar -L "$@"; }
c -o /tmp/page.html "$base/api/v1/auth/oidc/login"
action=$(grep -o "action=\"[^\"]*\"" /tmp/page.html | head -1 | sed "s/^action=\"//; s/\"\$//; s/&amp;/\&/g")
[ -n "$action" ] || { echo "NOFORM"; head -c 400 /tmp/page.html >&2; exit 1; }
c -o /dev/null --data-urlencode "username=$2" --data-urlencode "password=$3" "$action"
grep vinaire_session $jar | awk "{print \$NF}"'
signin() { docker run --rm --network "$NET" --add-host=host.docker.internal:host-gateway --entrypoint sh "$CURL_IMAGE" -c "$LOGIN" sh "$BASE" "$PERSON" "$PERSON_PASSWORD" "$PORT"; }
code() { curl -s -o /dev/null -w '%{http_code}' --max-time 20 -H "Cookie: vinaire_session=$1" "$BASE$2"; }
wait_code() { local c; for _ in $(seq 1 30); do c=$(code "$1" "$2"); [ "$c" = "$3" ] && break; sleep 1; done; printf %s "$c"; }
LABEL='vinaire.io/group-role-for'

say "3. the person signs in: bindings for their own account, and only those"
COOKIE=$(signin)
[ -n "$COOKIE" ] && [ "$COOKIE" != NOFORM ] || { echo "sign-in through Keycloak failed: $COOKIE"; exit 1; }
KUSER=$(curl -s --max-time 10 -H "Cookie: vinaire_session=$COOKIE" "$BASE/api/v1/auth/me" | sed -n 's/.*"kubernetesUser":"\([^"]*\)".*/\1/p')
case "$KUSER" in system:serviceaccount:*:oidc-*) ok "the cluster knows the person as $KUSER";; *) bad "kubernetesUser is '$KUSER'"; exit 1;; esac
USERNS=$(printf %s "$KUSER" | cut -d: -f3); ACCOUNT=$(printf %s "$KUSER" | cut -d: -f4)
# a binding made by hand for the same account: Vinaire must leave it alone
kubectl create rolebinding e2e-by-hand -n default --clusterrole=view --serviceaccount="$USERNS:$ACCOUNT" > /dev/null
check "one ClusterRoleBinding of Vinaire's for the person" 1 "$(kubectl get clusterrolebinding -l "$LABEL" -o name | wc -l | tr -d ' ')"
check "one RoleBinding of Vinaire's for the person" 1 "$(kubectl get rolebinding -A -l "$LABEL" -o name | wc -l | tr -d ' ')"
check "the RoleBinding is in $SCOPED_NS" "$SCOPED_NS" "$(kubectl get rolebinding -A -l "$LABEL" -o jsonpath='{.items[0].metadata.namespace}')"
check "the ClusterRoleBinding names the reader role" "$FULL-reader" "$(kubectl get clusterrolebinding -l "$LABEL" -o jsonpath='{.items[0].roleRef.name}')"
check "…and only the person's account as its subject" "$ACCOUNT" "$(kubectl get clusterrolebinding -l "$LABEL" -o jsonpath='{.items[0].subjects[0].name}')"
check "…and no second subject" 1 "$(kubectl get clusterrolebinding -l "$LABEL" -o jsonpath='{.items[0].subjects[*].name}' | wc -w | tr -d ' ')"
check "the person lists pods cluster-wide (reader)" 200 "$(wait_code "$COOKIE" /api/v1/pods 200)"

say "4. the person leaves ops at Keycloak and signs in again: the cluster-wide right goes, the namespace one stays"
check "the person left ops" 204 "$(kca -o /dev/null -w '%{http_code}' -X DELETE "$KC/admin/realms/$REALM/users/$uid/groups/$OPS")"
COOKIE2=$(signin)
[ -n "$COOKIE2" ] && [ "$COOKIE2" != NOFORM ] || { echo "second sign-in failed: $COOKIE2"; exit 1; }
check "no ClusterRoleBinding of Vinaire's is left" 0 "$(kubectl get clusterrolebinding -l "$LABEL" -o name | wc -l | tr -d ' ')"
check "the RoleBinding in $SCOPED_NS stays" 1 "$(kubectl get rolebinding -A -l "$LABEL" -o name | wc -l | tr -d ' ')"
check "the cluster-wide call is refused now" 403 "$(wait_code "$COOKIE2" /api/v1/pods 403)"
check "the person still reads in $SCOPED_NS" 200 "$(wait_code "$COOKIE2" "/api/v1/pods?namespace=$SCOPED_NS" 200)"
check "the binding made by hand is untouched" 1 "$(kubectl get rolebinding e2e-by-hand -n default -o name 2>/dev/null | wc -l | tr -d ' ')"

say "5. the administrator drops the rule for devs: the next sign-in removes the RoleBinding"
check "the rules are saved (only ops left)" 200 "$(adm -X PUT -H 'Content-Type: application/json' -d '{"rules":[{"group":"ops","role":"reader"}]}' "$BASE/api/v1/auth/group-roles" | tail -1)"
COOKIE3=$(signin)
[ -n "$COOKIE3" ] && [ "$COOKIE3" != NOFORM ] || { echo "third sign-in failed: $COOKIE3"; exit 1; }
check "no binding of Vinaire's is left" 0 "$(( $(kubectl get clusterrolebinding -l "$LABEL" -o name | wc -l) + $(kubectl get rolebinding -A -l "$LABEL" -o name | wc -l) ))"
check "the binding made by hand is still untouched" 1 "$(kubectl get rolebinding e2e-by-hand -n default -o name 2>/dev/null | wc -l | tr -d ' ')"

say "6. the audit trail and the limits of Vinaire's own identity"
LOGS=$(kubectl -n "$NS" logs "$POD" 2>/dev/null)
case "$LOGS" in *group-roles-applied*) ok "group-roles-applied is in the audit trail";; *) bad "no group-roles-applied record";; esac
case "$LOGS" in *group-roles-update*) ok "group-roles-update is in the audit trail";; *) bad "no group-roles-update record";; esac
SA="system:serviceaccount:$NS:$(kubectl -n "$NS" get pod "$POD" -o jsonpath='{.spec.serviceAccountName}')"
check "Vinaire may bind the reader role" yes "$(kubectl auth can-i bind "clusterroles/$FULL-reader" --as="$SA")"
check "Vinaire may not bind cluster-admin" no "$(kubectl auth can-i bind clusterroles/cluster-admin --as="$SA")"
check "Vinaire may not bind the installer role" no "$(kubectl auth can-i bind "clusterroles/$FULL-installer" --as="$SA")"
check "Vinaire may not create a role" no "$(kubectl auth can-i create clusterroles --as="$SA")"
if kubectl create clusterrolebinding e2e-escalate --clusterrole=cluster-admin --serviceaccount="$USERNS:$ACCOUNT" --as="$SA" > /dev/null 2>&1; then
  bad "Vinaire's identity bound cluster-admin"; kubectl delete clusterrolebinding e2e-escalate > /dev/null 2>&1
else ok "Kubernetes refused Vinaire's identity binding cluster-admin"; fi
# Roadmap Phase 128 (VNR-17): RBAC lets Vinaire's identity delete any binding; the admission policy narrows that to its own.
check "the admission policy is installed" 1 "$(kubectl get validatingadmissionpolicy "$FULL-group-roles" -o name 2>/dev/null | wc -l | tr -d ' ')"
kubectl create clusterrolebinding e2e-foreign --clusterrole="$FULL-reader" --serviceaccount="$NS:e2e-admin" > /dev/null
POLICY_ERR=$(kubectl delete clusterrolebinding e2e-foreign --as="$SA" 2>&1) && bad "Vinaire's identity deleted a binding that is not its own" \
  || case "$POLICY_ERR" in *"vinaire-gr-"*|*"may only"*) ok "the admission policy refused deleting a foreign binding";; *) bad "refused, but not by the policy: $POLICY_ERR";; esac
check "the foreign binding is still there" 1 "$(kubectl get clusterrolebinding e2e-foreign -o name 2>/dev/null | wc -l | tr -d ' ')"
kubectl delete clusterrolebinding e2e-foreign > /dev/null 2>&1
if kubectl create clusterrolebinding vinaire-gr-e2e-unlabelled --clusterrole="$FULL-reader" --serviceaccount="$NS:e2e-admin" --as="$SA" > /dev/null 2>&1; then
  bad "Vinaire's identity created a binding without its label"; kubectl delete clusterrolebinding vinaire-gr-e2e-unlabelled > /dev/null 2>&1
else ok "the admission policy refused a binding without Vinaire's label"; fi
kubectl create clusterrolebinding vinaire-gr-e2e-own --clusterrole="$FULL-reader" --serviceaccount="$NS:e2e-admin" > /dev/null
kubectl label clusterrolebinding vinaire-gr-e2e-own app.kubernetes.io/managed-by=vinaire vinaire.io/group-role-for=e2eown > /dev/null
if kubectl delete clusterrolebinding vinaire-gr-e2e-own --as="$SA" > /dev/null 2>&1; then ok "Vinaire's identity may still delete its own binding"
else bad "the policy refused Vinaire deleting its own binding"; kubectl delete clusterrolebinding vinaire-gr-e2e-own > /dev/null 2>&1; fi
# secrets must not be in the logs
case "$LOGS" in *"$ADMIN_TOKEN"*|*"$PERSON_PASSWORD"*|*"$KC_ADMIN_PASSWORD"*) bad "a credential is in the pod's log";; *) ok "no credential in the pod's log";; esac

echo
if [ "$fails" -eq 0 ]; then echo "ALL CHECKS PASSED"; else echo "$fails CHECK(S) FAILED"; exit 1; fi
