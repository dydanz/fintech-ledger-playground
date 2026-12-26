#!/usr/bin/env bash
# The chaos drills of spec/2026-11-09 Chaos Runbook (TRD §13.5) on the kind
# cluster (plan task K5.5): `RUNTIME=k8s make chaos FAULT=...`, or every one
# with `make k8s-chaos`. scripts/chaos/run.sh hands over here. The same client
# (scripts/load/ledger-chaos.js, 50 writes/s across 100 accounts, retrying
# with the same Idempotency-Key), the same samples and the same checks
# (scripts/chaos/check.py, then a full reconciler sweep) as compose; the
# faults are Kubernetes':
#
#   redis     the StatefulSet redis scaled to 0 for HOLD (60 s), then to 1
#   kafka     the broker's pod gone for HOLD (300 s): Strimzi paused, its
#             StrimziPodSet deleted, then reconciliation resumed
#   postgres  the CNPG primary's container killed (SIGKILL, crictl stop -t 0
#             on its node): the kubelet restarts it at once, so there is no
#             HOLD; one instance means a restart, not a failover
#   worker    ledger-worker scaled to 2; the replica leading outbox_relay is
#             killed the same way: the other must take over within 10 s
#   drain     the app node drained for HOLD (30 s), then uncordoned: every pod
#             on it is deleted (the operators' and Flux's too) and can run on
#             no other node, so the client gets refused connections until the
#             pods are back
#
# k6 runs on this machine (Docker) through a kubectl port-forward to
# ledger-api, restarted whenever it drops (the drain replaces the pod). Flux
# is suspended on the Kustomizations the drill changes (data, apps-core) and
# resumed on exit; fraud-engine's thresholds are raised for the run, as
# `make load-up` does on compose, and put back on exit.
#
# Run it against a throwaway cluster: it kills pods and drains a node.
# Results go to chaos-results/k8s-<RUN>-<FAULT>/ (report.txt, k6.txt,
# k6-log.json, samples.txt, timeline.txt). Refuses any context but
# kind-ledger. Bash 3.2-safe (the Mac).
set -uo pipefail
cd "$(dirname "$0")/../.." || exit 1
# shellcheck source=scripts/lib/flux-ns.sh
. scripts/lib/flux-ns.sh
# shellcheck source=scripts/lib/k6.sh
. scripts/lib/k6.sh

ctx=$(kubectl config current-context 2>/dev/null || true)
[ "$ctx" = kind-ledger ] || { echo "kubectl context is '$ctx', want kind-ledger (make k8s-up; export KUBECONFIG=$PWD/.local/kubeconfig)" >&2; exit 2; }

FAULT="${FAULT:-}"
case "$FAULT" in
  redis) HOLD="${HOLD:-60}" ;;
  kafka) HOLD="${HOLD:-300}" ;;
  postgres) HOLD=0 ;;
  worker) HOLD=0 ;;
  drain) HOLD="${HOLD:-30}"; RETRY_FOR="${RETRY_FOR:-600}" ;;
  *) echo "FAULT must be redis, kafka, postgres, worker or drain" >&2; exit 2 ;;
esac
RUN="${RUN:-$(date +%s)}"
RATE="${RATE:-50}"
ACCOUNTS="${ACCOUNTS:-100}"
WARMUP="${WARMUP:-30}"
TAIL="${TAIL:-90}"
[ "$FAULT" = drain ] && TAIL="${TAIL_DRAIN:-240}" # the app pods take a while to come back
RETRY_FOR="${RETRY_FOR:-180}"
DURATION="$(( WARMUP + HOLD + TAIL ))s"
# Clients back off (1, 2, 4, … 16 s, jittered): with a fixed 1 s retry, the
# drain drill's backlog (every write of an 80 s outage, ~2,500 clients)
# retried at once when ledger-api came back, and it stayed overloaded for
# minutes (kind-e2e run 51042381834: OOMKilled, answers after up to 295 s).
RETRY_BACKOFF_MAX="${RETRY_BACKOFF_MAX:-16}"
OUT="chaos-results/k8s-$RUN-$FAULT"
mkdir -p "$OUT"
PORT="${CHAOS_PORT:-18181}"
TOPIC="${KAFKA_TOPIC_EVENTS:-ledger.events.v1}"
KAFKA_POD=ledger-dual-role-0

