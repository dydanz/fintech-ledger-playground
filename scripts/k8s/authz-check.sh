#!/usr/bin/env bash
# make k8s-authz (plan task K5.2, TRD §12.3): who may call what, on the kind
# cluster.
#   1. the waypoints of core (and money-out when deployed) are Programmed
#      and their Envoy is Available on an app node; the namespaces carry
#      istio.io/use-waypoint; the policy waypoint-only is there;
#   2. every call of scripts/k8s/authz.yaml, made from a k6 pod running as
#      the row's ServiceAccount (in its namespace; a Gateway's Envoy account
#      in edge from a pod enrolled in the mesh by its own label): a denied
#      call must get the waypoint's 403 "RBAC: access denied", an allowed
#      one any other HTTP answer (the service's own: most calls carry no
#      token). A row `via: pod` calls a pod's address around the waypoint:
#      ztunnel must refuse it every time (no HTTP answer). Rows whose caller
#      or Service the cluster doesn't have (money-out off) are skipped and
#      named, and so are the banks' (a ServiceEntry in edge: make
#      k8s-egress calls them, K5.3).
# The probes need paths the NetworkPolicies don't open: the script adds
# NetworkPolicies authz-check-* for pods labelled authz-check=probe (to the
# waypoints, and to the pods of the `via: pod` rows, on HBONE's 15008) and
# deletes them, the probes and their ConfigMaps on exit. The calls then
# reach the waypoint, so what refuses them is the AuthorizationPolicies.
# A new pod's first calls can come before ztunnel has its certificate: a
# call without an answer is tried again, up to 8 times, 3 s apart.
# Run against .local/kubeconfig (make k8s-up); refuses any context but
# kind-ledger. Bash 3.2-safe (the Mac).
# shellcheck disable=SC2016  # check() evals its condition later
set -uo pipefail
cd "$(dirname "$0")/../.." || exit 1
# k6_pod: k6 in a pod (K6_SA, K6_LABELS)
# shellcheck source=scripts/lib/k6.sh
. scripts/lib/k6.sh

CLUSTER=ledger
DIR=.local/k8s-authz
K6_TIMEOUT=${K6_TIMEOUT:-300}
mkdir -p "$DIR"
rm -f "$DIR"/rows-*.json "$DIR"/out-*.txt
ctx=$(kubectl config current-context)
[[ "$ctx" == "kind-$CLUSTER" ]] || { echo "FAIL kubectl context is '$ctx', want kind-$CLUSTER"; exit 1; }

fail=0
check() { # description command
  if eval "$2"; then echo "ok   $1"; else echo "FAIL $1"; fail=1; fi
}
cleanup() {
  for ns in core money-out edge; do
    kubectl -n "$ns" delete pod -l authz-check=probe --ignore-not-found --wait=false >/dev/null 2>&1
    kubectl -n "$ns" delete networkpolicy -l authz-check=policy --ignore-not-found >/dev/null 2>&1
    kubectl -n "$ns" delete configmap authz-check --ignore-not-found >/dev/null 2>&1
  done
}
trap cleanup EXIT
cleanup

