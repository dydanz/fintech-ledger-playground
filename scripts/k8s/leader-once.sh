#!/usr/bin/env bash
# One leader per job across replicas (plan task K3.9, TRD §16 R1), run by
# `make k8s-smoke` after the smokes (LEADER=0 skips it), or alone:
# `scripts/k8s/leader-once.sh`.
#
# Every service on worker.Runner (internal/worker) runs its periodic jobs
# only on the replica that holds the job's session-level Postgres advisory
# lock, and logs `app.leader` with `state` `acquired` / `released`. For each
# of ledger-worker, iam-api, payout-adapter and money-out-middleware (the
# last two only while the money-out component is on), the script:
#   1. scales the Deployment to 2 replicas and waits STABLE seconds;
#   2. reads every pod's log: each job must have exactly one pod whose last
#      `app.leader` for it is `acquired`, and no job may change hands during
#      the wait (two leaders is what a transaction-mode pooler in front of
#      Postgres would give, §16 R1);
#   3. kills the pod leading the most jobs (SIGKILL: --grace-period=0
#      --force, so nothing is released by the process) and expects, for each
#      job it led, exactly one new `acquired` on another pod within TAKEOVER
#      seconds (default 10: worker.Runner's AcquireEvery of 5 s + 5 s), and
#      still one leader per job.
# Each pod's log is read with kubectl (pod names are not Loki labels), so the
# check needs no observability stack. While it runs, the Flux Kustomizations
# apps-core and apps-money-out (when present) are suspended so Flux doesn't
# scale the Deployments back halfway; on exit the replica counts are put back
# and Flux resumed. Logs in .local/k8s-leader/. Refuses any context but
# kind-ledger.
set -uo pipefail
cd "$(dirname "$0")/../.." || exit 1
# ks_ns: each Kustomization's namespace (K4.4)
# shellcheck source=scripts/lib/flux-ns.sh
. scripts/lib/flux-ns.sh

SERVICES="${SERVICES:-core/ledger-worker core/iam-api money-out/payout-adapter money-out/money-out-middleware}"
STABLE="${STABLE:-20}"
TAKEOVER="${TAKEOVER:-10}"
dir=.local/k8s-leader
rm -rf "$dir" && mkdir -p "$dir"

ctx=$(kubectl config current-context 2>/dev/null || true)
[[ "$ctx" == kind-ledger ]] || { echo "FAIL kubectl context is '$ctx', want kind-ledger"; exit 1; }
command -v jq >/dev/null || { echo "FAIL jq not found"; exit 1; }

# RFC 3339 with microseconds. Not date +%N: macOS's date has no %N.
now() { python3 -c 'import datetime as d; print(d.datetime.now(d.timezone.utc).strftime("%Y-%m-%dT%H:%M:%S.%fZ"))'; }

# pods NAMESPACE NAME: the Deployment's pods that are not being deleted.
pods() {
  # (kubectl's JSONPath has no negation: print the timestamp, keep those without)
  kubectl -n "$1" get pods -l "app.kubernetes.io/name=$2" \
    -o jsonpath='{range .items[*]}{.metadata.name}{" "}{.metadata.deletionTimestamp}{"\n"}{end}' |
    awk 'NF == 1 {print $1}'
}

