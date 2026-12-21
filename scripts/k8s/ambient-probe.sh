#!/usr/bin/env bash
# Throwaway probe for K5.1 (not for main): how Istio ambient 1.32.2 works
# with kind's NetworkPolicy implementation (kindnet / kube-network-policies)
# and K4's zone policies. Prints facts; always exits 0.
set -uo pipefail
V=1.32.2
CH=oci://gcr.io/istio-release/charts
r() { echo; echo "== $*"; }
ready() { kubectl -n "$1" get deploy -o custom-columns=NAME:.metadata.name,READY:.status.readyReplicas,WANT:.spec.replicas --no-headers; }
smoke() { # label: run make k8s-smoke, print the result lines
  echo "-- smoke ($1)"
  LEADER=0 timeout 600 scripts/k8s/smoke.sh > ".local/ambient-probe/smoke-$1.log" 2>&1; echo "   exit $?"
  grep -E '^(ok|FAIL|NOT)|smoke|k8s-smoke' ".local/ambient-probe/smoke-$1.log" | grep -vE '^ok' | head -30
  grep -cE '^ok' ".local/ambient-probe/smoke-$1.log" | sed 's/^/   ok lines: /'
}
mkdir -p .local/ambient-probe
command -v helm && helm version --short

r "istioctl"
curl -fsSL "https://github.com/istio/istio/releases/download/$V/istioctl-$V-linux-amd64.tar.gz" | tar xz -C .local/ambient-probe
I=.local/ambient-probe/istioctl; $I version --remote=false

r "install (istio-system: allow-all first, Kyverno would generate a default-deny)"
kubectl create namespace istio-system
cat <<Y | kubectl -n istio-system apply -f -
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata: {name: probe-allow-all}
spec: {podSelector: {}, policyTypes: [Ingress, Egress], ingress: [{}], egress: [{}]}
Y
kubectl -n istio-system get networkpolicy
helm install istio-base $CH/base --version $V -n istio-system --wait 2>&1 | tail -3
helm install istiod $CH/istiod --version $V -n istio-system --set profile=ambient --wait --timeout 5m 2>&1 | tail -3
helm install istio-cni $CH/cni --version $V -n istio-system --set profile=ambient --wait --timeout 5m 2>&1 | tail -3
helm install ztunnel $CH/ztunnel --version $V -n istio-system --wait --timeout 5m 2>&1 | tail -3
kubectl -n istio-system get pods -o wide
kubectl get gatewayclass
kubectl get crd | grep -E 'gateway.networking|istio.io' | awk '{print $1}' | tr '\n' ' '; echo
kubectl get crd gateways.gateway.networking.k8s.io -o jsonpath='{.metadata.annotations}'; echo

r "baseline smoke (core not in the mesh)"
smoke 0

r "core in ambient mode, K4 policies unchanged"
kubectl label namespace core istio.io/dataplane-mode=ambient
sleep 20
ready core
$I ztunnel-config workloads 2>&1 | head -40
sleep 40; ready core
kubectl -n core get pods -o wide
kubectl -n core get events --sort-by=.lastTimestamp | grep -iE 'unhealthy|probe|fail' | tail -10
smoke 1
kubectl -n istio-system logs ds/ztunnel --tail=40 2>&1 | grep -iE 'error|warn|deny|refused|timeout' | tail -20

r "plus: HBONE 15008 and the probe address, both ways, in core and to/from data"
cat <<Y | kubectl -n core apply -f -
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata: {name: probe-hbone}
spec:
  podSelector: {}
  policyTypes: [Ingress, Egress]
  ingress:
  - ports: [{port: 15008, protocol: TCP}]
  - from: [{ipBlock: {cidr: 169.254.7.127/32}}]
  egress:
  - ports: [{port: 15008, protocol: TCP}]
Y
sleep 10; ready core
smoke 2
kubectl -n istio-system logs ds/ztunnel --tail=60 2>&1 | grep -iE 'error|warn|deny|refused|timeout' | tail -20

r "negative tests with core in the mesh"
timeout 600 make k8s-negative > .local/ambient-probe/negative.log 2>&1; echo "exit $?"
grep -E '^(ok|FAIL)|negative' .local/ambient-probe/negative.log | tail -25

