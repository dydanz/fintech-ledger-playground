#!/bin/bash
# The flux-bootstrap module for real (plan K2.3): on a kind cluster from the
# kind-cluster module, in one apply (platform/terraform/tests/integration/
# flux-bootstrap), then:
#   - the bootstrap Job succeeded and its temporary RBAC and ConfigMap are gone;
#   - Flux took over: the sync Kustomization is Ready and owns the FluxInstance,
#     the sources follow SYNC_REF and carry the ignore list;
#   - Flux upgraded itself from Git: the run bootstraps BOOTSTRAP_FLUX (an
#     older Flux), and Git's FluxInstance (2.10.x) must replace it with no
#     Terraform run;
#   - `flux get all -A` all Ready, a second plan has no changes;
#   - re-running the Job (revision bump) changes nothing Flux has adopted;
# then destroy and check that nothing is left.
# CI: terraform.yml job flux-bootstrap (SYNC_REF = the branch under test, which
# must be on GitHub). On the Mac: SYNC_REF unset follows main.
# Needs terraform, kubectl, flux and docker.
# check() evals its condition later, so the conditions are single-quoted on
# purpose and the variables they read look unused to shellcheck.
# shellcheck disable=SC2016,SC2034
set -euo pipefail
cd "$(dirname "$0")/../.." || exit 1
fx=platform/terraform/tests/integration/flux-bootstrap
work="${WORK_DIR:-$PWD/.local/flux-bootstrap-it}"
mkdir -p "$work"
ref="${SYNC_REF:-refs/heads/main}"
old="${BOOTSTRAP_FLUX:-2.9.x}"
export CHECKPOINT_DISABLE=1 TF_IN_AUTOMATION=1 TF_INPUT=0 TF_VAR_work_dir="$work"
export TF_VAR_distribution_version="$old" TF_VAR_revision=1
[ -n "${SYNC_REF:-}" ] && export TF_VAR_sync_ref="$SYNC_REF"
export KUBECONFIG="$work/kubeconfig"
ctx=kind-ledger
fail=0
check() { if eval "$2"; then echo "ok   $1"; else echo "FAIL $1"; fail=1; fi; }
k() { kubectl --context "$ctx" "$@"; }
fs() { k -n flux-system "$@"; }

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
    echo "flux-bootstrap-it: FAIL (aborted)"
    [ "$rc" -ne 0 ] || rc=1
  fi
  exit "$rc"
}
trap on_exit EXIT

echo "== terraform apply (cluster + Flux $old, following $ref)"
terraform -chdir="$fx" init -no-color >/dev/null
SECONDS=0
applied=1
if ! terraform -chdir="$fx" apply -auto-approve -no-color >"$work/apply.log" 2>&1; then
  tail -60 "$work/apply.log"
  k -n flux-operator-bootstrap logs job/flux-operator-bootstrap --tail=60 2>/dev/null || true
  destroy; echo "flux-bootstrap-it: FAIL (apply)"; exit 1
fi
echo "apply: ${SECONDS}s"
grep -E '^Apply complete' "$work/apply.log"

echo "== bootstrap Job"
jobs=$(k -n flux-operator-bootstrap get jobs -o jsonpath='{range .items[*]}{.metadata.name}={.status.succeeded}{"\n"}{end}' | paste -sd' ' -)
check "bootstrap Job succeeded: $jobs" '[ "$jobs" = flux-operator-bootstrap=1 ]'
k -n flux-operator-bootstrap logs job/flux-operator-bootstrap >"$work/job-1.log" 2>&1 || true
grep -E 'Install Flux Operator|Create FluxInstance|FluxInstance exists|Wait for FluxInstance|Cleanup' "$work/job-1.log" || true
check "temporary ClusterRoleBinding removed" '! k get clusterrolebinding flux-operator-bootstrap >/dev/null 2>&1'
check "temporary ServiceAccount removed" '! k -n flux-operator-bootstrap get serviceaccount flux-operator-bootstrap >/dev/null 2>&1'
check "manifests ConfigMap removed" '! k -n flux-operator-bootstrap get configmap flux-operator-bootstrap >/dev/null 2>&1'
crb=$(k get clusterrolebindings -o jsonpath='{range .items[*]}{.metadata.name} {.subjects[*].namespace}{"\n"}{end}' | awk '$2 ~ /flux-operator-bootstrap/ {print $1}' | paste -sd' ' -)
check "no ClusterRoleBinding for the bootstrap namespace left: '$crb'" '[ -z "$crb" ]'
ri=$(fs get configmap flux-runtime-info -o jsonpath='{.data.cluster} {.data.sync_ref}')
check "flux-runtime-info: $ri" '[ "$ri" = "local ${SYNC_REF:-}" ]'

