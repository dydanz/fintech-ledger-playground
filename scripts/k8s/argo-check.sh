#!/usr/bin/env bash
# make k8s-argo-check (plan task K5.7): what Argo CD did on the second cluster
# (make k8s-argo-up), checked the way scripts/k8s/flux-order.sh and
# tenant-confined.sh check Flux:
#   1. the root Application and every child it manages Synced and Healthy
#      (up to WAIT seconds, default 1500);
#   2. the order: no wave's first sync started before every Application of
#      the waves before it had become Healthy (the first "Updated health
#      status: ... -> Healthy" event of each), and every migration Job of
#      core completed before apps-core's first Deployment was created;
#   3. the tenants: AppProjects data and core write only to their own
#      namespace, as its deployer. Three test Applications of project core,
#      on deploy/k8s/tests/argo-confined: the control (a ConfigMap) syncs;
#      the escape (a RoleBinding in core: the project allows the kind, the
#      deployer's Role doesn't) fails as forbidden for
#      system:serviceaccount:core:deployer and creates nothing; the other
#      namespace (the control, to namespace data) is refused by the project.
#      The test Applications and what they made are deleted on exit
#      (they carry no finalizer: the escape's would never finish).
# Run against .local/kubeconfig-argo; refuses any context but
# kind-ledger-argo. Logs in .local/argo-check. Bash 3.2-safe (the Mac).
# shellcheck disable=SC2016,SC2034  # check() evals its condition later (and the variables it reads)
set -uo pipefail
cd "$(dirname "$0")/../.." || exit 1
ctx=$(kubectl config current-context 2>/dev/null || true)
[ "$ctx" = kind-ledger-argo ] || { echo "FAIL kubectl context is '$ctx', want kind-ledger-argo (make k8s-argo-up; export KUBECONFIG=$PWD/.local/kubeconfig-argo)"; exit 1; }

WAIT=${WAIT:-1500}
PROBE_WAIT=${PROBE_WAIT:-180}
REPO=https://github.com/dydanz/fintech-ledger-playground.git
REF=$(kubectl -n argocd get application root -o jsonpath='{.spec.source.targetRevision}' 2>/dev/null)
DIR=.local/argo-check
mkdir -p "$DIR"
fail=0
check() { if eval "$2"; then echo "ok   $1"; else echo "FAIL $1"; fail=1; fi; }
app() { kubectl -n argocd get application "$1" -o jsonpath="$2" 2>/dev/null; }

echo "== 1. the root and its Applications Synced and Healthy (up to ${WAIT}s)"
[ -n "$REF" ] || { echo "FAIL no root Application (make k8s-argo-up)"; exit 1; }
start=$SECONDS
while :; do
  children=$(app root '{range .status.resources[?(@.kind=="Application")]}{.name}{"\n"}{end}' | sort)
  # name sync health wave: the wave last, as the root has none.
  kubectl -n argocd get applications -o jsonpath='{range .items[*]}{.metadata.name}{" "}{.status.sync.status}{" "}{.status.health.status}{" "}{.metadata.annotations.argocd\.argoproj\.io/sync-wave}{"\n"}{end}' > "$DIR/apps.txt" 2>/dev/null
  pending=$(awk '$2 != "Synced" || $3 != "Healthy"' "$DIR/apps.txt")
  if [ -n "$children" ] && [ -z "$pending" ] && [ "$(app root '{.status.health.status}')" = Healthy ]; then break; fi
  if [ $((SECONDS - start)) -ge "$WAIT" ]; then
    echo "FAIL not all Synced and Healthy after ${WAIT}s:"
    awk '{printf "     %-24s wave %-3s %-10s %s\n", $1, ($4 == "" ? "-" : $4), $2, $3}' "$DIR/apps.txt"
    awk '$2 != "Synced" || $3 != "Healthy" {print $1}' "$DIR/apps.txt" | while read -r a; do
      echo "     $a: $(app "$a" '{.status.operationState.phase} {.status.operationState.message} {range .status.conditions[*]}{.type}: {.message} {end}' | cut -c1-400)"
      app "$a" '{range .status.resources[?(@.health.status!="Healthy")]}{"       "}{.kind}/{.namespace}/{.name}: {.status} {.health.status} {.health.message}{"\n"}{end}' | head -10
    done
    exit 1
  fi
  sleep 10