# leaders NAMESPACE NAME SINCE [EXCLUDE]: reads each pod's log into $dir and
# prints, as JSON, the jobs' current leaders and the leadership changes since
# SINCE (RFC 3339).
leaders() {
  local ns=$1 name=$2 since=$3 exclude=${4:-} out="$dir/$2" p
  mkdir -p "$out"
  rm -f "$out"/*.log
  for p in $(pods "$ns" "$name"); do
    [ "$p" = "$exclude" ] && continue
    kubectl -n "$ns" logs "$p" -c "$name" >"$out/$p.log" 2>/dev/null || true
  done
  python3 - "$out" "$since" <<'PY'
import json, os, sys
from datetime import datetime

def ts(s):  # RFC 3339 with up to nanoseconds, as slog and date print it
    s = s.rstrip("Z")
    if "." in s:
        head, frac = s.split(".", 1)
        s = head + "." + frac[:6]
    return datetime.fromisoformat(s)

out, since = sys.argv[1], ts(sys.argv[2])
last, changes = {}, []
for f in sorted(os.listdir(out)):
    pod = f[:-4]
    for line in open(os.path.join(out, f), errors="replace"):
        try:
            e = json.loads(line)
        except ValueError:
            continue
        if e.get("event") != "app.leader" or e.get("state") not in ("acquired", "released"):
            continue
        job, t = e.get("job", "?"), ts(e["timestamp"])
        last[(pod, job)] = e["state"]
        if t >= since:
            changes.append({"pod": pod, "job": job, "state": e["state"], "at": e["timestamp"],
                            "after_s": round((t - since).total_seconds(), 3)})
jobs = sorted({j for _, j in last})
print(json.dumps({
    "jobs": jobs,
    "leaders": {j: sorted(p for (p, jj), s in last.items() if jj == j and s == "acquired") for j in jobs},
    "changes": changes,
}))
PY
}

orig=() # "namespace/name=replicas" (macOS's bash 3.2 has no associative arrays)
suspended=()
# shellcheck disable=SC2329  # run by the EXIT trap
restore() {
  set +u # a cleanup that stops halfway leaves the cluster scaled and Flux suspended
  local s d
  for s in ${orig[@]+"${orig[@]}"}; do
    d=${s%=*}
    kubectl -n "${d%/*}" scale deployment "${d#*/}" --replicas="${s##*=}" >/dev/null 2>&1
  done
  # Resume by removing the field, not by setting it to false: the ResourceSet
  # apps doesn't render spec.suspend and takes back fields that kubectl set,
  # so a `suspend: false` left here would be removed at its next apply, a new
  # generation of the Kustomization at a time nobody chose (K4.4 dry run #254:
  # it landed while migrations-rerun had migrations not Ready, and apps-core
  # was DependencyNotReady for 10 s). Then the ResourceSet may apply it again.
  for k in ${suspended[@]+"${suspended[@]}"}; do
    kubectl -n "$(ks_ns "$k")" patch kustomization "$k" --type=json -p '[{"op":"remove","path":"/spec/suspend"}]' >/dev/null
    kubectl -n "$(ks_ns "$k")" annotate kustomization "$k" fluxcd.controlplane.io/reconcile- >/dev/null
  done
  [ "${#orig[@]}" -gt 0 ] && echo "   replicas put back${suspended[*]:+, Flux resumed on ${suspended[*]}}"
}
# shellcheck disable=SC2154  # rc is set inside the trap string
trap 'rc=$?; restore; exit $rc' EXIT

for k in apps-core apps-money-out; do
  if kubectl -n "$(ks_ns "$k")" get kustomization "$k" >/dev/null 2>&1; then
    # Frozen for the ResourceSet apps first (it skips objects annotated
    # reconcile: disabled), or its next apply would take spec.suspend away
    # and Flux would scale the Deployments back in the middle of the run.
    kubectl -n "$(ks_ns "$k")" annotate kustomization "$k" --overwrite fluxcd.controlplane.io/reconcile=disabled >/dev/null &&
      kubectl -n "$(ks_ns "$k")" patch kustomization "$k" --type=merge -p '{"spec":{"suspend":true}}' >/dev/null && suspended+=("$k")
  fi
done
[ "${#suspended[@]}" -gt 0 ] && echo "   Flux suspended on ${suspended[*]} for the run"

fail=0
check() { # description command...
  local d=$1; shift
  if "$@"; then echo "ok   $d"; else echo "FAIL $d"; fail=1; fi
}
count() { jq "$1 | length" <<<"$r"; } # jq filter, on the last leaders output

