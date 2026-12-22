#!/usr/bin/env bash
# make k8s-ambient (plan task K5.1, TRD §12.1): Istio ambient on the kind
# cluster.
#   1. Istio's HelmReleases are Ready (istio-base, istiod, istio-cni,
#      ztunnel), and ztunnel and istio-cni run on every node;
#   2. core (and money-out when it is deployed) is in the mesh (namespace
#      label istio.io/dataplane-mode=ambient, from Git), and the
#      PeerAuthentication istio-system/default is STRICT;
#   3. every running pod of those namespaces is on HBONE in ztunnel's view
#      (istioctl ztunnel-config workloads), but the pods that opt out
#      (istio.io/dataplane-mode=none, such as the negative tests' probes);
#   4. mutual TLS refuses what the NetworkPolicies let through: two probe
#      pods in core labelled as fraud-engine. The one in the mesh calls
#      ledger-api's Service, through core's waypoint (K5.2), and gets an
#      answer over mutual TLS: the waypoint's 403 (the probe's identity is
#      the namespace's default, which no AuthorizationPolicy allows) or
#      ledger-api's own. The one out of the mesh is let through to
#      ledger-api's port 8081 by a NetworkPolicy this script adds for the
#      run (ledger-api admits only its waypoint, K5.2): its connection is
#      reset, not dropped (a NetworkPolicy drop would time out), refused by
#      ledger-api's ztunnel;
#   5. the Gateways are Istio's (GatewayClass istio), Programmed, and their
#      Envoy pods run in edge on the dmz node.
# The probes call from inside the pod with agnhost netexec's /dial (through
# kubectl port-forward), and are deleted on exit.
# Run against .local/kubeconfig (make k8s-up); refuses any context but
# kind-ledger. Needs istioctl (platform/mise.toml). Bash 3.2-safe (the Mac).
# shellcheck disable=SC2016  # check() evals its condition later
set -uo pipefail
cd "$(dirname "$0")/../.." || exit 1

CLUSTER=ledger
DIR=.local/k8s-ambient
# The negative tests' agnhost (deploy/k8s/tests/negative/jobs.yaml).
IMG=registry.k8s.io/e2e-test-images/agnhost:2.52@sha256:b173c7d0ffe3d805d49f4dfe48375169b7b8d2e1feb81783efd61eb9d08042e6
mkdir -p "$DIR"
ctx=$(kubectl config current-context)
[[ "$ctx" == "kind-$CLUSTER" ]] || { echo "FAIL kubectl context is '$ctx', want kind-$CLUSTER"; exit 1; }
command -v istioctl >/dev/null || { echo "FAIL istioctl not on PATH (platform/mise.toml pins it: mise -C platform install)"; exit 1; }

fail=0
check() { # description command
  if eval "$2"; then echo "ok   $1"; else echo "FAIL $1"; fail=1; fi
}
pids=()
cleanup() {
  for p in "${pids[@]+"${pids[@]}"}"; do kill "$p" 2>/dev/null; done
  kubectl -n core delete pod -l ambient-check=probe --ignore-not-found --wait=false >/dev/null 2>&1
  kubectl -n core delete networkpolicy -l ambient-check=policy --ignore-not-found >/dev/null 2>&1
}
trap cleanup EXIT

echo "== 1. Istio installed"
for hr in istio-base istiod istio-cni ztunnel; do
  st=$(kubectl -n istio-system get helmrelease "$hr" -o jsonpath='{.status.conditions[?(@.type=="Ready")].status} {.spec.chart.spec.version}' 2>/dev/null)
  check "HelmRelease istio-system/$hr Ready (${st:-absent})" '[ "${st%% *}" = True ]'
done
nodes=$(kubectl get nodes --no-headers | wc -l | tr -d ' ')
for ds in ztunnel istio-cni-node; do
  ready=$(kubectl -n istio-system get daemonset "$ds" -o jsonpath='{.status.numberReady}' 2>/dev/null)
  check "DaemonSet $ds ready on every node (${ready:-0}/$nodes)" '[ "${ready:-0}" = "$nodes" ]'
done
istioctl version --remote=false 2>&1 | sed 's/^/     istioctl /'

