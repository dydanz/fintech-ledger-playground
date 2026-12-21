#!/usr/bin/env bash
# make k8s-zones-check (plan task K4.1, TRD §5.2, §11.2, §12.5): the zones on
# the kind cluster.
#   1. every zone namespace present (edge, core, data, observability, and
#      money-out and partners when money-out is enabled) enforces Pod
#      Security restricted;
#   2. every pod runs on its zone's node: the app zone's namespaces on
#      zone=app, data on zone=data, edge (the Gateways' Envoy pods, K5.1) on
#      zone=dmz; on the dmz and data nodes nothing else runs but DaemonSet
#      pods (Istio's ztunnel and istio-cni among them). The pods per node
#      are printed;
#   3. Pod Security refuses a privileged pod in each zone namespace (server
#      side dry run), and accepts a restricted one there (the control: the
#      refusal is Pod Security's, not some other error);
#   4. no workload in a zone namespace is held back by Pod Security: no
#      FailedCreate event citing it, and every Deployment, StatefulSet and
#      DaemonSet has its pods ready.
# Run against .local/kubeconfig (make k8s-up); refuses any context but kind-ledger.
set -uo pipefail
cd "$(dirname "$0")/../.." || exit 1
ctx=$(kubectl config current-context 2>/dev/null || true)
[[ "$ctx" == kind-ledger ]] || { echo "FAIL kubectl context is '$ctx', want kind-ledger"; exit 1; }
fail=0
ok() { echo "ok   $1"; }
bad() { echo "FAIL $1"; fail=1; }
# A pause image: the server-side dry runs never pull it. Both probe pods set
# requests and limits, so in the app namespaces only Pod Security judges them
# (Kyverno requires them there since K4.5).
PROBE_IMAGE="${PROBE_IMAGE:-registry.k8s.io/pause:3.10}"

zones=()
for ns in edge core money-out data observability partners; do
  kubectl get namespace "$ns" >/dev/null 2>&1 && zones+=("$ns")
done
for ns in edge core data observability; do
  kubectl get namespace "$ns" >/dev/null 2>&1 || bad "namespace $ns exists"
done

echo "== 1. Pod Security restricted on the zone namespaces"
for ns in "${zones[@]}"; do
  got=$(kubectl get namespace "$ns" -o jsonpath='{.metadata.labels.pod-security\.kubernetes\.io/enforce}')
  if [ "$got" = restricted ]; then ok "$ns enforces restricted"; else bad "$ns enforces '${got:-nothing}', want restricted"; fi
done

echo "== 2. every pod on its zone's node"
# One python pass over nodes and pods: the Mac's bash 3.2 has no maps.
kubectl get nodes -o json > .local/zones-nodes.json 2>/dev/null
kubectl get pods -A -o json > .local/zones-pods.json 2>/dev/null
python3 - .local/zones-nodes.json .local/zones-pods.json <<'PY' || fail=1
import json, sys
nodes = {n["metadata"]["name"]: n["metadata"].get("labels", {}).get("zone", "-")
         for n in json.load(open(sys.argv[1]))["items"]}
APP = {"core", "money-out", "observability", "partners"}
rows, bad = {}, []
for p in json.load(open(sys.argv[2]))["items"]:
    ns, name = p["metadata"]["namespace"], p["metadata"]["name"]
    node = p["spec"].get("nodeName")
    if not node:
        continue  # not scheduled (yet): step 4 counts it
    zone = nodes.get(node, "?")
    ds = any(o.get("kind") == "DaemonSet" for o in p["metadata"].get("ownerReferences", []))
    rows.setdefault((zone, node), []).append(f"{ns}/{name}{' (DaemonSet)' if ds else ''}")
    if ds:
        continue
    want = "app" if ns in APP else "data" if ns == "data" else "dmz" if ns == "edge" else None
    if want and zone != want:
        bad.append(f"{ns}/{name} is on {node} (zone {zone}), want zone {want}")
    elif not want and zone in ("dmz", "data"):
        bad.append(f"{ns}/{name} is on {node} (zone {zone}): only DaemonSets{' and the data stores' if zone == 'data' else ''} run there")
