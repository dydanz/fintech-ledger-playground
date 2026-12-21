#!/usr/bin/env bash
# Throwaway probe for K5.1 (not for main): how Istio ambient 1.32.2 works
# with kind's NetworkPolicy implementation (kindnet / kube-network-policies)
# and K4's zone policies. Prints facts; always exits 0.
#
# Calls go from agnhost netexec pods (its /dial makes an HTTP request from
# inside the pod, so through its ztunnel); make k8s-smoke runs once, at the
# end (iam-api's per-address login limit trips on repeated smokes).
set -uo pipefail
V=1.32.2
IMG=registry.k8s.io/e2e-test-images/agnhost:2.52@sha256:b173c7d0ffe3d805d49f4dfe48375169b7b8d2e1feb81783efd61eb9d08042e6
D=.local/ambient-probe
mkdir -p $D
r() { echo; echo "== $*"; }
ready() { kubectl -n "$1" get deploy -o custom-columns=NAME:.metadata.name,READY:.status.readyReplicas,WANT:.spec.replicas --no-headers | tr '\n' ' '; echo; }
client() { # ns name label: an agnhost netexec pod, Pod Security restricted, with requests and limits
  cat <<Y | kubectl apply -f - >/dev/null
apiVersion: v1
kind: Pod
metadata: {name: $2, namespace: $1, labels: {app.kubernetes.io/name: $3, probe: ambient}}
spec:
  automountServiceAccountToken: false
  securityContext: {runAsNonRoot: true, runAsUser: 65534, runAsGroup: 65534, seccompProfile: {type: RuntimeDefault}}
  containers:
  - name: c
    image: $IMG
    args: [netexec, --http-port=8080]
    resources: {requests: {cpu: 10m, memory: 16Mi}, limits: {cpu: 100m, memory: 64Mi}}
    securityContext: {allowPrivilegeEscalation: false, readOnlyRootFilesystem: true, capabilities: {drop: [ALL]}}
Y
  kubectl -n "$1" wait --for=condition=Ready "pod/$2" --timeout=120s >/dev/null || echo "   $1/$2 not Ready"
}
pf_port=19500
dial() { # ns pod host port path: an HTTP GET from inside pod, via its /dial
  pf_port=$((pf_port + 1))
  kubectl -n "$1" port-forward "pod/$2" "$pf_port:8080" >/dev/null 2>&1 & local pf=$!
  sleep 2
  local out
  out=$(curl -s -m 20 "http://127.0.0.1:$pf_port/dial?request=$5&protocol=http&host=$3&port=$4&tries=1" 2>&1)
  kill $pf 2>/dev/null; wait $pf 2>/dev/null
  echo "   $1/$2 -> $3:$4$5: ${out:0:220}"
}
calls() { # label
  echo "-- calls ($1)"
  dial core probe-console iam-api.core.svc.cluster.local 8080 /healthz
  dial core probe-console ledger-api.core.svc.cluster.local 8081 /healthz
  dial core probe-other iam-api.core.svc.cluster.local 8080 /healthz
  dial default probe-plain iam-api.core.svc.cluster.local 8080 /healthz
  dial default probe-plain ledger-api.core.svc.cluster.local 8081 /healthz
}
ztlogs() { kubectl -n istio-system logs -l app=ztunnel --tail=200 --prefix 2>&1 | grep -iE 'error|warn|deny|denied|refused|timeout|rbac' | tail -"${1:-15}"; }

r "istioctl, helm"
helm version --short
curl -fsSL "https://github.com/istio/istio/releases/download/$V/istioctl-$V-linux-amd64.tar.gz" | tar xz -C $D
I=$D/istioctl; $I version --remote=false

r "install from https://blob.istio.io/istio-release/charts (istio-system: allow-all first, Kyverno generates a default-deny)"
kubectl create namespace istio-system
kubectl -n istio-system apply -f - <<Y
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata: {name: probe-allow-all}
spec: {podSelector: {}, policyTypes: [Ingress, Egress], ingress: [{}], egress: [{}]}
Y
helm repo add istio https://blob.istio.io/istio-release/charts >/dev/null && helm repo update istio >/dev/null
helm search repo istio --version $V | head
helm install istio-base istio/base --version $V -n istio-system --wait 2>&1 | tail -2
helm install istiod istio/istiod --version $V -n istio-system --set profile=ambient --wait --timeout 5m 2>&1 | tail -2
helm install istio-cni istio/cni --version $V -n istio-system --set profile=ambient --wait --timeout 5m 2>&1 | tail -2
helm install ztunnel istio/ztunnel --version $V -n istio-system --wait --timeout 5m 2>&1 | tail -2
kubectl -n istio-system get pods -o wide
kubectl get nodes -o custom-columns=NAME:.metadata.name,ZONE:.metadata.labels.zone,TAINTS:.spec.taints[*].key
kubectl get gatewayclass
kubectl -n istio-system get ds ztunnel istio-cni-node -o jsonpath='{range .items[*]}{.metadata.name} tolerations {.spec.template.spec.tolerations}{"\n"}{end}'
helm get values istiod -n istio-system -a 2>/dev/null | grep -nE '^\s*(profile|pilot|env):' | head

