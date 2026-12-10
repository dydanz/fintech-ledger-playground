#!/usr/bin/env bash
# Simulator faults for the money-out load (orchestrator O1.5), through each
# bank simulator's /_sim/faults (internal/banksim/README.md):
#
#   money-out-faults.sh apply <a|b|c|d> delay [ms]   every transfer call waits ms (default 15000), then answers
#   money-out-faults.sh apply <a|b|c|d> 5xx          every transfer call answers 503, not processed
#   money-out-faults.sh apply <a|b|c|d> timeout      every transfer call is processed, then held 30 s:
#                                                    past BMW_BANK_TIMEOUT (20 s), so MOM sees UNKNOWN
#   money-out-faults.sh clear                        remove every fault on every simulator
#   money-out-faults.sh cycle <a|b|c|d> [seconds]    delay, then 5xx, then timeout on one bank, each
#                                                    for seconds (default 120), then clear
#
# The fault applies to the bank's transfer step (A, B: transfer; C: initiate;
# D: remit-single). Simulator URLs: SIM_A_URL .. SIM_D_URL (default the
# compose ports 127.0.0.1:8191 .. 8194).
set -euo pipefail

declare -A URL=([a]="${SIM_A_URL:-http://127.0.0.1:8191}" [b]="${SIM_B_URL:-http://127.0.0.1:8192}"
  [c]="${SIM_C_URL:-http://127.0.0.1:8193}" [d]="${SIM_D_URL:-http://127.0.0.1:8194}")
declare -A STEP=([a]=transfer [b]=transfer [c]=initiate [d]=remit-single)
TIMES=1000000 # "every call" for the length of a run

usage() { sed -n '2,17p' "$0" >&2; exit 2; }

bank() {
  [[ -n "${URL[${1:-}]:-}" ]] || { echo "unknown bank '${1:-}': a, b, c or d" >&2; exit 2; }
}

post() { # bank json
  local code
  code=$(curl -sS -o /dev/null -w '%{http_code}' -X POST -H 'Content-Type: application/json' -d "$2" "${URL[$1]}/_sim/faults")
  [[ "$code" == 201 ]] || { echo "fault on bank $1: HTTP $code" >&2; exit 1; }
  echo "$(date -u +%H:%M:%SZ) bank $1: $2"
}

apply() { # bank kind [ms]
  bank "$1"
  local m="{\"step\": \"${STEP[$1]}\"}"
  case "${2:-}" in
    delay) post "$1" "{\"match\": $m, \"action\": \"delay\", \"delay_ms\": ${3:-15000}, \"times\": $TIMES}" ;;
    5xx) post "$1" "{\"match\": $m, \"action\": \"status\", \"http_status\": 503, \"times\": $TIMES}" ;;
    timeout) post "$1" "{\"match\": $m, \"action\": \"timeout\", \"delay_ms\": 30000, \"times\": $TIMES}" ;;
    *) usage ;;
  esac
}

clear_all() {
  for b in a b c d; do
    curl -sS -o /dev/null -X DELETE "${URL[$b]}/_sim/faults" || { echo "clear bank $b failed" >&2; exit 1; }
  done
  echo "$(date -u +%H:%M:%SZ) faults cleared on a, b, c, d"
}

case "${1:-}" in
  apply) shift; apply "$@" ;;
  clear) clear_all ;;
  cycle)
    bank "${2:-}"
    trap clear_all EXIT
    for kind in delay 5xx timeout; do
      apply "$2" "$kind"
      sleep "${3:-120}"
      clear_all
    done
    trap - EXIT
    ;;
  *) usage ;;
esac
