#!/usr/bin/env bash
# Orchestrator O1.5 baseline (spec/money-out/2026-12-10 Development Plan - MOM
# Orchestrator.md): `make load-money-out`.
#
# Runs scripts/load/money-out.js through payout-adapter once per scenario,
# on the running money-out stack (`make up-money-out`), with the routing mode
# it runs (MOM_ROUTING_MODE: active by default; the O1.5 baseline was v1, the
# end-of-O2 run shadow). Per scenario:
#   1. clear every simulator fault, then apply the scenario's fault
#      (scripts/load/money-out-faults.sh);
#   2. k6 at RATE/s for DURATION;
#   3. clear the faults, wait DRAIN for the transfers in flight to finish;
#   4. save MOM's GET /sla for the run's window and GET /routes/health.
# Scenarios (SCENARIOS, in order; default all four):
#   healthy   no fault
#   delay-a   bank A (BIFAST's first choice) answers transfers after 15 s
#   delay-c   bank C answers after 15 s (it gets BIFAST traffic only on failover)
#   5xx-a     bank A answers transfers 503
# and, for the O6.2 SLA report (each bank in turn slow and down):
#   delay-d   bank D answers after 15 s
#   down-a    bank A's simulator is stopped for the run (its bank middleware
#   down-c    can't reach the bank), then started again; likewise C and D
#   down-d
#   timeout-a bank A processes each transfer, then holds its answer 30 s, past
#   timeout-c the bank middleware's BMW_BANK_TIMEOUT: MOM sees UNKNOWN and its
#   timeout-d inquiries find the result (SLI-4 ambiguity); likewise C and D
# Results: load-results/money-out-<RUN>/{env.txt,progress.txt,report.md,<scenario>/}.
# report.md is built from the saved JSON only (money-out-baseline-report.py).
#
# On macOS it runs itself under `caffeinate -i`. The stack's own compose
# project is used as is (COMPOSE_PROJECT_NAME, default the directory's); this
# script never stops or removes it.
set -uo pipefail
cd "$(dirname "$0")/../.." || exit 1

if [[ "$(uname)" == Darwin && -z "${MO_BASELINE_CAFFEINATED:-}" ]]; then
  MO_BASELINE_CAFFEINATED=1 exec caffeinate -i "$0" "$@"
fi

RUN="${RUN:-$(date +%s)}"
SCENARIOS="${SCENARIOS:-healthy delay-a delay-c 5xx-a}"
RATE="${RATE:-5}"
DURATION="${DURATION:-10m}"
ACCOUNTS="${ACCOUNTS:-20}"
DRAIN="${DRAIN:-90}"
MOM_URL="${MOM_URL:-http://127.0.0.1:8085}"
PAYOUT_URL_HOST="${PAYOUT_URL_HOST:-http://127.0.0.1:8087}"
OPS_TOKEN="${OPS_TOKEN:-dev-ops-token}"
OUT="load-results/money-out-$RUN"
FAULTS=./scripts/load/money-out-faults.sh

mkdir -p "$OUT"
log() { echo "== $(date -u +%H:%M:%SZ) $*" | tee -a "$OUT/progress.txt"; }
die() { log "FAIL $*"; exit 1; }

for u in "$MOM_URL/readyz" "$PAYOUT_URL_HOST/readyz"; do
  curl -fsS -o /dev/null "$u" || die "$u not ready: start the stack with make up-money-out"
done
curl -fsS -o /dev/null -H "Authorization: Bearer $OPS_TOKEN" "$MOM_URL/sla" ||
  die "GET /sla refused: is money-out-middleware at O1.4 or later, and OPS_TOKEN an MOM_CLIENTS token?"

