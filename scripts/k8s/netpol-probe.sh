#!/usr/bin/env bash
# Throwaway probe for K4.2 (not for main): how kind's NetworkPolicy
# implementation (kindnet / kube-network-policies) treats the traffic the
# zones must allow: kubelet probes, the API server, cloud-provider-kind's
# Gateway proxies (Envoy containers outside the cluster), NodePorts from the
# host, DNS. Prints facts; exits 0.
set -uo pipefail
NS=np-probe
IMG=registry.k8s.io/e2e-test-images/agnhost:2.52
k() { kubectl -n "$NS" "$@"; }
r() { echo "-- $*"; }
try() { # label cmd...: run, print PASS/BLOCKED
  local l=$1; shift
  if out=$("$@" 2>&1); then echo "RESULT $l: CONNECTED ${out:0:120}"; else echo "RESULT $l: BLOCKED (${out:0:160})"; fi
}
echo "== facts"
kubectl get nodes -o wide
docker network inspect kind -f '{{range .IPAM.Config}}subnet {{.Subnet}} {{end}}' 2>&1
docker ps --format '{{.Names}} {{.Image}}' | grep -v kindest || true
for c in $(docker ps --format '{{.Names}}' | grep kindccm || true); do echo "$c $(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}} {{end}}' "$c")"; done
kubectl get svc kubernetes -o wide; kubectl get endpointslices -l kubernetes.io/service-name=kubernetes -o wide
kubectl -n kube-system get pods -o wide | head -20
kubectl get gatewayclass
kubectl -n kube-system get ds -o custom-columns=NAME:.metadata.name,IMAGES:.spec.template.spec.containers[*].image

kubectl create namespace $NS
cat <<Y | k apply -f -
apiVersion: apps/v1
kind: Deployment
metadata: {name: server}
spec:
  selector: {matchLabels: {app: server}}
  template:
    metadata: {labels: {app: server}}
    spec:
      nodeSelector: {zone: app}
      containers:
      - name: s
        image: $IMG
        args: [netexec, --http-port=8080]
        readinessProbe: {httpGet: {path: /hostname, port: 8080}, periodSeconds: 2, failureThreshold: 2}
---
apiVersion: v1
kind: Service
metadata: {name: server}
spec: {selector: {app: server}, ports: [{port: 8080}]}
---
apiVersion: v1
kind: Service
metadata: {name: server-np}
spec: {type: NodePort, selector: {app: server}, ports: [{port: 8080, nodePort: 30380}]}
---
apiVersion: v1
kind: Pod
metadata: {name: client, labels: {app: client}}
spec:
  nodeSelector: {zone: app}
  containers: [{name: c, image: $IMG, args: [pause]}]
---
apiVersion: gateway.networking.k8s.io/v1
kind: Gateway
metadata: {name: probe}
spec:
  gatewayClassName: $(kubectl get gatewayclass -o jsonpath='{.items[0].metadata.name}')
  listeners: [{name: http, protocol: HTTP, port: 80, allowedRoutes: {namespaces: {from: Same}}}]
---
apiVersion: gateway.networking.k8s.io/v1
kind: HTTPRoute
metadata: {name: probe}
spec:
  parentRefs: [{name: probe}]
  rules: [{backendRefs: [{name: server, port: 8080}]}]
Y
k rollout status deploy/server --timeout=3m; k wait pod/client --for=condition=Ready --timeout=3m
for i in $(seq 1 60); do gw=$(k get gateway probe -o jsonpath='{.status.addresses[0].value}' 2>/dev/null); [ -n "$gw" ] && break; sleep 3; done
sip=$(k get pod -l app=server -o jsonpath='{.items[0].status.podIP}')
appnode=$(kubectl get nodes -l zone=app -o jsonpath='{.items[0].status.addresses[?(@.type=="InternalIP")].address}')
cpip=$(kubectl get nodes -l node-role.kubernetes.io/control-plane -o jsonpath='{.items[0].status.addresses[?(@.type=="InternalIP")].address}')
echo "gateway=$gw server=$sip appnode=$appnode controlplane=$cpip"
for i in $(seq 1 30); do curl -s -m 3 "http://$gw/hostname" >/dev/null && break; sleep 2; done

