#!/usr/bin/env bash
# IAM M3.4 load check (spec/2026-12-05 Development Plan - IAM.md, Task M3.4):
# `make load-iam`.
#
# The repo has no November figures for logins or for the user-facing ledger
# read, and this machine isn't the one the November runs used. So the check is
# an A/B on one machine, in one sitting: the same k6 scripts against
#   base  BASE_REF (default b9966d0, main before the IAM program: auth-api,
#         logins without the audit chain, /api/v1/ledger behind api.Auth), and
#   head  this checkout (iam-api, the chain lock, the guard).
# Each gets its own throwaway compose project (iamload-base, iamload-head) with
# only Postgres, Redis, the auth service and ledger-api, built from its own
# source, and is removed afterwards (down -v, pinned -p). base is built first,
# so the images tagged fintech-ledger:local and ledger-api:local end on head.
#
# Per version: iam-login.js (RATE 50/s, 2 min) and ledger-guarded.js (300/s,
# 2 min), each after a WARMUP run at the same rate. The pass bar is on the
# server-side p99 from the access log of the measured requests:
#   login        head <= base + 10 ms (the audit chain lock)
#   ledger read  head - base < 1 ms (the guard)
# Results: load-results/iam-<RUN>/{env.txt,report.md,base/,head/}.
#
# On macOS it runs itself under `caffeinate -i`. Run it on AC power with Low
# Power Mode off (env.txt records both), with nothing else heavy running.
set -uo pipefail
cd "$(dirname "$0")/../.." || exit 1
ROOT=$PWD

if [[ "$(uname)" == Darwin && -z "${IAM_CHECK_CAFFEINATED:-}" ]]; then
  IAM_CHECK_CAFFEINATED=1 exec caffeinate -i "$0" "$@"
fi

RUN="${RUN:-$(date +%s)}"
BASE_REF="${BASE_REF:-b9966d0}"
BASE_DIR="${BASE_DIR:-$ROOT/../$(basename "$ROOT")-iam-base}"
VERSIONS="${VERSIONS:-base head}"
LOGIN_RATE="${LOGIN_RATE:-50}"
LOGIN_DURATION="${LOGIN_DURATION:-2m}"
READ_RATE="${READ_RATE:-300}"
READ_DURATION="${READ_DURATION:-2m}"
WARMUP="${WARMUP:-20s}"
BUILD="${BUILD:-1}" # 0: use the images already tagged (one version per run; for hosts that can't docker build)
K6_IMAGE="${K6_IMAGE:-grafana/k6:1.3.0}"
OUT="load-results/iam-$RUN"
# Same settings for both stacks, whatever .env says.
export BCRYPT_COST=12 LOG_LEVEL=info

# Both versions tag the same images (fintech-ledger:local, ledger-api:local):
# without a build, base and head would run the same binary.
if [[ "$BUILD" == 0 && " $VERSIONS " == *" base "* && " $VERSIONS " == *" head "* ]]; then
  echo "BUILD=0 runs one version per run (VERSIONS=base or VERSIONS=head): both would use the same image" >&2
  exit 2
fi

mkdir -p "$OUT"
log() { echo "== $(date -u +%H:%M:%SZ) $*" | tee -a "$OUT/progress.txt"; }

# The stacks publish the default ports (8080, 8081, 5432, 6379): nothing else
# may hold them. This never stops your stack: it asks you to.
busy=$(docker ps --format '{{.Names}} {{.Ports}}' | grep -E '(:|\])(8080|8081|5432|6379)->' | awk '{print $1}')
if [[ -n "$busy" ]]; then
  echo "these containers hold ports the load stacks need (8080, 8081, 5432, 6379):" >&2
  echo "$busy" | sed 's/^/  /' >&2
  echo "stop them first, e.g. docker compose -p fintech-ledger stop" >&2
  exit 1
fi

