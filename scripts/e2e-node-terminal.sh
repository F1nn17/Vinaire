#!/usr/bin/env bash
# The node terminal end to end (Roadmap Phase 137): a NEW disposable k3d cluster, Vinaire installed from the chart in token
# sign-in mode with nodeTerminal.enabled, and an sshd running in the network namespace of the k3d node, so "SSH to a node's
# address" is exactly what happens. The checks are backend/integration/nodeterminal (password and key login, wrong password,
# wrong host key with no credential sent, a foreign address, no right, no session, revoke and sign-out closing the shell);
# this script also reads Vinaire's log for the audit records and makes sure neither the password nor the key is in it.
#
#   IMAGE_REPO=vinaire IMAGE_TAG=nodeterm scripts/e2e-node-terminal.sh
#
# Needs: k3d, kubectl, helm, curl, docker, go. The Vinaire image must exist locally (it is imported into the new cluster).
# K3D_CLUSTER names the cluster (default e2e-nodeterm); it is deleted at the start and at the end.
set -uo pipefail

CLUSTER="${K3D_CLUSTER:-e2e-nodeterm}"
CTX="k3d-$CLUSTER"
SSHD="$CLUSTER-sshd"
SSHD_IMAGE="$CLUSTER-sshd:test"
ALPINE="alpine:3.22@sha256:49340b346798875b5592e5d420241f2f9cfba5f47e62ebb1446a1b34734e898f"
IMAGE_REPO="${IMAGE_REPO:-vinaire}"
IMAGE_TAG="${IMAGE_TAG:-nodeterm}"
NS=vinaire
PORT="${PORT:-18096}"
NT_USER=vtest
NT_PASSWORD="nt-$RANDOM$RANDOM-$$-pw"
PF_PID=""
WORK=$(mktemp -d)
ROOT="$(cd "$(dirname "$0")/.." && pwd)"

k() { kubectl --context "$CTX" "$@"; }
h() { helm --kube-context "$CTX" "$@"; }
die() { echo "FAIL: $*"; exit 1; }

cleanup() {
  [ -n "$PF_PID" ] && kill "$PF_PID" 2>/dev/null
  docker rm -f "$SSHD" > /dev/null 2>&1
  docker rmi "$SSHD_IMAGE" > /dev/null 2>&1
  k3d cluster delete "$CLUSTER" > /dev/null 2>&1
  rm -rf "$WORK"
}
trap cleanup EXIT
docker rm -f "$SSHD" > /dev/null 2>&1
k3d cluster delete "$CLUSTER" > /dev/null 2>&1

echo "== an sshd image"
printf 'FROM %s\nRUN apk add --no-cache openssh && ssh-keygen -A && adduser -D -s /bin/sh %s\n' "$ALPINE" "$NT_USER" \
  | docker build -q -t "$SSHD_IMAGE" - > /dev/null || die "the sshd image did not build"

echo "== a cluster, the image and the chart"
k3d cluster create "$CLUSTER" --agents 0 --no-lb --wait --timeout 180s --kubeconfig-switch-context=false > /dev/null || die "no cluster"
docker save "$IMAGE_REPO:$IMAGE_TAG" | docker exec -i "k3d-$CLUSTER-server-0" ctr -n k8s.io images import - > /dev/null || die "image import failed"
for _ in $(seq 1 60); do k get --raw /readyz > /dev/null 2>&1 && break; sleep 2; done

echo "== sshd in the node's network namespace"
docker run -d --name "$SSHD" --network "container:k3d-$CLUSTER-server-0" "$SSHD_IMAGE" /usr/sbin/sshd -D -e \
  -o PasswordAuthentication=yes -o PubkeyAuthentication=yes -o MaxAuthTries=3 > /dev/null || die "sshd did not start"
# the password travels on stdin, so it is in no process list
printf '%s:%s\n' "$NT_USER" "$NT_PASSWORD" | docker exec -i "$SSHD" chpasswd > /dev/null 2>&1 || die "no password set"
docker exec "$SSHD" sh -c "mkdir -p /home/$NT_USER/.ssh && ssh-keygen -q -t ed25519 -N '' -f /tmp/id && cp /tmp/id.pub /home/$NT_USER/.ssh/authorized_keys && chown -R $NT_USER /home/$NT_USER/.ssh && chmod 700 /home/$NT_USER/.ssh" || die "no key"
docker exec "$SSHD" cat /tmp/id > "$WORK/id" || die "no key"
docker exec "$SSHD" rm /tmp/id

