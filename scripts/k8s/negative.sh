#!/usr/bin/env bash
# make k8s-negative (TRD §11.6, plan task K4.3): the zones' negative tests on
# the kind cluster.
#   1. every in-cluster target is up (a ready endpoint behind its Service),
#      so a refused or timed-out connection means the policy, not a stopped
#      store; rows and targets of a zone that isn't deployed are left out
#      and named (money-out is off in kind-e2e core). A bank on the partner
#      network (K5.3; BANK_SIM_A in the Jobs) is a target when it answers
#      from the dmz node, the only one with a route to it. A zone is
#      deployed when its Flux Kustomization is in its namespace (K4.4: the
#      namespaces themselves are always there); edge is the platform's;
#   2. the control Job connects: the same probe from namespace default (no
#      NetworkPolicy) reaches kube-dns and the internet;
#   3. one Job per row of §11.6 (deploy/k8s/tests/negative), each passing
#      only when every connection is refused or times out;
#   4. the Gateway rows, from the host: public routes only to iam-api (a
#      ledger-api or ledger-console path gets iam-api's 404, where they would
#      answer 401), ops only to ledger-console, partner only to
#      bank-middleware-c's /callbacks/bank-c (any other path is the Gateway's
#      own 404; needs money-out).
# Run against .local/kubeconfig (make k8s-up); refuses any context but
# kind-ledger. Bash 3.2-safe (the Mac).
# shellcheck disable=SC2016  # check() evals its condition later
set -uo pipefail
cd "$(dirname "$0")/../.." || exit 1

CLUSTER=ledger
DIR=.local/k8s-negative
JOBS=deploy/k8s/tests/negative
mkdir -p "$DIR"
ctx=$(kubectl config current-context)
[[ "$ctx" == "kind-$CLUSTER" ]] || { echo "FAIL kubectl context is '$ctx', want kind-$CLUSTER"; exit 1; }

fail=0
check() { # description command
  if eval "$2"; then echo "ok   $1"; else echo "FAIL $1"; fail=1; fi
}
cleanup() { kubectl delete -k "$JOBS" --ignore-not-found --wait=false >/dev/null 2>&1; }
trap cleanup EXIT
cleanup
kubectl wait --for=delete pod -A -l app.kubernetes.io/part-of=negative-tests --timeout=60s >/dev/null 2>&1

# kubectl prints one JSON object per Job (not a List): gathered into a List.
kustomize build "$JOBS" | kubectl create --dry-run=client -o json -f - | python3 -c '
import json, sys
text, dec, items, i = sys.stdin.read(), json.JSONDecoder(), [], 0
while i < len(text):
    if text[i].isspace():
        i += 1
        continue
    obj, i = dec.raw_decode(text, i)
    items += obj["items"] if obj.get("kind") == "List" else [obj]
print(json.dumps({"apiVersion": "v1", "kind": "List", "items": items}))' > "$DIR/jobs.json" || { echo "FAIL render $JOBS"; exit 1; }

echo "== 1. the targets are up"
deployed() { # zone namespace: its Flux Kustomization is there (K4.4)
  case "$1" in
    edge|default) kubectl get namespace "$1" >/dev/null 2>&1 ;;
    *) [ -n "$(kubectl -n "$1" get kustomizations.kustomize.toolkit.fluxcd.io -o name 2>/dev/null)" ] ;;
  esac
}
# Each Job's TARGETS, kept when the target is an address or its Service has
# a ready endpoint, dropped (and named) when its namespace isn't there.
python3 - "$DIR/jobs.json" > "$DIR/targets.txt" <<'PY'
import json, sys
doc = json.load(open(sys.argv[1]))
for job in doc.get("items", [doc]):
    for e in job["spec"]["template"]["spec"]["containers"][0]["env"]:
        if e["name"] == "TARGETS":
            for t in e["value"].split():
                print(job["metadata"]["name"], job["metadata"]["namespace"], t)