r "STRICT mTLS mesh-wide"
cat <<Y | kubectl apply -f -
apiVersion: security.istio.io/v1
kind: PeerAuthentication
metadata: {name: default, namespace: istio-system}
spec: {mtls: {mode: STRICT}}
Y
sleep 10
smoke 3
echo "-- plaintext from a pod outside the mesh (ns default) to iam-api and ledger-api"
cat <<Y | kubectl -n core apply -f -
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata: {name: probe-from-default}
spec:
  podSelector: {}
  policyTypes: [Ingress]
  ingress: [{from: [{namespaceSelector: {matchLabels: {kubernetes.io/metadata.name: default}}}]}]
Y
sleep 5
for u in iam-api.core:8080 ledger-api.core:8081; do
  n=probe-plain-${u%%.*}
  kubectl -n default run "$n" --image=registry.k8s.io/e2e-test-images/agnhost:2.52 --restart=Never -- connect --timeout=5s "$u" >/dev/null
  sleep 20; echo "$u: $(kubectl -n default get pod "$n" -o jsonpath='{.status.phase}') $(kubectl -n default logs "$n" 2>&1 | tail -2 | tr '\n' ' ')"
  kubectl -n default delete pod "$n" --wait=false >/dev/null
done
kubectl -n core get svc -o custom-columns=NAME:.metadata.name,PORTS:.spec.ports[*].port --no-headers

r "an Istio-class Gateway in edge, routed to iam-api"
cat <<Y | kubectl apply -f -
apiVersion: gateway.networking.k8s.io/v1
kind: Gateway
metadata: {name: probe, namespace: edge}
spec:
  gatewayClassName: istio
  listeners:
  - name: http
    protocol: HTTP
    port: 80
    allowedRoutes: {namespaces: {from: Selector, selector: {matchLabels: {kubernetes.io/metadata.name: core}}}}
---
apiVersion: gateway.networking.k8s.io/v1
kind: HTTPRoute
metadata: {name: probe, namespace: core}
spec:
  parentRefs: [{name: probe, namespace: edge}]
  rules: [{backendRefs: [{name: iam-api, port: 8080}]}]
Y
kubectl -n edge wait --for=condition=Programmed gateway/probe --timeout=180s
kubectl -n edge get gateway probe -o yaml | sed -n '/status:/,$p' | head -40
kubectl -n edge get deploy,svc,pods -o wide
kubectl -n edge get events --sort-by=.lastTimestamp | tail -15
kubectl -n edge get pod -l gateway.networking.k8s.io/gateway-name=probe -o jsonpath='{.items[0].spec.securityContext}{"\n"}{.items[0].spec.containers[0].securityContext}{"\n"}{.items[0].spec.containers[0].resources}{"\n"}{.items[0].metadata.labels}{"\n"}'
docker ps --format '{{.Names}} {{.Image}} {{.Ports}}'
for c in $(docker ps --format '{{.Names}}' | grep kindccm); do echo "$c: $(docker inspect -f '{{json .Config.Labels}}' "$c")"; done
for c in $(docker ps --format '{{.Names}}' | grep kindccm); do p=$(docker port "$c" 80/tcp 2>/dev/null | head -1 | sed 's/.*://'); [ -n "$p" ] && echo "$c :$p -> $(curl -s -m 5 -o /dev/null -w '%{http_code}' "http://127.0.0.1:$p/healthz")"; done
echo "-- edge pod's policies allow nothing yet; with an allow-all:"
cat <<Y | kubectl -n edge apply -f -
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata: {name: probe-allow-all}
spec: {podSelector: {}, policyTypes: [Ingress, Egress], ingress: [{}], egress: [{}]}
Y
cat <<Y | kubectl -n core apply -f -
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata: {name: probe-from-edge}
spec:
  podSelector: {}
  policyTypes: [Ingress]
  ingress: [{from: [{namespaceSelector: {matchLabels: {kubernetes.io/metadata.name: edge}}}]}]
Y
sleep 10
for c in $(docker ps --format '{{.Names}}' | grep kindccm); do p=$(docker port "$c" 80/tcp 2>/dev/null | head -1 | sed 's/.*://'); [ -n "$p" ] && echo "$c :$p -> $(curl -s -m 5 -o /dev/null -w '%{http_code}' "http://127.0.0.1:$p/healthz")"; done
$I ztunnel-config workloads 2>&1 | grep -E 'edge|NAMESPACE' | head
kubectl get nodes -o wide
echo "-- memory"; docker stats --no-stream --format '{{.Name}} {{.MemUsage}}' | head
exit 0
