#!/usr/bin/env bash
# prune-keeps-state (plan K3.2 Step 2, Review Focus 1, TRD §7.6): a commit
# that drops the CNPG Cluster, its Database and the topics from the data
# stores must not delete them. Flux's `data` Kustomization prunes what leaves
# Git, so those objects carry kustomize.toolkit.fluxcd.io/prune: disabled.
#
# On a cluster where Flux has deployed the app and the smokes have written to
# it (nightly-local.yml runs it after make k8s-smoke):
#   1. record the ledger's transaction count, the objects' UIDs, the topics'
#      end offsets and the consumer groups' committed offsets;
#   2. point `data` at deploy/k8s/tests/prune-keeps-state (the same stores
#      without those objects, as a bad commit would leave them; flux-system
#      is suspended meanwhile so it doesn't put the path back) and reconcile;
#   3. check Flux no longer lists them, then that they are all still there,
#      unchanged, and the database answers with the same count;
#   4. put the path back (also on failure) and reconcile.
# Exit 1 on any difference. Refuses any context but kind-ledger.
set -euo pipefail
cd "$(dirname "$0")/../.."
ctx=$(kubectl config current-context 2>/dev/null || true)
[[ "$ctx" == kind-ledger ]] || { echo "FAIL kubectl context is '$ctx', want kind-ledger (make k8s-up; export KUBECONFIG=$PWD/.local/kubeconfig)"; exit 1; }

FIXTURE=./deploy/k8s/tests/prune-keeps-state
SETTLE="${SETTLE:-60}"   # seconds for a deletion to show, had one started
fail=0
ok() { echo "ok   $*"; }
bad() { echo "FAIL $*"; fail=1; }

broker() { kubectl -n data exec ledger-dual-role-0 -c kafka -- env KAFKA_HEAP_OPTS=-Xmx128m "$@"; }
tx_count() {
  local pod
  pod=$(kubectl -n data get pod -l cnpg.io/cluster=ledger-pg,cnpg.io/instanceRole=primary -o name 2>/dev/null)
  [ -n "$pod" ] || { echo "no-primary"; return; }
  kubectl -n data exec "$pod" -c postgres -- psql -XtAq -d auth -c 'SELECT count(*) FROM ledger.transactions' 2>/dev/null || echo "no-answer"
}
uids() {
  kubectl -n data get clusters.postgresql.cnpg.io,databases.postgresql.cnpg.io,kafkatopics.kafka.strimzi.io \
    -o jsonpath='{range .items[*]}{.kind}/{.metadata.name} {.metadata.uid}{"\n"}{end}' 2>/dev/null | sort
}
end_offsets() {
  broker /opt/kafka/bin/kafka-get-offsets.sh --bootstrap-server localhost:9092 --topic '(ledger|money-out)\..+' 2>/dev/null | sort || true
}
group_offsets() {
  broker /opt/kafka/bin/kafka-consumer-groups.sh --bootstrap-server localhost:9092 --describe --all-groups 2>/dev/null |
    awk '$2 ~ /^(ledger|money-out)\./ {print $1, $2, $3, $4}' | sort || true
}
inventory() { kubectl -n flux-system get kustomization data -o jsonpath='{range .status.inventory.entries[*]}{.id}{"\n"}{end}'; }
snapshot() {
  { echo "transactions: $(tx_count)"; uids; end_offsets; group_offsets; } >"$1"
}

restore() {
  echo "== restore: data back to its own path, flux-system resumed"
  kubectl -n flux-system patch kustomization data --type merge -p '{"spec":{"path":"./deploy/k8s/overlays/local/data"}}' >/dev/null || true
  flux resume kustomization flux-system --timeout=5m >/dev/null 2>&1 || true
  flux reconcile kustomization data --timeout=10m || bad "data not Ready after the restore"
}

dir=.local/prune-keeps-state
mkdir -p "$dir"
echo "== before"
snapshot "$dir/before.txt"
cat "$dir/before.txt"
n=$(sed -n 's/^transactions: //p' "$dir/before.txt")
[[ "$n" =~ ^[0-9]+$ && "$n" -gt 0 ]] || { echo "FAIL no transactions to keep ($n): run make k8s-smoke first"; exit 1; }
grep -q '^Cluster/ledger-pg ' "$dir/before.txt" || { echo "FAIL no Cluster ledger-pg before the test"; exit 1; }
[ "$(grep -c '^KafkaTopic/' "$dir/before.txt")" -eq 6 ] || { echo "FAIL want 6 KafkaTopics before the test"; exit 1; }
grep -Eq '^ledger\.events\.v1:[0-9]+:[1-9]' "$dir/before.txt" || { echo "FAIL ledger.events.v1 holds no messages: nothing to keep"; exit 1; }

echo "== data without the Cluster, the Database and the topics ($FIXTURE)"
trap restore EXIT
flux suspend kustomization flux-system
kubectl -n flux-system patch kustomization data --type merge -p "{\"spec\":{\"path\":\"$FIXTURE\"}}"
flux reconcile kustomization data --timeout=10m
inventory >"$dir/inventory.txt"
if grep -Eq '_(Cluster|Database|KafkaTopic)$' "$dir/inventory.txt"; then
  bad "Flux still lists them; the test didn't remove them from Git's view"
else
  ok "Flux's inventory of data no longer lists the Cluster, the Database or the topics ($(wc -l <"$dir/inventory.txt") entries)"
fi
echo "   waiting ${SETTLE}s for any deletion to show"
sleep "$SETTLE"

echo "== after"
snapshot "$dir/after.txt"
cat "$dir/after.txt"
if diff -u "$dir/before.txt" "$dir/after.txt" >"$dir/diff.txt"; then
  ok "same transaction count ($n), same Cluster, Database and topic UIDs, same end and committed offsets"
else
  cat "$dir/diff.txt"
  bad "state changed after the objects left Git"
fi
if kubectl -n data wait --for=condition=Ready cluster.postgresql.cnpg.io/ledger-pg --timeout=60s >/dev/null 2>&1; then
  ok "Cluster ledger-pg Ready"
else
  bad "Cluster ledger-pg not Ready"
fi

trap - EXIT
restore
if inventory | grep -q '_Cluster$'; then ok "data lists the Cluster again"; else bad "data doesn't list the Cluster after the restore"; fi

if [ "$fail" -ne 0 ]; then echo "prune-keeps-state: FAIL"; exit 1; fi
echo "prune-keeps-state: OK"
