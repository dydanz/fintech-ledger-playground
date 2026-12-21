#!/usr/bin/env bash
# Throwaway probe for K5.3 (not for main): the partner network (TRD §11.5)
# and an Istio ambient egress waypoint on kind. Prints facts; always exits 0.
#
#  1. A Docker network `partners-probe`, only the dmz node connected, two
#     containers on it: does the app node reach them (it must not), does the
#     dmz node?
#  2. The same from pods (app node, dmz node).
#  3. An egress waypoint in edge on the dmz node, a ServiceEntry for sim-a
#     using it: a meshed money-out pod calls sim-a by name; directly by
#     address it must fail; an AuthorizationPolicy on the ServiceEntry.
#  4. The partner Gateway from the partners network: its NodePort on the dmz
#     node's partners address, a pinned NodePort (parametersRef service
#     overlay), and cloud-provider-kind's published port via the host.
set -uo pipefail
IMG=registry.k8s.io/e2e-test-images/agnhost:2.52@sha256:b173c7d0ffe3d805d49f4dfe48375169b7b8d2e1feb81783efd61eb9d08042e6
CURL=curlimages/curl:8.11.1
NET=partners-probe SUB=172.29.0.0/24 A=172.29.0.10 C=172.29.0.30
D=.local/egress-probe
mkdir -p $D
r() { echo; echo "== $*"; }
node_curl() { echo "   node $1 -> $2: $(docker exec "$1" curl -s -m 5 -o /dev/null -w '%{http_code}' "$2" 2>&1; echo " exit=$?")"; }
pod() { # ns name zone sa
  cat <<Y | kubectl apply -f - >/dev/null
apiVersion: v1
kind: Pod
metadata: {name: $2, namespace: $1, labels: {egress-probe: probe}}
spec:
  serviceAccountName: ${4:-default}
  automountServiceAccountToken: false
  nodeSelector: {zone: $3}
  tolerations: [{key: zone, operator: Equal, value: $3, effect: NoSchedule}]
  securityContext: {runAsNonRoot: true, runAsUser: 65534, runAsGroup: 65534, seccompProfile: {type: RuntimeDefault}}
  containers:
  - name: c
    image: $IMG
    args: [netexec, --http-port=8080]
    resources: {requests: {cpu: 10m, memory: 16Mi}, limits: {cpu: 100m, memory: 64Mi}}
    securityContext: {allowPrivilegeEscalation: false, readOnlyRootFilesystem: true, capabilities: {drop: [ALL]}}
Y
}
pf_port=19700
pf_get() { # ns pod path(with query): GET from netexec's own API
  pf_port=$((pf_port + 1))
  kubectl -n "$1" port-forward "pod/$2" "$pf_port:8080" >/dev/null 2>&1 & local pf=$!
  sleep 2
  local out; out=$(curl -s -m 25 "http://127.0.0.1:$pf_port$3" 2>&1)
  kill $pf 2>/dev/null; wait $pf 2>/dev/null
  printf '%s' "$out"
}
dial() { # ns pod host port path
  echo "   $1/$2 -> $3:$4$5: $(pf_get "$1" "$2" "/dial?request=$5&protocol=http&host=$3&port=$4&tries=1" | head -c 300)"
}
sh_in() { # ns pod cmd
  echo "   $1/$2 \$ $3: $(pf_get "$1" "$2" "/shell?cmd=$(python3 -c 'import sys,urllib.parse;print(urllib.parse.quote(sys.argv[1]))' "$3")" | head -c 400)"
}

dmz=$(kubectl get nodes -l zone=dmz -o jsonpath='{.items[0].metadata.name}')
app=$(kubectl get nodes -l zone=app -o jsonpath='{.items[0].metadata.name}')
cp=$(kubectl get nodes -l node-role.kubernetes.io/control-plane -o jsonpath='{.items[0].metadata.name}')
r "docker, nodes: dmz=$dmz app=$app control-plane=$cp"
docker version --format '{{.Server.Version}}'
docker network inspect kind -f '{{json .IPAM.Config}}'