now() { date -u +%Y-%m-%dT%H:%M:%SZ; }
mark() { echo "$(now) $*" | tee -a "$OUT/timeline.txt"; }
wait_for() { # seconds, command: prints the seconds it took, or "timeout"
  local t0=$SECONDS
  while [ $(( SECONDS - t0 )) -lt "$1" ]; do eval "$2" >/dev/null 2>&1 && { echo $(( SECONDS - t0 )); return 0; }; sleep 1; done
  echo "timeout"; return 1
}
primary() { kubectl -n data get cluster ledger-pg -o jsonpath='{.status.currentPrimary}' 2>/dev/null; }
sql() { # the primary, as its local superuser, database auth
  local p; p=$(primary); [ -n "$p" ] || return 1
  kubectl -n data exec -i "$p" -c postgres --request-timeout=10s -- psql -X -q -At -d auth -c "$1" 2>/dev/null
}
drained() { [ "$(sql "SELECT count(*) FROM ledger.outbox WHERE published_at IS NULL")" = 0 ]; }
settled() { [ "$(sql "SELECT count(*) FROM ledger.transactions WHERE status IN ('PENDING', 'PROCESSING')")" = 0 ]; }
# Kafka is read from this machine through the data node's NodePort listener
# `host` (127.0.0.1:19094), by scripts/chaos/kafkaread. Not with the Kafka CLI
# inside the broker's container: its JVM shares the broker's memory limit, and
# reading 100,000 events got the broker OOM-killed (second kind run). Its
# errors go to kafkaread.log.
KAFKAREAD=.local/chaos/kafkaread
kafkaread() {
  echo "$(now) kafkaread $*" >> "$OUT/kafkaread.log"
  "$KAFKAREAD" -brokers "${KAFKA_HOST_BOOTSTRAP:-127.0.0.1:19094}" "$@" 2>>"$OUT/kafkaread.log"
}
# What the drill depends on, for the timeline: Flux's suspends, Strimzi's
# pause and the broker pod.
state() {
  local k s
  s=""
  for k in $suspended; do s="$s $k suspend=$(kubectl -n "$(ks_ns "$k")" get kustomization "$k" -o jsonpath='{.spec.suspend}' 2>/dev/null)"; done
  echo "flux:${s:- none suspended} (data last handled $(kubectl -n data get kustomization data -o jsonpath='{.status.lastAttemptedRevision} {.status.conditions[?(@.type=="Ready")].reason}' 2>/dev/null)); kafka pause=$(kubectl -n data get kafka ledger -o jsonpath='{.metadata.annotations.strimzi\.io/pause-reconciliation}' 2>/dev/null); broker pod: $(kubectl -n data get pod "$KAFKA_POD" -o jsonpath='{.metadata.creationTimestamp} {.status.phase}' 2>/dev/null || true)"
}
# kill_container NS POD CONTAINER: SIGKILL, as `docker kill` does on compose.
# crictl on the pod's node (a kind node is a container of that name) stops
# it with no grace; the kubelet then starts it again.
kill_container() {
  local node id
  node=$(kubectl -n "$1" get pod "$2" -o jsonpath='{.spec.nodeName}') || return 1
  id=$(docker exec "$node" crictl ps -q --label "io.kubernetes.pod.namespace=$1" --label "io.kubernetes.pod.name=$2" --label "io.kubernetes.container.name=$3") || return 1
  [ -n "$id" ] || return 1
  docker exec "$node" crictl stop --timeout 0 "$id" >/dev/null
}
worker_pods() { kubectl -n core get pods -l app.kubernetes.io/name=ledger-worker --field-selector=status.phase=Running -o jsonpath='{range .items[*]}{.metadata.name}{"\n"}{end}'; }
app_node() { kubectl get nodes -l zone=app -o jsonpath='{.items[0].metadata.name}'; }
rolled_out() { # deployments in core, all rolled out now
  local d; for d in "$@"; do kubectl -n core rollout status "deployment/$d" --timeout=5s >/dev/null 2>&1 || return 1; done
}

