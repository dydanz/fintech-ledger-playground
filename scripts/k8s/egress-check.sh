#!/usr/bin/env bash
# make k8s-egress (plan task K5.3, TRD §11.4, §11.5, §12.3): the way to the
# banks on the kind cluster.
#   1. the partner network: only the dmz node is on it (at the address
#      Terraform gave it), with the bank simulators; from the dmz node a
#      bank answers, from every other node its address doesn't (no route:
#      Docker drops traffic between bridge networks);
#   2. the egress gateway: edge's waypoint `egress` is Programmed and its
#      Envoy is Available on the dmz node; each bank's ServiceEntry is bound
#      to it and its endpoint is that bank's container address;
#   3. calls from pods of money-out (k6), as the bank middlewares'
#      ServiceAccounts, by the banks' names: a bank middleware reaches its
#      own bank (its answer, through the waypoint), a wrong identity gets
#      the waypoint's 403 "RBAC: access denied", a bank's address dialled
#      directly never answers, nor does a bank's name from a pod outside the
#      mesh (only ztunnel's DNS knows the name). The probes' NetworkPolicies
#      (egress-check-*, deleted on exit) open their way to the egress
#      waypoint and to the partner network itself, so what refuses the
#      direct call is the missing route, not a NetworkPolicy;
#   4. from the partner network, the Gateway partner's NodePort answers on
#      the dmz node only (bank C's callbacks: scripts/k8s/money-out-check.sh
#      checks the path).
# Without the money-out component (MONEY_OUT=0) there are no banks: 1 checks
# the network alone, 3 and 4 are skipped and say so.
# Run against .local/kubeconfig (make k8s-up); refuses any context but
# kind-ledger. Bash 3.2-safe (the Mac).
# shellcheck disable=SC2016  # check() evals its condition later
set -uo pipefail
cd "$(dirname "$0")/../.." || exit 1
# k6_pod: k6 in a pod (K6_SA, K6_LABELS); k6_partner: on the partner network
# shellcheck source=scripts/lib/k6.sh
. scripts/lib/k6.sh

CLUSTER=ledger
PARTNER_NET=${PARTNER_NET:-partners}   # Terraform's kind-cluster partner_network
DIR=.local/k8s-egress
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
  for ns in money-out edge; do
    kubectl -n "$ns" delete pod -l egress-check=probe --ignore-not-found --wait=false >/dev/null 2>&1
    kubectl -n "$ns" delete networkpolicy -l egress-check=policy --ignore-not-found >/dev/null 2>&1
    kubectl -n "$ns" delete configmap egress-check --ignore-not-found >/dev/null 2>&1
  done
}
trap cleanup EXIT
cleanup

flux_var() { kubectl -n flux-system get configmap flux-runtime-info -o jsonpath="{.data.$1}" 2>/dev/null; }
node_get() { # node url: the HTTP status a node's own curl gets (000: none)
  docker exec "$1" curl -s -m 5 -o /dev/null -w '%{http_code}' "$2" 2>/dev/null || true
}

echo "== 1. the partner network $PARTNER_NET"
dmz=$(kubectl get nodes -l zone=dmz -o jsonpath='{.items[0].metadata.name}')
cidr=$(flux_var partner_cidr); want_ip=$(flux_var partner_dmz_ip)
got_cidr=$(docker network inspect "$PARTNER_NET" -f '{{(index .IPAM.Config 0).Subnet}}' 2>/dev/null)
check "network $PARTNER_NET is ${got_cidr:-absent}, flux-runtime-info partner_cidr ${cidr:-unset}" '[ -n "$got_cidr" ] && [ "$got_cidr" = "$cidr" ]'
docker network inspect "$PARTNER_NET" -f '{{range .Containers}}{{.Name}} {{.IPv4Address}}{{"\n"}}{{end}}' 2>/dev/null | sed '/^$/d' | sort > "$DIR/network.txt"
sed 's/^/     /' "$DIR/network.txt"
dmz_ip=$(awk -v n="$dmz" '$1 == n { sub(/\/.*/, "", $2); print $2 }' "$DIR/network.txt")
check "the dmz node $dmz is on it at ${dmz_ip:-no address}, partner_dmz_ip ${want_ip:-unset}" '[ -n "$dmz_ip" ] && [ "$dmz_ip" = "$want_ip" ]'
others=$(kubectl get nodes -o jsonpath='{range .items[*]}{.metadata.name}{"\n"}{end}' | grep -vx "$dmz")
on=$(for n in $others; do awk -v n="$n" '$1 == n' "$DIR/network.txt"; done | xargs)
check "no other node is on it${on:+: $on}" '[ -z "$on" ]'
sims=$(docker ps --filter "label=io.x-k8s.kind.cluster=$CLUSTER" --filter 'label=app.kubernetes.io/name' --format '{{.Label "app.kubernetes.io/name"}}' | grep '^bank-sim-' | sort | xargs)
if [ -z "$sims" ]; then
  echo "     no bank simulators (money-out off): no bank to call"
