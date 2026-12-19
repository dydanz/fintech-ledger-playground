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

phase() {
  echo "== $1"
  sleep 8
  try "client->server svc" k exec client -- /agnhost connect --timeout=4s server:8080
  try "client->dns lookup" k exec client -- nslookup kubernetes.default
  try "client->api 10.96.0.1:443" k exec client -- /agnhost connect --timeout=4s 10.96.0.1:443
  try "client->api $cpip:6443" k exec client -- /agnhost connect --timeout=4s "$cpip:6443"
  try "host->gateway /clientip" curl -s -m 5 "http://$gw/clientip"
  try "host->nodeport $appnode:30380 /clientip" curl -s -m 5 "http://$appnode:30380/clientip"
  try "host->pod $sip:8080 /clientip" curl -s -m 5 "http://$sip:8080/clientip"
  echo "server ready: $(k get pod -l app=server -o jsonpath='{.items[0].status.conditions[?(@.type=="Ready")].status}') restarts $(k get pod -l app=server -o jsonpath='{.items[0].status.containerStatuses[0].restartCount}')"
}
phase "no policy"
k apply -f - <<Y
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata: {name: default-deny}
spec: {podSelector: {}, policyTypes: [Ingress, Egress]}
Y
phase "default-deny"
sleep 20; echo "server ready after 28s more: $(k get pod -l app=server -o jsonpath='{.items[0].status.conditions[?(@.type=="Ready")].status}')"
k apply -f - <<Y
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
phase "+ dns and same namespace"
k apply -f - <<Y
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata: {name: api-6443}
spec:
  podSelector: {matchLabels: {app: client}}
  policyTypes: [Egress]
  egress: [{to: [{ipBlock: {cidr: $cpip/32}}], ports: [{port: 6443}]}]
Y
phase "+ egress to the control plane node :6443 (client)"
gwip=$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}} {{end}}' "$(docker ps --format '{{.Names}}' | grep kindccm | head -1)" | awk '{print $1}')
k apply -f - <<Y
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata: {name: from-gateway-container}
spec:
  podSelector: {matchLabels: {app: server}}
  policyTypes: [Ingress]
  ingress: [{from: [{ipBlock: {cidr: $gwip/32}}], ports: [{port: 8080}]}]
Y
phase "+ ingress from one cpk container ($gwip) to server"
k apply -f - <<Y
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata: {name: from-nodes}
spec:
  podSelector: {matchLabels: {app: server}}
  policyTypes: [Ingress]
  ingress: [{from: [{ipBlock: {cidr: $appnode/32}}], ports: [{port: 8080}]}]
Y
phase "+ ingress from the app node ($appnode) to server"
kubectl delete namespace $NS --wait=false
echo "netpol-probe: done"
