#!/usr/bin/env bash
# Seeds a DISPOSABLE cluster with fake data for the load test (Roadmap Phase 140): KWOK nodes and pods
# (no containers run), namespaces, a Deployment per namespace, a Service, a ConfigMap and a Secret each,
# and the ServiceAccounts the virtual people sign in as. It refuses to run without an explicit context.
#
#   CONTEXT=k3d-vinaire-perf PODS=1000 scripts/perf/seed.sh
#   scripts/perf/seed.sh tokens 200 tokens.txt     # one ServiceAccount token per line (CONTEXT too)
#   scripts/perf/seed.sh real                      # 5 pods that really run, for the log and terminal scenarios (CONTEXT too)
set -euo pipefail

: "${CONTEXT:?set CONTEXT to the kube context of a disposable cluster}"
NAMESPACES=${NAMESPACES:-200}
PODS=${PODS:-1000}
NODES=${NODES:-50}
KWOK_VERSION=${KWOK_VERSION:-v0.8.0}
KWOK_SHA256=a4c16e6431e382dcb5c1903139344b7a68652f16a6460337fe17a678a426f405
STAGE_SHA256=2f28d95564ec43056c0873f7a25ac7d2a5bba4c8496c72f8b3ee73fd4f54ee24

k() { kubectl --context "$CONTEXT" "$@"; }

tokens() {
  local count=$1 out=$2
  k create namespace perf-users --dry-run=client -o yaml | k apply --server-side -f - >/dev/null
  k apply -f - >/dev/null <<YAML
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata: {name: perf-reader}
rules:
  - apiGroups: ["", "apps", "batch", "networking.k8s.io"]
    resources: [pods, deployments, statefulsets, daemonsets, jobs, configmaps, secrets, services, ingresses, nodes, namespaces, persistentvolumeclaims, resourcequotas]
    verbs: [get, list, watch]
YAML
  : >"$out"
  chmod 600 "$out"
  for i in $(seq 1 "$count"); do
    printf 'apiVersion: v1\nkind: ServiceAccount\nmetadata: {name: person-%s, namespace: perf-users}\n---\n' "$i"
    printf 'apiVersion: rbac.authorization.k8s.io/v1\nkind: ClusterRoleBinding\nmetadata: {name: perf-person-%s}\nroleRef: {apiGroup: rbac.authorization.k8s.io, kind: ClusterRole, name: perf-reader}\nsubjects: [{kind: ServiceAccount, name: person-%s, namespace: perf-users}]\n---\n' "$i" "$i"
  done | k apply --server-side -f - >/dev/null
  for i in $(seq 1 "$count"); do
    t=$(k create token "person-$i" -n perf-users --duration=8h)
    printf '%s\n' "$t" >>"$out"   # kubectl prints no newline of its own
  done
  echo "wrote $count tokens to $out (secret: delete it after the run)"
}

# The fake pods have no containers, so logs and terminals need a few real ones; the people may read and exec into these
# only, in this one namespace.
real() {
  k create namespace perf-real --dry-run=client -o yaml | k apply --server-side -f - >/dev/null
  k apply --server-side -f - >/dev/null <<YAML
apiVersion: apps/v1
kind: Deployment
metadata: {name: talker, namespace: perf-real}
spec:
  replicas: 5
  selector: {matchLabels: {app: talker}}
  template:
    metadata: {labels: {app: talker}}
    spec:
      terminationGracePeriodSeconds: 1
      containers:
        - name: talker
          image: busybox@sha256:5b0da975d434fb4475a57a353c505122dffbe8b066b7414a3a4391e20bc41028
          command: [sh, -c, 'i=0; while true; do i=\$((i+1)); echo "line \$i of the load test"; sleep 1; done']
          resources: {requests: {cpu: 5m, memory: 8Mi}}
---
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata: {name: perf-terminal, namespace: perf-real}
rules:
  - {apiGroups: [""], resources: [pods], verbs: [get, list]}
  - {apiGroups: [""], resources: [pods/log], verbs: [get]}
  - {apiGroups: [""], resources: [pods/exec], verbs: [create, get]}
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata: {name: perf-terminal, namespace: perf-real}
roleRef: {apiGroup: rbac.authorization.k8s.io, kind: Role, name: perf-terminal}
subjects: [{kind: Group, apiGroup: rbac.authorization.k8s.io, name: "system:serviceaccounts:perf-users"}]
YAML
  k -n perf-real rollout status deployment/talker --timeout=240s >/dev/null
  echo "ready: 5 pods in perf-real"
}

