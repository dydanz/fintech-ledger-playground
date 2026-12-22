#!/usr/bin/env bash
# make k8s-restore-drill (plan task K5.4, TRD §9): ledger-pg is lost and
# restored from its backups, timed.
#   1. the backups work: the plugin's WAL archiving is on (ContinuousArchiving)
#      and the ScheduledBackup has a completed backup;
#   2. known transactions: scripts/smoke-ledger.sh (a user, an account, its
#      credits, debit and void) once, then an on-demand base backup, then
#      the smoke again, so the second account is only in the WAL archive;
#   3. the state to compare: per table of the ledger, the payouts and the
#      transfers, a row count, a sum and an md5 of the rows; then a WAL
#      switch, and the wait until the archiver has that segment. The
#      snapshot is taken again after the archive; the two must be equal (no
#      one writes meanwhile), else the drill starts over (3 tries);
#   4. the loss: Flux's Kustomization data is suspended (it would recreate
#      the Cluster from Git, empty), and the Cluster is deleted with its
#      volume (Flux never prunes it: prune disabled, TRD §7.6);
#   5. the restore, timed: the Cluster from Git, bootstrapped by `recovery`
#      from the ObjectStore (the last base backup, then the WAL to its end),
#      until Ready. It archives on a new timeline into the same place, so
#      the empty-archive check is skipped (cnpg.io/skipEmptyWalArchiveCheck);
#   6. the comparison: the snapshot is the same, both smoke accounts are
#      there with their balances; ledger-worker's pods are replaced, and the
#      new leader's first reconciler run (a full sweep) reports 0 mismatches;
#   7. back to Git: the Cluster is applied again without the recovery
#      bootstrap (server-side, the same field manager, so the fields go),
#      Flux resumes, and the restored Cluster archives again.
# The restore time (step 5) is the drill's result; the whole run is timed
# too. Run against .local/kubeconfig (make k8s-up); refuses any context but
# kind-ledger. Bash 3.2-safe (the Mac).
set -uo pipefail
cd "$(dirname "$0")/../.." || exit 1
# ks_ns: each Flux Kustomization's namespace (K4.4)
# shellcheck source=scripts/lib/flux-ns.sh
. scripts/lib/flux-ns.sh

CLUSTER=ledger
PG=ledger-pg
NS=data
STORE=ledger-pg-backups
PLUGIN=barman-cloud.cloudnative-pg.io
DIR=.local/k8s-restore-drill
RESTORE_TIMEOUT=${RESTORE_TIMEOUT:-900}   # seconds for the restored Cluster to be Ready
mkdir -p "$DIR"
ctx=$(kubectl config current-context)
[ "$ctx" = "kind-$CLUSTER" ] || { echo "FAIL kubectl context is $ctx, want kind-$CLUSTER"; exit 1; }

fail=0
ok() { echo "ok   $*"; }
bad() { echo "FAIL $*"; fail=1; }
die() { echo "FAIL $*"; echo "restore-drill: FAIL (logs: $DIR)"; exit 1; }
SECONDS=0

primary() { kubectl -n "$NS" get pod -l "cnpg.io/cluster=$PG,cnpg.io/instanceRole=primary" -o name 2>/dev/null | head -1; }
psql_db() { # database, then psql args: the primary as the local superuser
  local db=$1; shift
  kubectl -n "$NS" exec -i "$(primary)" -c postgres -- psql -X -v ON_ERROR_STOP=1 -tA -d "$db" "$@"
}
cond() { # condition type on the Cluster
  kubectl -n "$NS" get cluster "$PG" -o jsonpath="{.status.conditions[?(@.type==\"$1\")].status}" 2>/dev/null
}