h upgrade --install vinaire "$ROOT/charts/vinaire" -n "$NS" --create-namespace \
  --set image.repository="$IMAGE_REPO" --set image.tag="$IMAGE_TAG" --set image.pullPolicy=Never \
  --set authMode=token --set cookie.secure=false --set nodeTerminal.enabled=true \
  --wait --timeout 240s > /dev/null || { k -n "$NS" get pods; die "install failed"; }

k -n "$NS" create serviceaccount nt-admin > /dev/null
k -n "$NS" create serviceaccount nt-reader > /dev/null
k create clusterrolebinding nt-admin --clusterrole=cluster-admin --serviceaccount="$NS:nt-admin" > /dev/null
k create clusterrolebinding nt-reader --clusterrole=vinaire-reader --serviceaccount="$NS:nt-reader" > /dev/null || die "no reader binding"
NODE=$(k get nodes -o jsonpath='{.items[0].status.addresses[?(@.type=="InternalIP")].address}')
[ -n "$NODE" ] || die "the node has no InternalIP"

k -n "$NS" port-forward svc/vinaire "$PORT:8080" > "$WORK/pf.log" 2>&1 &
PF_PID=$!
for _ in $(seq 1 60); do curl -sf "http://localhost:$PORT/healthz" > /dev/null && break; sleep 1; done
curl -sf "http://localhost:$PORT/healthz" > /dev/null || die "Vinaire is not reachable: $(cat "$WORK/pf.log")"

echo "== the checks (node $NODE)"
keyfile="$WORK/id"
command -v cygpath > /dev/null 2>&1 && keyfile=$(cygpath -m "$keyfile")
rc=0
(cd "$ROOT/backend" && NT_BASE_URL="http://localhost:$PORT" NT_NODE="$NODE" NT_USER="$NT_USER" NT_PASSWORD="$NT_PASSWORD" \
  NT_KEY_FILE="$keyfile" NT_SSHD="$SSHD" \
  NT_ADMIN_TOKEN="$(k -n "$NS" create token nt-admin --duration=30m)" NT_READER_TOKEN="$(k -n "$NS" create token nt-reader --duration=30m)" \
  go test -tags=nodeterminal -count=1 -v -timeout 10m ./integration/nodeterminal/) || rc=1

# Roadmap Phase 145: the same shell in a browser — axe and the keyboard (frontend/e2e/nodeterminal.spec.ts). Needs
# frontend/node_modules and Playwright's Chromium, so only when asked (CI does).
if [ "${E2E_BROWSER:-}" = 1 ]; then
  echo "== the browser checks"
  (cd "$ROOT/frontend" && E2E_BASE_URL="http://localhost:$PORT" E2E_SSH_USER="$NT_USER" E2E_SSH_PASSWORD="$NT_PASSWORD" \
    E2E_TOKEN="$(k -n "$NS" create token nt-admin --duration=15m)" \
    npx playwright test nodeterminal.spec.ts --project=chromium) || rc=1
fi

echo "== the audit trail and the log"
k -n "$NS" logs deploy/vinaire --tail=-1 > "$WORK/vinaire.log" || rc=1
for want in 'action=node-terminal ' 'action=node-terminal-ended ' 'action=node-terminal-failed ' 'reason=host-key' 'reason=auth' 'closed_by=session-ended'; do
  if grep -q -- "$want" "$WORK/vinaire.log"; then echo "   ok   the log has $want"; else echo "   FAIL the log lacks $want"; rc=1; fi
done
if grep -qF -- "$NT_PASSWORD" "$WORK/vinaire.log"; then echo "   FAIL the SSH password is in Vinaire's log"; rc=1; else echo "   ok   no password in the log"; fi
if grep -qF -- "$(sed -n 2p "$WORK/id")" "$WORK/vinaire.log"; then echo "   FAIL the private key is in Vinaire's log"; rc=1; else echo "   ok   no private key in the log"; fi

if [ "$rc" != 0 ]; then
  echo "== sshd"; docker logs "$SSHD" 2>&1 | tail -30
  echo "== vinaire"; tail -40 "$WORK/vinaire.log"
fi
exit "$rc"
