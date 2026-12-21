#!/usr/bin/env bash
# The money-out component on a cluster Flux deployed (plan K3.6, TRD §8.4,
# §5.4; deploy/k8s/components/money-out). Three modes:
#
#   payouts (default), with the component on (make k8s-up):
#     1. the Kustomizations partners and apps-money-out are Ready, every
#        Deployment in money-out and partners is Available and every
#        ExternalSecret there is synced;
#     2. the Gateway partner: its Envoy container is the host in
#        BANK_C_CALLBACK_BASE_URL, and from namespace partners (where the banks
#        are) /callbacks/bank-c reaches bank-middleware-c (an empty ACK-1 is
#        refused by bank-middleware-c itself, 400 invalid_input) while any other
#        path is a 404 from the Gateway;
#     3. payouts at RATE/s for DURATION (1/s for 30 s) from
#        scripts/load/money-out.js in a k6 pod, through payout-adapter, from
#        2 accounts. fraud-engine's payout rule (compose defaults: 10 payouts
#        or 500 M IDR an hour per account) freezes them during the run, so
#        the core refuses the later debits: payout-adapter answers the core's
#        refusal and sends no command (stage REFUSED). k6 runs without its
#        thresholds (every payout 201), and each payout must end final: REFUSED
#        with account_frozen, after a fraud.decision freeze in fraud-engine's
#        log, or, read back with GET /transfers/{id} through a port-forward to
#        MOM, SUCCEEDED or FAILED with the core's acknowledgement, or
#        deferred: ROUTED, waiting for a rail window that opens before its
#        sla_deadline (O5.5: a high_value payout between 06:00 and 06:30 WIB
#        on a weekday waits for RTGS); at least one SUCCEEDED, none in
#        NEEDS_MANUAL_REVIEW. Prints the outcome by state,
#        bank middleware and rail.
#   off, after make k8s-up MONEY_OUT=0: Flux removes partners and
#     apps-money-out and their workloads; the namespaces stay, with only
#     their tenant's ServiceAccount deployer (platform/clusters/local/tenants,
#     K4.4); the money_out database
#     keeps every transfer of the payouts run, the CNPG Database and the five
#     money-out KafkaTopics stay, apps-core stays Ready.
#   on, after make k8s-up again: the component is back, Ready, and MOM serves
#     the transfers of the payouts run as they were.
#
# Run against .local/kubeconfig; refuses any context but kind-ledger. Logs and
# state between modes in .local/money-out-check/.
# shellcheck disable=SC2016,SC2034  # check() evals its condition, and the variables in it, later
set -uo pipefail
cd "$(dirname "$0")/../.." || exit 1
# ks_ns: each Kustomization's namespace (K4.4)
# shellcheck source=scripts/lib/flux-ns.sh
. scripts/lib/flux-ns.sh
# gateway_container: the Gateway partner's load balancer (K5.1)
# shellcheck source=scripts/lib/gateway.sh
. scripts/lib/gateway.sh
MODE=${1:-payouts}
CLUSTER=ledger
RATE=${RATE:-1}
DURATION=${DURATION:-30s}
WAIT_FINAL=${WAIT_FINAL:-300}   # seconds for every payout to become final
OPS_TOKEN=${OPS_TOKEN:-dev-ops-token}   # MOM_CLIENTS' dev caller (.env.example)
K6_IMAGE=grafana/k6:1.3.0@sha256:3ddc8b1a33a2c3d8edc6e99b6a762ae36cba08788463458f5e6a7703e14eb77d
K6_TIMEOUT=${K6_TIMEOUT:-600}  # seconds for a k6 pod to finish (setup may take 5 min)
dir=.local/money-out-check
mkdir -p "$dir"
ctx=$(kubectl config current-context 2>/dev/null || true)
[[ "$ctx" == "kind-$CLUSTER" ]] || { echo "FAIL kubectl context is '$ctx', want kind-$CLUSTER (make k8s-up; export KUBECONFIG=$PWD/.local/kubeconfig)"; exit 1; }
fail=0
ok() { echo "ok   $*"; }
bad() { echo "FAIL $*"; fail=1; }
check() { if eval "$2"; then ok "$1"; else bad "$1"; fi; }
ready() { kubectl -n "$(ks_ns "$1")" get kustomization "$1" -o jsonpath='{.status.conditions[?(@.type=="Ready")].status}' 2>/dev/null; }
gone() { ! kubectl get "$@" >/dev/null 2>&1; }
# What the component leaves in its namespaces once off: anything but the
# tenant (ServiceAccounts deployer and default, the Role and RoleBinding
# deployer) and what the cluster puts in every namespace: kube-root-ca.crt,
# and since K5.1 istiod's ConfigMaps labelled istio.io/config=true
# (istio-ca-root-cert, and the CRL one when a CRL is set).
leftovers() {
  { kubectl get pods,deployments,services,configmaps,externalsecrets,networkpolicies,httproutes,serviceaccounts \
      -n money-out -l 'istio.io/config!=true' -o name 2>/dev/null
    kubectl get pods,deployments,services,configmaps,externalsecrets,networkpolicies,serviceaccounts \
      -n partners -l 'istio.io/config!=true' -o name 2>/dev/null
  } | grep -vxE 'configmap/kube-root-ca\.crt|serviceaccount/(default|deployer)'
}
runtime_money_out() { kubectl -n flux-system get configmap flux-runtime-info -o jsonpath='{.data.money_out}' 2>/dev/null; }
psql_db() { # database, then psql args: the CNPG primary as the local superuser
  local db=$1 pod; shift
  pod=$(kubectl -n data get pod -l cnpg.io/cluster=ledger-pg,cnpg.io/instanceRole=primary -o name)
  kubectl -n data exec -i "$pod" -c postgres -- psql -X -v ON_ERROR_STOP=1 -tA -d "$db" "$@"
}
reconcile_flux() { # pick up flux-runtime-info now rather than at the next interval
  flux reconcile kustomization flux-system --with-source --timeout=5m >/dev/null 2>&1 || true
  kubectl -n flux-system annotate resourceset apps --overwrite "reconcile.fluxcd.io/requestedAt=$(python3 -c 'import datetime as d; print(d.datetime.now(d.timezone.utc).strftime("%Y-%m-%dT%H:%M:%S.%fZ"))')" >/dev/null 2>&1 || true
}
k6_pod() { # namespace name configmap script [KEY=VALUE...]: run k6 in a pod, print its output, return its exit code
  local ns=$1 name=$2 cm=$3 script=$4; shift 4
  local env='' kv
  for kv in "$@"; do env+="{\"name\":\"${kv%%=*}\",\"value\":\"${kv#*=}\"},"; done
  local overrides
  overrides=$(cat <<JSON
{"apiVersion":"v1","spec":{
  "automountServiceAccountToken":false,"enableServiceLinks":false,
  "securityContext":{"runAsNonRoot":true,"runAsUser":12345,"runAsGroup":12345,"seccompProfile":{"type":"RuntimeDefault"}},
  "containers":[{"name":"$name","image":"$K6_IMAGE","args":["run","--quiet","--no-color","/scripts/$script"],
    "env":[${env%,}],
    "volumeMounts":[{"name":"scripts","mountPath":"/scripts","readOnly":true},{"name":"tmp","mountPath":"/tmp"}],
    "resources":{"requests":{"cpu":"100m","memory":"64Mi"},"limits":{"cpu":"1","memory":"512Mi"}},
    "securityContext":{"allowPrivilegeEscalation":false,"readOnlyRootFilesystem":true,"capabilities":{"drop":["ALL"]}}}],
  "volumes":[{"name":"scripts","configMap":{"name":"$cm"}},{"name":"tmp","emptyDir":{"sizeLimit":"64Mi"}}]}}
JSON
)
  # Not `kubectl run -i`: attach starts after the container does, so a short
  # run's first lines (the gateway probe's console.log) can be lost. The pod
  # runs to the end, then its whole log is read.
  local phase="" code started
  kubectl -n "$ns" delete pod "$name" --ignore-not-found >/dev/null 2>&1
  # The label is the name the NetworkPolicies allow (K4.2: money-out-check-load
  # is a payments client; partners has no policies).
  kubectl -n "$ns" run "$name" --quiet --restart=Never --image="$K6_IMAGE" --labels="app.kubernetes.io/name=$name" --overrides="$overrides" >/dev/null || return 1
  started=$SECONDS
  until [ "$phase" = Succeeded ] || [ "$phase" = Failed ] || [ $((SECONDS - started)) -gt "$K6_TIMEOUT" ]; do
    sleep 2
    phase=$(kubectl -n "$ns" get pod "$name" -o jsonpath='{.status.phase}' 2>/dev/null)
  done
  kubectl -n "$ns" logs "$name" 2>&1
  code=$(kubectl -n "$ns" get pod "$name" -o jsonpath='{.status.containerStatuses[0].state.terminated.exitCode}' 2>/dev/null)
  [ -n "$code" ] || echo "k6 pod $name: phase '${phase:-unknown}' after $((SECONDS - started))s, no exit code"
  kubectl -n "$ns" delete pod "$name" --ignore-not-found --wait=false >/dev/null 2>&1
  return "${code:-1}"
}