PY
[ -s "$DIR/targets.txt" ] || { echo "FAIL no targets read from $JOBS"; exit 1; }
keep=""
seen=" "
while read -r job jobns t; do
  # A row from a zone that isn't deployed (money-out with MONEY_OUT=0).
  if ! deployed "$jobns"; then
    echo "skip $job: zone $jobns not deployed (no Flux Kustomization in it)"; continue
  fi
  host=${t%:*}
  if [ "$host" = BANK_SIM_A ]; then
    ip=$(kubectl -n flux-system get configmap flux-runtime-info -o jsonpath='{.data.bank_sim_a_ip}' 2>/dev/null)
    dmz=$(kubectl get nodes -l zone=dmz -o jsonpath='{.items[0].metadata.name}')
    if [ -z "$ip" ]; then
      echo "skip $job: $t (money-out not deployed: no bank_sim_a_ip)"; continue
    fi
    t="$ip:${t##*:}"
    case "$seen" in *" $t "*) ;; *) seen="$seen $t "
    check "bank-sim-a $t answers from the dmz node $dmz" \
      '[ "$(docker exec "$dmz" curl -s -m 5 -o /dev/null -w "%{http_code}" "http://$t/_sim/calls" 2>/dev/null)" = 200 ]' ;;
    esac
  fi
  case "$host" in
    *.svc.cluster.local)
      svc=${host%%.*}; rest=${host#*.}; ns=${rest%%.*}
      # money-out is optional (MONEY_OUT=0); the zones' own stores and
      # services must be there.
      if ! kubectl -n "$ns" get service "$svc" >/dev/null 2>&1; then
        case "$ns" in
          money-out) echo "skip $job: $t (money-out not deployed)"; continue ;;
          *) echo "FAIL $job: $t: no Service $ns/$svc"; fail=1; continue ;;
        esac
      fi
      case "$seen" in *" $t "*) ;; *) seen="$seen $t "
      check "$t has a ready endpoint" \
        'kubectl -n "$ns" get endpointslices -l "kubernetes.io/service-name=$svc" -o jsonpath="{range .items[*].endpoints[*]}{.conditions.ready}{\"\n\"}{end}" | grep -qx true' ;;
      esac
      ;;
  esac
  keep="$keep$job $t
"
done < "$DIR/targets.txt"
printf '%s' "$keep" > "$DIR/kept.txt"

# The Jobs with only the kept targets; a Job left with none isn't run.
python3 - "$DIR/jobs.json" "$DIR/kept.txt" > "$DIR/run.json" <<'PY'
import json, sys
doc = json.load(open(sys.argv[1]))
kept = {}
for line in open(sys.argv[2]):
    job, t = line.split()
    kept.setdefault(job, []).append(t)
items = []
for job in doc.get("items", [doc]):
    name = job["metadata"]["name"]
    if name not in kept:
        print(f"skip {name}: no target deployed", file=sys.stderr)
        continue
    for e in job["spec"]["template"]["spec"]["containers"][0]["env"]:
        if e["name"] == "TARGETS":
            e["value"] = " ".join(kept[name])
    items.append(job)
print(json.dumps({"apiVersion": "v1", "kind": "List", "items": items}))
PY
[ -s "$DIR/run.json" ] || { echo "FAIL the Jobs to run couldn't be written"; exit 1; }
[ "$fail" -eq 0 ] || { echo "negative: FAIL (a target isn't up: nothing to prove)"; exit 1; }

run_jobs() { # job names...: apply, wait, print each Job's output; 0 when all completed
  local j ns rc=0
  python3 -c 'import json,sys; d=json.load(open(sys.argv[1])); d["items"]=[i for i in d["items"] if i["metadata"]["name"] in sys.argv[2:]]; print(json.dumps(d))' \
    "$DIR/run.json" "$@" | kubectl apply -f - >/dev/null || return 1
  for j in "$@"; do
    ns=$(python3 -c 'import json,sys; print(next(i["metadata"]["namespace"] for i in json.load(open(sys.argv[1]))["items"] if i["metadata"]["name"]==sys.argv[2]))' "$DIR/run.json" "$j")
    for _ in $(seq 1 75); do
      [ -n "$(kubectl -n "$ns" get job "$j" -o jsonpath='{.status.succeeded}{.status.failed}')" ] && break
      sleep 2
    done
    echo "   $ns/$j: $(kubectl -n "$ns" get job "$j" -o jsonpath='{.metadata.annotations.negative\.ledger/row}')"
    kubectl -n "$ns" logs "job/$j" 2>&1 | tee "$DIR/$j.log" | sed 's/^/     /'
    echo "     image $(kubectl -n "$ns" get pods -l "job-name=$j" -o jsonpath='{.items[0].status.containerStatuses[0].imageID}' 2>/dev/null)"
    if [ "$(kubectl -n "$ns" get job "$j" -o jsonpath='{.status.succeeded}')" = 1 ]; then
      echo "ok   $j"
    else
      echo "FAIL $j"; kubectl -n "$ns" describe "job/$j" > "$DIR/$j.describe.txt" 2>&1; rc=1
    fi
  done
  return $rc
}