{
  echo "run $RUN, $(date -u +%Y-%m-%dT%H:%M:%SZ)"
  echo "base $BASE_REF = $(git rev-parse "$BASE_REF" 2>/dev/null || echo '?')"
  echo "head $(git rev-parse HEAD)$(git diff --quiet HEAD -- . ':!load-results' || echo ' (uncommitted changes)')"
  echo "login ${LOGIN_RATE}/s for $LOGIN_DURATION; ledger read ${READ_RATE}/s for $READ_DURATION; warmup $WARMUP each; BCRYPT_COST=$BCRYPT_COST"
  echo "docker $(docker version --format '{{.Server.Version}}' 2>/dev/null), VM $(docker info --format '{{.NCPU}} CPUs, {{.MemTotal}} bytes' 2>/dev/null), k6 image $K6_IMAGE"
  echo "os $(uname -srm)"
  if [[ "$(uname)" == Darwin ]]; then
    echo "macOS $(sw_vers -productVersion 2>/dev/null), $(sysctl -n machdep.cpu.brand_string 2>/dev/null), $(sysctl -n hw.ncpu 2>/dev/null) cores, $(( $(sysctl -n hw.memsize 2>/dev/null || echo 0) / 1073741824 )) GiB"
    echo "power: $(pmset -g ps 2>/dev/null | head -1)"
    echo "low power mode: $(pmset -g 2>/dev/null | awk '/lowpowermode/ {print $2}')"
    echo "caffeinate: ${IAM_CHECK_CAFFEINATED:+yes (caffeinate -i)}"
  fi
} | tee "$OUT/env.txt"

if ! docker info >/dev/null 2>&1; then echo "docker isn't running" >&2; exit 1; fi

# The base source: a git worktree beside this checkout (never under /tmp).
if [[ " $VERSIONS " == *" base "* ]]; then
  if [[ -e "$BASE_DIR" ]]; then
    if [[ "$(git -C "$BASE_DIR" rev-parse --path-format=absolute --git-common-dir 2>/dev/null)" != "$(git rev-parse --path-format=absolute --git-common-dir)" ]]; then
      echo "$BASE_DIR exists and isn't a worktree of this repo: remove it or set BASE_DIR" >&2; exit 1
    fi
    git -C "$BASE_DIR" checkout -q --detach "$BASE_REF" || exit 1
  else
    git worktree add -q --detach "$BASE_DIR" "$BASE_REF" || exit 1
  fi
fi

P=
SRC=
dc() { (cd "$SRC" && docker compose -p "$P" "$@"); }
cleanup() { [[ -n "$P" ]] && { log "removing $P"; dc down -v --remove-orphans >/dev/null 2>&1; }; P=; }
trap 'cleanup; exit 130' INT TERM

# k6 in the stack's network, with the scripts from this checkout for both.
k6run() { # script rate duration phase [summary file]
  local summary=()
  [[ -n "${5:-}" ]] && summary=(--summary-export "/results/$5")
  docker run --rm --network "${P}_default" \
    -v "$ROOT/scripts/load:/scripts:ro" -v "$ROOT/$OUT/$V:/results" \
    -e AUTH_URL="http://$AUTH_SVC:8080" -e LEDGER_URL=http://ledger-api:8081 \
    -e RUN="$RUN" -e PHASE="$4" -e RATE="$2" -e DURATION="$3" \
    "$K6_IMAGE" run "${summary[@]+"${summary[@]}"}" "/scripts/$1"
}

wait_ready() { # url
  for _ in $(seq 1 120); do
    curl -fsS -o /dev/null --max-time 2 "$1" 2>/dev/null && return 0
    sleep 1
  done
  echo "not ready after 2 min: $1" >&2; return 1
}