r "1. partner network, only the dmz node on it"
docker network create --subnet $SUB $NET >/dev/null && echo "   created $NET $SUB"
docker network connect $NET "$dmz" && echo "   connected $dmz"
docker run -d --name probe-sim-a --network $NET --ip $A $IMG netexec --http-port=8090 >/dev/null
docker run -d --name probe-sim-c --network $NET --ip $C $IMG netexec --http-port=8090 >/dev/null
sleep 3
dmz_ip=$(docker inspect -f "{{(index .NetworkSettings.Networks \"$NET\").IPAddress}}" "$dmz")
gw_ip=$(docker network inspect $NET -f '{{(index .IPAM.Config 0).Gateway}}')
echo "   dmz node on $NET: $dmz_ip; network gateway $gw_ip"
node_curl "$dmz" "http://$A:8090/hostname"
node_curl "$app" "http://$A:8090/hostname"
node_curl "$cp" "http://$A:8090/hostname"
echo "   app node routes:"; docker exec "$app" ip route | sed 's/^/     /'
echo "   dmz node routes:"; docker exec "$dmz" ip route | sed 's/^/     /'
echo "   host iptables isolation chains:"; sudo iptables -S 2>/dev/null | grep -i isolation | head -12 | sed 's/^/     /'
echo "   host -> sim-a: $(curl -s -m 5 -o /dev/null -w '%{http_code}' http://$A:8090/hostname; echo " exit=$?")"

r "2. from pods (namespace default; a NetworkPolicy opens their egress)"
kubectl apply -f - >/dev/null <<Y
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata: {name: egress-probe, namespace: default}
spec:
  podSelector: {matchLabels: {egress-probe: probe}}
  policyTypes: [Egress]
  egress: [{}]
Y
pod default probe-app app
pod default probe-dmz dmz
kubectl -n default wait --for=condition=Ready pod/probe-app pod/probe-dmz --timeout=120s >/dev/null || echo "   probes not Ready"
kubectl -n default get pods -l egress-probe=probe -o wide | sed 's/^/     /'
dial default probe-app $A 8090 /hostname
dial default probe-dmz $A 8090 /hostname
dial default probe-dmz $A 8090 /clientip

r "3. egress waypoint in edge on the dmz node, ServiceEntry bank-sim-a.partners.internal"
kubectl apply -f - <<Y
apiVersion: gateway.networking.k8s.io/v1
kind: Gateway
metadata:
  name: egress-probe
  namespace: edge
  labels: {istio.io/waypoint-for: service}
spec:
  gatewayClassName: istio-waypoint
  infrastructure:
    parametersRef: {group: "", kind: ConfigMap, name: gateway-dmz}
  listeners:
  - {name: mesh, port: 15008, protocol: HBONE}
---
apiVersion: networking.istio.io/v1
kind: ServiceEntry
metadata:
  name: bank-sim-a
  namespace: edge
  labels: {istio.io/use-waypoint: egress-probe}
spec:
  hosts: [bank-sim-a.partners.internal]
  location: MESH_EXTERNAL
  resolution: STATIC
  ports: [{number: 8090, name: http, protocol: HTTP}]
  endpoints: [{address: $A}]
---
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata: {name: egress-probe, namespace: edge}
spec:
  podSelector: {matchLabels: {gateway.networking.k8s.io/gateway-name: egress-probe}}
  policyTypes: [Ingress, Egress]
  ingress: [{ports: [{port: 15008}, {port: 15021}]}]
  egress:
  - {to: [{ipBlock: {cidr: $SUB}}], ports: [{port: 8090}]}
  - {to: [{namespaceSelector: {matchLabels: {kubernetes.io/metadata.name: kube-system}}}], ports: [{port: 53, protocol: UDP}, {port: 53, protocol: TCP}]}
  - {to: [{namespaceSelector: {matchLabels: {kubernetes.io/metadata.name: istio-system}}}], ports: [{port: 15012}]}
