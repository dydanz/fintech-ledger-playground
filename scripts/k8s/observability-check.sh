#!/usr/bin/env bash
# make k8s-observability-check (plan task K3.8, TRD §14): the logs,
# dashboards, alert rules and metrics on the kind cluster, from the same
# sources as compose (deploy/alloy, deploy/loki, deploy/grafana).
#   1. the Flux Kustomization observability and the HelmRelease
#      kube-prometheus-stack are Ready, and so are Loki, Grafana, Prometheus,
#      and an Alloy pod on every node;
#   2. Loki has the stream labels compose has (level, service), only
#      low-cardinality ones (no event, user_id, …), and lines from every
#      service running (the core five, and money-out's when it is enabled);
#   3. Prometheus scrapes the cluster (API server, kubelet,
#      kube-state-metrics, CoreDNS) and the platform's own metrics (Flux's
#      controllers, CloudNativePG's operator and ledger-pg): every target up;
#   4. scripts/check-alerts.sh against the cluster's Grafana and Loki
#      (port-forwards): the same rules as compose provisioned, every dashboard
#      query runs, alerts quiet on the fresh stack, then they trip on synthetic
#      lines. Run it before anything that could trip a rule (the smokes).
# Grafana's admin login is read from the cluster's Secret grafana-admin and
# passed to check-alerts in its environment, never printed.
# Run against .local/kubeconfig (make k8s-up); refuses any context but kind-ledger.
# shellcheck disable=SC2016  # check() evals its condition later
set -uo pipefail
cd "$(dirname "$0")/../.." || exit 1
NS=observability
WAIT="${WAIT:-10m}"
LOGS=.local/observability
mkdir -p "$LOGS"
ctx=$(kubectl config current-context 2>/dev/null || true)
[[ "$ctx" == kind-ledger ]] || { echo "FAIL kubectl context is '$ctx', want kind-ledger"; exit 1; }
fail=0
check() { if eval "$2"; then echo "ok   $1"; else echo "FAIL $1"; fail=1; fi; }

pids=()
cleanup() { for p in "${pids[@]}"; do kill "$p" 2>/dev/null; done; }
trap cleanup EXIT
forward() { # service local:remote
  kubectl -n "$NS" port-forward "svc/$1" "$2" >"$LOGS/port-forward-$1.log" 2>&1 &
  pids+=($!)
}
wait_http() { # url
  for _ in $(seq 1 60); do curl -fsS -o /dev/null "$1" 2>/dev/null && return 0; sleep 1; done
  return 1
}

echo "== 1. Ready"
SECONDS=0
until kubectl -n flux-system get kustomization observability >/dev/null 2>&1 || [ "$SECONDS" -gt 300 ]; do sleep 5; done
check "Kustomization observability Ready" \
  'kubectl -n flux-system wait --for=condition=Ready kustomization/observability --timeout="$WAIT" >/dev/null'
echo "   waited ${SECONDS}s"
check "HelmRelease kube-prometheus-stack Ready" \
  'kubectl -n "$NS" wait --for=condition=Ready helmrelease/kube-prometheus-stack --timeout=60s >/dev/null'
for w in statefulset/loki deployment/grafana deployment/kps-operator deployment/kps-kube-state-metrics statefulset/prometheus-kps daemonset/alloy; do
  check "$w rolled out" 'kubectl -n "$NS" rollout status "$w" --timeout=300s >/dev/null'
done
nodes=$(kubectl get nodes --no-headers | wc -l | tr -d ' ') # BSD wc pads with spaces
alloys=$(kubectl -n "$NS" get daemonset alloy -o jsonpath='{.status.numberReady}')
check "an Alloy pod Ready on each of the $nodes nodes ($alloys)" '[ "$alloys" = "$nodes" ]'