status=0
for V in $VERSIONS; do
  case "$V" in
    base) SRC="$BASE_DIR" ;;
    head) SRC="$ROOT" ;;
    *) echo "unknown version $V (base or head)" >&2; exit 2 ;;
  esac
  P="iamload-$V"
  mkdir -p "$OUT/$V"; chmod a+rwx "$OUT/$V" # the k6 image runs as a non-root user
  if grep -q '^  iam-api:' "$SRC/docker-compose.yml"; then AUTH_SVC=iam-api; else AUTH_SVC=api; fi

  log "$V: $(git -C "$SRC" rev-parse --short HEAD), project $P, auth service $AUTH_SVC: building and starting"
  dc down -v --remove-orphans >/dev/null 2>&1
  if [[ "$BUILD" == 0 ]]; then build=--no-build; else build=--build; fi
  if ! dc up -d "$build" "$AUTH_SVC" ledger-api > "$OUT/$V/up.txt" 2>&1; then
    tail -30 "$OUT/$V/up.txt" >&2; cleanup; status=1; continue
  fi
  wait_ready http://127.0.0.1:8080/readyz && wait_ready http://127.0.0.1:8081/readyz || { cleanup; status=1; continue; }
  sleep 5 # let start-up work (catalog sync, jobs) settle

  log "$V: logins, warmup $WARMUP at ${LOGIN_RATE}/s"
  k6run iam-login.js "$LOGIN_RATE" "$WARMUP" warmup > "$OUT/$V/login-warmup.txt" 2>&1
  log "$V: logins, ${LOGIN_RATE}/s for $LOGIN_DURATION"
  since=$(date -u +%Y-%m-%dT%H:%M:%SZ)
  k6run iam-login.js "$LOGIN_RATE" "$LOGIN_DURATION" measure login-summary.json 2>&1 | tee "$OUT/$V/login-k6.txt"
  [[ ${PIPESTATUS[0]} -eq 0 ]] || status=1
  sleep 2
  dc logs --no-color --no-log-prefix --since "$since" "$AUTH_SVC" > "$OUT/$V/auth.log" 2>&1
  python3 -I scripts/load/iam-check-report.py server "$OUT/$V/auth.log" /api/v1/auth/login > "$OUT/$V/server-login.json"

  log "$V: ledger reads, warmup $WARMUP at ${READ_RATE}/s"
  k6run ledger-guarded.js "$READ_RATE" "$WARMUP" warmup > "$OUT/$V/read-warmup.txt" 2>&1
  log "$V: ledger reads, ${READ_RATE}/s for $READ_DURATION"
  since=$(date -u +%Y-%m-%dT%H:%M:%SZ)
  k6run ledger-guarded.js "$READ_RATE" "$READ_DURATION" measure read-summary.json 2>&1 | tee "$OUT/$V/read-k6.txt"
  [[ ${PIPESTATUS[0]} -eq 0 ]] || status=1
  sleep 2
  dc logs --no-color --no-log-prefix --since "$since" ledger-api > "$OUT/$V/ledger-api.log" 2>&1
  python3 -I scripts/load/iam-check-report.py server "$OUT/$V/ledger-api.log" /api/v1/ledger/account > "$OUT/$V/server-account.json"

  # The warn and error lines, for the report; the full logs are kept gzipped.
  for f in auth ledger-api; do
    grep -iE '"level":"(warn|error)"' "$OUT/$V/$f.log" | head -200 > "$OUT/$V/$f-errors.log"
    gzip -f "$OUT/$V/$f.log"
  done
  cleanup
done
trap - INT TERM

[[ " $VERSIONS " == *" base "* ]] && git worktree remove --force "$BASE_DIR" 2>/dev/null

{
  echo "# IAM M3.4 load check, run $RUN"
  echo
  sed 's/^/    /' "$OUT/env.txt"
  echo
  python3 -I scripts/load/iam-check-report.py compare "$OUT"
  echo
  echo "calibration (one login alone):"
  grep -ho 'calibration: [^"]*' "$OUT"/*/login-k6.txt 2>/dev/null | sed 's/^/  /'
} | tee "$OUT/report.md"
echo "results in $OUT/ (k6 exit status $status)"
exit "$status"