---
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata: {name: egress-probe, namespace: istio-system}
spec:
  podSelector: {matchLabels: {app: istiod}}
  policyTypes: [Ingress]
  ingress:
  - from: [{namespaceSelector: {matchLabels: {kubernetes.io/metadata.name: edge}}, podSelector: {matchLabels: {gateway.networking.k8s.io/gateway-name: egress-probe}}}]
    ports: [{port: 15012}]
---
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata: {name: egress-probe, namespace: money-out}
spec:
  podSelector: {matchLabels: {egress-probe: probe}}
  policyTypes: [Egress]
  egress:
  - {to: [{namespaceSelector: {matchLabels: {kubernetes.io/metadata.name: edge}}, podSelector: {matchLabels: {gateway.networking.k8s.io/gateway-name: egress-probe}}}], ports: [{port: 15008}]}
  - {to: [{ipBlock: {cidr: $SUB}}], ports: [{port: 8090}]}
  - {to: [{namespaceSelector: {matchLabels: {kubernetes.io/metadata.name: kube-system}}}], ports: [{port: 53, protocol: UDP}, {port: 53, protocol: TCP}]}
---
apiVersion: v1
kind: ServiceAccount
metadata: {name: probe-allowed, namespace: money-out}
automountServiceAccountToken: false
Y
for _ in $(seq 1 30); do kubectl -n edge get deploy egress-probe >/dev/null 2>&1 && break; sleep 2; done
kubectl -n edge wait --for=condition=Available deploy/egress-probe --timeout=180s >/dev/null || echo "   egress-probe not Available"
kubectl -n edge get gateway egress-probe -o jsonpath='   Gateway Programmed={.status.conditions[?(@.type=="Programmed")].status} {.status.conditions[?(@.type=="Programmed")].message}{"\n"}'
kubectl -n edge get pods -l gateway.networking.k8s.io/gateway-name=egress-probe -o wide | sed 's/^/     /'
kubectl -n edge get serviceentry bank-sim-a -o jsonpath='   ServiceEntry status: {.status}{"\n"}'
pod money-out probe-mo app
pod money-out probe-mo2 app probe-allowed
kubectl -n money-out wait --for=condition=Ready pod/probe-mo pod/probe-mo2 --timeout=120s >/dev/null || echo "   money-out probes not Ready"
kubectl -n money-out get pods -l egress-probe=probe -o wide | sed 's/^/     /'
sh_in money-out probe-mo "nslookup bank-sim-a.partners.internal"
sh_in money-out probe-mo "getent hosts bank-sim-a.partners.internal"
echo "-- no AuthorizationPolicy yet"
dial money-out probe-mo bank-sim-a.partners.internal 8090 /hostname
dial money-out probe-mo2 bank-sim-a.partners.internal 8090 /clientip
dial money-out probe-mo $A 8090 /hostname
dial default probe-app bank-sim-a.partners.internal 8090 /hostname
echo "-- AuthorizationPolicy on the ServiceEntry: only money-out/sa/probe-allowed"
kubectl apply -f - >/dev/null <<Y
apiVersion: security.istio.io/v1
kind: AuthorizationPolicy
metadata: {name: bank-sim-a, namespace: edge}
spec:
  targetRefs: [{kind: ServiceEntry, group: networking.istio.io, name: bank-sim-a}]
  action: ALLOW
  rules:
  - from: [{source: {principals: [cluster.local/ns/money-out/sa/probe-allowed]}}]
    to: [{operation: {methods: [GET], paths: [/hostname, /clientip]}}]