echo "== 1. the waypoints"
meshed=(core)
kubectl -n money-out get deployments -o name 2>/dev/null | grep -v '/waypoint$' | grep -q . && meshed+=(money-out)
for ns in "${meshed[@]}"; do
  kubectl -n "$ns" wait --for=condition=Programmed gateway/waypoint --timeout=120s >/dev/null 2>&1
  cls=$(kubectl -n "$ns" get gateway waypoint -o jsonpath='{.spec.gatewayClassName}' 2>/dev/null)
  prog=$(kubectl -n "$ns" get gateway waypoint -o jsonpath='{.status.conditions[?(@.type=="Programmed")].status}' 2>/dev/null)
  check "Gateway $ns/waypoint: class ${cls:-absent}, Programmed ${prog:-unknown}" '[ "$cls" = istio-waypoint ] && [ "$prog" = True ]'
  check "Deployment $ns/waypoint Available" 'kubectl -n "$ns" wait --for=condition=Available deployment/waypoint --timeout=180s >/dev/null 2>&1'
  node=$(kubectl -n "$ns" get pods -l gateway.networking.k8s.io/gateway-name=waypoint -o jsonpath='{.items[0].spec.nodeName}' 2>/dev/null)
  zone=$( [ -n "$node" ] && kubectl get node "$node" -o jsonpath='{.metadata.labels.zone}')
  check "$ns/waypoint's Envoy on ${node:-no node} (zone ${zone:-?}), want zone app" '[ "$zone" = app ]'
  use=$(kubectl get namespace "$ns" -o jsonpath='{.metadata.labels.istio\.io/use-waypoint}')
  check "namespace $ns: istio.io/use-waypoint=${use:-unset}, want waypoint" '[ "$use" = waypoint ]'
  check "AuthorizationPolicy $ns/waypoint-only (ztunnel admits the waypoint only)" 'kubectl -n "$ns" get authorizationpolicy waypoint-only >/dev/null 2>&1'
  kubectl -n "$ns" get authorizationpolicies -o custom-columns='NAMESPACE:.metadata.namespace,NAME:.metadata.name,TARGETS:.spec.targetRefs[*].name' --no-headers 2>/dev/null | sed 's/^/     /'
done

echo "== 2. the calls of scripts/k8s/authz.yaml, by identity"
# What exists: ServiceAccounts, and each Service's first pod address.
kubectl get serviceaccounts -A -o jsonpath='{range .items[*]}{.metadata.namespace}/{.metadata.name}{"\n"}{end}' > "$DIR/accounts.txt"
: > "$DIR/services.txt"
for ns in "${meshed[@]}"; do
  for s in $(kubectl -n "$ns" get services -o jsonpath='{.items[*].metadata.name}'); do
    ip=$(kubectl -n "$ns" get pods -l "app.kubernetes.io/name=$s" --field-selector=status.phase=Running -o jsonpath='{.items[0].status.podIP}' 2>/dev/null)
    echo "$ns/$s ${ip:--}" >> "$DIR/services.txt"
  done
done
# One file of calls per caller (rows-<ns>_<account>.json), and the plan.
python3 - "$DIR" <<'PY' > "$DIR/plan.txt" || { echo "FAIL scripts/k8s/authz.yaml"; exit 1; }
import json, sys, yaml
d = sys.argv[1]
accounts = set(open(f"{d}/accounts.txt").read().split())
pods = dict(l.split() for l in open(f"{d}/services.txt") if l.strip())
rows = yaml.safe_load(open("scripts/k8s/authz.yaml"))["rows"]
callers = {}
for i, r in enumerate(rows):
    sns, rest = r["to"].split("/")
    svc, port = rest.split(":")
    via = r.get("via", "service")
    if sns == "edge":
        print(f"skip {i} {r['as']} -> {r['to']}: a bank's ServiceEntry, called by scripts/k8s/egress-check.sh")
        continue
    if r["as"] not in accounts or f"{sns}/{svc}" not in pods:
        print(f"skip {i} {r['as']} -> {r['to']}: {'no ServiceAccount ' + r['as'] if r['as'] not in accounts else 'no Service ' + sns + '/' + svc}")
        continue
    host = f"{svc}.{sns}.svc.cluster.local" if via == "service" else pods[f"{sns}/{svc}"]
    if host == "-":
        print(f"skip {i} {r['as']} -> {r['to']}: no running pod")
        continue
    callers.setdefault(r["as"], []).append({"id": i, "method": r["method"], "via": via, "want": r["want"],
                                            "url": f"http://{host}:{port}{r['path']}",
                                            "desc": f"{r['as']} -> {r['to']}{' (pod)' if via == 'pod' else ''} {r['method']} {r['path']}"})
