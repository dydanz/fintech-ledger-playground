#!/usr/bin/env bash
# Removes everything kind-up.sh made: the cluster (and its kubeconfig
# context), cloud-provider-kind and the proxies it started, the registry.
set -euo pipefail
CLUSTER=ledger
kind delete cluster --name "$CLUSTER" 2>/dev/null || true
docker rm -f ledger-cloud-provider-kind ledger-registry >/dev/null 2>&1 || true
# The load-balancer and gateway proxies carry the cluster's label.
ids=$(docker ps -aq --filter "label=io.x-k8s.cloud-provider-kind.cluster=$CLUSTER")
[ -z "$ids" ] || echo "$ids" | xargs docker rm -f >/dev/null
left=$(docker ps -a --format '{{.Names}}' | grep -E "^($CLUSTER-|ledger-registry$|ledger-cloud-provider-kind$|kindccm-)" || true)
ctx=$(kubectl config get-contexts -o name 2>/dev/null | grep -x "kind-$CLUSTER" || true)
if [ -n "$left$ctx" ]; then
  echo "kind-down: left over: ${left//$'\n'/ } ${ctx}"; exit 1
fi
echo "kind-down: OK (no containers, registry or context left)"
