#!/bin/bash
# What `make k8s-down` must leave behind: nothing (plan K2.4). Prints each
# leftover and exits 1; prints nothing and exits 0 when the machine is clean.
#   - no container on Docker's `kind` network (nodes, registry,
#     cloud-provider-kind and its load-balancer proxies all join it);
#   - no ledger-* container (the bank simulators too, K5.3), no proxy
#     labelled for the ledger cluster;
#   - no Docker network labelled for the cluster (the partner network, K5.3);
#   - no kind-ledger context in the repository's kubeconfig (nor in
#     ~/.kube/config, which nothing here should ever touch);
#   - no resource in envs/local's state.
# Also run by nightly-local.yml after the destroy. K8S_CLUSTER=ledger-argo
# checks the Argo CD cluster (K5.7: envs/local-argo, .local/kubeconfig-argo)
# instead; then only that cluster's containers count on the kind network.
set -uo pipefail
cd "$(dirname "$0")/../.." || exit 1
cluster=${K8S_CLUSTER:-ledger}
env_dir=platform/terraform/envs/local
kubeconfig=.local/kubeconfig
mine='.'
if [ "$cluster" != ledger ]; then
  env_dir=platform/terraform/envs/local-${cluster#ledger-}
  kubeconfig=.local/kubeconfig-${cluster#ledger-}
  mine="^${cluster}-"
fi
left=()

if docker network inspect kind >/dev/null 2>&1; then
  while read -r c; do [ -n "$c" ] && left+=("container on the kind network: $c"); done \
    < <(docker network inspect kind -f '{{range .Containers}}{{.Name}}{{"\n"}}{{end}}' | grep -E "$mine")
fi
while read -r c; do [ -n "$c" ] && left+=("container: $c"); done \
  < <(docker ps -a --format '{{.Names}}' | grep -E "^${cluster}-")
while read -r c; do [ -n "$c" ] && left+=("load-balancer proxy: $c"); done \
  < <(docker ps -a --filter "label=io.x-k8s.cloud-provider-kind.cluster=$cluster" --format '{{.Names}}')
while read -r n; do [ -n "$n" ] && left+=("network: $n"); done \
  < <(docker network ls --filter "label=io.x-k8s.kind.cluster=$cluster" --format '{{.Name}}')
for kc in "$kubeconfig" "$HOME/.kube/config"; do
  [ -f "$kc" ] || continue
  if KUBECONFIG="$kc" kubectl config get-contexts -o name 2>/dev/null | grep -qx "kind-$cluster"; then
    left+=("kube context kind-$cluster in $kc")
  fi
done
if [ -f "$env_dir/terraform.tfstate" ] && command -v terraform >/dev/null; then
  while read -r r; do [ -n "$r" ] && left+=("state resource: $r"); done \
    < <(terraform -chdir="$env_dir" state list 2>/dev/null)
fi

[ "${#left[@]}" -eq 0 ] && exit 0
printf 'leftover: %s\n' "${left[@]}"
exit 1