for c, calls in callers.items():
    json.dump(calls, open(f"{d}/rows-{c.replace('/', '_')}.json", "w"), indent=1)
    print(f"caller {c} {len(calls)}")
PY
grep '^skip' "$DIR/plan.txt" | sed 's/^skip [0-9]* /     skipped: /'

# The probes' paths: out of their namespace to the waypoints and the pod
# rows' pods (and DNS); into the waypoints and those pods.
pod_targets=$(python3 -c 'import yaml; print(",".join(sorted({r["to"].split("/")[1].split(":")[0] for r in yaml.safe_load(open("scripts/k8s/authz.yaml"))["rows"] if r.get("via") == "pod"})))')
for ns in core money-out edge; do
  kubectl get namespace "$ns" >/dev/null 2>&1 || continue
  cat <<Y | kubectl apply -f - >/dev/null || { echo "FAIL NetworkPolicy $ns/authz-check-probe"; fail=1; }
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata:
  name: authz-check-probe
  namespace: $ns
  labels: {authz-check: policy}
spec:
  podSelector:
    matchLabels: {authz-check: probe}
  policyTypes: [Egress]
  egress:
  - to:
    - namespaceSelector:
        matchLabels: {kubernetes.io/metadata.name: kube-system}
      podSelector:
        matchLabels: {k8s-app: kube-dns}
    ports:
    - {port: 53, protocol: UDP}
    - {port: 53, protocol: TCP}
  - to:
    - namespaceSelector:
        matchExpressions:
        - {key: kubernetes.io/metadata.name, operator: In, values: [core, money-out]}
      podSelector:
        matchLabels: {gateway.networking.k8s.io/gateway-name: waypoint}
    - namespaceSelector:
        matchExpressions:
        - {key: kubernetes.io/metadata.name, operator: In, values: [core, money-out]}
      podSelector:
        matchExpressions:
        - {key: app.kubernetes.io/name, operator: In, values: [$pod_targets]}
    ports:
    - {port: 15008, protocol: TCP}
Y
done
for ns in "${meshed[@]}"; do
  cat <<Y | kubectl apply -f - >/dev/null || { echo "FAIL NetworkPolicies $ns/authz-check-*"; fail=1; }
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata:
  name: authz-check-waypoint
  namespace: $ns
  labels: {authz-check: policy}
spec:
  podSelector:
    matchLabels: {gateway.networking.k8s.io/gateway-name: waypoint}
  policyTypes: [Ingress]
  ingress:
  - from:
    - namespaceSelector: {}
      podSelector:
        matchLabels: {authz-check: probe}
    ports:
    - {port: 15008, protocol: TCP}
---
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata:
  name: authz-check-pods
  namespace: $ns
  labels: {authz-check: policy}
spec:
  podSelector:
    matchExpressions:
    - {key: app.kubernetes.io/name, operator: In, values: [$pod_targets]}
  policyTypes: [Ingress]
  ingress:
  - from:
    - namespaceSelector: {}
      podSelector:
        matchLabels: {authz-check: probe}
    ports:
    - {port: 15008, protocol: TCP}
Y
done

cat > "$DIR/authz.js" <<'JS'
// One caller's calls (ROWS: a JSON file next to this script). A call without
// an HTTP answer is tried again (a new pod's ztunnel may not have its
// certificate yet), except a call around the waypoint, which is tried 3
// times and must never be answered.
import http from 'k6/http';
import { sleep } from 'k6';
export const options = { iterations: 1, vus: 1 };
const rows = JSON.parse(open(`/scripts/${__ENV.ROWS}`));
export default function () {
  for (const r of rows) {
    let res, got, tries = 0, answered = 0;
    for (;;) {
      tries++;
      res = http.request(r.method, r.url, r.method === 'GET' ? null : '{}',
        { headers: { 'Content-Type': 'application/json' }, timeout: '5s', responseType: 'text' });
      const body = String(res.body || '');
      got = res.status === 0 ? 'none' : (res.status === 403 && body.includes('RBAC: access denied') ? 'deny' : 'allow');
      if (got !== 'none') answered++;
      if (r.via === 'pod' ? tries >= 3 : (got !== 'none' || tries >= 8)) break;
      sleep(3);
    }
    const body = String(res.body || '').slice(0, 100).replace(/\s+/g, ' ');
    console.log(`RESULT ${r.id} got=${got} status=${res.status} tries=${tries} answered=${answered} error=${(res.error || '').replace(/\s+/g, '_')} body=${body}`);
  }
}
JS