Y
sleep 8
kubectl -n edge get authorizationpolicy bank-sim-a -o jsonpath='   policy status: {.status}{"\n"}'
dial money-out probe-mo bank-sim-a.partners.internal 8090 /hostname
dial money-out probe-mo2 bank-sim-a.partners.internal 8090 /hostname
dial money-out probe-mo2 bank-sim-a.partners.internal 8090 /echo
echo "-- ztunnel / waypoint"
istioctl ztunnel-config services 2>/dev/null | grep -iE 'NAMESPACE|bank-sim|egress' | sed 's/^/     /'
kubectl -n edge logs deploy/egress-probe --tail=20 2>&1 | sed 's/^/     waypoint: /'
kubectl -n istio-system logs -l app=ztunnel --tail=300 --prefix 2>/dev/null | grep -iE 'bank-sim|172\.29\.' | tail -8 | sed 's/^/     ztunnel: /'

r "4. the partner Gateway from the partner network"
np=$(kubectl -n edge get svc partner-istio -o jsonpath='{.spec.ports[?(@.port==80)].nodePort}')
echo "   partner-istio: $(kubectl -n edge get svc partner-istio -o jsonpath='{.spec.type} {.spec.externalTrafficPolicy} ports={.spec.ports}')"
kubectl apply -f - >/dev/null <<Y
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata: {name: egress-probe-partner, namespace: edge}
spec:
  podSelector: {matchLabels: {gateway.networking.k8s.io/gateway-name: partner}}
  policyTypes: [Ingress]
  ingress: [{from: [{ipBlock: {cidr: $SUB}}]}]
Y
pc() { echo "   $1: $(docker run --rm --network $NET --add-host host.docker.internal:host-gateway $CURL -s -m 8 -o /dev/null -w '%{http_code}' "$2" 2>&1; echo " exit=$?")"; }
pc "sim network -> dmz node NodePort $dmz_ip:$np" "http://$dmz_ip:$np/callbacks/bank-c/ack-1"
cpk=$(docker ps --filter "label=io.x-k8s.cloud-provider-kind.loadbalancer.name=ledger/edge/partner-istio" --format '{{.Names}}' | head -1)
[ -z "$cpk" ] && cpk=$(docker ps --format '{{.Names}}' | grep -i partner | head -1)
hp=$(docker port "$cpk" 80/tcp 2>/dev/null | head -1)
echo "   cloud-provider-kind proxy $cpk publishes 80 at: $(docker port "$cpk" 80/tcp 2>&1 | tr '\n' ' ')"
pc "sim network -> host gateway $gw_ip:${hp##*:}" "http://$gw_ip:${hp##*:}/callbacks/bank-c/ack-1"
pc "sim network -> host.docker.internal:${hp##*:}" "http://host.docker.internal:${hp##*:}/callbacks/bank-c/ack-1"
pc "sim network -> app node NodePort" "http://$(docker inspect -f '{{.NetworkSettings.Networks.kind.IPAddress}}' "$app"):$np/"
echo "-- pin the NodePort with a service overlay (ConfigMap edge/partner-nodeport, parametersRef)"
kubectl apply -f - >/dev/null <<Y
apiVersion: v1
kind: ConfigMap
metadata: {name: partner-nodeport, namespace: edge}
data:
  deployment: |
    spec:
      template:
        spec:
          nodeSelector: {zone: dmz}
          tolerations: [{key: zone, operator: Equal, value: dmz, effect: NoSchedule}]
  service: |
    spec:
      ports:
      - port: 80
        nodePort: 31880
Y
kubectl -n edge patch gateway partner --type merge -p '{"spec":{"infrastructure":{"parametersRef":{"group":"","kind":"ConfigMap","name":"partner-nodeport"}}}}' 2>&1 | sed 's/^/     /'
sleep 15
echo "   partner-istio now: $(kubectl -n edge get svc partner-istio -o jsonpath='{.spec.ports}')"
pc "sim network -> dmz node NodePort $dmz_ip:31880" "http://$dmz_ip:31880/callbacks/bank-c/ack-1"
kubectl -n edge get gateway partner -o jsonpath='   Gateway partner Programmed={.status.conditions[?(@.type=="Programmed")].status} {.status.conditions[?(@.type=="Programmed")].message}{"\n"}'
echo; echo "egress-probe: done"
exit 0
