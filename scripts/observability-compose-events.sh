#!/usr/bin/env bash
# The compose side of the event-set comparison (platform task K3.8, step 2):
# a fresh default stack (its own project), scripts/check-alerts.sh, the five
# smokes, then the (service, event, level) set since the stack started
# (scripts/observability-events.sh) into OUT. The kind side runs the same
# sequence in nightly-local (scripts/k8s/observability-check.sh, then
# make k8s-smoke); scripts/observability-events-diff.py compares the two.
#   IMAGES=local (default): the images `make images` built;
#   IMAGES=main: GHCR's main images, tagged under compose's names, so both
#   stacks run the same build (kind follows GHCR's main, K3.5).
# The stack is removed at the end, volumes included (-p pinned).
#   usage: [IMAGES=main] [COMPOSE_PROJECT_NAME=evcompose] scripts/observability-compose-events.sh OUT
set -uo pipefail
cd "$(dirname "$0")/.." || exit 1
OUT=${1:?usage: observability-compose-events.sh OUT}
export COMPOSE_PROJECT_NAME="${COMPOSE_PROJECT_NAME:-evcompose}"
P=$COMPOSE_PROJECT_NAME
LOGS=.local/observability-compose
mkdir -p "$LOGS" "$(dirname "$OUT")"
[ -f .env ] || cp .env.example .env
# Without .env's values the defaults are compose's (.env.example's).
cleanup() { docker compose -p "$P" down -v --remove-orphans >/dev/null 2>&1; }
trap cleanup EXIT

if [ "${IMAGES:-local}" = main ]; then
  # compose image -> GHCR name, as in scripts/k8s/kind-load.sh
  while read -r local name; do
    docker pull -q "ghcr.io/dydanz/$name:main" >/dev/null || { echo "FAIL pull ghcr.io/dydanz/$name:main"; exit 1; }
    docker tag "ghcr.io/dydanz/$name:main" "$local"
    echo "ok   ghcr.io/dydanz/$name:main@$(docker image inspect "ghcr.io/dydanz/$name:main" --format '{{index .RepoDigests 0}}' | sed 's/.*@//' | cut -c1-19)… -> $local"
  done <<'EOF'
fintech-ledger:local iam-api
ledger-api:local ledger-api
ledger-worker:local ledger-worker
fraud-engine:local fraud-engine
ledger-console:local ledger-console
ledger-migrations:local ledger-migrations
EOF
fi

SINCE=$(date +%s)
echo "== docker compose -p $P up (default profile)"
docker compose -p "$P" up -d --no-build --wait iam-api ledger-api ledger-worker fraud-engine ledger-console loki alloy grafana \
  >"$LOGS/up.log" 2>&1 || { tail -40 "$LOGS/up.log"; echo "FAIL compose up"; exit 1; }
echo "ok   stack up ($(( $(date +%s) - SINCE ))s)"
scripts/grafana-reload.sh >/dev/null

fail=0
echo "== check-alerts"
scripts/check-alerts.sh >"$LOGS/check-alerts.log" 2>&1 || fail=1
grep -E '^(ok|FAIL)|all alert checks passed' "$LOGS/check-alerts.log" | sed 's/^/   /'
for s in smoke smoke-ledger smoke-iam smoke-console smoke-fraud; do
  echo "== $s"
  "scripts/$s.sh" >"$LOGS/$s.log" 2>&1
  rc=$?
  grep -E '^(ok|FAIL)' "$LOGS/$s.log" | tail -2 | sed 's/^/   /'
  echo "$s: exit $rc, $(grep -c '^ok' "$LOGS/$s.log") ok lines"
  [ "$rc" -eq 0 ] || fail=1
done
# Alloy ships within seconds; give the last lines time to land.
sleep 15
SINCE=$SINCE LOKI_URL=http://localhost:3100 scripts/observability-events.sh >"$OUT" || { echo "FAIL reading the event set from Loki"; exit 1; }
echo "ok   $(( $(wc -l <"$OUT") - 1 )) (service, event, level) triples in $OUT"
if [ "$fail" -ne 0 ]; then echo "compose-events: FAIL"; exit 1; fi
echo "compose-events: OK"