datanode=$(kubectl get nodes -l zone=data -o jsonpath='{.items[0].status.addresses[?(@.type=="InternalIP")].address}')
podcidr=$(kubectl get nodes -o jsonpath='{.items[*].spec.podCIDR}')
echo "datanode=$datanode podCIDRs=$podcidr"
fresh() { # new server pod: the Gateway's Envoy must open a new upstream connection
  k rollout restart deploy/server >/dev/null; k rollout status deploy/server --timeout=3m >/dev/null
  sip=$(k get pod -l app=server --field-selector=status.phase=Running -o jsonpath='{.items[0].status.podIP}')
  sleep 8
}
phase() {
  echo "== $1"
  fresh
  echo "server pod $sip"
  try "client->server svc" k exec client -- /agnhost connect --timeout=4s server:8080
  try "client->api 10.96.0.1:443" k exec client -- /agnhost connect --timeout=4s 10.96.0.1:443
  for n in 1 2; do try "host->gateway /clientip #$n" curl -s -m 5 "http://$gw/clientip"; done
  try "host->nodeport app node $appnode:30380 /clientip" curl -s -m 5 "http://$appnode:30380/clientip"
  try "host->nodeport data node $datanode:30380 /clientip" curl -s -m 5 "http://$datanode:30380/clientip"
  echo "server ready: $(k get pod -l app=server --field-selector=status.phase=Running -o jsonpath='{.items[0].status.conditions[?(@.type=="Ready")].status}')"
}
from() { # name cidr: the only ingress rule from outside the namespace
  k delete networkpolicy -l probe=from --ignore-not-found >/dev/null
  [ -z "$2" ] && return
  k apply -f - <<Y
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata: {name: from-$1, labels: {probe: from}}
spec:
  podSelector: {matchLabels: {app: server}}
  policyTypes: [Ingress]
  ingress: [{from: [{ipBlock: {cidr: $2}}], ports: [{port: 8080}]}]
Y
}
phase "no policy"
k apply -f - <<Y
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata: {name: default-deny}
spec: {podSelector: {}, policyTypes: [Ingress, Egress]}
---
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata: {name: dns-and-same-ns}
spec:
  podSelector: {}
  policyTypes: [Ingress, Egress]
  ingress: [{from: [{podSelector: {}}]}]
  egress:
  - to: [{podSelector: {}}]
  - to: [{namespaceSelector: {matchLabels: {kubernetes.io/metadata.name: kube-system}}, podSelector: {matchLabels: {k8s-app: kube-dns}}}]
    ports: [{port: 53, protocol: UDP}, {port: 53, protocol: TCP}]
Y
phase "default-deny + dns + same namespace"
k apply -f - <<Y
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata: {name: api-port-only}
spec:
  podSelector: {matchLabels: {app: client}}
  policyTypes: [Egress]
  egress: [{ports: [{port: 6443, protocol: TCP}]}]
Y
from cp "$cpip/32";        phase "+ egress to any :6443 (client); ingress from the control plane node $cpip/32"
from app "$appnode/32";    phase "ingress from the app node $appnode/32 only"
from data "$datanode/32";  phase "ingress from the data node $datanode/32 only"
from pods "10.244.0.0/16"; phase "ingress from the pod CIDR 10.244.0.0/16 only"
from gw "$gw/32";          phase "ingress from the probe Gateway's address $gw/32 only"
from nodes "$(docker network inspect kind -f '{{range .IPAM.Config}}{{.Subnet}} {{end}}' | tr ' ' '\n' | grep -m1 '\.')"; phase "ingress from the kind network only"
from none "";              phase "no ingress from outside the namespace"
kubectl delete namespace $NS --wait=false
echo "netpol-probe: done"