# Flux: data suspended for the drill, resumed on exit whatever happened
# (annotated first, as e2e-money-out.sh does: a resume only removes the field).
data_ns=$(ks_ns data)
suspended=0
resume() {
  [ "$suspended" = 1 ] || return 0
  kubectl -n "$data_ns" patch kustomization data --type=json -p '[{"op":"remove","path":"/spec/suspend"}]' >/dev/null 2>&1
  kubectl -n "$data_ns" annotate kustomization data fluxcd.controlplane.io/reconcile- >/dev/null 2>&1
  suspended=0
  echo "     Flux Kustomization data resumed"
}
trap resume EXIT

echo "== 1. the backups"
# The ScheduledBackup's first backup runs when the Cluster is new: wait for it.
arch=''; done_backups=0
for _ in $(seq 1 60); do
  arch=$(cond ContinuousArchiving)
  done_backups=$(kubectl -n "$NS" get backups.postgresql.cnpg.io -o jsonpath='{range .items[?(@.status.phase=="completed")]}{.metadata.name}{"\n"}{end}' 2>/dev/null | grep -c .)
  [ "$arch" = True ] && [ "$done_backups" -ge 1 ] && break
  sleep 5
done
if [ "$arch" = True ]; then ok "Cluster $NS/$PG archives its WAL (ContinuousArchiving True)"
else die "Cluster $NS/$PG: ContinuousArchiving is '$arch', want True: $(kubectl -n "$NS" get cluster "$PG" -o jsonpath='{.status.conditions[?(@.type=="ContinuousArchiving")].message}')"; fi
if [ "$done_backups" -ge 1 ]; then ok "$done_backups completed backup(s) of $PG (ScheduledBackup ledger-pg-daily takes one at creation)"
else die "no completed Backup in $NS: $(kubectl -n "$NS" get backups.postgresql.cnpg.io 2>&1 | tail -3)"; fi

smoke() { # label: smoke-ledger through the usual port-forwards; prints the newest account
  SMOKES=smoke-ledger LEADER=0 OBS_WAIT=1s scripts/k8s/smoke.sh >"$DIR/smoke-$1.log" 2>&1 || return 1
  psql_db auth -c "SELECT id FROM ledger.accounts ORDER BY created_at DESC LIMIT 1"
}
smoke_failed() { echo "smoke-ledger ($1) failed: $(grep -E '^FAIL' "$DIR/smoke-$1.log" | head -3)"; }
# Tables of the money-out component's migrations are left out where they
# aren't (MONEY_OUT=0 still migrates them, but the check doesn't rely on it).
table_rows() { # database table sum-column key-column more-columns: name count sum md5, or nothing
  local db=$1 t=$2 sum=$3 key=$4 cols=$5
  [ -n "$(psql_db "$db" -c "SELECT to_regclass('$t')")" ] || return 0
  psql_db "$db" -F ' ' -c "SELECT '$db.$t', count(*), coalesce(sum($sum), 0),
    md5(coalesce(string_agg(concat_ws(':', $key, $cols), ',' ORDER BY $key), '')) FROM $t"
}
snapshot() { # one line per table: name count sum md5-of-rows
  table_rows auth ledger.ledgers balance id "balance, last_sequence" &&
  table_rows auth ledger.transactions amount id "status, version" &&
  table_rows auth ledger.journal_entries amount id "amount, balance_after" &&
  table_rows auth public.users 0 id "created_at" &&
  table_rows auth payout.payouts amount transfer_id "stage" &&
  table_rows money_out transfers amount transfer_id "state, version"
}
balance() { # account id: its IDR ledger's balance
  psql_db auth -c "SELECT balance FROM ledger.ledgers WHERE account_id = '$1' AND currency = 'IDR'"
}

echo "== 2. known transactions, a base backup between them"
acct_a=$(smoke a) || die "$(smoke_failed a)"
ok "smoke-ledger before the backup: account $acct_a, balance $(balance "$acct_a")"
bk="restore-drill-$(date +%s)"
kubectl -n "$NS" apply -f - >/dev/null <<EOF || die "Backup $bk not created"
apiVersion: postgresql.cnpg.io/v1
kind: Backup
metadata:
  name: $bk