echo "== 2. the namespaces in the mesh, STRICT mutual TLS"
meshed=(core)
# The platform's waypoint (K5.2) is there even with money-out off: it doesn't count.
kubectl -n money-out get deployments -o name 2>/dev/null | grep -v '/waypoint$' | grep -q . && meshed+=(money-out)
for ns in "${meshed[@]}"; do
  got=$(kubectl get namespace "$ns" -o jsonpath='{.metadata.labels.istio\.io/dataplane-mode}')
  check "namespace $ns: istio.io/dataplane-mode=${got:-unset}, want ambient" '[ "$got" = ambient ]'
done
mode=$(kubectl -n istio-system get peerauthentication default -o jsonpath='{.spec.mtls.mode}' 2>/dev/null)
check "PeerAuthentication istio-system/default: mode ${mode:-absent}, want STRICT" '[ "$mode" = STRICT ]'

echo "== 3. every pod of the meshed namespaces on HBONE"
istioctl ztunnel-config workloads > "$DIR/workloads.txt" 2>&1 || { echo "FAIL istioctl ztunnel-config workloads"; cat "$DIR/workloads.txt"; fail=1; }
for ns in "${meshed[@]}"; do
  kubectl -n "$ns" get pods -o json > "$DIR/pods-$ns.json"
  python3 - "$ns" "$DIR/pods-$ns.json" "$DIR/workloads.txt" <<'PY' || fail=1
import json, sys
ns, pods, table = sys.argv[1], json.load(open(sys.argv[2]))["items"], open(sys.argv[3]).read().splitlines()
# NAMESPACE POD_NAME ADDRESS NODE WAYPOINT PROTOCOL
proto = {}
for line in table[1:]:
    f = line.split()
    if len(f) >= 3 and f[0] == ns:
        proto[f[1]] = f[-1]
want, out, bad = [], [], []
for p in pods:
    name, phase = p["metadata"]["name"], p["status"].get("phase")
    if phase != "Running":
        continue
    if (p["metadata"].get("labels") or {}).get("istio.io/dataplane-mode") == "none":
        out.append(name)
        continue
    want.append(name)
    if proto.get(name) != "HBONE":
        bad.append(f"{name}: {proto.get(name, 'not in ztunnel')}")
for b in bad:
    print(f"FAIL {ns}/{b}, want HBONE")
print(f"{'ok  ' if not bad else 'FAIL'} {ns}: {len(want) - len(bad)}/{len(want)} running pods on HBONE"
      + (f" ({len(out)} opted out: {', '.join(sorted(out))})" if out else ""))
sys.exit(1 if bad or not want else 0)
PY
done

echo "== 4. mutual TLS refuses plaintext the NetworkPolicies allow"
probe() { # name dataplane-mode-label-line: an agnhost netexec pod labelled as fraud-engine
  cat <<Y | kubectl apply -f - >/dev/null
apiVersion: v1
kind: Pod
metadata:
  name: $1
  namespace: core
  labels:
    app.kubernetes.io/name: fraud-engine
    ambient-check: probe
$2
spec:
  automountServiceAccountToken: false
  securityContext: {runAsNonRoot: true, runAsUser: 65534, runAsGroup: 65534, seccompProfile: {type: RuntimeDefault}}
  containers:
  - name: netexec
    image: $IMG
    args: [netexec, --http-port=8080]
    resources: {requests: {cpu: 10m, memory: 16Mi}, limits: {cpu: 100m, memory: 64Mi}}
    securityContext: {allowPrivilegeEscalation: false, readOnlyRootFilesystem: true, capabilities: {drop: [ALL]}}
Y
}
probe ambient-check-meshed ""
probe ambient-check-plain "    istio.io/dataplane-mode: none"
# The plaintext probe's path to ledger-api:8081, for this run only.
cat <<Y | kubectl apply -f - >/dev/null || { echo "FAIL NetworkPolicies core/ambient-check-*"; fail=1; }
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata:
  name: ambient-check-out
  namespace: core
  labels: {ambient-check: policy}
spec:
  podSelector:
    matchLabels: {ambient-check: probe}
  policyTypes: [Egress]
  egress:
  - to:
    - podSelector:
        matchLabels: {app.kubernetes.io/name: ledger-api}
    ports:
    - {port: 8081, protocol: TCP}
---
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata:
  name: ambient-check-in
  namespace: core
  labels: {ambient-check: policy}
spec:
  podSelector:
    matchLabels: {app.kubernetes.io/name: ledger-api}
  policyTypes: [Ingress]
  ingress:
  - from:
    - podSelector:
        matchLabels: {ambient-check: probe}
    ports:
    - {port: 8081, protocol: TCP}