for (zone, node), pods in sorted(rows.items()):
    nss = sorted({x.split("/")[0] for x in pods})
    print(f"   {node} (zone {zone}): {len(pods)} pods, namespaces {', '.join(nss)}")
    if zone in ("dmz", "data"):
        for x in sorted(pods):
            print(f"     {x}")
for b in bad:
    print("FAIL " + b)
if not bad:
    print(f"ok   every pod on its zone's node ({sum(len(v) for v in rows.values())} pods on {len(rows)} nodes)")
sys.exit(1 if bad else 0)
PY

echo "== 3. Pod Security at admission (server-side dry run)"
for ns in "${zones[@]}"; do
  if priv=$(kubectl -n "$ns" run zones-check-privileged --image="$PROBE_IMAGE" --restart=Never --dry-run=server \
    --overrides='{"apiVersion":"v1","spec":{"containers":[{"name":"zones-check-privileged","image":"'"$PROBE_IMAGE"'","securityContext":{"privileged":true},"resources":{"requests":{"cpu":"10m","memory":"16Mi"},"limits":{"cpu":"10m","memory":"16Mi"}}}]}}' 2>&1); then
    bad "$ns: a privileged pod was accepted"
  elif printf '%s' "$priv" | grep -q 'violates PodSecurity "restricted'; then
    ok "$ns refuses a privileged pod: $(printf '%s' "$priv" | grep -o 'violates PodSecurity "restricted[^"]*"' | head -1)"
  else
    bad "$ns: a privileged pod was refused, but not by Pod Security: $priv"
  fi
  if good=$(kubectl -n "$ns" run zones-check-restricted --image="$PROBE_IMAGE" --restart=Never --dry-run=server \
    --overrides='{"apiVersion":"v1","spec":{"securityContext":{"runAsNonRoot":true,"runAsUser":65535,"seccompProfile":{"type":"RuntimeDefault"}},"containers":[{"name":"zones-check-restricted","image":"'"$PROBE_IMAGE"'","securityContext":{"allowPrivilegeEscalation":false,"capabilities":{"drop":["ALL"]}},"resources":{"requests":{"cpu":"10m","memory":"16Mi"},"limits":{"cpu":"10m","memory":"16Mi"}}}]}}' 2>&1); then ok "$ns accepts a restricted pod (dry run)"; else bad "$ns refused a restricted pod: $good"; fi
done

echo "== 4. nothing held back by Pod Security"
for ns in "${zones[@]}"; do
  ev=$(kubectl -n "$ns" get events --field-selector reason=FailedCreate -o jsonpath='{range .items[*]}{.involvedObject.kind}/{.involvedObject.name}: {.message}{"\n"}{end}' 2>/dev/null | grep 'PodSecurity' || true)
  if [ -n "$ev" ]; then bad "$ns: FailedCreate by Pod Security:"; printf '%s\n' "$ev" | sed 's/^/     /'; fi
  notready=$(kubectl -n "$ns" get deployments,statefulsets,daemonsets -o json | python3 -c '
import json, sys
for o in json.load(sys.stdin)["items"]:
    s, k, n = o.get("status", {}), o["kind"], o["metadata"]["name"]
    want = s.get("desiredNumberScheduled") if k == "DaemonSet" else o["spec"].get("replicas", 1)
    have = s.get("numberReady") if k == "DaemonSet" else s.get("readyReplicas", 0)
    if (have or 0) < (want or 0):
        print(f"{k}/{n} {have or 0}/{want}")')
  n=$(kubectl -n "$ns" get deployments,statefulsets,daemonsets -o name | wc -l | tr -d ' ')
  if [ -z "$notready" ] && [ -z "$ev" ]; then ok "$ns: $n workloads ready, no Pod Security refusal"; elif [ -n "$notready" ]; then bad "$ns not ready: $notready"; fi
done

if [ "$fail" -ne 0 ]; then echo "zones-check: FAIL"; exit 1; fi
echo "zones-check: OK"