spec:
  cluster:
    name: $PG
  method: plugin
  pluginConfiguration:
    name: $PLUGIN
EOF
phase=
for _ in $(seq 1 120); do
  phase=$(kubectl -n "$NS" get backups.postgresql.cnpg.io "$bk" -o jsonpath='{.status.phase}' 2>/dev/null)
  [ "$phase" = completed ] || [ "$phase" = failed ] && break
  sleep 5
done
[ "$phase" = completed ] || die "Backup $bk: phase '$phase', want completed: $(kubectl -n "$NS" get backups.postgresql.cnpg.io "$bk" -o jsonpath='{.status.error}')"
ok "Backup $bk completed ($(kubectl -n "$NS" get backups.postgresql.cnpg.io "$bk" -o jsonpath='{.status.backupId}'), started $(kubectl -n "$NS" get backups.postgresql.cnpg.io "$bk" -o jsonpath='{.status.startedAt}'))"
acct_b=$(smoke b) || die "$(smoke_failed b)"
ok "smoke-ledger after the backup (only in the WAL archive): account $acct_b, balance $(balance "$acct_b")"
bal_a=$(balance "$acct_a"); bal_b=$(balance "$acct_b")

echo "== 3. the state to compare, archived"
got_it=0
for try in 1 2 3; do
  snapshot > "$DIR/before.txt" || die "snapshot failed"
  seg=$(psql_db auth -c "SELECT pg_walfile_name(pg_current_wal_lsn())")
  psql_db auth -c "SELECT pg_switch_wal()" >/dev/null
  archived=
  for _ in $(seq 1 60); do
    archived=$(psql_db auth -c "SELECT coalesce(last_archived_wal, '') FROM pg_stat_archiver")
    # Same timeline: the names sort as the segments do.
    [ -n "$archived" ] && [ ! "$archived" \< "$seg" ] && break
    sleep 2
  done
  [ -n "$archived" ] && [ ! "$archived" \< "$seg" ] || die "segment $seg not archived within 120 s (last archived: '$archived')"
  snapshot > "$DIR/before-again.txt" || die "snapshot failed"
  if cmp -s "$DIR/before.txt" "$DIR/before-again.txt"; then got_it=1; break; fi
  echo "     try $try: the state changed while archiving:"; diff "$DIR/before.txt" "$DIR/before-again.txt" | sed 's/^/     /'
done
[ "$got_it" = 1 ] || die "the state kept changing: someone writes during the drill"
ok "segment $seg archived (last archived $archived); the state, twice the same:"
sed 's/^/     /' "$DIR/before.txt"

echo "== 4. the loss: Cluster $NS/$PG deleted"
kubectl -n "$data_ns" annotate kustomization data --overwrite fluxcd.controlplane.io/reconcile=disabled >/dev/null || die "could not annotate Kustomization data"
kubectl -n "$data_ns" patch kustomization data --type=merge -p '{"spec":{"suspend":true}}' >/dev/null || die "could not suspend Kustomization data"
suspended=1
ok "Flux Kustomization data suspended (it would recreate an empty $PG)"
kubectl kustomize deploy/k8s/overlays/local/data | python3 -c '
import sys, yaml
for d in yaml.safe_load_all(sys.stdin):
    if d and d["kind"] == "Cluster" and d["metadata"]["name"] == sys.argv[1]:
        yaml.safe_dump(d, open(sys.argv[2], "w"), sort_keys=False)' "$PG" "$DIR/cluster-git.yaml" ||
  die "the Cluster's manifest (deploy/k8s/overlays/local/data) could not be built"
t0=$SECONDS
kubectl -n "$NS" delete cluster "$PG" --wait=true --timeout=180s >/dev/null || die "Cluster $PG not deleted"
for _ in $(seq 1 60); do
  [ -z "$(kubectl -n "$NS" get pvc -l "cnpg.io/cluster=$PG" -o name 2>/dev/null)" ] && break
  sleep 2
