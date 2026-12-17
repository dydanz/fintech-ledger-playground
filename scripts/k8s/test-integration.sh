#!/usr/bin/env bash
# make test-integration against the kind cluster's data stores (plan K3.2
# Step 1, TRD §16 R4), through the NodePorts the kind-cluster module maps to
# 127.0.0.1 on the data node (envs/local data_ports): Postgres 15432 (the
# CNPG primary), Redis 16379, Kafka 19094 (the broker's listener `host`, which
# advertises 127.0.0.1:19094). Not kubectl port-forward: it dies on the first
# connection the server resets, which the tests do on purpose. S3 stays the
# in-process fake (TEST_S3_ENDPOINT=fake, the default). Not compose's ports,
# so compose can run alongside. Log in .local/k8s-it/. Refuses any context but
# kind-ledger.
set -euo pipefail
cd "$(dirname "$0")/../.."
ctx=$(kubectl config current-context 2>/dev/null || true)
[[ "$ctx" == kind-ledger ]] || { echo "FAIL kubectl context is '$ctx', want kind-ledger (make k8s-up; export KUBECONFIG=$PWD/.local/kubeconfig)"; exit 1; }

dir=.local/k8s-it
mkdir -p "$dir"
for port in 15432 16379 19094; do
  (exec 3<>"/dev/tcp/127.0.0.1/$port") 2>/dev/null || { echo "FAIL nothing on 127.0.0.1:$port (make k8s-up maps it; the data stores Ready?)"; exit 1; }
done
echo "ok   127.0.0.1:15432 (ledger-pg-host), 16379 (redis-host), 19094 (Kafka listener host)"

SECONDS=0
rc=0
make test-integration \
  TEST_DATABASE_URL='postgres://auth:auth_dev_password@127.0.0.1:15432/auth?sslmode=disable' \
  TEST_REDIS_ADDR=127.0.0.1:16379 TEST_KAFKA_BROKERS=127.0.0.1:19094 \
  >"$dir/test-integration.log" 2>&1 || rc=$?
grep -E '^(ok|FAIL|---|panic)' "$dir/test-integration.log" | grep -v '^--- PASS' || true
if [ "$rc" -ne 0 ]; then
  # Each failure's block: the --- FAIL line and what follows it (t.Fatal
  # lines, or testing.go's "race detected"), and each race report, whose
  # stacks are the only record of a race (the log is otherwise only in the
  # artifact).
  echo "== the failures (first 300 lines)"
  awk '/^--- FAIL|^WARNING: DATA RACE|^panic:/{p=1} /^(ok|FAIL|PASS)([[:space:]]|$)/{p=0} p' "$dir/test-integration.log" | head -300 || true
fi
echo "make test-integration: exit $rc, ${SECONDS}s (log: $dir/test-integration.log)"
exit "$rc"
