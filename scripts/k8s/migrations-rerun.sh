#!/usr/bin/env bash
# A new migrations image reruns the migration Jobs (plan task K3.4, TRD §7.5):
#   1. before: the Jobs' UIDs, completion times and image, and the digest the
#      completed pods ran (their imageID);
#   2. with flux-system suspended (so the change isn't reverted), the
#      `migrations` Kustomization pins the image by that digest (spec.images):
#      the image reference changes, the bytes don't, as when K3.5's
#      automation moves to a new digest;
#   3. Flux must replace both Jobs (a Job's pod template is immutable; the
#      force annotation recreates them), wait for them, and be Ready: new
#      UIDs, completed after the change, on the pinned reference, and
#      `migrate` says "no change" (an up-to-date schema);
#   4. apps-core stays Ready; the pin is removed and flux-system resumed, and
#      the Jobs are back on the tag.
# Needs kubectl and flux; run after make k8s-up and scripts/k8s/flux-order.sh
# against a cluster that pulled the image (nightly-local.yml), not one with
# images loaded under a tag (kind-e2e.yml).
set -euo pipefail
cd "$(dirname "$0")/../.."
ctx=$(kubectl config current-context 2>/dev/null || true)
[[ "$ctx" == kind-ledger ]] || { echo "FAIL kubectl context is '$ctx', want kind-ledger (make k8s-up; export KUBECONFIG=$PWD/.local/kubeconfig)"; exit 1; }

IMAGE=ghcr.io/dydanz/ledger-migrations
JOBS=(migrate-core migrate-money-out)
fail=0
ok() { echo "ok   $*"; }
bad() { echo "FAIL $*"; fail=1; }
job() { kubectl -n core get job "$1" -o jsonpath="$2" 2>/dev/null; }
show() {
  local j
  for j in "${JOBS[@]}"; do
    printf '%-18s uid %s  completed %s  image %s\n' "$j" "$(job "$j" '{.metadata.uid}')" \
      "$(job "$j" '{.status.completionTime}')" "$(job "$j" '{.spec.template.spec.containers[0].image}')"
  done
}

restore() {
  echo "== restore: no pin, flux-system resumed"
  kubectl -n flux-system patch kustomization migrations --type json -p '[{"op":"remove","path":"/spec/images"}]' >/dev/null 2>&1 || true
  flux resume kustomization flux-system --timeout=5m >/dev/null 2>&1 || true
  flux reconcile kustomization migrations --timeout=10m >/dev/null || bad "migrations not Ready after the restore"
}

dir=.local/migrations-rerun
mkdir -p "$dir"
echo "== before"
show | tee "$dir/before.txt"
for j in "${JOBS[@]}"; do
  [ -n "$(job "$j" '{.status.completionTime}')" ] || { echo "FAIL job $j hasn't completed: run after scripts/k8s/flux-order.sh"; exit 1; }
done
digest=$(kubectl -n core get pods -l job-name=migrate-core -o jsonpath='{.items[0].status.containerStatuses[0].imageID}' | sed -n 's/.*@\(sha256:[0-9a-f]\{64\}\)$/\1/p')
[ -n "$digest" ] || { echo "FAIL no pulled digest in migrate-core's pod (images loaded under a tag?)"; exit 1; }
echo "   the pods ran $IMAGE@$digest"

echo "== migrations pinned to that digest"
trap restore EXIT
flux suspend kustomization flux-system
changed_at=$(date -u +%Y-%m-%dT%H:%M:%SZ)
kubectl -n flux-system patch kustomization migrations --type merge \
  -p "{\"spec\":{\"images\":[{\"name\":\"$IMAGE\",\"digest\":\"$digest\"}]}}"
SECONDS=0
if flux reconcile kustomization migrations --timeout=10m; then
  ok "migrations Ready again after ${SECONDS}s"
else
  bad "migrations not Ready after the image changed"
fi

echo "== after"
show | tee "$dir/after.txt"
for j in "${JOBS[@]}"; do
  before_uid=$(awk -v j="$j" '$1 == j {print $3}' "$dir/before.txt")
  uid=$(job "$j" '{.metadata.uid}'); done_at=$(job "$j" '{.status.completionTime}')
  img=$(job "$j" '{.spec.template.spec.containers[0].image}')
  if [ -n "$uid" ] && [ "$uid" != "$before_uid" ]; then ok "$j replaced (new uid)"; else bad "$j not replaced (uid $uid)"; fi
  if [ -n "$done_at" ] && [[ ! "$done_at" < "$changed_at" ]]; then ok "$j completed at $done_at, after the change at $changed_at"; else bad "$j not completed after the change ($done_at)"; fi
  if [[ "$img" == *"@$digest" ]]; then ok "$j runs the pinned reference"; else bad "$j runs $img, not the pin"; fi
done
for c in migrate migrate-payout; do
  if kubectl -n core logs job/migrate-core -c "$c" 2>/dev/null | grep -q 'no change'; then ok "migrate-core/$c: no change (schema already current)"; else bad "migrate-core/$c didn't report 'no change'"; fi
done
if kubectl -n core logs job/migrate-money-out 2>/dev/null | grep -q 'no change'; then ok "migrate-money-out: no change"; else bad "migrate-money-out didn't report 'no change'"; fi
if [ "$(kubectl -n flux-system get kustomization apps-core -o jsonpath='{.status.conditions[?(@.type=="Ready")].status}')" = True ]; then
  ok "apps-core still Ready"
else
  bad "apps-core not Ready"
fi
flux events --for Kustomization/migrations -n flux-system 2>/dev/null | tail -5 || true

trap - EXIT
restore
for j in "${JOBS[@]}"; do
  img=$(job "$j" '{.spec.template.spec.containers[0].image}')
  if [[ "$img" != *@sha256:* ]] && [ -n "$(job "$j" '{.status.completionTime}')" ]; then ok "$j back on $img, completed"; else bad "$j after the restore: $img"; fi
done

if [ "$fail" -ne 0 ]; then echo "migrations-rerun: FAIL"; exit 1; fi
echo "migrations-rerun: OK"
