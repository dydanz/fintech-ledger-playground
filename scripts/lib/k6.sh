# shellcheck shell=bash
# k6 in a pod of the kind cluster: scripts/k8s/money-out-check.sh's load and
# Gateway probes, scripts/k8s/authz-check.sh's callers (K5.2). Pod Security
# restricted, requests and limits, a pinned digest (Kyverno, K4.5).
# Bash 3.2-safe (the Mac).
K6_IMAGE=${K6_IMAGE:-grafana/k6:1.3.0@sha256:3ddc8b1a33a2c3d8edc6e99b6a762ae36cba08788463458f5e6a7703e14eb77d}
K6_TIMEOUT=${K6_TIMEOUT:-600}  # seconds for a k6 pod to finish

k6_pod() { # namespace name configmap script [KEY=VALUE...]: run k6 in a pod, print its output, return its exit code
  # K6_SA: the pod's ServiceAccount, the identity the AuthorizationPolicies
  # know it by (K5.2; default: the namespace's default). K6_LABELS: more
  # labels, k=v,k=v.
  local ns=$1 name=$2 cm=$3 script=$4; shift 4
  local env='' kv sa=''
  for kv in "$@"; do env+="{\"name\":\"${kv%%=*}\",\"value\":\"${kv#*=}\"},"; done
  [ -n "${K6_SA:-}" ] && sa="\"serviceAccountName\":\"$K6_SA\","
  local overrides
  overrides=$(cat <<JSON
{"apiVersion":"v1","spec":{$sa
  "automountServiceAccountToken":false,"enableServiceLinks":false,
  "securityContext":{"runAsNonRoot":true,"runAsUser":12345,"runAsGroup":12345,"seccompProfile":{"type":"RuntimeDefault"}},
  "containers":[{"name":"$name","image":"$K6_IMAGE","args":["run","--quiet","--no-color","/scripts/$script"],
    "env":[${env%,}],
    "volumeMounts":[{"name":"scripts","mountPath":"/scripts","readOnly":true},{"name":"tmp","mountPath":"/tmp"}],
    "resources":{"requests":{"cpu":"100m","memory":"64Mi"},"limits":{"cpu":"1","memory":"512Mi"}},
    "securityContext":{"allowPrivilegeEscalation":false,"readOnlyRootFilesystem":true,"capabilities":{"drop":["ALL"]}}}],
  "volumes":[{"name":"scripts","configMap":{"name":"$cm"}},{"name":"tmp","emptyDir":{"sizeLimit":"64Mi"}}]}}
JSON
)
  # Not `kubectl run -i`: attach starts after the container does, so a short
  # run's first lines (the gateway probe's console.log) can be lost. The pod
  # runs to the end, then its whole log is read.
  local phase="" code started
  kubectl -n "$ns" delete pod "$name" --ignore-not-found >/dev/null 2>&1
  # The label is the name the NetworkPolicies allow (K4.2: money-out-check-load
  # is a payments client; partners has no policies).
  kubectl -n "$ns" run "$name" --quiet --restart=Never --image="$K6_IMAGE" \
    --labels="app.kubernetes.io/name=$name${K6_LABELS:+,$K6_LABELS}" --overrides="$overrides" >/dev/null || return 1
  started=$SECONDS
  until [ "$phase" = Succeeded ] || [ "$phase" = Failed ] || [ $((SECONDS - started)) -gt "$K6_TIMEOUT" ]; do
    sleep 2
    phase=$(kubectl -n "$ns" get pod "$name" -o jsonpath='{.status.phase}' 2>/dev/null)
  done
  kubectl -n "$ns" logs "$name" 2>&1
  code=$(kubectl -n "$ns" get pod "$name" -o jsonpath='{.status.containerStatuses[0].state.terminated.exitCode}' 2>/dev/null)
  [ -n "$code" ] || echo "k6 pod $name: phase '${phase:-unknown}' after $((SECONDS - started))s, no exit code"
  kubectl -n "$ns" delete pod "$name" --ignore-not-found --wait=false >/dev/null 2>&1
  return "${code:-1}"
}