if [ "${1:-}" = real ]; then
  real
  exit 0
fi

if [ "${1:-}" = tokens ]; then
  tokens "${2:?count}" "${3:?output file}"
  exit 0
fi

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
base=https://github.com/kubernetes-sigs/kwok/releases/download/$KWOK_VERSION
curl -fsSL -o "$tmp/kwok.yaml" "$base/kwok.yaml"
curl -fsSL -o "$tmp/stage-fast.yaml" "$base/stage-fast.yaml"
if [ "$KWOK_VERSION" = v0.8.0 ]; then
  (cd "$tmp" && printf '%s  kwok.yaml\n%s  stage-fast.yaml\n' "$KWOK_SHA256" "$STAGE_SHA256" | sha256sum -c -)
fi
k apply -f "$tmp/kwok.yaml" >/dev/null
k -n kube-system rollout status deployment/kwok-controller --timeout=180s
k apply -f "$tmp/stage-fast.yaml" >/dev/null

for i in $(seq 1 "$NODES"); do
  cat <<YAML
apiVersion: v1
kind: Node
metadata:
  name: kwok-$i
  annotations: {kwok.x-k8s.io/node: fake, node.alpha.kubernetes.io/ttl: "0"}
  labels: {type: kwok, kubernetes.io/hostname: kwok-$i}
spec:
  taints: [{effect: NoSchedule, key: kwok.x-k8s.io/node, value: fake}]
status:
  allocatable: {cpu: "64", memory: 256Gi, pods: "200"}
  capacity: {cpu: "64", memory: 256Gi, pods: "200"}
---
YAML
done | k apply --server-side -f - >/dev/null

replicas=$((PODS / NAMESPACES))
for i in $(seq 1 "$NAMESPACES"); do
  ns=perf-$i
  cat <<YAML
apiVersion: v1
kind: Namespace
metadata: {name: $ns}
---
apiVersion: apps/v1
kind: Deployment
metadata: {name: web-$i, namespace: $ns}
spec:
  replicas: $replicas
  selector: {matchLabels: {app: web}}
  template:
    metadata: {labels: {app: web}}
    spec:
      nodeSelector: {type: kwok}
      tolerations: [{key: kwok.x-k8s.io/node, operator: Exists, effect: NoSchedule}]
      containers: [{name: web, image: fake, resources: {requests: {cpu: 10m, memory: 16Mi}}}]
---
apiVersion: v1
kind: Service
metadata: {name: web-$i, namespace: $ns}
spec: {selector: {app: web}, ports: [{port: 80}]}
---
apiVersion: v1
kind: ConfigMap
metadata: {name: web-config-$i, namespace: $ns}
data: {greeting: hello}
---
apiVersion: v1
kind: Secret
metadata: {name: web-secret-$i, namespace: $ns}
stringData: {key: not-a-secret}
---
YAML
done | k apply --server-side -f - >/dev/null

echo "waiting for $((replicas * NAMESPACES)) pods"
until [ "$(k get pods -A -l app=web --field-selector=status.phase=Running --no-headers 2>/dev/null | wc -l)" -ge $((replicas * NAMESPACES)) ]; do sleep 10; done
echo "ready: $NAMESPACES namespaces, $((replicas * NAMESPACES)) pods, $NODES fake nodes"