else
  check "the bank simulators run: $sims" '[ "$sims" = "bank-sim-a bank-sim-b bank-sim-c bank-sim-d" ]'
  sim_a=$(awk -v n="$CLUSTER-bank-sim-a" '$1 == n { sub(/\/.*/, "", $2); print $2 }' "$DIR/network.txt")
  url="http://$sim_a:8090/_sim/calls"
  # Docker Desktop lets every network reach a published container port
  # directly (Linux Engine 28 doesn't): with the e2e suite's host ports
  # (the ci overlay), the other nodes reach the banks there.
  published=$(docker port "$CLUSTER-bank-sim-a" 2>/dev/null | xargs)
  echo "     bank-sim-a's published ports: ${published:-none}"
  code=$(node_get "$dmz" "$url")
  check "the dmz node reaches bank-sim-a ($url): $code" '[ "$code" = 200 ]'
  for n in $others; do
    code=$(node_get "$n" "$url")
    check "node $n ($(kubectl get node "$n" -o jsonpath='{.metadata.labels.zone}' 2>/dev/null || true)) doesn't: ${code:-000}" '[ "${code:-000}" = 000 ]'
  done
fi

echo "== 2. the egress gateway"
kubectl -n edge wait --for=condition=Programmed gateway/egress --timeout=120s >/dev/null 2>&1
cls=$(kubectl -n edge get gateway egress -o jsonpath='{.spec.gatewayClassName}' 2>/dev/null)
prog=$(kubectl -n edge get gateway egress -o jsonpath='{.status.conditions[?(@.type=="Programmed")].status}' 2>/dev/null)
check "Gateway edge/egress: class ${cls:-absent}, Programmed ${prog:-unknown}" '[ "$cls" = istio-waypoint ] && [ "$prog" = True ]'
check "Deployment edge/egress Available" 'kubectl -n edge wait --for=condition=Available deployment/egress --timeout=180s >/dev/null 2>&1'
node=$(kubectl -n edge get pods -l gateway.networking.k8s.io/gateway-name=egress -o jsonpath='{.items[0].spec.nodeName}' 2>/dev/null)
check "edge/egress's Envoy on ${node:-no node}, want the dmz node $dmz" '[ -n "$node" ] && [ "$node" = "$dmz" ]'
for b in a b c d; do
  se=bank-sim-$b
  addr=$(kubectl -n edge get serviceentry "$se" -o jsonpath='{.spec.endpoints[0].address}' 2>/dev/null)
  wp=$(kubectl -n edge get serviceentry "$se" -o jsonpath='{.metadata.labels.istio\.io/use-waypoint}' 2>/dev/null)
  bound=$(kubectl -n edge get serviceentry "$se" -o jsonpath='{range .status.conditions[*]}{.type}={.status}{"\n"}{end}' 2>/dev/null |
    sed -nE 's#^(istio\.io/)?WaypointBound=##p' | head -1)
  check "ServiceEntry edge/$se: waypoint ${wp:-none}, bound ${bound:-unknown}" '[ "$wp" = egress ] && [ "$bound" = True ]'
  if [ -n "$sims" ]; then
    ip=$(awk -v n="$CLUSTER-$se" '$1 == n { sub(/\/.*/, "", $2); print $2 }' "$DIR/network.txt")
    check "ServiceEntry edge/$se's endpoint ${addr:-none} is the container's address ${ip:-none}" '[ -n "$addr" ] && [ "$addr" = "$ip" ]'
  fi
done
kubectl -n edge get authorizationpolicies -o custom-columns='NAME:.metadata.name,TARGETS:.spec.targetRefs[*].name,FROM:.spec.rules[*].from[*].source.principals[*]' --no-headers 2>/dev/null | sed 's/^/     /'

if [ -z "$sims" ] || ! kubectl -n money-out get serviceaccount bank-middleware-a >/dev/null 2>&1; then
  echo "== 3. calls: skipped (money-out off: no bank middlewares, no banks)"
  echo "== 4. the partner network in: skipped (money-out off)"
