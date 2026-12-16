#!/usr/bin/env bash
# make test-integration against the kind cluster's data stores (plan K3.2
# Step 1, TRD §16 R4): port-forwards to the CNPG primary (5432), Redis (6379)
# and the Kafka broker's `host` listener (9094, which advertises
# 127.0.0.1:9094), then the Makefile's defaults point the tests at them, as
# they do at compose's published ports. S3 stays the in-process fake
# (TEST_S3_ENDPOINT=fake, the default). Stop compose first if it publishes the
# same ports. Logs in .local/k8s-it/. Refuses any context but kind-ledger.
set -euo pipefail
cd "$(dirname "$0")/../.."
ctx=$(kubectl config current-context 2>/dev/null || true)
[[ "$ctx" == kind-ledger ]] || { echo "FAIL kubectl context is '$ctx', want kind-ledger (make k8s-up; export KUBECONFIG=$PWD/.local/kubeconfig)"; exit 1; }

dir=.local/k8s-it
mkdir -p "$dir"
pids=()
# shellcheck disable=SC2329 # run by the EXIT trap
cleanup() { for p in "${pids[@]}"; do kill "$p" 2>/dev/null || true; done; }
trap cleanup EXIT

forward() { # NAME TARGET PORT
  kubectl -n data port-forward "$2" "$3:$3" >"$dir/pf-$1.log" 2>&1 &
  pids+=("$!")
}
forward postgres svc/ledger-pg-rw 5432
forward redis svc/redis 6379
forward kafka pod/ledger-dual-role-0 9094

for port in 5432 6379 9094; do
  for _ in $(seq 1 30); do
    (exec 3<>"/dev/tcp/127.0.0.1/$port") 2>/dev/null && break
    sleep 1
  done
  (exec 3<>"/dev/tcp/127.0.0.1/$port") 2>/dev/null || { echo "FAIL port-forward to 127.0.0.1:$port"; cat "$dir"/pf-*.log; exit 1; }
done
echo "ok   port-forwards 5432 (ledger-pg-rw), 6379 (redis), 9094 (ledger-dual-role-0)"

SECONDS=0
rc=0
make test-integration >"$dir/test-integration.log" 2>&1 || rc=$?
grep -E '^(ok|FAIL|---|panic)' "$dir/test-integration.log" | grep -v '^--- PASS' || true
echo "make test-integration: exit $rc, ${SECONDS}s (log: $dir/test-integration.log)"
if grep -q 'lost connection to pod\|error forwarding port' "$dir"/pf-*.log; then
  echo "note: a port-forward reported a dropped connection:"; grep -h 'lost connection to pod\|error forwarding port' "$dir"/pf-*.log | head -5
fi
exit "$rc"
