#!/usr/bin/env bash
# IAM M3.4 load check (spec/2026-12-05 Development Plan - IAM.md Task M3.4):
# measures logins and the guarded ledger read on two builds, one after the
# other on the same machine, and compares them:
#
#   base  BASE_REF (default b9966d0, main just before IAM: auth-api, the
#         api.Auth middleware, no audit chain)
#   head  this checkout (iam-api, the guard, the audit chain lock)
#
# For each build it starts a throwaway compose project (iamload-base,
# iamload-head) with Postgres, Redis, the auth service and ledger-api, runs
# ledger-guarded.js then iam-login.js with k6 in that project's network, and
# removes the project (docker compose -p ... down -v). The default stack is
# never touched, but it must be stopped first: the projects publish the same
# ports.
#
# Pass bars (Task M3.4 Step 2):
#   logins:        head p99 <= base p99 + 10 ms (the audit chain lock)
#   guarded read:  head p99 - base p99 < 1 ms
#
# Run it on AC power with Low Power Mode off:
#   caffeinate -i ./scripts/load/iam-check.sh
# Knobs: LOGIN_RATE (50), READ_RATE (300), DURATION (2m), USERS (50), BASE_REF,
# BUILD (--build; --no-build uses images already tagged for each build).
# Results: load-results/iam-<RUN>/ (k6 output, summaries, report.txt).
set -euo pipefail
ROOT=$(cd "$(dirname "$0")/../.." && pwd)
cd "$ROOT"

BASE_REF=${BASE_REF:-b9966d0}
LOGIN_RATE=${LOGIN_RATE:-50}
READ_RATE=${READ_RATE:-300}
DURATION=${DURATION:-2m}
USERS=${USERS:-50}
RUN=${RUN:-$(date +%s)}
OUT="$ROOT/load-results/iam-$RUN"
SRC="$ROOT/load-results/iam-src-$(git rev-parse --short "$BASE_REF")"
K6_IMAGE=grafana/k6:1.3.0
BUILD=${BUILD:---build}
mkdir -p "$OUT"
chmod a+rwx "$OUT" # k6 runs as a non-root user and writes its summaries here

for port in 8080 8081 5432 6379; do
  if docker ps --format '{{.Names}} {{.Ports}}' | grep -E ":$port->" >/dev/null; then
    echo "port $port is in use by a running container:" >&2
    docker ps --format '  {{.Names}} {{.Ports}}' | grep -E ":$port->" >&2
    echo "stop that stack first (e.g. make down), then rerun" >&2
    exit 1
  fi
done

if [[ ! -d "$SRC" ]]; then
  git worktree add --detach "$SRC" "$BASE_REF" >/dev/null 2>&1
fi

# The same Postgres settings as make load-up.
export PG_SHARED_BUFFERS=1GB PG_MAX_WAL_SIZE=8GB PG_CHECKPOINT_TIMEOUT=15min PG_WAL_COMPRESSION=lz4

measure() { # label src
  local label=$1 src=$2 project="iamload-$1" auth
  if grep -qE '^  iam-api:' "$src/docker-compose.yml"; then auth=iam-api; else auth=api; fi
  local C=(docker compose -p "$project" --project-directory "$src" -f "$src/docker-compose.yml")
  echo "== $label: $(git -C "$src" rev-parse --short HEAD) ($auth), project $project"
  "${C[@]}" up -d "$BUILD" --wait "$auth" ledger-api >"$OUT/$label-up.txt" 2>&1 || { tail -20 "$OUT/$label-up.txt" >&2; return 1; }
  local k6=(docker run --rm --network "${project}_default" -v "$ROOT/scripts/load:/scripts:ro" -v "$OUT:/out"
    -e AUTH_URL="http://$auth:8080" -e LEDGER_URL=http://ledger-api:8081 -e USERS="$USERS" -e DURATION="$DURATION" "$K6_IMAGE" run --quiet)
  echo "   guarded read at $READ_RATE/s for $DURATION"
  "${k6[@]}" -e RATE="$READ_RATE" --summary-export "/out/$label-read.json" /scripts/ledger-guarded.js >"$OUT/$label-read.txt" 2>&1 ||
    echo "   (k6 reported a failed threshold; see $OUT/$label-read.txt)"
  sleep 10
  echo "   logins at $LOGIN_RATE/s for $DURATION"
  "${k6[@]}" -e RATE="$LOGIN_RATE" --summary-export "/out/$label-login.json" /scripts/iam-login.js >"$OUT/$label-login.txt" 2>&1 ||
    echo "   (k6 reported a failed threshold; see $OUT/$label-login.txt)"
  "${C[@]}" down -v >/dev/null 2>&1
}

# Whatever happens, leave no load project behind (each down pins -p).
cleanup() {
  for p in iamload-base iamload-head; do docker compose -p "$p" down -v >/dev/null 2>&1 || true; done
}
trap cleanup EXIT

{
  echo "run $RUN on $(uname -srm), $(docker info --format '{{.NCPU}} CPUs, {{.MemTotal}} bytes' 2>/dev/null) for Docker"
  echo "base $(git -C "$SRC" rev-parse --short HEAD) · head $(git rev-parse --short HEAD) · logins $LOGIN_RATE/s · reads $READ_RATE/s · $DURATION each · $USERS users"
} | tee "$OUT/env.txt"
measure base "$SRC"
measure head "$ROOT"

python3 - "$OUT" <<'PY' | tee "$OUT/report.txt"
import json, sys
out = sys.argv[1]
def stats(label, kind, scenario):
    m = json.load(open(f"{out}/{label}-{kind}.json"))["metrics"]
    d = m[f"http_req_duration{{scenario:{scenario}}}"]
    f = m[f"http_req_failed{{scenario:{scenario}}}"]
    return d, f.get("value", f.get("rate", 0))
ok = True
for kind, scenario, bar, what in (("read", "reads", 1.0, "head p99 - base p99 < 1 ms"),
                                  ("login", "logins", 10.0, "head p99 <= base p99 + 10 ms")):
    (b, bf), (h, hf) = stats("base", kind, scenario), stats("head", kind, scenario)
    delta = h["p(99)"] - b["p(99)"]
    passed = delta < bar if kind == "read" else delta <= bar
    ok &= passed and bf < 0.01 and hf < 0.01
    print(f"{kind}: {what}")
    for label, s, fr in (("base", b, bf), ("head", h, hf)):
        print(f"  {label}: med {s['med']:.2f} ms  p95 {s['p(95)']:.2f} ms  p99 {s['p(99)']:.2f} ms  max {s['max']:.2f} ms  failed {fr:.2%}")
    print(f"  delta p99 {delta:+.2f} ms -> {'PASS' if passed else 'FAIL'}")
print("all bars met" if ok else "a bar was not met")
PY