# --- Flux, fraud-engine and the port-forward: changed for the run, put back on exit.
suspended=""
fraud_set=0
pf=""
k6c=""
cleanup() {
  set +u
  [ -n "$k6c" ] && docker rm -f "$k6c" >/dev/null 2>&1
  touch "$OUT/.done"
  [ -n "$pf" ] && kill "$pf" >/dev/null 2>&1
  [ "$FAULT" = drain ] && kubectl uncordon "$(app_node)" >/dev/null 2>&1
  [ "$FAULT" = kafka ] && kubectl -n data annotate kafka ledger strimzi.io/pause-reconciliation- >/dev/null 2>&1
  [ "$FAULT" = redis ] && kubectl -n data scale statefulset redis --replicas=1 >/dev/null 2>&1
  [ "$FAULT" = worker ] && kubectl -n core scale deployment ledger-worker --replicas=1 >/dev/null 2>&1
  if [ "$fraud_set" = 1 ]; then
    kubectl -n core set env deployment/fraud-engine FRAUD_TOPUP_MAX- FRAUD_DEBIT_MAX_COUNT- FRAUD_DEBIT_LIMITS- >/dev/null 2>&1
  fi
  # A resume removes the field: the ResourceSet that renders these
  # Kustomizations takes back any field kubectl set (K4.4).
  for k in $suspended; do
    kubectl -n "$(ks_ns "$k")" patch kustomization "$k" --type=json -p '[{"op":"remove","path":"/spec/suspend"}]' >/dev/null 2>&1
    kubectl -n "$(ks_ns "$k")" annotate kustomization "$k" fluxcd.controlplane.io/reconcile- kustomize.toolkit.fluxcd.io/reconcile- >/dev/null 2>&1
  done
  # The next drill starts on a settled cluster: each resumed Kustomization
  # Ready at its new generation (a reconcile still running would go on
  # applying after the next drill suspends it).
  for k in $suspended; do
    g=$(kubectl -n "$(ks_ns "$k")" get kustomization "$k" -o jsonpath='{.metadata.generation}' 2>/dev/null)
    w=$(wait_for 600 "kubectl -n $(ks_ns "$k") wait kustomization/$k --for=jsonpath='{.status.observedGeneration}'=$g --timeout=5s && kubectl -n $(ks_ns "$k") wait kustomization/$k --for=condition=Ready --timeout=5s")
    echo "Flux resumed on $k: Ready at generation $g after ${w}s"
  done
  [ "$fraud_set" = 1 ] && echo "fraud-engine's thresholds put back"
  rm -f "$OUT/.done"
}
trap cleanup EXIT
# A Kustomization the ResourceSet apps renders (apps-core) keeps its suspend
# only while flux-operator skips it; one that flux-system applies (data) only
# while kustomize-controller skips it (first kind run: data reconciled in the
# middle of the Kafka drill, and Strimzi brought the broker back). Both
# annotations, then the suspend.
suspend() {
  kubectl -n "$(ks_ns "$1")" annotate kustomization "$1" --overwrite fluxcd.controlplane.io/reconcile=disabled kustomize.toolkit.fluxcd.io/reconcile=disabled >/dev/null &&
    kubectl -n "$(ks_ns "$1")" patch kustomization "$1" --type=merge -p '{"spec":{"suspend":true}}' >/dev/null &&
    suspended="$suspended $1"
}

: > "$OUT/timeline.txt"; rm -f "$OUT/.failed" "$OUT/.done"
go build -o "$KAFKAREAD" ./scripts/chaos/kafkaread || { echo "could not build scripts/chaos/kafkaread" >&2; exit 1; }
kubectl -n core get deployment ledger-api >/dev/null 2>&1 || { echo "ledger-api is not deployed (make k8s-up)" >&2; exit 1; }
suspend apps-core || { echo "could not suspend Flux on apps-core" >&2; exit 1; }
case "$FAULT" in redis|kafka) suspend data || { echo "could not suspend Flux on data" >&2; exit 1; } ;; esac
if kubectl -n core set env deployment/fraud-engine FRAUD_TOPUP_MAX=1000000000 FRAUD_DEBIT_MAX_COUNT=1000000000 FRAUD_DEBIT_LIMITS=IDR:1000000000000000 >/dev/null; then
  fraud_set=1
else
  echo "fraud-engine's thresholds not raised" >&2; exit 1
fi
kubectl -n core rollout status deployment/fraud-engine --timeout=180s >/dev/null || { echo "fraud-engine not rolled out" >&2; exit 1; }

