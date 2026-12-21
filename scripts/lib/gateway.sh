# shellcheck shell=bash
# A Gateway's load balancer on the kind cluster (K5.1). Gateways are of
# GatewayClass istio: istiod fronts Gateway <ns>/<name> with the
# LoadBalancer Service <ns>/<name>-istio, and cloud-provider-kind serves it
# as an Envoy container on the kind network, labelled
# io.x-k8s.cloud-provider-kind.loadbalancer.name=<cluster>/<ns>/<name>-istio,
# with the listener's port 80 published on an ephemeral localhost port.
# Sourced by scripts/k8s/*.sh, which set CLUSTER. Bash 3.2-safe (the Mac).

gateway_container() { # namespace/name -> the load balancer container's name (empty if none)
  docker ps --filter "label=io.x-k8s.cloud-provider-kind.loadbalancer.name=$CLUSTER/$1-istio" --format '{{.Names}}' | head -1
}

gateway_url() { # namespace/name -> http://127.0.0.1:<published port of listener 80>
  local id port=
  kubectl -n "${1%/*}" wait --for=condition=Programmed "gateway/${1#*/}" --timeout=120s >/dev/null || return 1
  for _ in $(seq 1 30); do
    id=$(gateway_container "$1")
    [ -n "$id" ] && port=$(docker port "$id" 80/tcp 2>/dev/null | head -1 | sed 's/.*://') && [ -n "$port" ] && break
    sleep 2
  done
  [ -n "$port" ] || return 1
  echo "http://127.0.0.1:$port"
}