{
  echo "run: $RUN"
  echo "commit: $(git rev-parse --short HEAD) ($(git status --porcelain | wc -l | tr -d ' ') local changes)"
  echo "host: $(uname -srm)"
  echo "docker: $(docker info --format '{{.NCPU}} CPUs, {{.MemTotal}} bytes, server {{.ServerVersion}}' 2>/dev/null)"
  [[ "$(uname)" == Darwin ]] && echo "power: $(pmset -g batt 2>/dev/null | head -1); low power mode: $(pmset -g 2>/dev/null | awk '/lowpowermode/ {print $2}')"
  echo "scenarios: $SCENARIOS"
  echo "rate: $RATE/s, duration: $DURATION, accounts: $ACCOUNTS, drain: ${DRAIN}s"
  echo "started: $(date -u +%FT%TZ) ($(TZ=Asia/Jakarta date +'%a %H:%M') WIB: SKNBI/RTGS windows decide high_value)"
} > "$OUT/env.txt"
cat "$OUT/env.txt"

trap 'docker compose start bank-sim-a bank-sim-c bank-sim-d >/dev/null 2>&1; $FAULTS clear >/dev/null 2>&1' EXIT

for s in $SCENARIOS; do
  dir="$OUT/$s"
  mkdir -p "$dir"
  $FAULTS clear >> "$dir/faults.txt" || die "$s: clearing faults"
  case "$s" in
    healthy) ;;
    delay-a) $FAULTS apply a delay 15000 >> "$dir/faults.txt" || die "$s: fault" ;;
    delay-c) $FAULTS apply c delay 15000 >> "$dir/faults.txt" || die "$s: fault" ;;
    5xx-a) $FAULTS apply a 5xx >> "$dir/faults.txt" || die "$s: fault" ;;
    delay-d) $FAULTS apply d delay 15000 >> "$dir/faults.txt" || die "$s: fault" ;;
    timeout-a | timeout-c | timeout-d) $FAULTS apply "${s#timeout-}" timeout >> "$dir/faults.txt" || die "$s: fault" ;;
    down-a | down-c | down-d)
      docker compose stop "bank-sim-${s#down-}" >> "$dir/faults.txt" 2>&1 || die "$s: stopping bank-sim-${s#down-}"
      echo "$(date -u +%H:%M:%SZ) bank ${s#down-}: simulator stopped" >> "$dir/faults.txt" ;;
    *) die "unknown scenario $s" ;;
  esac
  from=$(date -u +%FT%TZ)
  log "$s: k6 at $RATE/s for $DURATION (from $from)"
  docker compose --profile load run --rm -e RATE="$RATE" -e DURATION="$DURATION" -e ACCOUNTS="$ACCOUNTS" -e RUN="$RUN-$s" \
    k6 run --quiet /scripts/money-out.js > "$dir/k6.txt" 2>&1
  k6status=$?
  echo "$k6status" > "$dir/k6-exit.txt"
  if [[ "$s" == down-* ]]; then
    docker compose start "bank-sim-${s#down-}" >> "$dir/faults.txt" 2>&1 &&
      docker compose up -d --no-build --wait "bank-sim-${s#down-}" >> "$dir/faults.txt" 2>&1 || die "$s: starting bank-sim-${s#down-}"
    echo "$(date -u +%H:%M:%SZ) bank ${s#down-}: simulator started" >> "$dir/faults.txt"
  fi
  $FAULTS clear >> "$dir/faults.txt"
  log "$s: k6 exit $k6status; draining ${DRAIN}s"
  sleep "$DRAIN"
  to=$(date -u +%FT%TZ)
  curl -fsS -H "Authorization: Bearer $OPS_TOKEN" "$MOM_URL/sla?from=$from&to=$to" > "$dir/sla.json" || die "$s: GET /sla"
  curl -fsS -H "Authorization: Bearer $OPS_TOKEN" "$MOM_URL/routes/health" > "$dir/routes-health.json" || die "$s: GET /routes/health"
  echo "{\"scenario\": \"$s\", \"from\": \"$from\", \"to\": \"$to\", \"k6_exit\": $k6status}" > "$dir/window.json"
  log "$s: saved /sla [$from, $to) and /routes/health"
done

python3 scripts/load/money-out-baseline-report.py "$OUT" > "$OUT/report.md" || die "report"
log "done: $OUT/report.md"
