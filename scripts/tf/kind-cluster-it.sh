#!/bin/bash
# The kind-cluster module for real (plan K2.2 step 4): apply
# platform/terraform/tests/integration/kind-cluster, check the cluster the
# TRD describes (§5.2–§5.4), plan again (no changes), destroy, and check that
# nothing is left. CI: terraform.yml job kind-cluster; on the Mac from a clean
# Docker. Needs terraform, kubectl, docker and curl.
# check() evals its condition later, so the conditions are single-quoted on
# purpose and the variables they read look unused to shellcheck.
# shellcheck disable=SC2016,SC2034
set -euo pipefail
cd "$(dirname "$0")/../.." || exit 1
fx=platform/terraform/tests/integration/kind-cluster
work="${WORK_DIR:-$PWD/.local/kind-cluster-it}"
mkdir -p "$work"
export CHECKPOINT_DISABLE=1 TF_IN_AUTOMATION=1 TF_INPUT=0 TF_VAR_work_dir="$work"
export KUBECONFIG="$work/kubeconfig"
ctx=kind-ledger
fail=0
check() { if eval "$2"; then echo "ok   $1"; else echo "FAIL $1"; fail=1; fi; }
k() { kubectl --context "$ctx" "$@"; }

destroyed=0
destroy() {
  destroyed=1
  echo "== terraform destroy"
  SECONDS=0
  scripts/tf/apply.sh "$fx" -destroy >"$work/destroy.log" 2>&1 || { tail -20 "$work/destroy.log"; fail=1; }
  echo "destroy: ${SECONDS}s"
}
# A check that aborts the script (set -e) must not leave the cluster behind:
# the next run, or make k8s-up, would find a "ledger" cluster already there.
applied=0
on_exit() {
  local rc=$?
  if [ "$applied" -eq 1 ] && [ "$destroyed" -eq 0 ]; then
    echo "aborted (exit $rc) before the destroy"
    destroy
    echo "kind-cluster-it: FAIL (aborted)"
    [ "$rc" -ne 0 ] || rc=1
  fi
  exit "$rc"
}
trap on_exit EXIT

echo "== terraform apply"
terraform -chdir="$fx" init -no-color >/dev/null
SECONDS=0
applied=1
if ! terraform -chdir="$fx" apply -auto-approve -no-color >"$work/apply.log" 2>&1; then
  tail -40 "$work/apply.log"; destroy; echo "kind-cluster-it: FAIL (apply)"; exit 1
fi
echo "apply: ${SECONDS}s"
grep -E '^Apply complete' "$work/apply.log"

echo "== cluster"
k get nodes -o wide -L zone,node.kubernetes.io/exclude-from-external-load-balancers
nodes=$(k get nodes --no-headers | wc -l)
check "four nodes" '[ "$nodes" -eq 4 ]'
check "all nodes Ready" '! k get nodes --no-headers | grep -vq " Ready "'
zones=$(k get nodes -l zone -o jsonpath='{range .items[*]}{.metadata.labels.zone}{"\n"}{end}' | sort | paste -sd, -)
check "one worker per zone (dmz,app,data): $zones" '[ "$zones" = app,data,dmz ]'
for z in dmz data; do
  t=$(k get nodes -l zone=$z -o jsonpath='{.items[0].spec.taints[?(@.key=="zone")].value}:{.items[0].spec.taints[?(@.key=="zone")].effect}')
  check "$z tainted zone=$t" '[ "$t" = "$z:NoSchedule" ]'
done
# Only the zone taint is ours: a node may still carry Kubernetes' own taints.
t=$(k get nodes -l zone=app -o jsonpath='{range .items[*].spec.taints[*]}{.key}{"\n"}{end}' | grep -x zone || true)
check "app has no zone taint" '[ -z "$t" ]'
# Workers only: kind itself labels the control-plane node as excluded.
ex=$(k get nodes -l zone,node.kubernetes.io/exclude-from-external-load-balancers -o jsonpath='{range .items[*]}{.metadata.labels.zone}{"\n"}{end}' | sort | paste -sd, -)
check "excluded from load balancers: $ex" '[ "$ex" = app,data ]'

echo "== registry"
p=$(docker port ledger-registry 5000/tcp | paste -sd' ' -)
check "registry published on loopback only: $p" '[ "$p" = 127.0.0.1:5001 ]'
check "registry answers on 127.0.0.1:5001" 'curl -fsS -o /dev/null http://127.0.0.1:5001/v2/'
img=$(docker inspect -f '{{.Config.Image}}' ledger-registry)
docker tag "$img" localhost:5001/it/probe:1 && docker push -q localhost:5001/it/probe:1 >/dev/null
k run probe --image=localhost:5001/it/probe:1 --restart=Never >/dev/null
check "a pod pulls localhost:5001/it/probe:1 through the registry" 'k wait --for=condition=Ready pod/probe --timeout=120s >/dev/null'
k get pod probe -o wide --no-headers || true
check "local-registry-hosting ConfigMap" 'k -n kube-public get configmap local-registry-hosting -o jsonpath="{.data.localRegistryHosting\.v1}" | grep -q "localhost:5001"'

echo "== cloud-provider-kind"
check "GatewayClass cloud-provider-kind Accepted" 'k wait --for=condition=Accepted gatewayclass/cloud-provider-kind --timeout=60s >/dev/null'
cidr=$(terraform -chdir="$fx" output -raw node_cidr)
net=$(docker network inspect kind -f '{{range .IPAM.Config}}{{.Subnet}} {{end}}')
check "node_cidr is the kind network's IPv4 range: $cidr (network: $net)" '[[ "$cidr" == *.*/* ]] && [[ " $net " == *" $cidr "* ]]'
docker inspect -f '{{.Name}} {{index .Config.Image}} {{json .Config.Cmd}}' ledger-cloud-provider-kind

echo "== plan again"
set +e; terraform -chdir="$fx" plan -detailed-exitcode -no-color >"$work/replan.log" 2>&1; rc=$?; set -e
check "second plan has no changes (exit $rc)" '[ "$rc" -eq 0 ]'
[ "$rc" -eq 0 ] || grep -E '^  [#~+-]' "$work/replan.log" | head -20

destroy

echo "== leftovers"
left=$(docker ps -a --filter label=io.x-k8s.kind.cluster=ledger --format '{{.Names}}' | paste -sd' ' -)
check "no container of the cluster left: '$left'" '[ -z "$left" ]'
left=$(docker ps -a --filter label=io.x-k8s.cloud-provider-kind.cluster=ledger --format '{{.Names}}' | paste -sd' ' -)
check "no load-balancer proxy left: '$left'" '[ -z "$left" ]'
check "no ledger-registry or ledger-cloud-provider-kind" '! docker ps -a --format "{{.Names}}" | grep -Eq "^ledger-(registry|cloud-provider-kind)$"'
check "no kind-ledger context left" '! kubectl config get-contexts -o name 2>/dev/null | grep -qx kind-ledger'
check "state is empty" '[ -z "$(terraform -chdir="$fx" state list 2>/dev/null)" ]'

if [ "$fail" -ne 0 ]; then echo "kind-cluster-it: FAIL"; exit 1; fi
echo "kind-cluster-it: OK"