if [ "$FAULT" = worker ]; then
  mark "scaling ledger-worker to 2 replicas"
  kubectl -n core scale deployment ledger-worker --replicas=2 >/dev/null && kubectl -n core rollout status deployment/ledger-worker --timeout=180s >/dev/null || exit 1
  sleep 10
fi

# ledger-api on 127.0.0.1:$PORT for k6, the port-forward restarted when it drops.
# A port-forward whose pod went away can stay up and refuse every connection
# (first kind run: the drain's 5 minutes of status 0), so a watchdog restarts
# it after 3 failed health checks in a row.
( while [ ! -e "$OUT/.done" ]; do
    kubectl -n core port-forward svc/ledger-api "$PORT:8081" >>"$OUT/port-forward.log" 2>&1 &
    k=$!; bad=0
    sleep 2
    while [ ! -e "$OUT/.done" ] && kill -0 "$k" 2>/dev/null; do
      if curl -fsS -m 2 "http://127.0.0.1:$PORT/healthz" >/dev/null 2>&1; then bad=0; else bad=$((bad + 1)); fi
      [ "$bad" -ge 3 ] && { echo "$(now) restarting the port-forward" >>"$OUT/port-forward.log"; kill "$k" 2>/dev/null; break; }
      sleep 1
    done
    wait "$k" 2>/dev/null
    sleep 1
  done ) &
pf=$!
[ "$(wait_for 60 "curl -fsS http://127.0.0.1:$PORT/healthz")" != timeout ] || { echo "ledger-api not reachable on 127.0.0.1:$PORT" >&2; exit 1; }

sql "INSERT INTO users (id, email, password_hash)
     SELECT md5('chaos-$RUN-' || i)::uuid, 'chaos-$RUN-' || i || '@chaos.test', '!no-login'
     FROM generate_series(0, $((ACCOUNTS - 1))) AS i" >/dev/null || { echo "could not insert the chaos users" >&2; exit 1; }
t0=$(now)
mark "run $RUN fault $FAULT on kind: $RATE writes/s across $ACCOUNTS accounts for $DURATION (warmup ${WARMUP}s, hold ${HOLD}s, tail ${TAIL}s)"

echo "time pending lag_ms in_flight" > "$OUT/samples.txt"
( while [ ! -e "$OUT/.done" ]; do
    s=$(sql "SELECT (SELECT count(*) FROM ledger.outbox WHERE published_at IS NULL) || ' ' ||
                    coalesce((SELECT round(extract(epoch FROM clock_timestamp() - min(created_at)) * 1000)
                              FROM ledger.outbox WHERE published_at IS NULL), 0) || ' ' ||
                    (SELECT count(*) FROM ledger.transactions WHERE status IN ('PENDING', 'PROCESSING'))")
    echo "$(date -u +%H:%M:%S) ${s:-down}" >> "$OUT/samples.txt"
    sleep 1
  done ) &
sampler=$!

# k6 in Docker on this machine: the host's network on Linux; on Docker
# Desktop (the Mac), the host through host.docker.internal.
net=(--network host); url="http://127.0.0.1:$PORT"
[ "$(uname -s)" = Darwin ] && { net=(); url="http://host.docker.internal:$PORT"; }
k6c="chaos-k6-$RUN"
docker run --rm --name "$k6c" ${net[@]+"${net[@]}"} --user "$(id -u):$(id -g)" \
  -v "$PWD/$OUT:/results" -v "$PWD/scripts/load:/scripts:ro" \
  -e LEDGER_URL="$url" -e RUN="$RUN" -e RATE="$RATE" -e ACCOUNTS="$ACCOUNTS" -e DURATION="$DURATION" -e RETRY_FOR="$RETRY_FOR" -e RETRY_BACKOFF_MAX="$RETRY_BACKOFF_MAX" \
  "$K6_IMAGE" run --log-format json --log-output file=/results/k6-log.json --summary-export=/results/summary.json \
  /scripts/ledger-chaos.js > "$OUT/k6.txt" 2>&1 &
k6=$!

wait_for 300 "grep -q 'chaos-$RUN-[0-9]' '$OUT/k6-log.json'" >/dev/null || { mark "k6 did not start writing"; tail -20 "$OUT/k6.txt"; exit 1; }
mark "writes started"
sleep "$WARMUP"

case "$FAULT" in
redis)
  mark "FAULT scale redis to 0"; kubectl -n data scale statefulset redis --replicas=0 >/dev/null
  sleep "$HOLD"
  mark "RECOVER scale redis to 1"; kubectl -n data scale statefulset redis --replicas=1 >/dev/null
  mark "redis Ready after $(wait_for 120 "kubectl -n data rollout status statefulset/redis --timeout=5s")s"
  ;;
kafka)
  mark "before the fault: $(state)"
  mark "FAULT kafka: reconciliation paused, StrimziPodSet ledger-dual-role deleted"
  kubectl -n data annotate kafka ledger --overwrite strimzi.io/pause-reconciliation=true >/dev/null
  kubectl -n data delete strimzipodset ledger-dual-role --wait=false >/dev/null
  mark "broker pod gone after $(wait_for 120 "! kubectl -n data get pod $KAFKA_POD")s; $(state)"
  s=30
  while [ "$s" -le "$HOLD" ]; do
    sleep 30
    mark "kafka down ${s}s: outbox pending $(sql "SELECT count(*) FROM ledger.outbox WHERE published_at IS NULL"); $(state)"
    s=$(( s + 30 ))
  done
  mark "RECOVER kafka: reconciliation resumed"
  kubectl -n data annotate kafka ledger strimzi.io/pause-reconciliation- >/dev/null
  mark "broker Ready after $(wait_for 300 "kubectl -n data wait --for=condition=Ready pod/$KAFKA_POD --timeout=5s")s; $(state)"
  mark "Kafka ledger Ready after $(wait_for 300 "kubectl -n data wait --for=condition=Ready kafka/ledger --timeout=5s")s"
  mark "outbox drained $(wait_for 600 drained)s after the broker was Ready"
  ;;