for s in $SERVICES; do
  ns=${s%/*} name=${s#*/}
  echo "== $name"
  if ! kubectl -n "$ns" get deployment "$name" >/dev/null 2>&1; then
    echo "   not deployed (money-out off?): skipped"
    continue
  fi
  orig+=("$s=$(kubectl -n "$ns" get deployment "$name" -o jsonpath='{.spec.replicas}')")
  kubectl -n "$ns" scale deployment "$name" --replicas=2 >/dev/null
  if ! kubectl -n "$ns" rollout status deployment "$name" --timeout=5m >/dev/null; then
    echo "FAIL $name: 2 replicas not ready within 5m"; fail=1; continue
  fi
  t0=$(now)
  sleep "$STABLE"
  r=$(leaders "$ns" "$name" "$t0")
  echo "$r" >"$dir/$name-steady.json"
  jobs=$(jq -r '.jobs | join(" ")' <<<"$r")
  echo "   2 pods: $(pods "$ns" "$name" | tr '\n' ' ')"
  echo "   jobs: $jobs"
  jq -r '.leaders | to_entries[] | "   leader \(.key): \(.value | join(", "))"' <<<"$r"
  check "$name: every job has a leader" [ "${jobs:+some}/$(count '[.leaders[] | select(length == 0)]')" = some/0 ]
  check "$name: no job has two leaders" [ "$(count '[.leaders[] | select(length > 1)]')" = 0 ]
  check "$name: no job changed hands in ${STABLE}s with 2 replicas" [ "$(count .changes)" = 0 ]
  jq -r '.changes[] | "   \(.after_s)s \(.pod) \(.job) \(.state)"' <<<"$r"

  # The pod that leads the most jobs, and those jobs.
  victim=$(jq -r '[.leaders | to_entries[] | .value[]] | group_by(.) | max_by(length) | .[0] // empty' <<<"$r")
  [ -n "$victim" ] || { echo "FAIL $name: no leader to kill"; fail=1; continue; }
  orphans=$(jq -r --arg v "$victim" '[.leaders | to_entries[] | select(.value == [$v]) | .key] | join(" ")' <<<"$r")
  vip=$(kubectl -n "$ns" get pod "$victim" -o jsonpath='{.status.podIP}' 2>/dev/null)
  tk=$(now)
  kubectl -n "$ns" delete pod "$victim" --grace-period=0 --force >/dev/null 2>&1
  # Its address and the time: a force-deleted pod's process outlives its API
  # object for a moment, and in the mesh (K5.1) istio-cni takes it out of
  # ztunnel on the delete, so its last log lines can be its connections and
  # DNS failing (spec/k8s/README.md, the mesh).
  echo "   killed $victim (${vip:-no address}, at $tk; leader of: $orphans)"
  SECONDS=0
  while :; do
    r=$(leaders "$ns" "$name" "$tk" "$victim")
    missing=$(jq -r --arg o "$orphans" '($o | split(" ")) - [.changes[] | select(.state == "acquired") | .job] | join(" ")' <<<"$r")
    [ -z "$missing" ] && break
    [ "$SECONDS" -gt $((TAKEOVER + 20)) ] && break
    sleep 1
  done
  sleep 6 # one more AcquireEvery: a second acquire would show now
  r=$(leaders "$ns" "$name" "$tk" "$victim")
  echo "$r" >"$dir/$name-takeover.json"
  jq -r '.changes[] | "   +\(.after_s)s \(.pod) \(.job) \(.state)"' <<<"$r"
  once=$(jq -r --arg o "$orphans" '[($o | split(" "))[] as $j | [.changes[] | select(.state == "acquired" and .job == $j)] | length] | all(. == 1)' <<<"$r")
  check "$name: each job of the killed pod taken over exactly once" [ "$once" = true ]
  slowest=$(jq -r '[.changes[] | select(.state == "acquired") | .after_s] | max // "none"' <<<"$r")
  within=$(python3 -c "print('yes' if '$slowest' != 'none' and float('$slowest') <= $TAKEOVER else 'no')")
  check "$name: taken over within ${TAKEOVER}s (slowest ${slowest}s)" [ "$within" = yes ]
  check "$name: still one leader per job" [ "$(count '[.leaders[] | select(length != 1)]')" = 0 ]
done

if [ "$fail" -ne 0 ]; then echo "leader-once: FAIL"; exit 1; fi
echo "leader-once: OK"
