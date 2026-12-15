#!/usr/bin/env bash
# The local kind cluster, by hand (plan task K1.4; K2.4's Terraform replaces
# this script). Idempotent: run it again to repair what's missing.
#   1. registry:3 on 127.0.0.1:$REGISTRY_PORT (`ledger-registry`) (TRD §5.3)
#   2. the kind cluster from deploy/kind/cluster.yaml (TRD §5.2)
#   3. one containerd hosts.toml per node for localhost:$REGISTRY_PORT
#   4. the exclude-from-external-load-balancers label on the app and data nodes
#   5. cloud-provider-kind as a container (no sudo), with load-balancer port
#      mapping, so Gateways get a localhost port on macOS too (TRD §5.4)
#   6. with LOAD_IMAGES=1, the locally built images (make images) loaded into
#      the nodes under their GHCR names: scripts/k8s/kind-load.sh
# Then: kubectl apply -k deploy/k8s/overlays/local/{data,edge,core}, make k8s-smoke.
set -euo pipefail
cd "$(dirname "$0")/../.."

CLUSTER=ledger
REGISTRY=ledger-registry
REGISTRY_PORT="${REGISTRY_PORT:-5001}"
CPK_NAME=ledger-cloud-provider-kind
CPK_IMAGE="${CPK_IMAGE:-registry.k8s.io/cloud-provider-kind/cloud-controller-manager:v0.12.0}"
KIND_WANT=v0.33.

kv=$(kind version | awk '{print $2}')
[[ "$kv" == "$KIND_WANT"* ]] || echo "warn: kind $kv; this cluster is tested with ${KIND_WANT}x"

echo "== registry $REGISTRY on 127.0.0.1:$REGISTRY_PORT"
if [ "$(docker inspect -f '{{.State.Running}}' "$REGISTRY" 2>/dev/null || true)" != true ]; then
  docker rm -f "$REGISTRY" >/dev/null 2>&1 || true
  docker run -d --restart=always -p "127.0.0.1:${REGISTRY_PORT}:5000" --network bridge --name "$REGISTRY" registry:3 >/dev/null
fi

echo "== cluster $CLUSTER"
if ! kind get clusters 2>/dev/null | grep -qx "$CLUSTER"; then
  kind create cluster --config deploy/kind/cluster.yaml --wait 180s
fi
kubectl config use-context "kind-$CLUSTER" >/dev/null

echo "== registry hosts.toml on each node"
dir="/etc/containerd/certs.d/localhost:${REGISTRY_PORT}"
for node in $(kind get nodes --name "$CLUSTER"); do
  docker exec "$node" mkdir -p "$dir"
  printf '[host."http://%s:5000"]\n' "$REGISTRY" | docker exec -i "$node" cp /dev/stdin "$dir/hosts.toml"
done
if [ "$(docker inspect -f '{{json .NetworkSettings.Networks.kind}}' "$REGISTRY")" = null ]; then
  docker network connect kind "$REGISTRY"
fi
kubectl apply -f - >/dev/null <<YAML
apiVersion: v1
kind: ConfigMap
metadata:
  name: local-registry-hosting
  namespace: kube-public
data:
  localRegistryHosting.v1: |
    host: "localhost:${REGISTRY_PORT}"
    help: "https://kind.sigs.k8s.io/docs/user/local-registry/"
YAML

echo "== load balancers only through the dmz node"
kubectl label node -l 'zone in (app,data)' node.kubernetes.io/exclude-from-external-load-balancers= --overwrite >/dev/null
kubectl get nodes -L zone,node.kubernetes.io/exclude-from-external-load-balancers

echo "== cloud-provider-kind ($CPK_IMAGE)"
if [ "$(docker inspect -f '{{.State.Running}}' "$CPK_NAME" 2>/dev/null || true)" != true ]; then
  docker rm -f "$CPK_NAME" >/dev/null 2>&1 || true
  docker run -d --restart=unless-stopped --name "$CPK_NAME" --network kind \
    -v /var/run/docker.sock:/var/run/docker.sock "$CPK_IMAGE" --enable-lb-port-mapping >/dev/null
fi
for _ in $(seq 1 60); do
  kubectl get gatewayclass cloud-provider-kind >/dev/null 2>&1 && break
  sleep 2
done
kubectl wait --for=condition=Accepted gatewayclass/cloud-provider-kind --timeout=120s

if [ "${LOAD_IMAGES:-0}" = 1 ]; then
  scripts/k8s/kind-load.sh
fi
echo "kind-up: OK (context kind-$CLUSTER)"