echo "== 2. control: the probe sees open paths"
run_jobs negative-control || { echo "negative: FAIL (the control didn't connect: the rows would prove nothing)"; exit 1; }

echo "== 3. the rows of TRD §11.6"
rows=$(python3 -c 'import json,sys; print(" ".join(i["metadata"]["name"] for i in json.load(open(sys.argv[1]))["items"] if i["metadata"]["name"]!="negative-control"))' "$DIR/run.json")
# shellcheck disable=SC2086 # one word per Job
run_jobs $rows || fail=1

echo "== 4. the Gateway rows (from the host)"
# gateway_url: scripts/lib/gateway.sh (K5.1: Istio's Gateways).
# shellcheck source=scripts/lib/gateway.sh
. scripts/lib/gateway.sh
backends() { # gateway name -> the sorted backend names of the HTTPRoutes attached to it
  kubectl get httproutes -A -o json | python3 -c '
import json, sys
gw = sys.argv[1]
names = set()
for r in json.load(sys.stdin)["items"]:
    if any(p["name"] == gw and p.get("namespace", r["metadata"]["namespace"]) == "edge" for p in r["spec"]["parentRefs"]):
        for rule in r["spec"].get("rules", []):
            names.update(b["name"] for b in rule.get("backendRefs", []))
print(" ".join(sorted(names)))' "$1"
}
code() { curl -s -o /dev/null -w '%{http_code}' -m 10 "$@"; }

check "Gateway public routes only to iam-api (routes: $(backends public))" '[ "$(backends public)" = iam-api ]'
check "Gateway ops routes only to ledger-console (routes: $(backends ops))" '[ "$(backends ops)" = ledger-console ]'
if PUBLIC=$(gateway_url edge/public); then
  c=$(code "$PUBLIC/api/v1/ledger/account")
  check "public: a ledger-api path is not routed to ledger-api (GET /api/v1/ledger/account: $c from iam-api, ledger-api answers 401)" '[ "$c" = 404 ]'
  c=$(code "$PUBLIC/console/api/ops/overview")
  check "public: a ledger-console path is not routed to ledger-console (GET /console/api/ops/overview: $c)" '[ "$c" = 404 ]'
else
  check "Gateway public has an address" false
fi
if kubectl -n money-out get service bank-middleware-c >/dev/null 2>&1; then
  check "Gateway partner routes only to bank-middleware-c (routes: $(backends partner))" '[ "$(backends partner)" = bank-middleware-c ]'
  if PARTNER=$(gateway_url edge/partner); then
    cb=$(code -X POST -H 'Content-Type: application/json' "$PARTNER/callbacks/bank-c/ack-1")
    other=$(code "$PARTNER/healthz")
    check "partner: /callbacks/bank-c reaches bank-middleware-c ($cb, its invalid_input)" '[ "$cb" = 400 ]'
    check "partner: another path is the Gateway's 404 (GET /healthz: $other; bank-middleware-c answers 200)" '[ "$other" = 404 ]'
  else
    check "Gateway partner has an address" false
  fi
else
  echo "skip Gateway partner rows: money-out not deployed"
fi

if [ "$fail" -ne 0 ]; then echo "negative: FAIL (logs: $DIR)"; exit 1; fi
echo "negative: OK (logs: $DIR)"
