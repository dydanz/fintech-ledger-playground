#!/usr/bin/env bash
# Checks the reconciliation order on a cluster Flux deployed (plan K3.1,
# K3.4, K3.6, K4.5, TRD §7.3): infra-controllers → policies →
# infra-configs → data → migrations → apps-core, and with money_out enabled
# (flux-runtime-info) infra-configs → partners → apps-money-out after
# apps-core.
#   1. waits until apps-core (and apps-money-out) is Ready (WAIT, default
#      20m), then every step of the chain must be Ready;
#   2. each step's first object was created after the step before it first
#      became Ready: the first object is one only that step applies
#      (ClusterPolicy disallow-latest, namespace edge, namespace data, namespace core, Deployment
#      core/iam-api, namespace partners, Deployment money-out/payout-adapter),
#      and "first Ready" is the earliest firstReconciled of the step's
#      status.history entries with status ReconciliationSucceeded, or its
#      earliest ReconciliationSucceeded event if that is earlier (the Ready
#      condition's lastTransitionTime moves at every later reconcile, and
#      the event alone isn't enough: client-go's spam filter drops a
#      source's events past a burst of 25 per object, refilled 1 per 5 min,
#      so a step that waited long on its dependency (24 DependencyNotReady
#      + Progressing) loses it);
#   3. every migration Job completed before apps-core's first object (K3.4);
#      a Job Flux replaced after migrations was first Ready (a new image)
#      must have completed;
#   4. the waypoints of core (and money-out) are Available (K5.2);
#   5. prints the times, and `flux get kustomizations`.
# Run against .local/kubeconfig (make k8s-up); refuses any context but kind-ledger.
# shellcheck disable=SC2016  # check() evals its condition later
set -uo pipefail
cd "$(dirname "$0")/../.." || exit 1
# ks_ns: each Kustomization's namespace (K4.4)
# shellcheck source=scripts/lib/flux-ns.sh
. scripts/lib/flux-ns.sh
WAIT="${WAIT:-20m}"
ctx=$(kubectl config current-context 2>/dev/null || true)
[[ "$ctx" == kind-ledger ]] || { echo "FAIL kubectl context is '$ctx', want kind-ledger"; exit 1; }
fail=0
check() { if eval "$2"; then echo "ok   $1"; else echo "FAIL $1"; fail=1; fi; }
ready_at() { # first successful reconcile of Kustomization $1 (see 2.)
  {
    kubectl -n "$(ks_ns "$1")" get kustomization "$1" \
      -o jsonpath='{range .status.history[?(@.lastReconciledStatus=="ReconciliationSucceeded")]}{.firstReconciled}{"\n"}{end}' 2>/dev/null
    kubectl -n "$(ks_ns "$1")" get events --field-selector "involvedObject.kind=Kustomization,involvedObject.name=$1,reason=ReconciliationSucceeded" \
      -o jsonpath='{range .items[*]}{.firstTimestamp}{.eventTime}{"\n"}{end}' 2>/dev/null
  } | grep . | cut -c1-19 | sort | head -1
}
ready() { kubectl -n "$(ks_ns "$1")" get kustomization "$1" -o jsonpath='{.status.conditions[?(@.type=="Ready")].status}'; }
created() { kubectl get "$@" -o jsonpath='{.metadata.creationTimestamp}' 2>/dev/null | cut -c1-19; }

money_out=$(kubectl -n flux-system get configmap flux-runtime-info -o jsonpath='{.data.money_out}' 2>/dev/null)
last=apps-core
[ "${money_out:-enabled}" = enabled ] && last=apps-money-out
echo "== waiting for $last (up to $WAIT; money_out ${money_out:-unset, so enabled})"
SECONDS=0
# The ResourceSet creates the Kustomization a moment after Flux starts.
until kubectl -n "$(ks_ns "$last")" get kustomization "$last" >/dev/null 2>&1 || [ "$SECONDS" -gt 300 ]; do sleep 5; done
kubectl -n "$(ks_ns "$last")" wait --for=condition=Ready "kustomization/$last" --timeout="$WAIT" || true
echo "waited ${SECONDS}s"
flux get kustomizations -A