r "clients: core (as ledger-console, and an unlisted name), default (outside the mesh)"
client core probe-console ledger-console
client core probe-other probe-other
client default probe-plain probe-plain
kubectl -n core apply -f - <<Y
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata: {name: probe-from-default}
spec:
  podSelector: {matchLabels: {app.kubernetes.io/name: iam-api}}
  policyTypes: [Ingress]
  ingress: [{from: [{namespaceSelector: {matchLabels: {kubernetes.io/metadata.name: default}}}]}]
Y
sleep 5
calls "no mesh; expect console ok, other blocked by K4, default->iam-api ok (probe policy), default->ledger-api blocked"

r "core in ambient mode, K4 policies unchanged"
kubectl label namespace core istio.io/dataplane-mode=ambient
sleep 15
$I ztunnel-config workloads 2>&1 | grep -E 'NAMESPACE|core|default' | head -20
calls "core ambient, K4 policies"
ztlogs
sleep 60; echo "-- after 75 s"; ready core
kubectl -n core get events --sort-by=.lastTimestamp | grep -iE 'unhealthy|probe' | tail -8

r "plus HBONE 15008 in and out, and the kubelet probe address, in core"
kubectl -n core apply -f - <<Y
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
sleep 10
calls "core ambient + hbone"
ztlogs
ready core

r "core -> data (out of the mesh) from a meshed pod"
for p in $(kubectl -n core get pods -l app.kubernetes.io/name=ledger-api -o name | head -1); do kubectl -n core logs "$p" --tail=5 | cut -c1-200; done
kubectl -n data get pods -o wide | head

r "STRICT mTLS mesh-wide"
kubectl apply -f - <<Y
apiVersion: security.istio.io/v1
kind: PeerAuthentication
metadata: {name: default, namespace: istio-system}
spec: {mtls: {mode: STRICT}}
Y
sleep 10
calls "STRICT"
ztlogs 25

r "negative tests (core in the mesh, STRICT)"
timeout 600 make k8s-negative > $D/negative.log 2>&1; echo "exit $?"
grep -E '^(ok|FAIL)|negative:' $D/negative.log | tail -20

r "an Istio-class Gateway in edge, routed to iam-api"
kubectl apply -f - <<Y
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
kubectl -n edge get gateway probe -o jsonpath='{.status.addresses}{"\n"}{range .status.conditions[*]}{.type}={.status} {.reason}: {.message}{"\n"}{end}'
kubectl -n edge get deploy,svc,pods -o wide
kubectl -n edge get events --sort-by=.lastTimestamp | tail -12
P=$(kubectl -n edge get pod -l gateway.networking.k8s.io/gateway-name=probe -o name | head -1)
[ -n "$P" ] && kubectl -n edge get "$P" -o jsonpath='podSC {.spec.securityContext}{"\n"}SC {.spec.containers[0].securityContext}{"\n"}res {.spec.containers[0].resources}{"\n"}labels {.metadata.labels}{"\n"}sa {.spec.serviceAccountName} node {.spec.nodeName}{"\n"}'
docker ps --format '{{.Names}} {{.Image}} {{.Ports}}'
for c in $(docker ps --format '{{.Names}}' | grep kindccm); do echo "$c: $(docker inspect -f '{{json .Config.Labels}}' "$c")"; done
probe_lb() { for c in $(docker ps --format '{{.Names}}' | grep kindccm); do p=$(docker port "$c" 80/tcp 2>/dev/null | head -1 | sed 's/.*://'); [ -n "$p" ] && echo "   $c :$p -> $(curl -s -m 5 -o /dev/null -w '%{http_code}' "http://127.0.0.1:$p/healthz")"; done; }
probe_lb
echo "-- with edge allow-all and core ingress from edge (15008 is already open)"
kubectl -n edge apply -f - <<Y
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata: {name: probe-allow-all}
spec: {podSelector: {}, policyTypes: [Ingress, Egress], ingress: [{}], egress: [{}]}
Y
sleep 10; probe_lb
echo "-- edge in the mesh too"
kubectl label namespace edge istio.io/dataplane-mode=ambient
sleep 15; probe_lb
$I ztunnel-config workloads 2>&1 | grep -E 'NAMESPACE|edge' | head
ztlogs 10

r "make k8s-smoke once (Gateways still cloud-provider-kind's: expect the public and ops calls to fail under STRICT)"
LEADER=0 timeout 600 scripts/k8s/smoke.sh > $D/smoke.log 2>&1; echo "exit $?"
grep -E 'FAIL|smoke' $D/smoke.log | head -20
ztlogs 15

r "memory"
docker stats --no-stream --format '{{.Name}} {{.MemUsage}}' | head
kubectl top nodes 2>/dev/null || true
exit 0