postgres)
  p=$(primary)
  mark "FAULT SIGKILL the postgres container of $p (crictl stop -t 0)"
  kill_container data "$p" postgres || { mark "could not kill $p"; exit 1; }
  mark "RECOVER the kubelet restarts it"
  mark "postgres accepting queries after $(wait_for 180 "sql 'SELECT 1'")s"
  mark "nothing PENDING after $(wait_for 180 settled)s"
  mark "$p: $(kubectl -n data get pod "$p" -o jsonpath='restarts={.status.containerStatuses[?(@.name=="postgres")].restartCount}')"
  ;;
worker)
  leader=""
  for p in $(worker_pods); do
    last=$(kubectl -n core logs "$p" --tail=-1 2>/dev/null | grep '"app.leader"' | grep '"job":"outbox_relay"' | tail -1)
    case "$last" in *'"state":"acquired"'*) leader=$p ;; esac
  done
  [ -n "$leader" ] || { mark "no outbox_relay leader found"; exit 1; }
  held=$(kubectl -n core logs "$leader" --tail=-1 2>/dev/null | grep '"state":"acquired"' | sed -E 's/.*"job":"([a-z_]+)".*/\1/' | sort -u | tr '\n' ' ')
  mark "leader $leader holds: $held; outbox pending $(sql "SELECT count(*) FROM ledger.outbox WHERE published_at IS NULL")"
  killed_ms=$(python3 -c 'import time; print(int(time.time()*1000))')
  mark "FAULT SIGKILL $leader (crictl stop -t 0)"; kill_container core "$leader" ledger-worker || { mark "could not kill $leader"; exit 1; }
  sleep 15
  # The other replica, or the killed one's new container (the kubelet starts
  # it again at once, unlike compose): whichever acquires first.
  for p in $(worker_pods); do kubectl -n core logs "$p" --tail=-1 2>/dev/null | sed "s/^/$p /"; done | grep '"state":"acquired"' | python3 -c '
import json,sys,datetime
killed=int(sys.argv[1])/1000
first={}
for l in sys.stdin:
    pod=l.split(" ",1)[0]
    r=json.loads(l[l.index("{"):])
    ts=r["timestamp"].rstrip("Z")
    t=datetime.datetime.strptime(ts[:19],"%Y-%m-%dT%H:%M:%S").replace(tzinfo=datetime.timezone.utc).timestamp()+float("0"+ts[19:26])
    job=r.get("job")
    if t >= killed - 1 and (job not in first or t-killed < first[job][0]):
        first[job]=(t-killed,pod)