chain=(infra-controllers policies infra-configs data migrations apps-core)
[ "$last" = apps-money-out ] && chain+=(partners apps-money-out)
for k in "${chain[@]}"; do check "$k Ready" '[ "$(ready "$k")" = True ]'; done

# The waypoints (K5.2): istiod deploys their Envoy for infra-configs'
# Gateways, so no Kustomization waits for it, and every call to a service of
# core or money-out passes one. The steps after this one start from here.
waypoints=(core)
[ "$last" = apps-money-out ] && waypoints+=(money-out)
for ns in "${waypoints[@]}"; do
  SECONDS=0
  until kubectl -n "$ns" get deployment waypoint >/dev/null 2>&1 || [ "$SECONDS" -gt 120 ]; do sleep 5; done
  check "waypoint $ns Available" 'kubectl -n "$ns" wait --for=condition=Available deployment/waypoint --timeout=5m >/dev/null 2>&1'
done

# step, the step before it, the step's first object. The zone namespaces are
# the platform's (tenants, K4.4), there from the start: a zone's first object
# is one it deploys.
rows=("policies infra-controllers clusterpolicy disallow-latest"
      "infra-configs policies namespace edge"
      "data infra-configs -n data statefulset redis"
      "migrations data -n core serviceaccount migrations"
      "apps-core migrations -n core deployment iam-api")
[ "$last" = apps-money-out ] && rows+=(
      "partners infra-configs -n partners deployment bank-sim-a"
      "apps-money-out apps-core -n money-out deployment payout-adapter"
      "apps-money-out partners -n money-out deployment payout-adapter")
printf '%-18s %-22s %-22s\n' STEP "BEFORE FIRST READY" "FIRST OBJECT CREATED"
for r in "${rows[@]}"; do
  read -r step before rest <<<"$r"
  read -ra obj <<<"$rest"
  b=$(ready_at "$before"); c=$(created "${obj[@]}")
  printf '%-18s %-22s %-22s (%s)\n' "$step" "$b" "$c" "$rest"
  # Both cut to YYYY-MM-DDTHH:MM:SS (UTC), which compare as strings.
  check "$step started after $before was Ready" '[ -n "$b" ] && [ -n "$c" ] && [[ ! "$c" < "$b" ]]'
done

# The services started on the new schema: each migration Job had completed
# before apps-core created its first object. A Job created after migrations
# first became Ready is a later run: Flux replaced it because its template
# changed, e.g. image automation followed a new main digest while the
# cluster came up (#228). The first run's Job is gone with it; its order is
# what "apps-core started after migrations was Ready" checked (migrations
# waits for its Jobs). The later run must still have completed.
c=$(created -n core deployment iam-api)
m=$(ready_at migrations)
for j in migrate-core migrate-money-out; do
  d=$(kubectl -n core get job "$j" -o jsonpath='{.status.completionTime}' 2>/dev/null | cut -c1-19)
  jc=$(created -n core job "$j")
  printf '%-18s %-22s %-22s %-22s (deployment iam-api)\n' "job $j" "created $jc" "completed $d" "$c"
  if [ -n "$jc" ] && [ -n "$m" ] && [[ "$jc" > "$m" ]]; then
    check "job $j replaced after migrations was first Ready (a later run, $(kubectl -n core get job "$j" -o jsonpath='{.spec.template.spec.containers[0].image}' 2>/dev/null | sed 's/.*@//' | cut -c1-19)…), and completed" '[ -n "$d" ]'
  else
    check "job $j completed before apps-core's first object" '[ -n "$d" ] && [ -n "$c" ] && [[ ! "$c" < "$d" ]]'
  fi
done

if [ "$fail" -ne 0 ]; then
  kubectl get kustomizations -A -o custom-columns='NAMESPACE:.metadata.namespace,NAME:.metadata.name,READY:.status.conditions[?(@.type=="Ready")].status,REASON:.status.conditions[?(@.type=="Ready")].reason,MESSAGE:.status.conditions[?(@.type=="Ready")].message'
  echo "flux-order: FAIL"; exit 1
fi
echo "flux-order: OK"
