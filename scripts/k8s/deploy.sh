#!/usr/bin/env bash
# Applies the stack to a kind cluster without Flux (make k8s-up K8S_FLUX=0,
# as kind-e2e.yml does) in order and waits for it: data stores, the kafka-init
# Job, the Gateways (platform/infrastructure/configs/local), then the core
# services and their migration Job. With Flux, the Kustomizations in
# platform/clusters/local apply the same folders (Gateways before data
# there). CORE_OVERLAY picks the core overlay (default
# deploy/k8s/overlays/local/core; CI uses overlays/ci/core).
set -euo pipefail
cd "$(dirname "$0")/../.."
CORE_OVERLAY="${CORE_OVERLAY:-deploy/k8s/overlays/local/core}"
ctx=$(kubectl config current-context 2>/dev/null || true)
[[ "$ctx" == kind-ledger ]] || { echo "FAIL kubectl context is '$ctx', want kind-ledger (make k8s-up; export KUBECONFIG=$PWD/.local/kubeconfig)"; exit 1; }
step() { echo "== $*"; SECONDS=0; "$@"; echo "   (${SECONDS}s)"; }

step kubectl apply -k deploy/k8s/overlays/local/data
step kubectl -n data rollout status statefulset/postgres statefulset/redis statefulset/kafka statefulset/archive-store --timeout=10m
step kubectl -n data wait --for=condition=complete job/kafka-init --timeout=5m
step kubectl apply -k platform/infrastructure/configs/local
step kubectl -n edge wait --for=condition=Programmed gateway/public gateway/ops --timeout=3m
# A finished migrate-core Job can't take a new pod template (a new image):
# delete it so the apply recreates it. Migrations are idempotent.
kubectl -n core delete job migrate-core --ignore-not-found >/dev/null 2>&1 || true
step kubectl apply -k "$CORE_OVERLAY"
step kubectl -n core wait --for=condition=complete job/migrate-core --timeout=5m
step kubectl -n core rollout status deployment --timeout=10m
kubectl get pods -A -o wide | grep -Ev '^kube-system|^local-path-storage'
echo "deploy: OK"