done
[ -z "$(kubectl -n "$NS" get pvc -l "cnpg.io/cluster=$PG" -o name 2>/dev/null)" ] || die "the volumes of $PG are still there"
ok "Cluster $PG and its volume deleted ($((SECONDS - t0)) s)"

echo "== 5. the restore from $STORE, timed"
python3 - "$DIR/cluster-git.yaml" "$DIR/cluster-recovery.yaml" "$PG" "$STORE" "$PLUGIN" <<'PY' || die "recovery manifest"
import sys, yaml
src, dst, name, store, plugin = sys.argv[1:]
c = yaml.safe_load(open(src))
init = c["spec"]["bootstrap"]["initdb"]
c["metadata"].setdefault("annotations", {})["cnpg.io/skipEmptyWalArchiveCheck"] = "enabled"
c["spec"]["bootstrap"] = {"recovery": {"source": "origin", "database": init["database"],
                                       "owner": init["owner"], "secret": init["secret"]}}
c["spec"]["externalClusters"] = [{"name": "origin", "plugin": {"name": plugin, "parameters": {
    "barmanObjectName": store, "serverName": name}}}]
yaml.safe_dump(c, open(dst, "w"), sort_keys=False)
PY
t1=$SECONDS
kubectl -n "$NS" apply --server-side --field-manager=restore-drill -f "$DIR/cluster-recovery.yaml" >/dev/null ||
  die "the recovery Cluster was refused: $(kubectl -n "$NS" apply --server-side --field-manager=restore-drill --dry-run=server -f "$DIR/cluster-recovery.yaml" 2>&1 | tail -2)"
ready=
for _ in $(seq 1 $((RESTORE_TIMEOUT / 5))); do
  ready=$(cond Ready)
  [ "$ready" = True ] && break
  sleep 5
done
restore_s=$((SECONDS - t1))
kubectl -n "$NS" get pods -l "cnpg.io/cluster=$PG" > "$DIR/pods-restore.txt" 2>&1
[ "$ready" = True ] || {
  kubectl -n "$NS" get cluster "$PG" -o jsonpath='{.status.phase}{": "}{.status.phaseReason}{"\n"}' 2>&1
  cat "$DIR/pods-restore.txt"
  die "the restored $PG not Ready within ${RESTORE_TIMEOUT}s"
}
ok "restored $PG Ready in ${restore_s} s (from the recovery Cluster's creation; $((SECONDS - t0)) s since the delete)"
echo "restore_seconds=$restore_s" > "$DIR/restore-time.txt"
kubectl -n "$NS" get cluster "$PG" -o jsonpath='{"     timeline "}{.status.timelineID}{", phase "}{.status.phase}{"\n"}'

echo "== 6. what came back"
snapshot > "$DIR/after.txt" || die "snapshot after the restore failed"
if cmp -s "$DIR/before.txt" "$DIR/after.txt"; then
  ok "the state is the one before the loss ($(wc -l < "$DIR/after.txt" | tr -d ' ') tables: row counts, sums, md5 of the rows)"
else
  bad "the state differs from before the loss:"; diff "$DIR/before.txt" "$DIR/after.txt" | sed 's/^/     /'
fi
if [ "$(balance "$acct_a")" = "$bal_a" ]; then ok "account $acct_a (in the base backup): balance $bal_a"
else bad "account $acct_a: balance '$(balance "$acct_a")', want $bal_a"; fi
if [ "$(balance "$acct_b")" = "$bal_b" ]; then ok "account $acct_b (only in the WAL archive): balance $bal_b"
else bad "account $acct_b: balance '$(balance "$acct_b")', want $bal_b"; fi

since=$(date -u +%Y-%m-%dT%H:%M:%SZ)
kubectl -n core delete pod -l app.kubernetes.io/name=ledger-worker --wait=false >/dev/null || bad "ledger-worker's pods not replaced"
kubectl -n core rollout status deployment/ledger-worker --timeout=180s >/dev/null || bad "ledger-worker not available again"
line=
for _ in $(seq 1 60); do
  line=$(kubectl -n core logs -l app.kubernetes.io/name=ledger-worker --since-time="$since" --tail=-1 --prefix 2>/dev/null |
    grep '"event":"ledger.reconcile"' | grep '"mode":"full"' | grep -E '"outcome":"success"|"reason":"(mismatches_found|pg_error)"' | head -1)
  [ -n "$line" ] && break
  sleep 5