else
  echo "== 3. calls from money-out, by identity"
  # The calls: id, caller (ServiceAccount, or - for a pod outside the mesh),
  # URL, want (allow, deny, none).
  cat > "$DIR/calls.txt" <<CALLS
1 bank-middleware-a http://bank-sim-a.partners.internal:8090/_sim/calls allow
2 bank-middleware-a http://bank-sim-d.partners.internal:8090/_sim/calls deny
3 bank-middleware-a http://$sim_a:8090/_sim/calls none
4 bank-middleware-b http://bank-sim-b.partners.internal:8090/_sim/calls allow
5 bank-middleware-b http://bank-sim-a.partners.internal:8090/_sim/calls deny
6 bank-middleware-c http://bank-sim-c.partners.internal:8090/_sim/calls allow
7 bank-middleware-d http://bank-sim-d.partners.internal:8090/_sim/calls allow
8 money-out-middleware http://bank-sim-a.partners.internal:8090/_sim/calls deny
9 payout-adapter http://bank-sim-b.partners.internal:8090/_sim/calls deny
10 - http://bank-sim-a.partners.internal:8090/_sim/calls none
11 - http://$sim_a:8090/_sim/calls none
CALLS
  python3 - "$DIR" <<'PY'
import json, sys
d = sys.argv[1]
callers = {}
for line in open(f"{d}/calls.txt"):
    i, sa, url, want = line.split()
    callers.setdefault(sa, []).append({"id": int(i), "url": url, "want": want, "desc": f"{sa if sa != '-' else 'a pod outside the mesh'} -> {url}"})
for sa, rows in callers.items():
    json.dump(rows, open(f"{d}/rows-{'unmeshed' if sa == '-' else sa}.json", "w"), indent=1)
PY
  cat <<Y | kubectl apply -f - >/dev/null || { echo "FAIL NetworkPolicies egress-check-*"; fail=1; }
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata:
  name: egress-check-probe
  namespace: money-out
  labels: {egress-check: policy}
spec:
  podSelector:
    matchLabels: {egress-check: probe}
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
        matchLabels: {kubernetes.io/metadata.name: edge}
      podSelector:
        matchLabels: {gateway.networking.k8s.io/gateway-name: egress}
    ports:
    - {port: 15008, protocol: TCP}
  - to:
    - ipBlock:
        cidr: $cidr
    ports:
    - {port: 8090, protocol: TCP}
---
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata:
  name: egress-check-waypoint
  namespace: edge
  labels: {egress-check: policy}
spec:
  podSelector:
    matchLabels: {gateway.networking.k8s.io/gateway-name: egress}
  policyTypes: [Ingress]
  ingress:
  - from:
    - namespaceSelector:
        matchLabels: {kubernetes.io/metadata.name: money-out}
      podSelector:
        matchLabels: {egress-check: probe}
    ports:
    - {port: 15008, protocol: TCP}
Y
  cat > "$DIR/egress.js" <<'JS'