echo "== Flux takes over"
check "Kustomization flux-system Ready" 'fs wait --for=condition=Ready kustomization/flux-system --timeout=300s >/dev/null'
owner=$(fs get fluxinstance flux -o jsonpath='{.metadata.labels.kustomize\.toolkit\.fluxcd\.io/name}')
check "FluxInstance adopted by Flux (kustomize.toolkit.fluxcd.io/name=$owner)" '[ "$owner" = flux-system ]'
r=$(fs get gitrepository flux-system -o jsonpath='{.spec.ref.name}')
check "sync source follows $r" '[ "$r" = "$ref" ]'
check "sync source keeps only deploy/, config/money-out/, platform/{clusters,infrastructure}/" 'fs get gitrepository flux-system -o jsonpath="{.spec.ignore}" | grep -qx "!/platform/clusters/"'
check "GitRepository ledger-app Ready" 'fs wait --for=condition=Ready gitrepository/ledger-app --timeout=180s >/dev/null'
r=$(fs get gitrepository ledger-app -o jsonpath='{.spec.ref.name}')
check "ledger-app follows $r" '[ "$r" = "$ref" ]'

echo "== Flux upgrades itself from Git ($old bootstrapped, Git says $(grep -oE 'version: "[^"]+"' platform/clusters/local/flux-system/flux-instance.yaml))"
want=$(sed -nE 's/^ *version: "([0-9]+\.[0-9]+)\.x"$/v\1./p' platform/clusters/local/flux-system/flux-instance.yaml)
rev=""
for _ in $(seq 1 60); do
  rev=$(fs get fluxinstance flux -o jsonpath='{.status.lastAppliedRevision}')
  case "$rev" in "$want"*) break ;; esac
  sleep 5
done
check "FluxInstance applied ${rev%%@*} (wanted $want*)" '[[ "$rev" == "$want"* ]]'
# The FluxInstance's status.history can't show it: the operator's first
# reconcile (the bootstrapped version) waits on the sync Kustomization, which
# applies Git's FluxInstance meanwhile, so that reconcile is cancelled and
# never recorded. The controllers' ReplicaSets keep both versions' images.
rs=$(fs get rs -l app.kubernetes.io/component=source-controller -o jsonpath='{range .items[*]}{.spec.template.spec.containers[0].image} replicas={.status.replicas}{"\n"}{end}' 2>/dev/null)
[ -n "$rs" ] || rs=$(fs get rs -o jsonpath='{range .items[*]}{.spec.template.spec.containers[0].image} replicas={.status.replicas}{"\n"}{end}' | grep '/source-controller:')
printf '%s\n' "$rs"
n=$(grep -c . <<<"$rs")
cur=$(fs get deploy source-controller -o jsonpath='{.spec.template.spec.containers[0].image}')
check "source-controller rolled from the bootstrapped Flux to Git's ($n ReplicaSets, now ${cur%%@*})" '[ "$n" -ge 2 ] && grep -q "^${cur%%@*}.* replicas=1" <<<"$rs" && grep -v "^${cur%%@*}" <<<"$rs" | grep -q "replicas=0"'
check "FluxInstance Ready" 'fs wait --for=condition=Ready fluxinstance/flux --timeout=300s >/dev/null'
fs get deploy -o custom-columns=NAME:.metadata.name,IMAGE:.spec.template.spec.containers[0].image --no-headers
fs get fluxinstance flux -o jsonpath='{.status.lastAppliedRevision}{"\n"}'

echo "== flux get all -A"
# A Kustomization reads Ready=Unknown ("Reconciliation in progress") for the
# few seconds of each reconcile. Besides the routine ones (every interval, each
# event of what it applies), the upgrade above brings one more that a single
# wait can't catch: Git's FluxInstance rolls kustomize-controller, the new pod
# is Ready before it leads (the old one holds the leader lease until it stops),
# and once it takes the lease it reconciles every Kustomization again. A wait
# that returns while the old leader's Ready=True still stands is followed by
# that pass (#274's first run read flux-system mid-reconcile 0.5 s after the
# wait). So read the table until the bootstrap's own objects are Ready, at most
# 5 min: a real failure stays not Ready and fails below. The leader leases are
# printed to show when each new controller took over.
# READY is the fifth tab-separated column (SUSPENDED, the fourth, says False too).
# Only the bootstrap's own objects (the sync source and Kustomization
# flux-system, the ledger-app source): what platform/clusters/local deploys
# next (operators, the app, K3.1) is nightly-local.yml's test, not this one's.
own='$1 !~ /^NAMESPACE/ && NF >= 5 && $2 ~ /\/(flux-system|ledger-app) *$/'
reads=0
for _ in $(seq 1 60); do
  reads=$((reads + 1))
  flux --context "$ctx" get all -A >"$work/flux-get-all.log" 2>&1 || true
  notready=$(awk -F'\t' "$own"' { r=$5; gsub(/ /, "", r); if (r != "True") print $2 }' "$work/flux-get-all.log" | paste -sd' ' -)
  objs=$(awk -F'\t' "$own" "$work/flux-get-all.log" | wc -l)
  if [ "$objs" -ge 3 ] && [ -z "$notready" ]; then break; fi
  [ "$reads" -gt 1 ] || echo "not Ready yet: '$notready'; reading again every 5 s (at most 5 min)"
  sleep 5