done
n=$(echo "$children" | grep -c .)
echo "ok   root Synced and Healthy on $REF@$(app root '{.status.sync.revision}' | cut -c1-12), with $n Applications, each Synced and Healthy after $((SECONDS - start)) s:"
awk '{printf "     %-24s wave %-3s %s %s\n", $1, ($4 == "" ? "-" : $4), $2, $3}' "$DIR/apps.txt" | sort -k3,3n -k1,1

echo "== 2. the order"
# name wave first-deploy-start first-healthy, sorted by wave.
: > "$DIR/order.txt"
events() { # application reason -> "<time> <message>" lines
  kubectl -n argocd get events --field-selector "involvedObject.kind=Application,involvedObject.name=$1,reason=$2" \
    -o jsonpath='{range .items[*]}{.firstTimestamp}{.eventTime}{" "}{.message}{"\n"}{end}' 2>/dev/null
}
for a in $children; do
  w=$(app "$a" '{.metadata.annotations.argocd\.argoproj\.io/sync-wave}'); w=${w:-0}
  # The first sync attempt: the first OperationStarted event (a failed
  # attempt that started early is early too). status.history only lists
  # syncs that succeeded (controller/sync.go), so it is the fallback: on
  # the mutant's run (#284) kyverno was Synced and Healthy with none.
  started=$(events "$a" OperationStarted | cut -c1-20 | sort | head -1)
  [ -n "$started" ] || started=$(app "$a" '{.status.history[0].deployStartedAt}')
  healthy=$(events "$a" ResourceUpdated | grep -- '-> Healthy' | cut -c1-20 | sort | head -1)
  [ -n "$(app "$a" '{.status.history[0].id}')" ] ||
    echo "     $a: no successful sync in its history; last operation $(app "$a" '{.status.operationState.phase} (started {.status.operationState.startedAt}, retries {.status.operationState.retryCount}): {.status.operationState.message}' | cut -c1-400)"
  echo "$a $w ${started:--} ${healthy:--}" >> "$DIR/order.txt"
done
sort -k2,2n -k1,1 "$DIR/order.txt" -o "$DIR/order.txt"
awk '{printf "     %-24s wave %-3s first sync %s, Healthy %s\n", $1, $2, $3, $4}' "$DIR/order.txt"
check "every Application's first sync and first Healthy recorded" '! awk "\$3 == \"-\" || \$4 == \"-\"" "$DIR/order.txt" | grep -q .'
for w in $(awk '{print $2}' "$DIR/order.txt" | sort -n -u | tr '\n' ' '); do
  before=$(awk -v w="$w" '$2 < w && $4 != "-" {print $4}' "$DIR/order.txt" | sort | tail -1)
  [ -n "$before" ] || continue
  first=$(awk -v w="$w" '$2 == w && $3 != "-" {print $3}' "$DIR/order.txt" | sort | head -1)
  early=$(awk -v w="$w" -v b="$before" '$2 == w && $3 < b {print $1 " (" $3 ")"}' "$DIR/order.txt" | tr '\n' ' ')
  check "wave $w started at $first, after the waves before it were Healthy ($before)${early:+: early $early}" '[ -z "$early" ]'
done
deps=$(kubectl -n core get deployments -l app.kubernetes.io/part-of=fintech-ledger -o jsonpath='{range .items[*]}{.metadata.creationTimestamp}{"\n"}{end}' | sort | head -1)
for j in $(kubectl -n core get jobs -o name); do
  done_at=$(kubectl -n core get "$j" -o jsonpath='{.status.completionTime}')
  check "${j#job.batch/} completed ($done_at) before apps-core's first Deployment ($deps)" '[ -n "$done_at" ] && [ -n "$deps" ] && [[ ! "$deps" < "$done_at" ]]'
done

echo "== 3. the tenants"
for p in data core; do
  dest=$(kubectl -n argocd get appproject "$p" -o jsonpath='{range .spec.destinations[*]}{.namespace}{" "}{end}')
  sa=$(kubectl -n argocd get appproject "$p" -o jsonpath='{range .spec.destinationServiceAccounts[*]}{.namespace}:{.defaultServiceAccount}{" "}{end}')
  crw=$(kubectl -n argocd get appproject "$p" -o jsonpath='{.spec.clusterResourceWhitelist}')
  check "AppProject $p: writes only to namespace $p ($dest), as $p:deployer ($sa), nothing cluster-wide" \
    '[ "$dest" = "$p " ] && [ "$sa" = "$p:deployer " ] && [ -z "$crw" ]'