for job,(d,pod) in sorted(first.items()):
    print(f"takeover job={job} after {d:.1f}s by {pod}")' "$killed_ms" | tee -a "$OUT/timeline.txt"
  mark "killed replica $leader: $(kubectl -n core get pod "$leader" -o jsonpath='restarts={.status.containerStatuses[0].restartCount}' 2>/dev/null)"
  ;;
drain)
  node=$(app_node)
  mark "FAULT drain the app node $node"
  # --disable-eviction: delete the pods as a lost node would. An eviction
  # waits on PodDisruptionBudgets, and one on a single-replica pod of this
  # node (a chart may add it; nowhere else to go on kind) would hold the
  # drain until its timeout.
  kubectl drain "$node" --ignore-daemonsets --delete-emptydir-data --force --disable-eviction --timeout=300s >"$OUT/drain.txt" 2>&1 ||
    { mark "drain failed: $(tail -3 "$OUT/drain.txt" | tr '\n' ' ')"; echo fail >> "$OUT/.failed"; }
  mark "drained: $(grep -cE '^pod/.* (evicted|deleted)$' "$OUT/drain.txt") pods deleted; ledger-api ready replicas $(r=$(kubectl -n core get deployment ledger-api -o jsonpath='{.status.readyReplicas}'); echo "${r:-0}")"
  sleep "$HOLD"
  mark "RECOVER uncordon $node"; kubectl uncordon "$node" >/dev/null
  mark "ledger-api, ledger-worker, fraud-engine Ready after $(wait_for 600 "rolled_out ledger-api ledger-worker fraud-engine")s"
  mark "nothing PENDING after $(wait_for 180 settled)s"
  ;;
esac

wait "$k6"; k6_exit=$?
k6c=""
mark "k6 finished (exit $k6_exit)"
mark "outbox drained $(wait_for 300 drained)s after k6; nothing PENDING after $(wait_for 120 settled)s"
touch "$OUT/.done"; wait "$sampler"

# The app pods' whole log since the run started, read on the node:
# kubectl logs reads only the current file, and a burst of retries rotates
# ledger-api's past the kubelet's 10 MiB within the drain (#280), taking
# the refusals with it. CRI lines are "<time> <stream> <tag> <message>".
applogs() {  # <app>...
  local app p node uid
  for app in "$@"; do
    for p in $(kubectl -n core get pods -l app.kubernetes.io/name="$app" -o name 2>/dev/null); do
      p=${p#pod/}
      node=$(kubectl -n core get pod "$p" -o jsonpath='{.spec.nodeName}')
      uid=$(kubectl -n core get pod "$p" -o jsonpath='{.metadata.uid}')
      docker exec "$node" sh -c 'cd "/var/log/pods/core_$1_$2/$3" 2>/dev/null || exit 0
        for f in $(ls -tr); do case "$f" in *.gz) zcat "$f" ;; *) cat "$f" ;; esac; done' sh "$p" "$uid" "$app" |
        cut -d' ' -f4- | awk -v t0="$t0" 'index($0, "\"timestamp\":\"") { split($0, a, "\"timestamp\":\""); if (substr(a[2], 1, 19) >= substr(t0, 1, 19)) print }'
    done
  done
}

# The data check, as compose's.
sql "SELECT t.id || '|' || t.account_id || '|' || t.status || '|' || coalesce(t.failure_reason, '')
     FROM ledger.transactions t JOIN ledger.accounts a ON a.id = t.account_id JOIN users u ON u.id = a.user_id
     WHERE u.email LIKE 'chaos-$RUN-%'" > "$OUT/tx.txt"
sql "SELECT a.id || '|' || l.balance FROM ledger.ledgers l JOIN ledger.accounts a ON a.id = l.account_id
     JOIN users u ON u.id = a.user_id WHERE u.email LIKE 'chaos-$RUN-%' AND l.currency = 'IDR'" > "$OUT/balances.txt"
sql "SELECT event_id FROM ledger.outbox WHERE created_at >= '$t0'" > "$OUT/outbox.txt"
kafkaread -topic "$TOPIC" events > "$OUT/kafka.txt" || echo "kafkaread events failed: see kafkaread.log" | tee -a "$OUT/timeline.txt"

