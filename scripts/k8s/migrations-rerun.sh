#!/usr/bin/env bash
# A new migrations image reruns the migration Jobs (plan tasks K3.4, K3.5,
# TRD §7.5):
#   1. before: the Jobs' UIDs, completion times and image, and the digest the
#      completed pods ran (their imageID);
#   2. the `migrations` Kustomization (rendered by the ResourceSet apps, K3.5)
#      is frozen (fluxcd.controlplane.io/reconcile: disabled, so the
#      ResourceSet leaves it alone) and its image reference changed, the bytes
#      not: with image automation (main@digest pinned) it goes to the bare
#      main tag; without it (the overlay's main tag) to main@digest. Either
#      way the template changes, as when the automation moves to a new digest;
#   3. Flux must replace both Jobs (a Job's pod template is immutable; the
#      force annotation recreates them), wait for them, and be Ready: new
#      UIDs, completed after the change, on the new reference, and `migrate`
#      says "no change" (an up-to-date schema);
#   4. apps-core stays Ready; the Kustomization is unfrozen and rendered again,
#      and the Jobs are back on the reference they had.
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
  echo "== restore: unfrozen, rendered again by the ResourceSet apps"
  kubectl -n core patch kustomization migrations --type json -p '[{"op":"remove","path":"/spec/images"}]' >/dev/null 2>&1 || true
  kubectl -n core annotate kustomization migrations fluxcd.controlplane.io/reconcile- >/dev/null 2>&1 || true
  kubectl -n flux-system annotate resourceset apps --overwrite "reconcile.fluxcd.io/requestedAt=$(python3 -c 'import datetime as d; print(d.datetime.now(d.timezone.utc).strftime("%Y-%m-%dT%H:%M:%S.%fZ"))')" >/dev/null 2>&1 || true
  kubectl -n flux-system wait --for=condition=Ready resourceset/apps --timeout=5m >/dev/null 2>&1 || bad "ResourceSet apps not Ready after the restore"
  for _ in $(seq 1 60); do [ "$(images)" = "$before_images" ] && break; sleep 2; done
  [ "$(images)" = "$before_images" ] || bad "migrations images after the restore: $(images), want $before_images"
  flux reconcile kustomization migrations -n core --timeout=10m >/dev/null || bad "migrations not Ready after the restore"
}
images() { kubectl -n core get kustomization migrations -o jsonpath='{.spec.images}'; }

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

before_images=$(images)
if [[ "$before_images" == *"$digest"* ]]; then
  new_ref="$IMAGE:main"; patch="{\"spec\":{\"images\":[{\"name\":\"$IMAGE\",\"newTag\":\"main\"}]}}"
else
  new_ref="$IMAGE:main@$digest"; patch="{\"spec\":{\"images\":[{\"name\":\"$IMAGE\",\"newTag\":\"main\",\"digest\":\"$digest\"}]}}"
fi
echo "== migrations frozen and moved to $new_ref (was: ${before_images:-the overlay tag})"
trap restore EXIT
kubectl -n core annotate kustomization migrations --overwrite fluxcd.controlplane.io/reconcile=disabled >/dev/null
changed_at=$(date -u +%Y-%m-%dT%H:%M:%SZ)
kubectl -n core patch kustomization migrations --type merge -p "$patch"
SECONDS=0
if flux reconcile kustomization migrations -n core --timeout=10m; then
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
  if [ "$img" = "$new_ref" ]; then ok "$j runs $new_ref"; else bad "$j runs $img, not $new_ref"; fi
done
for c in migrate migrate-payout; do
  if kubectl -n core logs job/migrate-core -c "$c" 2>/dev/null | grep -q 'no change'; then ok "migrate-core/$c: no change (schema already current)"; else bad "migrate-core/$c didn't report 'no change'"; fi
done
if kubectl -n core logs job/migrate-money-out 2>/dev/null | grep -q 'no change'; then ok "migrate-money-out: no change"; else bad "migrate-money-out didn't report 'no change'"; fi
# apps-core stays Ready: nothing in the rerun gives it a new generation, so it
# doesn't reconcile while migrations is rerunning. (K4.4 dry run #254 caught
# one that did: leader-once had left spec.suspend: false, set by kubectl, which
# the ResourceSet apps took away at its next apply, inside this window, and
# apps-core was DependencyNotReady until its 10 s retry. leader-once now
# removes the field.) Its condition is printed, and the events on a failure.
ks_state() { kubectl -n core get kustomization apps-core -o jsonpath='{.status.conditions[?(@.type=="Ready")].status} {.status.conditions[?(@.type=="Ready")].reason} gen {.metadata.generation} observed {.status.observedGeneration} handled {.status.lastHandledReconcileAt}: {.status.conditions[?(@.type=="Ready")].message}'; }
state=$(ks_state)
echo "   apps-core right after the rerun: $state"
if [ "${state%% *}" = True ]; then
  ok "apps-core still Ready"
else
  bad "apps-core not Ready: ${state%%:*}"
  kubectl -n core get events --field-selector involvedObject.kind=Kustomization --sort-by=.lastTimestamp 2>/dev/null | tail -8 || true
  kubectl -n flux-system get events --field-selector involvedObject.name=apps --sort-by=.lastTimestamp 2>/dev/null | tail -4 || true
fi
flux events --for Kustomization/migrations -n core 2>/dev/null | tail -5 || true

trap - EXIT
restore
for j in "${JOBS[@]}"; do
  img=$(job "$j" '{.spec.template.spec.containers[0].image}')
  was=$(awk -v j="$j" '$1 == j {print $7}' "$dir/before.txt")
  if [ "$img" = "$was" ] && [ -n "$(job "$j" '{.status.completionTime}')" ]; then ok "$j back on $img, completed"; else bad "$j after the restore: $img, want $was"; fi
done

if [ "$fail" -ne 0 ]; then echo "migrations-rerun: FAIL"; exit 1; fi
echo "migrations-rerun: OK"