for f in "$DIR"/rows-*.json; do
  [ -e "$f" ] || continue
  caller=$(basename "$f" .json); caller=${caller#rows-}
  ns=${caller%%_*}; sa=${caller#*_}
  name="authz-check-$ns-$sa"; name=${name:0:63}
  labels="authz-check=probe"
  # A namespace outside the mesh (edge): the probe enrolls itself.
  [ "$ns" = edge ] && labels="$labels,istio.io/dataplane-mode=ambient"
  kubectl -n "$ns" create configmap authz-check --from-file=authz.js="$DIR/authz.js" --from-file="$(basename "$f")=$f" \
    --dry-run=client -o yaml | kubectl apply -f - >/dev/null
  K6_SA=$sa K6_LABELS=$labels k6_pod "$ns" "$name" authz-check authz.js "ROWS=$(basename "$f")" > "$DIR/out-$caller.txt" 2>&1
  code=$?
  kubectl -n "$ns" delete configmap authz-check --ignore-not-found >/dev/null 2>&1
  [ "$code" = 0 ] || { echo "FAIL k6 as $ns/$sa: exit $code"; sed 's/^/     /' "$DIR/out-$caller.txt" | tail -20; fail=1; }
  python3 - "$f" "$DIR/out-$caller.txt" <<'PY' || fail=1
import json, re, sys
rows = json.load(open(sys.argv[1]))
res = {}
for line in open(sys.argv[2], errors="replace"):
    # k6's console line: msg="RESULT ..." source=console (quotes in the body escaped)
    m = re.search(r'RESULT (\d+) got=(\S+) status=(\d+) tries=(\d+) answered=(\d+) error=(\S*) body=(.*?)(?:\\?" source=console)?\s*$', line.rstrip())
    if m:
        res[int(m.group(1))] = m.groups()[1:]
bad = 0
for r in rows:
    g = res.get(r["id"])
    if not g:
        print(f"FAIL {r['desc']}: no result"); bad = 1
        continue
    got, status, tries, answered, err, body = g
    if r["via"] == "pod":
        ok = answered == "0"
        what = f"{tries} tries, {answered} answered ({err or 'status ' + status})"
        want = "never answered (ztunnel refuses all but the waypoint)"
    else:
        ok = got == r["want"]
        what = f"{got}: {status} {body[:80]}" + (f" (try {tries})" if tries != "1" else "")
        want = {"allow": "an answer from the service", "deny": "403 RBAC: access denied"}[r["want"]]
    print(f"{'ok  ' if ok else 'FAIL'} {r['desc']}: {what}" + ("" if ok else f", want {want}"))
    bad |= not ok
sys.exit(bad)
PY
done
n=$(grep -c '^caller ' "$DIR/plan.txt")
check "$n callers ran" '[ "$n" -gt 0 ]'

if [ "$fail" -ne 0 ]; then
  for ns in "${meshed[@]}"; do
    kubectl -n "$ns" logs deployment/waypoint --tail=40 2>/dev/null | sed "s/^/     $ns waypoint: /"
  done
  echo "authz: FAIL (logs: $DIR)"; exit 1
fi
echo "authz: OK (logs: $DIR)"
