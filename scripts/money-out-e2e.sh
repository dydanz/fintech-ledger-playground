#!/usr/bin/env bash
# make test-money-out-e2e: P§5's 16 scenarios (spec/2026-11-25 PROMPT-money-out.md §5)
# against the whole money-out stack, in its own compose project (deploy/e2e/money-out.yml):
# Kafka, both databases, ledger-api, payout-adapter, two money-out-middleware
# instances, the four bank middlewares and their simulators. Torn down after,
# volumes included, unless E2E_KEEP=1. Extra arguments go to `go test`
# (e.g. -run 'TestP5_0[1-4]').
set -euo pipefail
cd "$(dirname "$0")/.."
export COMPOSE_PROJECT_NAME="${E2E_PROJECT:-money-out-e2e}"
# Absolute: the tests run docker compose from their own package directory.
export COMPOSE_FILE="$PWD/docker-compose.yml:$PWD/deploy/e2e/money-out.yml"
export COMPOSE_PROFILES=money-out
services=(payout-adapter money-out-middleware money-out-middleware-2
  bank-middleware-a bank-middleware-b bank-middleware-c bank-middleware-d
  bank-sim-a bank-sim-b bank-sim-c bank-sim-d)

cleanup() {
  status=$?
  if [ "${E2E_KEEP:-}" != 1 ]; then
    docker compose down -v --remove-orphans >/dev/null 2>&1 || true
  fi
  exit "$status"
}
trap cleanup EXIT

docker compose up -d --build --wait "${services[@]}"
go test -tags e2e -count=1 -timeout 25m -v ./e2e/moneyout/ "$@"
