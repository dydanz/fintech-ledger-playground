#!/usr/bin/env bash
# make k8s-smoke: the compose smokes against the kind cluster (plan task K1.4).
#   - iam-api through the `public` Gateway (its localhost port, read from
#     cloud-provider-kind's proxy container);
#   - ledger-api and ledger-console through kubectl port-forward on the
#     compose ports (8081, 8090): ledger-api has no route by design, and the
#     console answers only on its allowed hosts (see base/routes);
#   - the `ops` Gateway: /healthz reaches the console, anything else is
#     refused with host_not_allowed;
#   - SMOKE_RUNTIME=k8s for the helpers in scripts/lib/runtime.sh;
#   - with the Flux Kustomization observability on the cluster (K3.8), it
#     waits for it (OBS_WAIT, default 10m), and smoke-console then requires
#     the console's activity signals from Loki (SIGNALS_REQUIRED=1).
#   - then scripts/k8s/leader-once.sh (K3.9): one leader per job across two
#     replicas, and one takeover when the leader is killed (LEADER=0 skips).
# SMOKES selects the smokes (default: all five). Exits non-zero if any fails.
set -uo pipefail
cd "$(dirname "$0")/../.." || exit 1

CLUSTER=ledger
SMOKES="${SMOKES:-smoke smoke-ledger smoke-iam smoke-console smoke-fraud}"
export SMOKE_RUNTIME=k8s
LOGS=.local/k8s-smoke
mkdir -p "$LOGS"

ctx=$(kubectl config current-context)
[[ "$ctx" == "kind-$CLUSTER" ]] || { echo "FAIL kubectl context is $ctx, want kind-$CLUSTER"; exit 1; }

if kubectl -n flux-system get kustomization observability >/dev/null 2>&1; then
  kubectl -n flux-system wait --for=condition=Ready kustomization/observability --timeout="${OBS_WAIT:-10m}" >/dev/null ||
    { echo "FAIL Kustomization observability not Ready within ${OBS_WAIT:-10m}"; exit 1; }
  export SIGNALS_REQUIRED=1
  echo "ok   observability Ready: smoke-console requires the console's activity signals"
fi

gateway_url() { # namespace/name -> http://127.0.0.1:<published port of listener 80>
  local id port
  kubectl -n "${1%/*}" wait --for=condition=Programmed "gateway/${1#*/}" --timeout=120s >/dev/null || return 1
  for _ in $(seq 1 30); do
    id=$(docker ps -q --filter "label=io.x-k8s.cloud-provider-kind.gateway.name=$CLUSTER/$1" | head -1)
    [ -n "$id" ] && port=$(docker port "$id" 80/tcp 2>/dev/null | head -1 | sed 's/.*://') && [ -n "$port" ] && break
    sleep 2
  done
  [ -n "${port:-}" ] || return 1
  echo "http://127.0.0.1:$port"
}

pids=()
cleanup() { for p in "${pids[@]}"; do kill "$p" 2>/dev/null; done; }
trap cleanup EXIT
forward() { # service local:remote
  kubectl -n core port-forward "svc/$1" "$2" >"$LOGS/port-forward-$1.log" 2>&1 &
  pids+=($!)
}
wait_http() { # url
  for _ in $(seq 1 60); do curl -fsS -o /dev/null "$1" 2>/dev/null && return 0; sleep 1; done
  echo "FAIL $1 not answering"; return 1
}

PUBLIC=$(gateway_url edge/public) || { echo "FAIL Gateway edge/public has no address"; exit 1; }
OPS=$(gateway_url edge/ops) || { echo "FAIL Gateway edge/ops has no address"; exit 1; }
echo "ok   Gateway public at $PUBLIC, ops at $OPS"
forward ledger-api 8081:8081
forward ledger-console 8090:8090
wait_http "$PUBLIC/healthz" && wait_http http://127.0.0.1:8081/healthz && wait_http http://127.0.0.1:8090/healthz || exit 1
echo "ok   iam-api through Gateway public; ledger-api and ledger-console port-forwarded"

fail=0
code=$(curl -s -o /dev/null -w '%{http_code}' "$OPS/healthz")
if [[ "$code" == 200 ]]; then echo "ok   ledger-console /healthz through Gateway ops (200)"; else echo "FAIL ops /healthz: $code"; fail=1; fi
body=$(curl -s -w ' %{http_code}' "$OPS/console/api/me")
if [[ "$body" == *host_not_allowed*" 403" ]]; then echo "ok   ledger-console refuses Gateway ops's own host (403 host_not_allowed)"; else echo "FAIL ops host check: $body"; fail=1; fi

for s in $SMOKES; do
  echo "== $s"
  BASE_URL="$PUBLIC" AUTH_URL="$PUBLIC" IAM_URL="$PUBLIC" LEDGER_URL=http://127.0.0.1:8081 CONSOLE_URL=http://127.0.0.1:8090 \
    "scripts/$s.sh" >"$LOGS/$s.log" 2>&1
  rc=$?
  grep -E '^(ok|FAIL)' "$LOGS/$s.log" | tail -3
  grep -E 'NOT CHECKED' "$LOGS/$s.log"
  echo "$s: exit $rc, $(grep -c '^ok' "$LOGS/$s.log") ok lines (log: $LOGS/$s.log)"
  [ "$rc" -eq 0 ] || fail=1
done
if [ "${LEADER:-1}" != 0 ]; then
  echo "== leader-once"
  scripts/k8s/leader-once.sh >"$LOGS/leader-once.log" 2>&1
  rc=$?
  grep -vE '^leader-once: ' "$LOGS/leader-once.log" # short: the leaders and takeovers are the evidence
  echo "leader-once: exit $rc (log: $LOGS/leader-once.log)"
  # A pass is exit 0 AND its last verdict line: a crash can exit 0 (seen on
  # macOS's bash 3.2, where a set -u error inside the EXIT trap lost the code).
  if [ "$rc" -ne 0 ] || ! grep -qx 'leader-once: OK' "$LOGS/leader-once.log"; then
    echo "FAIL leader-once didn't end with 'leader-once: OK'"; fail=1
  fi
fi
if [ "$fail" -ne 0 ]; then echo "k8s-smoke: FAIL"; exit 1; fi
echo "k8s-smoke: OK"