payouts() {
  echo "== 1. the component is up"
  check "money_out is enabled in flux-runtime-info" '[ "$(runtime_money_out)" != disabled ]'
  for k in partners apps-money-out; do
    kubectl -n "$(ks_ns "$k")" wait --for=condition=Ready "kustomization/$k" --timeout=10m >/dev/null 2>&1
    check "Kustomization $k Ready" '[ "$(ready "$k")" = True ]'
  done
  for ns in partners money-out; do
    for d in $(kubectl -n "$ns" get deployments -o name); do
      check "$ns ${d#*/} Available" 'kubectl -n "$ns" wait --for=condition=Available "$d" --timeout=5m >/dev/null 2>&1'
    done
    total=$(kubectl -n "$ns" get externalsecrets -o name | wc -l | tr -d ' ') # BSD wc pads with spaces
    synced=$(kubectl -n "$ns" get externalsecrets -o jsonpath='{range .items[*]}{.status.conditions[?(@.type=="Ready")].reason}{"\n"}{end}' | grep -c '^SecretSynced$')
    check "$ns: $synced of $total ExternalSecrets synced" '[ "$total" -gt 0 ] && [ "$synced" = "$total" ]'
  done
  kubectl -n money-out get deployments -o wide > "$dir/deployments.txt" 2>&1
  kubectl -n partners get deployments -o wide >> "$dir/deployments.txt" 2>&1

  echo "== 2. the Gateway partner"
  kubectl -n edge wait --for=condition=Programmed gateway/partner --timeout=3m >/dev/null 2>&1
  url=$(kubectl -n money-out get configmap bank-middleware-c -o jsonpath='{.data.BANK_C_CALLBACK_BASE_URL}')
  host=${url#http://}; host=${host%%/*}
  name=$(gateway_container edge/partner)
  check "Gateway edge/partner's load balancer runs as container $name, the host of BANK_C_CALLBACK_BASE_URL ($url)" '[ -n "$name" ] && [ "$name" = "$host" ]'
  kubectl -n partners create configmap money-out-check-gateway --from-file=gateway.js=/dev/stdin --dry-run=client -o yaml <<'JS' | kubectl apply -f - >/dev/null
import http from 'k6/http';
export const options = { iterations: 1 };
export default function () {
  // ACK-1 with no body: bank-middleware-c answers it (invalid_input); a path
  // outside /callbacks/bank-c has no route.
  for (let i = 0; i < 30; i++) {
    const cb = http.post(`${__ENV.CALLBACK}/ack-1`, '', { headers: { 'Content-Type': 'application/json' } });
    const other = http.get(`${__ENV.ORIGIN}/healthz`);
    console.log(`RESULT callback=${cb.status} ${String(cb.body).slice(0, 120).replace(/\s+/g, ' ')} | other=${other.status} server=${other.headers['Server'] || ''}`);
    if (cb.status !== 0) return;
  }
}
JS
  out=$(k6_pod partners money-out-check-gateway money-out-check-gateway gateway.js "CALLBACK=$url" "ORIGIN=http://$host" 2>&1)
  echo "$out" > "$dir/gateway.txt"
  line=$(grep -o 'RESULT .*' "$dir/gateway.txt" | tail -1 | tr -d '"')
  echo "   $line"
  check "from namespace partners, the callback path reaches bank-middleware-c (400 invalid_input)" '[[ "$line" == *"callback=400 "*invalid_input* ]]'
  check "from namespace partners, any other path is the Gateway's 404" '[[ "$line" == *"other=404"* ]]'
  kubectl -n partners delete configmap money-out-check-gateway --ignore-not-found >/dev/null

  echo "== 3. payouts at ${RATE}/s for $DURATION (scripts/load/money-out.js), each to a final state"
  start=$(psql_db auth -c 'SELECT now()' | head -1)
  kubectl -n money-out create configmap money-out-check-load --from-file=money-out.js=scripts/load/money-out.js --dry-run=client -o yaml | kubectl apply -f - >/dev/null
  SECONDS=0
  k6_pod money-out money-out-check-load money-out-check-load money-out.js K6_NO_THRESHOLDS=true \
    "RATE=$RATE" "DURATION=$DURATION" ACCOUNTS=2 FUND=100000000000 "RUN=k8s-$(date +%s)" \
    AUTH_URL=http://iam-api.core.svc.cluster.local:8080 \
    LEDGER_URL=http://ledger-api.core.svc.cluster.local:8081 \
    PAYOUT_URL=http://payout-adapter.money-out.svc.cluster.local:8087 > "$dir/k6.txt" 2>&1
  k6=$?
  kubectl -n money-out delete configmap money-out-check-load --ignore-not-found >/dev/null
  grep -E 'checks|http_req_failed|http_reqs|iterations\.' "$dir/k6.txt" | sed 's/^/   /'
  iterations=$(sed -n 's/^ *iterations\.*: *\([0-9]*\) .*/\1/p' "$dir/k6.txt" | head -1)
  check "k6 exit $k6 (thresholds off: refusals are checked below), ${SECONDS}s" '[ "$k6" = 0 ]'
  payout_rows() { psql_db auth -F ' ' -c "SELECT transfer_id, stage, coalesce(refusal_code, '-') FROM payout.payouts WHERE created_at >= '$start' ORDER BY created_at"; }
  payout_rows > "$dir/payouts.txt"
  n=$(grep -c . "$dir/payouts.txt")
  check "$n payouts stored by payout-adapter, one per k6 request (${iterations:-?})" '[ "$n" -gt 0 ] && [ "$n" = "$iterations" ]'

  kubectl -n money-out port-forward svc/money-out-middleware 18085:8085 > "$dir/port-forward.log" 2>&1 &
  pf=$!
  trap 'kill $pf 2>/dev/null' EXIT
  for _ in $(seq 1 30); do curl -fsS -o /dev/null http://127.0.0.1:18085/healthz 2>/dev/null && break; sleep 1; done
  SECONDS=0
  while :; do
    # A DEBITING payout (the core answered 202) may still end either way.
    payout_rows > "$dir/payouts.txt"
    : > "$dir/transfers.jsonl"
    while read -r id stage code; do
      if [ "$stage" = REFUSED ]; then
        printf '{"refused":"%s"}\n' "$code" >> "$dir/transfers.jsonl"
        continue
      fi
      curl -fsS -H "Authorization: Bearer $OPS_TOKEN" "http://127.0.0.1:18085/transfers/$id" >> "$dir/transfers.jsonl" 2>/dev/null || echo '{}' >> "$dir/transfers.jsonl"
      echo >> "$dir/transfers.jsonl"
    done < "$dir/payouts.txt"
    open=$(python3 - "$dir/transfers.jsonl" <<'PY'
import json, sys
n = 0
for line in open(sys.argv[1]):
    if not line.strip():
        continue
    d = json.loads(line)
    t = d.get("transfer", {})
    if "refused" in d or (t.get("state") in ("SUCCEEDED", "FAILED") and t.get("core_ack") == "done"):
        continue
    r = t.get("routing") or {}
    c = r.get("cutoff") or {}
    if t.get("state") == "ROUTED" and not r.get("candidates") and c.get("wait") and c.get("opens_at"):
        continue  # deferred until a rail window opens (O5.5), checked below
    n += 1
print(n)
PY
)
    [ "$open" = 0 ] || [ "$SECONDS" -gt "$WAIT_FINAL" ] && break
    sleep 10
  done
  python3 - "$dir/transfers.jsonl" > "$dir/outcome.txt" <<'PY'
import collections, json, sys
by = collections.Counter()
states = collections.Counter()
for line in open(sys.argv[1]):
    if not line.strip():
        continue
    d = json.loads(line)
    if "refused" in d:  # the core refused the debit: payout-adapter sent no command
        by[("REFUSED (core)", "", "", "-", "-", d["refused"])] += 1
        states["REFUSED"] += 1
        continue
    t, a = d.get("transfer", {}), d.get("attempts", [])
    last = a[-1] if a else {}
    state, reason = t.get("state", "not found"), last.get("reason", "") or "-"
    r = t.get("routing") or {}
    c = r.get("cutoff") or {}
    if state == "ROUTED" and not r.get("candidates") and c.get("wait") and c.get("opens_at"):
        # O5.5: no route is open now, one opens in time for its deadline.
        state = "DEFERRED"
        reason = f"window opens {c['opens_at']}, sla_deadline {t.get('sla_deadline', '-')}"
    key = (state, t.get("core_ack", ""), t.get("service_class", ""),
           last.get("bank_middleware", "-"), last.get("rail", "-"), reason)
    by[key] += 1
    states[state] += 1
print("STATES " + " ".join(f"{k}={v}" for k, v in sorted(states.items())))
print(f"{'COUNT':>5}  {'STATE':<20} {'CORE_ACK':<8} {'CLASS':<11} {'BANK MIDDLEWARE':<18} {'RAIL':<9} LAST ATTEMPT REASON")
for k, v in sorted(by.items(), key=lambda kv: (-kv[1], kv[0])):
    print(f"{v:>5}  {k[0]:<20} {k[1]:<8} {k[2]:<11} {k[3]:<18} {k[4]:<9} {k[5]}")
PY
  sed 's/^/   /' "$dir/outcome.txt"
  states=$(head -1 "$dir/outcome.txt")
  check "every payout final (SUCCEEDED or FAILED) and acknowledged by the core, or deferred, within ${WAIT_FINAL}s (${SECONDS}s)" '[ "$open" = 0 ]'
  late=$(python3 - "$dir/transfers.jsonl" <<'PY'
from datetime import datetime
import json, re, sys
def at(v):  # Go's RFC 3339: nanoseconds, Z or an offset
    return datetime.fromisoformat(re.sub(r"(\.\d{6})\d+", r"\1", v).replace("Z", "+00:00"))
n = 0
for line in open(sys.argv[1]):
    if not line.strip():
        continue
    t = json.loads(line).get("transfer", {})
    c = (t.get("routing") or {}).get("cutoff") or {}
    if t.get("state") == "ROUTED" and c.get("wait") and c.get("opens_at"):
        if not t.get("sla_deadline") or at(c["opens_at"]) >= at(t["sla_deadline"]):
            n += 1
print(n)
PY
)
  deferred=$(grep -o 'DEFERRED=[0-9]*' <<<"$states" | cut -d= -f2)
  check "every deferred payout (${deferred:-0}) waits for a window that opens before its sla_deadline" '[ "$late" = 0 ]'
  check "at least one SUCCEEDED" '[[ "$states" == *SUCCEEDED=* ]]'
  check "none NEEDS_MANUAL_REVIEW" '[[ "$states" != *NEEDS_MANUAL_REVIEW* ]]'
  refused=$(awk '$2 == "REFUSED"' "$dir/payouts.txt" | grep -c .)
  frozen=$(awk '$2 == "REFUSED" && $3 == "account_frozen"' "$dir/payouts.txt" | grep -c .)
  kubectl -n core logs deployment/fraud-engine --since=30m 2>/dev/null | grep '"event":"fraud.decision"' > "$dir/fraud-decisions.jsonl"
  freezes=$(grep -c '"outcome":"success"' "$dir/fraud-decisions.jsonl")
  echo "   fraud.decision freezes in fraud-engine's log: $freezes ($(grep -o '"rule":"[a-z_]*"' "$dir/fraud-decisions.jsonl" | sort | uniq -c | tr -s ' \n' ' '))"
  check "every refused payout ($refused) is account_frozen ($frozen), after a fraud freeze ($freezes)" \
    '[ "$refused" = "$frozen" ] && { [ "$refused" = 0 ] || [ "$freezes" -gt 0 ]; }'
  # The transfers MOM has, for the off and on modes.
  awk '$2 != "REFUSED" { print $1 }' "$dir/payouts.txt" > "$dir/transfer-ids.txt"
  kill "$pf" 2>/dev/null; trap - EXIT
  psql_db money_out -c 'SELECT count(*) FROM transfers' > "$dir/money-out-transfers.txt"
  echo "   money_out.transfers: $(cat "$dir/money-out-transfers.txt") rows (kept for the off and on modes)"
}

off() {
  echo "== the component switched off (make k8s-up MONEY_OUT=0)"
  check "money_out is disabled in flux-runtime-info" '[ "$(runtime_money_out)" = disabled ]'
  reconcile_flux
  SECONDS=0
  until { gone -n partners kustomization partners && gone -n money-out kustomization apps-money-out &&
          [ -z "$(leftovers)" ]; } || [ "$SECONDS" -gt 600 ]; do sleep 5; done
  check "Kustomizations partners and apps-money-out deleted (${SECONDS}s)" 'gone -n partners kustomization partners && gone -n money-out kustomization apps-money-out'
  leftover=$(leftovers | xargs)
  check "nothing of the component left in money-out and partners${leftover:+: $leftover}" '[ -z "$leftover" ]'
  check "the tenants stay: namespaces money-out and partners with their deployer" \
    'kubectl -n money-out get serviceaccount deployer >/dev/null 2>&1 && kubectl -n partners get serviceaccount deployer >/dev/null 2>&1'
  check "apps-core still Ready" '[ "$(ready apps-core)" = True ]'
  check "CNPG Database money-out still there" 'kubectl -n data get database.postgresql.cnpg.io money-out >/dev/null 2>&1'
  before=$(cat "$dir/money-out-transfers.txt" 2>/dev/null)
  now=$(psql_db money_out -c 'SELECT count(*) FROM transfers' 2>/dev/null)
  check "money_out.transfers kept: $now rows (before: ${before:-unknown})" '[ -n "$before" ] && [ "$now" = "$before" ]'
  topics=$(kubectl -n data get kafkatopics -o name | grep -c 'money-out\.')
  check "the 5 money-out KafkaTopics still there ($topics)" '[ "$topics" = 5 ]'
}

on() {
  echo "== the component switched on again (make k8s-up)"
  check "money_out is enabled in flux-runtime-info" '[ "$(runtime_money_out)" != disabled ]'
  reconcile_flux
  SECONDS=0
  until kubectl -n money-out get kustomization apps-money-out >/dev/null 2>&1 || [ "$SECONDS" -gt 300 ]; do sleep 5; done
  kubectl -n partners wait --for=condition=Ready kustomization/partners --timeout=10m >/dev/null 2>&1
  kubectl -n money-out wait --for=condition=Ready kustomization/apps-money-out --timeout=10m >/dev/null 2>&1
  check "partners and apps-money-out Ready again (${SECONDS}s)" '[ "$(ready partners)" = True ] && [ "$(ready apps-money-out)" = True ]'
  kubectl -n money-out wait --for=condition=Available deployment --all --timeout=5m >/dev/null 2>&1
  kubectl -n money-out port-forward svc/money-out-middleware 18085:8085 > "$dir/port-forward.log" 2>&1 &
  pf=$!
  trap 'kill $pf 2>/dev/null' EXIT
  for _ in $(seq 1 30); do curl -fsS -o /dev/null http://127.0.0.1:18085/healthz 2>/dev/null && break; sleep 1; done
  same=0 moved=0 total=0
  while read -r id; do
    total=$((total + 1))
    got=$(curl -fsS -H "Authorization: Bearer $OPS_TOKEN" "http://127.0.0.1:18085/transfers/$id" 2>/dev/null |
      python3 -c 'import json,sys; t=json.load(sys.stdin)["transfer"]; print(t["state"])' 2>/dev/null)
    want=$(grep "\"$id\"" "$dir/transfers.jsonl" | python3 -c 'import json,sys; print(json.loads(sys.stdin.readline())["transfer"]["state"])' 2>/dev/null)
    if [ -n "$got" ] && [ "$got" = "$want" ]; then
      same=$((same + 1))
    elif [ "$want" = ROUTED ] && [[ "$got" =~ ^(ROUTED|DISPATCHING|ACCEPTED|PROCESSING|UNKNOWN|ATTEMPT_FAILED|SUCCEEDED|FAILED)$ ]]; then
      moved=$((moved + 1)) # deferred in payouts (O5.5): its window may have opened since
    fi
  done < "$dir/transfer-ids.txt"
  check "MOM serves the payouts run's $total transfers as before: $same the same, $moved deferred ones moved on" '[ "$total" -gt 0 ] && [ $((same + moved)) = "$total" ]'
  kill "$pf" 2>/dev/null; trap - EXIT
}

case "$MODE" in
  payouts) payouts ;;
  off) off ;;
  on) on ;;
  *) echo "usage: $0 [payouts|off|on]"; exit 2 ;;
esac
if [ "$fail" -ne 0 ]; then echo "money-out-check $MODE: FAIL"; exit 1; fi
echo "money-out-check $MODE: OK"