Y
for p in ambient-check-meshed ambient-check-plain; do
  kubectl -n core wait --for=condition=Ready "pod/$p" --timeout=120s >/dev/null || { echo "FAIL core/$p not Ready"; fail=1; }
done
pf_port=19610
dial() { # pod: GET ledger-api:8081/readyz from inside the pod; netexec's JSON in $out
  # (not in a subshell: each call forwards a port of its own)
  pf_port=$((pf_port + 1))
  kubectl -n core port-forward "pod/$1" "$pf_port:8080" >/dev/null 2>&1 & local pf=$!
  pids+=("$pf")
  local _
  out=''
  for _ in 1 2 3 4 5; do
    sleep 1
    out=$(curl -s -m 20 "http://127.0.0.1:$pf_port/dial?request=/readyz&protocol=http&host=ledger-api.core.svc.cluster.local&port=8081&tries=1" 2>/dev/null) && [ -n "$out" ] && break
  done
  kill "$pf" 2>/dev/null; wait "$pf" 2>/dev/null
}
answered() { python3 -c 'import json,sys; d=json.loads(sys.argv[1] or "{}"); sys.exit(0 if d.get("responses") else 1)' "$1" 2>/dev/null; }
# A new pod's first call can come before ztunnel has its certificate: up to
# 6 tries, 5 s apart, for the meshed probe.
for i in 1 2 3 4 5 6; do
  dial ambient-check-meshed; m=$out; answered "$m" && break; sleep 5
done
echo "     core/ambient-check-meshed -> ledger-api:8081/readyz: ${m:0:200}"
check "a meshed pod's call is answered over mutual TLS, by core's waypoint or ledger-api (try $i)" 'answered "$m"'
# The plaintext probe must be refused every time, and refused by ztunnel
# closing the connection, not a timeout. Go's client names the close by when
# it lands: "connection reset by peer", "EOF", or "server closed idle
# connection" when ztunnel closes before the client has counted the request
# as sent (seen on a runner; ztunnel logged that one as a policy rejection
# too).
refused=0
for i in 1 2 3; do
  dial ambient-check-plain; pl=$out
  echo "     core/ambient-check-plain -> ledger-api:8081/readyz (try $i): ${pl:0:200}"
  if ! answered "$pl" && printf '%s' "$pl" | grep -Eqi 'reset by peer|EOF|server closed idle connection'; then refused=$((refused + 1)); fi
  sleep 2
done
check "plaintext from a pod outside the mesh, which the NetworkPolicies admit, is refused by mutual TLS ($refused/3 closed by ztunnel)" '[ "$refused" = 3 ]'
# ztunnel's view of the probes only: the meshed one by name, the plain one
# (outside the mesh, so unnamed in ztunnel's log) by its address.
plain_ip=$(kubectl -n core get pod ambient-check-plain -o jsonpath='{.status.podIP}' 2>/dev/null)
kubectl -n istio-system logs -l app=ztunnel --tail=400 --prefix 2>/dev/null |
  grep -E "ambient-check${plain_ip:+|src.addr=${plain_ip//./\\.}:}" | grep -iE 'error|denied|refus|reset' | tail -5 | sed 's/^/     ztunnel: /'

echo "== 5. the Gateways: Istio's, Programmed, on the dmz node"
for gw in public ops partner; do
  cls=$(kubectl -n edge get gateway "$gw" -o jsonpath='{.spec.gatewayClassName}' 2>/dev/null)
  prog=$(kubectl -n edge get gateway "$gw" -o jsonpath='{.status.conditions[?(@.type=="Programmed")].status}' 2>/dev/null)
  check "Gateway edge/$gw: class ${cls:-absent}, Programmed ${prog:-unknown}" '[ "$cls" = istio ] && [ "$prog" = True ]'
  node=$(kubectl -n edge get pods -l "gateway.networking.k8s.io/gateway-name=$gw" -o jsonpath='{.items[0].spec.nodeName}' 2>/dev/null)
  zone=$( [ -n "$node" ] && kubectl get node "$node" -o jsonpath='{.metadata.labels.zone}')
  check "Gateway edge/$gw's Envoy pod on ${node:-no node} (zone ${zone:-?}), want zone dmz" '[ "$zone" = dmz ]'
done

if [ "$fail" -ne 0 ]; then echo "ambient: FAIL (logs: $DIR)"; exit 1; fi
echo "ambient: OK (logs: $DIR)"