done
check "the impersonation is on (argocd-cm application.sync.impersonation.enabled)" \
  '[ "$(kubectl -n argocd get configmap argocd-cm -o jsonpath="{.data.application\.sync\.impersonation\.enabled}")" = true ]'

probe() { # name path namespace
  kubectl apply -f - >/dev/null <<EOF
apiVersion: argoproj.io/v1alpha1
kind: Application
metadata:
  name: $1
  namespace: argocd
  labels: {app.kubernetes.io/name: argo-confined}
spec:
  project: core
  source: {repoURL: $REPO, targetRevision: $REF, path: $2, plugin: {name: kustomize-envsubst}}
  destination: {server: https://kubernetes.default.svc, namespace: $3}
  # The zone Applications' sync options: server-side apply. A client-side
  # apply of RBAC objects goes through kubectl auth reconcile, which crashed
  # under impersonation on Argo CD v3.6.7 (nil pointer) instead of answering.
  syncPolicy: {automated: {}, retry: {limit: 0}, syncOptions: [ServerSideApply=true]}
EOF
}
# shellcheck disable=SC2329  # run by the trap
cleanup() {
  kubectl -n argocd delete applications -l app.kubernetes.io/name=argo-confined --wait=true --timeout=60s >/dev/null 2>&1
  # No finalizer on the test Applications: what they made goes here.
  for n in core data; do
    kubectl -n "$n" delete configmap,rolebinding -l app.kubernetes.io/name=argo-confined --ignore-not-found >/dev/null 2>&1
  done
}
trap cleanup EXIT
settle() { # name -> waits for a finished sync or a condition; prints phase|message|conditions
  local s=$SECONDS out
  while [ $((SECONDS - s)) -lt "$PROBE_WAIT" ]; do
    out=$(app "$1" '{.status.operationState.phase}|{.status.operationState.message}{range .status.operationState.syncResult.resources[*]} {.kind}/{.name}: {.message}{end}|{range .status.conditions[*]}{.type}: {.message} {end}')
    case "$out" in Succeeded\|*|Failed\|*|Error\|*|*\|*Error:*) echo "$out"; return 0 ;; esac
    sleep 3
  done
  echo "$out"
}
probe argo-confined-control deploy/k8s/tests/argo-confined/control core
probe argo-confined-escape deploy/k8s/tests/argo-confined/escape core
probe argo-confined-other-ns deploy/k8s/tests/argo-confined/control data
r=$(settle argo-confined-control); echo "$r" > "$DIR/control.txt"
check "the control (a ConfigMap in core) syncs: ${r%%|*}" '[ "${r%%|*}" = Succeeded ] && kubectl -n core get configmap argo-confined-control >/dev/null 2>&1'
r=$(settle argo-confined-escape); echo "$r" > "$DIR/escape.txt"
check "the escape (a RoleBinding in core) fails as forbidden for core's deployer: $(echo "$r" | grep -o 'rolebindings[^|]*forbidden[^|]*' | head -1 | cut -c1-160)$(echo "$r" | grep -o 'User "system:serviceaccount:core:deployer" cannot [a-z]* resource "rolebindings"' | head -1)" \
  'echo "$r" | grep -q "system:serviceaccount:core:deployer" && echo "$r" | grep -qi forbidden'
check "  and the RoleBinding wasn't created" '! kubectl -n core get rolebinding argo-confined-escape >/dev/null 2>&1'
r=$(settle argo-confined-other-ns); echo "$r" > "$DIR/other-ns.txt"
check "the control to namespace data is refused by the project: $(echo "$r" | awk -F'|' '{print $3}' | cut -c1-200)" \
  'echo "$r" | grep -Eq "not permitted in project|do not match any of the allowed destinations" && ! kubectl -n data get configmap argo-confined-control >/dev/null 2>&1'

[ "$fail" = 0 ] && echo "argo-check: OK" || echo "argo-check: FAIL (logs: $DIR)"
exit "$fail"
