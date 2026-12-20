# shellcheck shell=bash
# Sourced by the smoke scripts: the few things they need from the stack
# itself, on either runtime (plan task K1.4).
#   SMOKE_RUNTIME=compose (default): the compose project in this checkout
#                                    (COMPOSE_PROJECT_NAME and .env apply).
#   SMOKE_RUNTIME=k8s:               the current kubectl context; the core
#                                    services in K8S_NAMESPACE (default core),
#                                    Postgres (the CNPG cluster ledger-pg)
#                                    in K8S_DATA_NAMESPACE (data).
#
# rt_name                  a name for this stack (the compose project, or
#                          k8s-<context>), for per-stack caches
# rt_service_env SVC VAR   VAR as SVC runs with it ("" when unset)
# rt_run SVC ARGS...       a one-off SVC container running its binary with
#                          ARGS; stdin is passed through, nothing else
#                          (compose: docker compose run --rm -T; k8s: a pod
#                          with the Deployment's image, ServiceAccount,
#                          ConfigMap, Secret and security settings)
# rt_psql ARGS...          psql on the app database (compose: as its owner;
#                          k8s: as postgres on the CNPG primary's socket)
SMOKE_RUNTIME="${SMOKE_RUNTIME:-compose}"
K8S_NAMESPACE="${K8S_NAMESPACE:-core}"
K8S_DATA_NAMESPACE="${K8S_DATA_NAMESPACE:-data}"

case "$SMOKE_RUNTIME" in
  compose|k8s) ;;
  *) echo "FAIL SMOKE_RUNTIME=$SMOKE_RUNTIME: want compose or k8s"; exit 1 ;;
esac

rt_name() {
  if [[ "$SMOKE_RUNTIME" == k8s ]]; then
    echo "k8s-$(kubectl config current-context)"
  else
    docker compose config --format json | python3 -c 'import json, sys; print(json.load(sys.stdin)["name"])'
  fi
}

rt_service_env() {
  local svc=$1 var=$2
  if [[ "$SMOKE_RUNTIME" == k8s ]]; then
    # The Deployment's own env, then its envFrom ConfigMaps and Secrets: the
    # same precedence the kubelet applies (env wins over envFrom).
    kubectl -n "$K8S_NAMESPACE" get deployment "$svc" -o json | python3 -c '
import base64, json, subprocess, sys
var, ns = sys.argv[1], sys.argv[2]
c = json.load(sys.stdin)["spec"]["template"]["spec"]["containers"][0]
for e in c.get("env", []):
    if e["name"] == var and "value" in e:
        print(e["value"]); sys.exit()
found = ""
for src in c.get("envFrom", []):
    kind = "configmap" if "configMapRef" in src else "secret"
    name = (src.get("configMapRef") or src.get("secretRef"))["name"]
    data = json.loads(subprocess.run(["kubectl", "-n", ns, "get", kind, name, "-o", "json"],
                                     check=True, capture_output=True, text=True).stdout).get("data", {})
    if var in data:
        found = data[var] if kind == "configmap" else base64.b64decode(data[var]).decode()
print(found)' "$var" "$K8S_NAMESPACE"
  else
    docker compose config --format json | python3 -c '
import json, sys
env = json.load(sys.stdin)["services"][sys.argv[1]].get("environment") or {}
v = env.get(sys.argv[2])
print("" if v is None else v)' "$svc" "$var"
  fi
}

rt_run() {
  local svc=$1; shift
  if [[ "$SMOKE_RUNTIME" != k8s ]]; then
    docker compose run --rm -T "$svc" "$@"
    return
  fi
  local pod overrides
  pod="$svc-run-$(date +%s)-$RANDOM"
  overrides=$(kubectl -n "$K8S_NAMESPACE" get deployment "$svc" -o json | python3 -c '
import json, sys
spec = json.load(sys.stdin)["spec"]["template"]["spec"]
c = spec["containers"][0]
for k in ("livenessProbe", "readinessProbe", "startupProbe", "ports"):
    c.pop(k, None)
c.update(args=sys.argv[1:], stdin=True, stdinOnce=True, tty=False)
spec.update(containers=[c], restartPolicy="Never")
print(json.dumps({"apiVersion": "v1", "spec": spec}))' "$@")
  # Labelled SVC-cli: the zone's NetworkPolicies (K4.2) allow it what the
  # command needs; SVC's own label would put it behind SVC's Service and
  # under its ReplicaSet.
  kubectl -n "$K8S_NAMESPACE" run "$pod" --quiet --rm -i --restart=Never \
    --labels="app.kubernetes.io/name=$svc-cli" \
    --image="$(kubectl -n "$K8S_NAMESPACE" get deployment "$svc" -o jsonpath='{.spec.template.spec.containers[0].image}')" \
    --overrides="$overrides" --pod-running-timeout=2m
}

rt_psql() {
  # shellcheck disable=SC2016 # expanded by the shell in the container
  if [[ "$SMOKE_RUNTIME" == k8s ]]; then
    # The CNPG primary of ledger-pg (K3.2), as the local superuser on its
    # socket, in the ledger's database (compose's POSTGRES_DB).
    local pod
    pod=$(kubectl -n "$K8S_DATA_NAMESPACE" get pod -l cnpg.io/cluster=ledger-pg,cnpg.io/instanceRole=primary -o name)
    kubectl -n "$K8S_DATA_NAMESPACE" exec -i "$pod" -c postgres -- psql -X -v ON_ERROR_STOP=1 -d auth "$@"
  else
    docker compose exec -T postgres sh -c 'exec psql -X -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$POSTGRES_DB" "$@"' psql "$@"
  fi
}
