#!/usr/bin/env bash
# Diagnostics of the kind cluster into DIR (default .local/k8s-dump): nodes,
# pods, events, Gateways, Flux's objects, the data stores' custom resources,
# the secret store and ExternalSecrets (status only, never a Secret's data),
# Istio's view (K5.1: its releases, PeerAuthentications, ztunnel's
# workloads) and every pod's logs (current and previous). Used by
# kind-e2e.yml on failure; handy by hand too.
set -uo pipefail
dir="${1:-.local/k8s-dump}"
ctx=$(kubectl config current-context 2>/dev/null || true)
[[ "$ctx" == kind-ledger ]] || { echo "FAIL kubectl context is '$ctx', want kind-ledger (make k8s-up; export KUBECONFIG=$PWD/.local/kubeconfig)"; exit 1; }
mkdir -p "$dir/logs"
kubectl get nodes -L zone -o wide >"$dir/nodes.txt" 2>&1
kubectl get pods -A -o wide >"$dir/pods.txt" 2>&1
kubectl get events -A --sort-by=.lastTimestamp >"$dir/events.txt" 2>&1
kubectl get gateway,httproute,svc,jobs -A -o wide >"$dir/network-jobs.txt" 2>&1
kubectl describe pods -n core >"$dir/describe-core.txt" 2>&1
kubectl describe pods -n data >"$dir/describe-data.txt" 2>&1
kubectl describe pods -n money-out >"$dir/describe-money-out.txt" 2>&1
{ flux get all -A; flux events -A | tail -80; } >"$dir/flux.txt" 2>&1
kubectl -n data get clusters.postgresql.cnpg.io,databases.postgresql.cnpg.io,scheduledbackups.postgresql.cnpg.io,backups.postgresql.cnpg.io,objectstores.barmancloud.cnpg.io,kafkas.kafka.strimzi.io,kafkanodepools.kafka.strimzi.io,kafkatopics.kafka.strimzi.io -o wide >"$dir/data-resources.txt" 2>&1
# ledger-pg's backups (K5.4): the Cluster's conditions and the plugin's own log.
{ kubectl -n data get clusters.postgresql.cnpg.io ledger-pg -o jsonpath='{range .status.conditions[*]}{.type}={.status} {.reason}: {.message}{"\n"}{end}'
  kubectl -n cnpg-system logs deploy/plugin-barman-cloud --tail=200; } >"$dir/backups.txt" 2>&1
kubectl get clustersecretstores,externalsecrets -A -o wide >"$dir/externalsecrets.txt" 2>&1
{ kubectl -n istio-system get helmreleases,pods -o wide; kubectl get peerauthentications -A -o wide
  command -v istioctl >/dev/null && istioctl ztunnel-config workloads; } >"$dir/istio.txt" 2>&1
kubectl get pods -A --no-headers -o custom-columns=NS:.metadata.namespace,NAME:.metadata.name | while read -r ns pod; do
  kubectl -n "$ns" logs "$pod" --all-containers --prefix >"$dir/logs/$ns.$pod.log" 2>&1
  kubectl -n "$ns" logs "$pod" --all-containers --prefix --previous >"$dir/logs/$ns.$pod.previous.log" 2>/dev/null || rm -f "$dir/logs/$ns.$pod.previous.log"
done
docker logs ledger-cloud-provider-kind >"$dir/cloud-provider-kind.log" 2>&1
echo "dump: $dir"