echo "== 2. Loki"
forward loki 13100:3100
forward grafana 13000:3000
forward kps-prometheus 19090:9090
LOKI=http://127.0.0.1:13100 GRAFANA=http://127.0.0.1:13000 PROM=http://127.0.0.1:19090
check "Loki ready" 'wait_http "$LOKI/ready"'
labels=$(curl -fsS "$LOKI/loki/api/v1/labels" | python3 -c 'import json, sys; print(" ".join(sorted(json.load(sys.stdin)["data"])))')
echo "   stream labels: $labels"
check "stream labels level and service, as on compose" '[[ " $labels " == *" level "* && " $labels " == *" service "* ]]'
# What the shared processing (deploy/alloy/process.alloy) may add, plus the
# discovery's namespace and container, and Loki's own service_name.
extra=$(tr ' ' '\n' <<<"$labels" | grep -vxE 'level|service|service_name|namespace|container' | tr '\n' ' ')
check "no other stream label (event, user_id, … stay in the line)${extra:+: $extra}" '[ -z "$extra" ]'
want=(iam-api ledger-api ledger-worker fraud-engine ledger-console)
money_out=$(kubectl -n flux-system get configmap flux-runtime-info -o jsonpath='{.data.money_out}' 2>/dev/null)
[ "${money_out:-enabled}" = enabled ] && want+=(money-out-middleware payout-adapter)
services=""
for _ in $(seq 1 24); do
  services=$(curl -fsS -G "$LOKI/loki/api/v1/label/service/values" --data-urlencode "start=$(( $(date +%s) - 3600 ))000000000" |
    python3 -c 'import json, sys; print(" ".join(sorted(json.load(sys.stdin).get("data") or [])))')
  missing=()
  for s in "${want[@]}"; do [[ " $services " == *" $s "* ]] || missing+=("$s"); done
  [ "${#missing[@]}" -eq 0 ] && break
  sleep 5
done
echo "   services in Loki: $services"
check "lines from ${want[*]}${missing[*]:+ (missing: ${missing[*]})}" '[ "${#missing[@]}" -eq 0 ]'

echo "== 3. Prometheus"
check "Prometheus ready" 'wait_http "$PROM/-/ready"'
targets=""
for _ in $(seq 1 24); do
  targets=$(curl -fsS -G "$PROM/api/v1/query" --data-urlencode 'query=min by (job) (up)' |
    python3 -c 'import json, sys
for r in sorted(json.load(sys.stdin)["data"]["result"], key=lambda r: r["metric"].get("job", "")):
    print(r["metric"].get("job", "?"), r["value"][1])')
  for j in apiserver kubelet kube-state-metrics coredns observability/flux observability/cnpg-operator observability/cnpg-ledger-pg; do
    grep -qx "$j 1" <<<"$targets" || continue 2
  done
  break
done
while read -r line; do echo "   up $line"; done <<<"$targets"
for j in apiserver kubelet kube-state-metrics coredns observability/flux observability/cnpg-operator observability/cnpg-ledger-pg; do
  check "Prometheus scrapes $j (up 1)" 'grep -qx "$j 1" <<<"$targets"'
done
down=$(awk '$2 != 1 {print $1}' <<<"$targets" | tr '\n' ' ')
check "every target up${down:+ (down: $down)}" '[ -z "$down" ]'

echo "== 4. Alert rules and dashboard queries (scripts/check-alerts.sh)"
rules=$(grep -cE '^[[:space:]]+- uid: ' deploy/grafana/provisioning/alerting/ledger.yaml)
echo "   $rules rules in deploy/grafana/provisioning/alerting/ledger.yaml (what compose provisions)"
user=$(kubectl -n "$NS" get secret grafana-admin -o jsonpath='{.data.GF_SECURITY_ADMIN_USER}' | base64 -d)
pass=$(kubectl -n "$NS" get secret grafana-admin -o jsonpath='{.data.GF_SECURITY_ADMIN_PASSWORD}' | base64 -d)
provisioned=$(curl -fsS -u "$user:$pass" "$GRAFANA/api/v1/provisioning/alert-rules" | python3 -c 'import json, sys; print(len(json.load(sys.stdin)))')
check "Grafana provisioned the same $rules rules ($provisioned)" '[ "$provisioned" = "$rules" ]'
GRAFANA_URL=$GRAFANA LOKI_URL=$LOKI GRAFANA_ADMIN_USER=$user GRAFANA_ADMIN_PASSWORD=$pass \
  scripts/check-alerts.sh >"$LOGS/check-alerts.log" 2>&1
rc=$?
grep -E '^(ok|FAIL)|all alert checks passed' "$LOGS/check-alerts.log" | sed 's/^/   /'
check "check-alerts against the cluster (exit $rc)" '[ "$rc" -eq 0 ]'
unset user pass

if [ "$fail" -ne 0 ]; then echo "observability-check: FAIL"; exit 1; fi
echo "observability-check: OK"
