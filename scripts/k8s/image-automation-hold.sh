#!/usr/bin/env bash
# Holds or releases the image input providers (image-NAME in flux-system,
# plan K3.5), so a check run sees the images it started with:
#   scripts/k8s/image-automation-hold.sh hold | release | status
#
# Every merge to main publishes new main images, and each provider moves to
# the new digest within its 3 minutes; the ResourceSet apps then rolls every
# pod. A check that runs meanwhile loses its port-forwards and pod logs (seen
# on the nightly of 2026-12-17: a merge mid-run rolled money-out's pods under
# money-out-check, whose GET /transfers then failed and whose fraud-engine log
# was the new pod's). nightly-local holds the providers after flux-order.sh;
# image-automation-check.sh releases them for its own run (that check is
# about following main) and holds them again after.
#
# hold sets fluxcd.controlplane.io/reconcile=disabled on each provider (Flux
# Operator then skips it; its status stays as it was) with its own field
# manager, so Flux's apply of flux-system, which doesn't set the annotation,
# leaves it alone. It then checks the hold: a forced reconcile (forceAt) must
# stay unhandled for 10 s (status.lastHandledForceAt is set only by a scan;
# lastHandledReconcileAt is set even when reconciliation is disabled), and waits for what the providers last exported to be
# rolled out: the ResourceSet apps reconciled, every Kustomization Ready on
# its current generation, every Deployment in core, money-out and partners
# rolled out (a merge just before the hold may still be rolling). release
# removes the annotation and forces a scan. pins (the rollback pins) is
# never held. SETTLE_TIMEOUT (default 600 s) bounds the wait for the
# Kustomizations. Refuses any context but kind-ledger.
set -uo pipefail
cd "$(dirname "$0")/../.." || exit 1
ctx=$(kubectl config current-context 2>/dev/null || true)
[[ "$ctx" == kind-ledger ]] || { echo "FAIL kubectl context is '$ctx', want kind-ledger (export KUBECONFIG=$PWD/.local/kubeconfig)"; exit 1; }

ANN=fluxcd.controlplane.io/reconcile
MANAGER=image-automation-hold
providers() { kubectl -n flux-system get resourcesetinputproviders -o name 2>/dev/null | sed -n 's#.*/\(image-.*\)#\1#p'; }
held() { [ "$(kubectl -n flux-system get resourcesetinputprovider "$1" -o jsonpath="{.metadata.annotations.fluxcd\.controlplane\.io/reconcile}" 2>/dev/null)" = disabled ]; }
handled() { kubectl -n flux-system get resourcesetinputprovider "$1" -o jsonpath='{.status.lastHandledForceAt}' 2>/dev/null; }
unsettled() { # Kustomizations not Ready on their current generation
  kubectl get kustomizations -A -o jsonpath='{range .items[*]}{.metadata.namespace}/{.metadata.name}{" "}{.metadata.generation}{" "}{.status.observedGeneration}{" "}{.status.conditions[?(@.type=="Ready")].status}{"\n"}{end}' 2>/dev/null |
    awk '$2 != $3 || $4 != "True" { print $1 }'
}
# RFC 3339 with microseconds (macOS's date has no %N).
utcnow() { python3 -c 'import datetime as d; print(d.datetime.now(d.timezone.utc).strftime("%Y-%m-%dT%H:%M:%S.%fZ"))'; }
request() {
  kubectl -n flux-system annotate resourcesetinputprovider "$1" --overwrite \
    "reconcile.fluxcd.io/requestedAt=$2" "reconcile.fluxcd.io/forceAt=$2" >/dev/null
}

P=() # a read loop, not mapfile: macOS's bash 3.2 has none
while IFS= read -r p; do P+=("$p"); done < <(providers)
[ "${#P[@]}" -gt 0 ] || { echo "FAIL no image providers in flux-system (image automation disabled?)"; exit 1; }
fail=0

case "${1:-}" in
  hold)
    for p in "${P[@]}"; do
      kubectl -n flux-system annotate resourcesetinputprovider "$p" --overwrite --field-manager="$MANAGER" "$ANN=disabled" >/dev/null ||
        { echo "FAIL $p: annotation not set"; fail=1; }
    done
    t=$(utcnow)
    for p in "${P[@]}"; do request "$p" "$t"; done
    sleep 10
    moved=()
    for p in "${P[@]}"; do
      held "$p" || { echo "FAIL $p: not held"; fail=1; }
      [ "$(handled "$p")" = "$t" ] && moved+=("$p")
    done
    if [ "${#moved[@]}" -gt 0 ]; then
      echo "FAIL a forced reconcile was handled while held: ${moved[*]}"; fail=1
    fi
    # Settle: whatever the providers exported last is rolled out.
    SECONDS=0
    kubectl -n flux-system annotate resourceset apps --overwrite "reconcile.fluxcd.io/requestedAt=$t" >/dev/null 2>&1
    until [ "$(kubectl -n flux-system get resourceset apps -o jsonpath='{.status.lastHandledReconcileAt}' 2>/dev/null)" = "$t" ] || [ "$SECONDS" -gt 120 ]; do sleep 2; done
    kubectl -n flux-system wait --for=condition=Ready resourceset/apps --timeout=5m >/dev/null 2>&1 || { echo "FAIL ResourceSet apps not Ready"; fail=1; }
    until [ -z "$(unsettled)" ] || [ "$SECONDS" -gt "${SETTLE_TIMEOUT:-600}" ]; do sleep 5; done
    [ -z "$(unsettled)" ] || { echo "FAIL Kustomizations not Ready on their generation: $(unsettled | tr '\n' ' ')"; fail=1; }
    for ns in core money-out partners; do
      for d in $(kubectl -n "$ns" get deployments -o name 2>/dev/null); do
        kubectl -n "$ns" rollout status "$d" --timeout=5m >/dev/null 2>&1 || { echo "FAIL $ns/${d#*/} not rolled out"; fail=1; }
      done
    done
    [ "$fail" = 0 ] && echo "image-automation-hold: ${#P[@]} providers held (a forced reconcile stayed unhandled for 10 s), apps settled in ${SECONDS}s"
    ;;
  release)
    for p in "${P[@]}"; do
      kubectl -n flux-system annotate resourcesetinputprovider "$p" --field-manager="$MANAGER" "$ANN-" >/dev/null 2>&1 || true
      held "$p" && { echo "FAIL $p: still held"; fail=1; }
    done
    t=$(utcnow)
    for p in "${P[@]}"; do request "$p" "$t"; done
    [ "$fail" = 0 ] && echo "image-automation-hold: ${#P[@]} providers released"
    ;;
  status)
    n=0
    for p in "${P[@]}"; do held "$p" && n=$((n + 1)); done
    echo "image-automation-hold: $n of ${#P[@]} providers held"
    ;;
  *)
    echo "usage: $0 hold|release|status" >&2; exit 2 ;;
esac
exit "$fail"