{
echo "== run $RUN, fault $FAULT on kind, from $t0, k6 exit $k6_exit"
echo
echo "== timeline"
cat "$OUT/timeline.txt"
echo
echo "== k6: iterations, dropped (no free VU), most VUs"
python3 - "$OUT/summary.json" "$RETRY_BACKOFF_MAX" <<'PY' || echo "no summary.json"
import json, sys
m = json.load(open(sys.argv[1]))["metrics"]
g = lambda k, f: m.get(k, {}).get(f, 0)
print(f"iterations {g('iterations','count'):.0f}, dropped {g('dropped_iterations','count'):.0f}, vus_max {g('vus_max','max') or g('vus_max','value'):.0f}, backoff max {sys.argv[2]} s")
PY
echo
echo "== client vs database vs Kafka"
python3 scripts/chaos/check.py "$OUT" "$FAULT" || echo fail >> "$OUT/.failed"
echo
echo "== host stalls (gaps over 5 s between the 1 s samples)"
awk -F'[: ]' 'NR>1 {t=$1*3600+$2*60+$3; if (NR>2 && t-p>5) {printf "STALL %ds before %s:%s:%s\n", t-p, $1, $2, $3; n++}; p=t}
     END {if (!n) print "none"}' "$OUT/samples.txt" | tee "$OUT/stalls.txt"
echo
echo "== samples (outbox pending, oldest unpublished ms, PENDING/PROCESSING): peak, and the first and last 'down'"
awk 'NR>1 && $2!="down" {if ($2>p) {p=$2; pl=$1}; if ($3>l) {l=$3}; if ($4>f) {f=$4}} NR>1 && $2=="down" {if (!d1) d1=$1; d2=$1}
     END {printf "peak pending %d (at %s), peak lag %d ms, peak in-flight %d", p, pl, l, f; if (d1) printf ", postgres unreachable from %s to %s", d1, d2; print ""}' "$OUT/samples.txt"
echo
echo "== log events since the run started (service event outcome reason: count; the pods running now, so not a killed container's)"
applogs ledger-api ledger-worker fraud-engine | python3 -c '
import collections,json,sys
c=collections.Counter()
for l in sys.stdin:
    try: r=json.loads(l)
    except ValueError: continue
    e=r.get("event") or ("http.request" if r.get("message")=="http_request" else None)
    if not e or (e=="http.request" and r.get("status",0)<500) or e in ("ledger.credit","ledger.debit") and r.get("outcome")=="success":
        continue
    c[(r.get("service"),e,r.get("outcome","-"),r.get("reason") or r.get("dependency") or str(r.get("status","")) or "-")]+=1
for k,n in sorted(c.items()): print(" ".join(map(str,k))+":",n)'
echo
echo "== every 10 s from the fault: outbox pending, oldest unpublished ms, PENDING/PROCESSING"
fault_at=$(sed -n 's/^[0-9-]*T\([0-9:]*\)Z FAULT.*/\1/p' "$OUT/timeline.txt" | head -1)
awk -v from="${fault_at:-00:00:00}" 'NR>1 && $1>=from && (n++ % 10 == 0)' "$OUT/samples.txt" | tr '\n' ';' | sed 's/;/; /g'; echo
echo
echo "== failures by error text (ledger-api, ledger-worker; first 120 characters)"
applogs ledger-api ledger-worker | python3 -c '
import collections,json,sys
c=collections.Counter()
for l in sys.stdin:
    try: r=json.loads(l)
    except ValueError: continue
    if r.get("error") and r.get("outcome") in ("failure","partial"):
        c[(r.get("service"),r.get("event"),r.get("reason"),str(r["error"])[:120])]+=1
for k,n in c.most_common(12): print(n, " | ".join(map(str,k)))
if not c: print("none")'
echo
echo "== ledger-api's log since the run started: lines read, refusals over its cap (ledger.admission, 503 overloaded)"
applogs ledger-api > "$OUT/ledger-api.log"
echo "$(wc -l < "$OUT/ledger-api.log") lines, $(grep -c '"status":503' "$OUT/ledger-api.log") answered 503, $(grep -c 'overloaded: too many' "$OUT/ledger-api.log") of them overloaded"
grep '"event":"ledger.admission"' "$OUT/ledger-api.log" | python3 -c '
import json,sys
for l in sys.stdin:
    r=json.loads(l); print("  ", r["timestamp"], r["level"], r["outcome"], r.get("reason", "-"), "limit", r.get("limit"), "refused", r.get("refused", "-"), "duration_ms", r.get("duration_ms", "-"))'
rm -f "$OUT/ledger-api.log"
echo
echo "== app containers' restarts (last termination reason)"
kubectl -n core get pods -l 'app.kubernetes.io/name in (ledger-api,ledger-worker,fraud-engine)' -o jsonpath='{range .items[*]}{.metadata.name} {.status.containerStatuses[0].restartCount} {.status.containerStatuses[0].lastState.terminated.reason}{"\n"}{end}' 2>/dev/null
echo
echo "== ledger-api memory now (cgroup: peak since the container started, limit, OOM kills)"
# The pods running now; a container the kernel killed shows in the restarts above (#280).
for p in $(kubectl -n core get pods -l app.kubernetes.io/name=ledger-api -o name 2>/dev/null); do
  node=$(kubectl -n core get "$p" -o jsonpath='{.spec.nodeName}')
  cid=$(kubectl -n core get "$p" -o jsonpath='{.status.containerStatuses[0].containerID}' | sed 's#.*://##')
  docker exec "$node" sh -c 'd=$(find /sys/fs/cgroup -type d -name "*$1*" | head -1); [ -n "$d" ] || { echo "$2: no cgroup"; exit 0; }
    echo "$2 on $3: peak $(( $(cat "$d/memory.peak" 2>/dev/null || echo 0) / 1048576 )) MiB, limit $(( $(cat "$d/memory.max") / 1048576 )) MiB, $(grep -h oom_kill "$d/memory.events" | tr "\n" " ")"' \
    sh "$cid" "${p#pod/}" "$node" 2>/dev/null || echo "${p#pod/}: not read"
done
echo
echo "== Kafka reader errors (kafkaread.log)"
grep -v '^20[0-9][0-9]-.*Z kafkaread ' "$OUT/kafkaread.log" 2>/dev/null | tail -10 | grep . || echo none
echo
echo "== the broker's container restarts (0 unless the drill killed it)"
kubectl -n data get pod "$KAFKA_POD" -o jsonpath='{.status.containerStatuses[0].restartCount} {.status.containerStatuses[0].lastState.terminated.reason}{"\n"}' 2>/dev/null
echo
echo "== fraud-engine consumer lag after the run"
kafkaread lag || echo "not read: see kafkaread.log"
} 2>&1 | tee "$OUT/report.txt"