done
echo "$line" > "$DIR/reconcile.txt"
if [ -z "$line" ]; then
  bad "no full reconciler run of a new ledger-worker leader within 300 s"
elif printf '%s' "$line" | grep -q '"outcome":"success"' && printf '%s' "$line" | grep -q '"mismatches":0'; then
  ok "ledger-worker's new leader: full reconcile, 0 mismatches: $(printf '%s' "$line" | python3 -c 'import sys,json
l=sys.stdin.read(); d=json.loads(l[l.index("{"):]); print(", ".join("%s %s" % (k, d[k]) for k in ("transactions","ledgers","accounts","mismatches","duration_ms") if k in d))')"
else
  bad "ledger-worker's full reconcile: $line"
fi

echo "== 7. back to Git"
kubectl -n "$NS" apply --server-side --force-conflicts --field-manager=restore-drill -f "$DIR/cluster-git.yaml" >/dev/null ||
  bad "the Cluster from Git not applied over the restored one"
left=$(kubectl -n "$NS" get cluster "$PG" -o jsonpath='{.spec.bootstrap.recovery.source}{.spec.externalClusters}{.metadata.annotations.cnpg\.io/skipEmptyWalArchiveCheck}')
if [ -z "$left" ]; then ok "the recovery bootstrap, its source and the skipped check are gone from the spec"; else bad "still in the spec: $left"; fi
resume
# Ready=True from before the suspend still stands right after the resume:
# request a reconcile and wait until Flux has handled it, so Ready is about
# Flux applying Git's data over the restored Cluster.
t=$(python3 -c 'import datetime as d; print(d.datetime.now(d.timezone.utc).strftime("%Y-%m-%dT%H:%M:%S.%fZ"))')
kubectl -n "$data_ns" annotate kustomization data --overwrite "reconcile.fluxcd.io/requestedAt=$t" >/dev/null
handled=
for _ in $(seq 1 150); do
  handled=$(kubectl -n "$data_ns" get kustomization data -o jsonpath='{.status.lastHandledReconcileAt}')
  [ "$handled" = "$t" ] && break
  sleep 2
done
ks=$(kubectl -n "$data_ns" get kustomization data -o jsonpath='{.status.conditions[?(@.type=="Ready")].status} {.status.lastAppliedRevision}')
if [ "$handled" = "$t" ] && [ "${ks%% *}" = True ]; then
  ok "Flux reconciled data over the restored Cluster (requested $t, handled), Ready on ${ks#* }"
else bad "Kustomization data: reconcile requested $t, handled '$handled', Ready '${ks%% *}': $(kubectl -n "$data_ns" get kustomization data -o jsonpath='{.status.conditions[?(@.type=="Ready")].message}')"; fi
arch=
for _ in $(seq 1 36); do arch=$(cond ContinuousArchiving); [ "$arch" = True ] && break; sleep 5; done
if [ "$arch" = True ]; then ok "the restored $PG archives its WAL again (ContinuousArchiving True)"
else bad "restored $PG: ContinuousArchiving '$arch': $(kubectl -n "$NS" get cluster "$PG" -o jsonpath='{.status.conditions[?(@.type=="ContinuousArchiving")].message}')"; fi
kubectl -n "$NS" delete backups.postgresql.cnpg.io "$bk" --wait=false >/dev/null 2>&1

echo "restore: ${restore_s} s; the drill: ${SECONDS} s"
if [ "$fail" = 0 ]; then echo "restore-drill: OK (logs: $DIR)"; else echo "restore-drill: FAIL (logs: $DIR)"; exit 1; fi