// One caller's calls (ROWS: a JSON file next to this script). A call that
// must be answered is tried again while it isn't (a new pod's ztunnel may
// not have its certificate yet), up to 8 times; one that must not be is
// tried 3 times.
import http from 'k6/http';
import { sleep } from 'k6';
export const options = { iterations: 1, vus: 1 };
const rows = JSON.parse(open(`/scripts/${__ENV.ROWS}`));
export default function () {
  for (const r of rows) {
    let res, got, tries = 0, answered = 0;
    for (;;) {
      tries++;
      res = http.get(r.url, { timeout: '5s', responseType: 'text' });
      const body = String(res.body || '');
      got = res.status === 0 ? 'none' : (res.status === 403 && body.includes('RBAC: access denied') ? 'deny' : 'allow');
      if (got !== 'none') answered++;
      if (r.want === 'none' ? tries >= 3 : (got !== 'none' || tries >= 8)) break;
      sleep(3);
    }
    const body = String(res.body || '').slice(0, 80).replace(/\s+/g, ' ');
    console.log(`RESULT ${r.id} got=${got} status=${res.status} tries=${tries} answered=${answered} error=${(res.error || '').replace(/\s+/g, '_')} body=${body}`);
  }
}
JS
  for f in "$DIR"/rows-*.json; do
    caller=$(basename "$f" .json); caller=${caller#rows-}
    name="egress-check-$caller"; name=${name:0:63}
    labels="egress-check=probe"
    if [ "$caller" = unmeshed ]; then sa=default; labels="$labels,istio.io/dataplane-mode=none"; else sa=$caller; fi
    kubectl -n money-out create configmap egress-check --from-file=egress.js="$DIR/egress.js" --from-file="$(basename "$f")=$f" \
      --dry-run=client -o yaml | kubectl apply -f - >/dev/null
    K6_SA=$sa K6_LABELS=$labels k6_pod money-out "$name" egress-check egress.js "ROWS=$(basename "$f")" > "$DIR/out-$caller.txt" 2>&1
    code=$?
    kubectl -n money-out delete configmap egress-check --ignore-not-found >/dev/null 2>&1
    [ "$code" = 0 ] || { echo "FAIL k6 as money-out/$sa: exit $code"; sed 's/^/     /' "$DIR/out-$caller.txt" | tail -20; fail=1; }
    python3 - "$f" "$DIR/out-$caller.txt" <<'PY' || fail=1
import json, re, sys
rows = json.load(open(sys.argv[1]))
res = {}
for line in open(sys.argv[2], errors="replace"):
    m = re.search(r'RESULT (\d+) got=(\S+) status=(\d+) tries=(\d+) answered=(\d+) error=(\S*) body=(.*?)(?:\\?" source=console)?\s*$', line.rstrip())
    if m:
        res[int(m.group(1))] = m.groups()[1:]
want_text = {"allow": "the bank's answer, through the egress gateway", "deny": "403 RBAC: access denied",
             "none": "never answered"}
bad = 0
for r in rows:
    g = res.get(r["id"])
    if not g:
        print(f"FAIL {r['desc']}: no result"); bad = 1
        continue
    got, status, tries, answered, err, body = g
    if r["want"] == "none":
        ok = answered == "0"
        what = f"{tries} tries, {answered} answered ({err or 'status ' + status})"
    else:
        ok = got == r["want"]
        what = f"{got}: {status} {body[:60]}" + (f" (try {tries})" if tries != "1" else "")
    print(f"{'ok  ' if ok else 'FAIL'} {r['desc']}: {what}" + ("" if ok else f", want {want_text[r['want']]}"))
    bad |= not ok
sys.exit(bad)
PY
  done

  echo "== 4. the partner network in: the Gateway partner's NodePort"
  np=$(kubectl -n edge get service partner-istio -o jsonpath='{.spec.ports[?(@.port==80)].nodePort}')
  app=$(kubectl get nodes -l zone=app -o jsonpath='{.items[0].metadata.name}')
  app_ip=$(docker inspect -f '{{.NetworkSettings.Networks.kind.IPAddress}}' "$app")
  cat > "$DIR/nodeport.js" <<'JS'
import http from 'k6/http';
export const options = { iterations: 1 };
export default function () {
  for (const [name, url] of [['dmz', __ENV.DMZ], ['app', __ENV.APP]]) {
    const res = http.get(url, { timeout: '5s' });
    console.log(`RESULT ${name}=${res.status}`);
  }
}
JS
  out=$(k6_partner "$PARTNER_NET" "$DIR/nodeport.js" "DMZ=http://$dmz_ip:$np/healthz" "APP=http://$app_ip:$np/healthz")
  echo "$out" > "$DIR/nodeport.txt"
  dmz_code=$(grep -o 'RESULT dmz=[0-9]*' "$DIR/nodeport.txt" | sed 's/.*=//')
  app_code=$(grep -o 'RESULT app=[0-9]*' "$DIR/nodeport.txt" | sed 's/.*=//')
  check "from the partner network, the dmz node's NodePort $dmz_ip:$np answers (the Gateway's 404): ${dmz_code:-none}" '[ "$dmz_code" = 404 ]'
  check "from the partner network, the app node's $app_ip:$np doesn't: ${app_code:-none}" '[ "${app_code:-0}" = 0 ]'
fi

if [ "$fail" -ne 0 ]; then
  [ -z "${published:-}" ] || echo "     bank-sim-a publishes ${published}: on Docker Desktop a published container port answers every network, so the other nodes reach the banks there. The host ports are for the e2e suite only (APPS_OVERLAY=ci); a cluster without them (the local overlay) keeps the partner network closed."
  kubectl -n edge logs deployment/egress --tail=40 2>/dev/null | sed 's/^/     egress waypoint: /'
  echo "egress: FAIL (logs: $DIR)"; exit 1
fi
echo "egress: OK (logs: $DIR)"
