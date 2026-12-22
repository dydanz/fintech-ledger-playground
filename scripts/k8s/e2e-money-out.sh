#!/usr/bin/env bash
# money-out's e2e suite (P§5's scenarios and the orchestrator's) on the kind
# cluster, plan K3.7: `make k8s-e2e-money-out`. The same Go tests as
# `make test-money-out-e2e`, with E2E_STACK=kube (e2e/moneyout/stack_test.go):
# HTTP through port-forwards on compose's ports, the bank simulators on
# their containers' host ports (127.0.0.1:1819x, Terraform module
# partner-banks, K5.3), Kafka on the listener `host` (127.0.0.1:19094),
# kubectl for the rest.
#
# Needs the cluster with the ci overlays and the component on:
#   make k8s-up APPS_OVERLAY=ci LOAD_IMAGES=1 IMAGE_TAG=ci   (images from make images)
# The script waits for apps-money-out and the simulators, suspends it for the run
# (a scenario scales services down and replaces routing.yaml; Flux must not
# undo that halfway), and resumes them after, whatever happened: Flux then
# puts the manifests back. A Kafka the suite stopped is started again too.
# Extra arguments go to `go test` (e.g. -run 'TestP5_1[04]'). Logs in
# .local/k8s-e2e-money-out/. Refuses any context but kind-ledger.
set -uo pipefail
cd "$(dirname "$0")/../.." || exit 1
# ks_ns: each Kustomization's namespace (K4.4)
# shellcheck source=scripts/lib/flux-ns.sh
. scripts/lib/flux-ns.sh
dir=.local/k8s-e2e-money-out
mkdir -p "$dir"
ctx=$(kubectl config current-context 2>/dev/null || true)
[[ "$ctx" == kind-ledger ]] || { echo "FAIL kubectl context is '$ctx', want kind-ledger"; exit 1; }
info=$(kubectl -n flux-system get configmap flux-runtime-info -o jsonpath='{.data.apps_overlay} {.data.money_out}' 2>/dev/null)
[ "$info" = "ci enabled" ] || {
  echo "FAIL flux-runtime-info has apps_overlay/money_out '$info', want 'ci enabled' (make k8s-up APPS_OVERLAY=ci LOAD_IMAGES=1 IMAGE_TAG=ci)"
  exit 1
}

echo "== waiting for apps-money-out and the bank simulators"
SECONDS=0
until kubectl -n money-out get kustomization apps-money-out >/dev/null 2>&1 || [ "$SECONDS" -gt 600 ]; do sleep 5; done
kubectl -n money-out wait --for=condition=Ready kustomization/apps-money-out --timeout=20m || exit 1
kubectl -n money-out wait --for=condition=Available deployment --all --timeout=5m || exit 1
port=18191
for b in a b c d; do # the suite's /_sim API (e2e/moneyout helpers_test.go simURL)
  until [ "$(curl -s -m 2 -o /dev/null -w '%{http_code}' "http://127.0.0.1:$port/_sim/calls")" = 200 ]; do
    [ "$SECONDS" -gt 900 ] && { echo "FAIL bank-sim-$b doesn't answer on 127.0.0.1:$port"; exit 1; }
    sleep 2
  done
  port=$((port + 1))
done
echo "ready after ${SECONDS}s"

# apps-money-out is rendered by the ResourceSet apps, which takes back fields kubectl
# set at its next apply: so they are frozen for it first (it skips objects
# annotated reconcile: disabled), and resumed by removing spec.suspend, which
# it doesn't render, not by setting it to false (see leader-once.sh).
suspend() { # true|false on apps-money-out
  local k=apps-money-out
  if [ "$1" = true ]; then
    kubectl -n "$(ks_ns "$k")" annotate kustomization "$k" --overwrite fluxcd.controlplane.io/reconcile=disabled >/dev/null
    kubectl -n "$(ks_ns "$k")" patch kustomization "$k" --type=merge -p '{"spec":{"suspend":true}}' >/dev/null
  else
    kubectl -n "$(ks_ns "$k")" patch kustomization "$k" --type=json -p '[{"op":"remove","path":"/spec/suspend"}]' >/dev/null
    kubectl -n "$(ks_ns "$k")" annotate kustomization "$k" fluxcd.controlplane.io/reconcile- >/dev/null
  fi
}
# shellcheck disable=SC2329  # run by the EXIT trap
restore() {
  echo "== restore: Kafka running, Flux resumed (it puts the manifests back)"
  if [ -n "$(kubectl -n data get kafka ledger -o jsonpath='{.metadata.annotations.strimzi\.io/pause-reconciliation}' 2>/dev/null)" ]; then
    kubectl -n data annotate kafka/ledger strimzi.io/pause-reconciliation- >/dev/null
    echo "   Kafka's reconciliation resumed (the suite had stopped it)"
  fi
  suspend false
  flux reconcile kustomization apps-money-out -n money-out --timeout=5m >/dev/null 2>&1 || true
}
suspend true
trap restore EXIT
echo "== apps-money-out suspended for the run"

E2E_STACK=kube go test -tags e2e -count=1 -timeout 30m -v ./e2e/moneyout/ "$@" 2>&1 | tee "$dir/go-test.log"
code=${PIPESTATUS[0]}
for svc in money-out-middleware money-out-middleware-2 payout-adapter bank-middleware-a bank-middleware-b bank-middleware-c bank-middleware-d; do
  kubectl -n money-out logs -l "app.kubernetes.io/name=$svc" --all-containers --tail=-1 > "$dir/$svc.log" 2>&1 || true
done
for b in a b c d; do docker logs "ledger-bank-sim-$b" > "$dir/bank-sim-$b.log" 2>&1 || true; done
grep -E '^(--- |ok|FAIL|PASS)' "$dir/go-test.log" | grep -cE '^--- PASS' | sed 's/^/passed: /'
grep -E '^--- (FAIL|SKIP)' "$dir/go-test.log" || true
exit "$code"