# A full reconciler sweep: the ledger-worker that gains leadership sweeps everything.
{
echo
echo "== reconciler full sweep after the run"
[ "$FAULT" = worker ] && { kubectl -n core scale deployment ledger-worker --replicas=1 >/dev/null; kubectl -n core rollout status deployment/ledger-worker --timeout=120s >/dev/null; }
restarted=$(now)
kubectl -n core delete pod -l app.kubernetes.io/name=ledger-worker --wait=false >/dev/null
line=""
for _ in $(seq 1 60); do
  line=$(kubectl -n core logs -l app.kubernetes.io/name=ledger-worker --since-time="$restarted" --tail=-1 2>/dev/null |
    grep '"ledger.reconcile"' | grep '"mode":"full"' | grep -E '"outcome":"(success|failure)"' | grep -v '"check"' |
    grep -v '"error":"context canceled"' | tail -1)
  [ -n "$line" ] && break
  sleep 5
done
if [ -z "$line" ]; then
  echo "FAIL  no full sweep summary within 5 minutes"; echo fail >> "$OUT/.failed"
else
  echo "$line" | python3 -c '
import json,sys
r=json.loads(sys.stdin.read())
print("PASS " if r.get("outcome")=="success" else "FAIL ", " ".join(f"{k}={r.get(k)}" for k in ("mode","outcome","reason","transactions","ledgers","accounts","mismatches","duration_ms") if k in r))'
  case "$line" in *'"outcome":"success"'*) ;; *) echo fail >> "$OUT/.failed" ;; esac
fi
} 2>&1 | tee -a "$OUT/report.txt"
echo "results in $OUT/"
if grep -q STALL "$OUT/stalls.txt"; then
  echo "INVALID: the host stalled during the run, so its timings mean nothing; rerun it"; exit 3
fi
[ ! -e "$OUT/.failed" ] && [ "$k6_exit" -eq 0 ]