done
cat "$work/flux-get-all.log"
fs get lease -o custom-columns=LEASE:.metadata.name,HOLDER:.spec.holderIdentity,ACQUIRED:.spec.acquireTime --no-headers 2>/dev/null | grep -- '-controller' || true
echo "table read $reads time(s); now $(date -u +%H:%M:%S) UTC"
check "Flux's own objects Ready ($objs objects, not ready: '$notready')" '[ "$objs" -ge 3 ] && [ -z "$notready" ]'

echo "== plan again"
set +e; terraform -chdir="$fx" plan -detailed-exitcode -no-color >"$work/replan.log" 2>&1; rc=$?; set -e
check "second plan has no changes (exit $rc)" '[ "$rc" -eq 0 ]'
[ "$rc" -eq 0 ] || grep -E '^  [#~+-]' "$work/replan.log" | head -20

echo "== the Job again (revision 2, same inputs)"
gen1=$(fs get fluxinstance flux -o jsonpath='{.metadata.generation} {.status.lastAppliedRevision}')
op1=$(fs get deploy flux-operator -o jsonpath='{.spec.template.spec.containers[0].image}' 2>/dev/null || k get deploy -A -l app.kubernetes.io/name=flux-operator -o jsonpath='{.items[0].spec.template.spec.containers[0].image}')
export TF_VAR_revision=2
if terraform -chdir="$fx" apply -auto-approve -no-color >"$work/apply-2.log" 2>&1; then
  check "re-run applied" 'true'
else
  tail -40 "$work/apply-2.log"; check "re-run applied" 'false'
fi
k -n flux-operator-bootstrap logs job/flux-operator-bootstrap >"$work/job-2.log" 2>&1 || true
grep -E 'Flux Operator exists|FluxInstance exists|Reapply|Create FluxInstance|Install Flux Operator|Upgrade Flux Operator' "$work/job-2.log" || true
check "Job left the adopted FluxInstance alone" 'grep -q "FluxInstance exists (adopted by Flux)" "$work/job-2.log"'
gen2=$(fs get fluxinstance flux -o jsonpath='{.metadata.generation} {.status.lastAppliedRevision}')
check "FluxInstance unchanged (generation and revision: $gen2)" '[ "$gen1" = "$gen2" ]'
op2=$(fs get deploy flux-operator -o jsonpath='{.spec.template.spec.containers[0].image}' 2>/dev/null || k get deploy -A -l app.kubernetes.io/name=flux-operator -o jsonpath='{.items[0].spec.template.spec.containers[0].image}')
check "Flux Operator unchanged ($op2)" '[ "$op1" = "$op2" ]'
check "temporary ClusterRoleBinding removed again" '! k get clusterrolebinding flux-operator-bootstrap >/dev/null 2>&1'

destroy

echo "== leftovers"
left=$(docker ps -a --filter label=io.x-k8s.kind.cluster=ledger --format '{{.Names}}' | paste -sd' ' -)
check "no container of the cluster left: '$left'" '[ -z "$left" ]'
left=$(docker ps -a --filter label=io.x-k8s.cloud-provider-kind.cluster=ledger --format '{{.Names}}' | paste -sd' ' -)
check "no load-balancer proxy left: '$left'" '[ -z "$left" ]'
check "no ledger-registry or ledger-cloud-provider-kind" '! docker ps -a --format "{{.Names}}" | grep -Eq "^ledger-(registry|cloud-provider-kind)$"'
check "no kind-ledger context left" '! kubectl config get-contexts -o name 2>/dev/null | grep -qx kind-ledger'
check "state is empty" '[ -z "$(terraform -chdir="$fx" state list 2>/dev/null)" ]'

if [ "$fail" -ne 0 ]; then echo "flux-bootstrap-it: FAIL"; exit 1; fi
echo "flux-bootstrap-it: OK"
