#!/usr/bin/env bash
# make k8s-upgrade-drill (plan task K5.6, TRD §17 phase 5): the local
# cluster's upgrades, one after another, on a cluster that make k8s-up built
# from an older Git ref (and node image), with Flux following that ref.
#
#   1. Flux: Flux's Git ref moves to UPGRADE_TO (the ConfigMap
#      flux-runtime-info's sync_ref, as a merge to main moves main), with
#      the OCIRepository of the CloudNativePG chart held (kustomize-
#      controller skips it: kustomize.toolkit.fluxcd.io/reconcile=disabled),
#      so the change that lands is Git's FluxInstance distribution. A held
#      Kustomization would hold its dependants too (a suspend changes its
#      generation, so it isn't Ready for dependsOn: first run). Flux's
#      controllers are replaced; every Kustomization must be Ready at
#      UPGRADE_TO's commit, and no app pod may restart or be replaced.
#   2. An operator: the OCIRepository is released, so the CloudNativePG chart of
#      UPGRADE_TO is installed (the change Renovate's PR makes: Renovate
#      isn't installed on the repository, plan amendment). The operator rolls
#      out; ledger-pg's instance must be restarted by it (the instance
#      manager follows the operator's version), the Cluster must be Ready and
#      archiving, smoke-ledger must pass, and no app pod may restart.
#   3. The node image (only with NODE_IMAGE_TO): kind can't upgrade nodes in
#      place, so the cluster is replaced and the data restored, timed:
#      restore-drill PHASE=export (a base backup, the state, the backups
#      copied to this machine) → make k8s-down → make k8s-up with
#      NODE_IMAGE_TO → Flux's chain (flux-order.sh) → restore-drill
#      PHASE=import (the backups copied in, ledger-pg restored, the state
#      compared, a full reconcile) → the smokes. Every node must run the new
#      image's Kubernetes version.
#
# UPGRADE_TO   Git ref to move to, refs/heads/<branch> (required; pushed).
# NODE_IMAGE_TO  kind node image for step 3 (by digest); empty skips it.
# NODE_IMAGE_FROM  the image the cluster was made with (k8s-down plans with
#              it: another image makes the cluster's kubeconfig unknown to
#              Terraform, first run: "dial tcp [::1]:80"); empty: the default.
# K8S_UP_ARGS  make variables for step 3's k8s-down and k8s-up, as the
#              cluster was made (e.g. "APPS_OVERLAY=ci LOAD_IMAGES=1
#              IMAGE_TAG=ci MONEY_OUT=0").
# Run against .local/kubeconfig; refuses any context but kind-ledger. The
# report is .local/k8s-upgrade-drill/report.txt. Bash 3.2-safe (the Mac).
set -uo pipefail
cd "$(dirname "$0")/../.." || exit 1
# shellcheck source=scripts/lib/flux-ns.sh
. scripts/lib/flux-ns.sh

UPGRADE_TO=${UPGRADE_TO:?UPGRADE_TO: the Git ref to upgrade to, refs/heads/<branch>}
NODE_IMAGE_TO=${NODE_IMAGE_TO:-}
NODE_IMAGE_FROM=${NODE_IMAGE_FROM:-}
K8S_UP_ARGS=${K8S_UP_ARGS:-}
WAIT=${WAIT:-900}   # seconds for each step's rollout
DIR=.local/k8s-upgrade-drill
mkdir -p "$DIR"
exec > >(tee "$DIR/report.txt") 2>&1
ctx=$(kubectl config current-context)
[ "$ctx" = kind-ledger ] || { echo "FAIL kubectl context is $ctx, want kind-ledger"; exit 1; }

fail=0
ok() { echo "ok   $*"; }
bad() { echo "FAIL $*"; fail=1; }
die() { echo "FAIL $*"; echo "upgrade-drill: FAIL (logs: $DIR)"; exit 1; }
now() { date -u +%H:%M:%S; }
SECONDS=0

# Pods of the apps (Running ones; a Job's finished pods don't count): name,
# uid and each container's restart count. Step 1 and 2 compare them.
APP_NS="core money-out"
app_pods() {
  local ns
  for ns in $APP_NS; do
    kubectl -n "$ns" get pods --field-selector=status.phase=Running \
      -o jsonpath='{range .items[*]}{.metadata.namespace}/{.metadata.name} {.metadata.uid} {range .status.containerStatuses[*]}{.restartCount},{end}{"\n"}{end}' 2>/dev/null
  done | sort
}
same_pods() { # label, the file from before
  app_pods > "$DIR/pods-$1.txt"
  if cmp -s "$2" "$DIR/pods-$1.txt"; then
    ok "no app pod restarted or replaced ($(grep -c . "$2" | tr -d ' ') pods in $APP_NS)"
  else
    bad "app pods changed ($1):"; diff "$2" "$DIR/pods-$1.txt" | sed 's/^/     /'
  fi
}
flux_version() { kubectl -n flux-system get fluxinstance flux -o jsonpath='{.status.lastAppliedRevision}' 2>/dev/null; }
controllers() { kubectl -n flux-system get deployments -o jsonpath='{range .items[*]}{.metadata.name}={.spec.template.spec.containers[0].image}{" "}{end}' 2>/dev/null; }
pg_pod() { kubectl -n data get pod -l cnpg.io/cluster=ledger-pg,cnpg.io/instanceRole=primary -o jsonpath='{.items[0].metadata.name} {.items[0].metadata.uid} {.items[0].metadata.annotations.cnpg\.io/operatorVersion}' 2>/dev/null; }
pg_cond() { kubectl -n data get cluster ledger-pg -o jsonpath="{.status.conditions[?(@.type==\"$1\")].status}" 2>/dev/null; }
operator_image() { kubectl -n cnpg-system get deployments -o jsonpath='{range .items[*]}{.spec.template.spec.containers[0].image}{" "}{end}' 2>/dev/null | tr ' ' '\n' | grep cloudnative-pg | head -1; }
hr_chart() { kubectl -n cnpg-system get helmrelease cloudnative-pg -o jsonpath='{.status.history[0].chartVersion}' 2>/dev/null; }
reconcile() { # kustomization: request a reconcile now
  kubectl -n "$(ks_ns "$1")" annotate kustomization "$1" --overwrite "reconcile.fluxcd.io/requestedAt=$(date +%s)" >/dev/null
}
# Every Kustomization (but those named) Ready at the commit; prints the ones that aren't.
not_at() { # sha, kustomizations to skip
  kubectl get kustomizations -A -o jsonpath='{range .items[*]}{.metadata.name} {.status.lastAppliedRevision} {.status.conditions[?(@.type=="Ready")].status}{"\n"}{end}' |
    awk -v sha="$1" -v skip=" $2 " 'index(skip, " " $1 " ") == 0 && !($2 ~ sha "$" && $3 == "True") {print $1 "(" $2 " " $3 ")"}'
}
smoke_ledger() { SMOKES=smoke-ledger LEADER=0 OBS_WAIT=1s scripts/k8s/smoke.sh >"$DIR/smoke-$1.log" 2>&1; }

held=0
hold() {
  kubectl -n cnpg-system annotate ocirepository cloudnative-pg --overwrite kustomize.toolkit.fluxcd.io/reconcile=disabled >/dev/null && held=1
}
release() {
  [ "$held" = 1 ] || return 0
  kubectl -n cnpg-system annotate ocirepository cloudnative-pg kustomize.toolkit.fluxcd.io/reconcile- >/dev/null 2>&1
  held=0
}
trap release EXIT

echo "== 0. the starting point"
from=$(kubectl -n flux-system get configmap flux-runtime-info -o jsonpath='{.data.sync_ref}')
[ -n "$from" ] || from=refs/heads/main
echo "     Git ref $from → $UPGRADE_TO"
echo "     Flux $(flux_version)"
echo "     controllers: $(controllers)"
echo "     CloudNativePG chart $(hr_chart), operator $(operator_image)"
echo "     ledger-pg primary (name uid operatorVersion): $(pg_pod)"
echo "     nodes: $(kubectl get nodes -o jsonpath='{range .items[*]}{.metadata.name}={.status.nodeInfo.kubeletVersion} {end}')"
app_pods > "$DIR/pods-before.txt"
[ -s "$DIR/pods-before.txt" ] || die "no app pods running in $APP_NS"
[ "$(not_at "" "")" = "" ] || echo "     not Ready yet: $(not_at "" "")"
flux_before=$(flux_version); ctl_before=$(controllers); pg_before=$(pg_pod); op_before=$(operator_image); chart_before=$(hr_chart)

echo "== 1. Flux: the Git ref moves, the CloudNativePG chart held ($(now))"
hold || die "could not hold OCIRepository cnpg-system/cloudnative-pg"
ok "OCIRepository cnpg-system/cloudnative-pg held (kustomize-controller skips it)"
t1=$SECONDS
kubectl -n flux-system patch configmap flux-runtime-info --type=merge -p "{\"data\":{\"sync_ref\":\"$UPGRADE_TO\"}}" >/dev/null ||
  die "flux-runtime-info not patched"
reconcile flux-system
rev=
for _ in $(seq 1 $((WAIT / 5))); do
  rev=$(kubectl -n flux-system get gitrepository flux-system -o jsonpath='{.status.artifact.revision}' 2>/dev/null)
  case "$rev" in "$UPGRADE_TO@"*) break ;; esac
  reconcile flux-system 2>/dev/null; sleep 5
done
case "$rev" in "$UPGRADE_TO@"*) ok "Flux's source follows $rev after $((SECONDS - t1)) s" ;; *) die "GitRepository flux-system at '$rev', want $UPGRADE_TO" ;; esac
sha=${rev##*:}
want_flux=$(git show "${sha}:platform/clusters/local/flux-system/flux-instance.yaml" 2>/dev/null | sed -n 's/^ *version: "\(.*\)"/\1/p' | head -1)
fv=
for _ in $(seq 1 $((WAIT / 5))); do
  fv=$(flux_version)
  ready=$(kubectl -n flux-system get fluxinstance flux -o jsonpath='{.status.conditions[?(@.type=="Ready")].status}')
  [ "$fv" != "$flux_before" ] && [ "$ready" = True ] && break
  sleep 5
done
if [ "$fv" != "$flux_before" ] && [ "$ready" = True ]; then
  ok "FluxInstance Ready on $fv (Git asks for ${want_flux:-?}; was $flux_before) after $((SECONDS - t1)) s"
else bad "FluxInstance: '$fv' Ready '$ready', want a new version than $flux_before (Git asks for ${want_flux:-?})"; fi
left=
for _ in $(seq 1 $((WAIT / 5))); do
  left=$(not_at "$sha" "")
  [ -z "$left" ] && break
  sleep 5
done
if [ -z "$left" ]; then ok "every Kustomization Ready at ${sha:0:12} after $((SECONDS - t1)) s"
else bad "Kustomizations not Ready at ${sha:0:12}: $left"; fi
ctl_after=$(controllers)
echo "     controllers now: $ctl_after"
if [ "$ctl_after" != "$ctl_before" ]; then ok "Flux's controllers replaced"; else bad "Flux's controllers' images unchanged"; fi
same_pods flux "$DIR/pods-before.txt"
chart=$(hr_chart)
if [ "${chart%%+*}" = "${chart_before%%+*}" ]; then ok "the CloudNativePG chart still ${chart%%+*} (held)"
else bad "the CloudNativePG chart moved to $chart while held"; fi
echo "     step 1: $((SECONDS - t1)) s"

echo "== 2. CloudNativePG: the chart released ($(now))"
want_chart=$(git show "${sha}:platform/infrastructure/controllers/cloudnative-pg.yaml" 2>/dev/null | sed -n 's/^ *tag: "\(.*\)"/\1/p' | head -1)
app_pods > "$DIR/pods-before-cnpg.txt"
t2=$SECONDS
release; reconcile infra-controllers
: > "$DIR/cnpg-phases.txt"
last=; pg_now=; chart=
for _ in $(seq 1 $((WAIT / 2))); do
  chart=$(hr_chart)
  pg_now=$(pg_pod)
  p="$(kubectl -n data get cluster ledger-pg -o jsonpath='{.status.phase}' 2>/dev/null) | pod $(echo "$pg_now" | cut -d' ' -f1,3)"
  [ "$p" != "$last" ] && echo "$(now) +$((SECONDS - t2))s $p" >> "$DIR/cnpg-phases.txt" && last=$p
  # Done: the chart Git asks for (Helm adds +<digest>), a new instance pod
  # (its uid: the operatorVersion annotation changes first, on the old pod),
  # and the Cluster Ready.
  [ "${chart%%+*}" = "$want_chart" ] && [ -n "$pg_now" ] &&
    [ "$(echo "$pg_now" | cut -d' ' -f2)" != "$(echo "$pg_before" | cut -d' ' -f2)" ] &&
    [ "$(pg_cond Ready)" = True ] && break
  sleep 2
done
sed 's/^/     /' "$DIR/cnpg-phases.txt"
if [ "${chart%%+*}" = "$want_chart" ]; then ok "HelmRelease cloudnative-pg on chart $chart (was $chart_before); operator $(operator_image) (was $op_before)"
else bad "HelmRelease cloudnative-pg on chart '$chart', want $want_chart: $(kubectl -n cnpg-system get helmrelease cloudnative-pg -o jsonpath='{.status.conditions[?(@.type=="Ready")].message}')"; fi
if [ -n "$pg_now" ] && [ "$(echo "$pg_now" | cut -d' ' -f2)" != "$(echo "$pg_before" | cut -d' ' -f2)" ]; then
  ok "ledger-pg's instance restarted by the operator: $pg_before → $pg_now"
else bad "ledger-pg's instance not replaced: before '$pg_before', now '$pg_now'"; fi
if [ "$(pg_cond Ready)" = True ]; then ok "Cluster ledger-pg Ready after $((SECONDS - t2)) s"; else bad "Cluster ledger-pg Ready '$(pg_cond Ready)'"; fi
arch=
for _ in $(seq 1 36); do arch=$(pg_cond ContinuousArchiving); [ "$arch" = True ] && break; sleep 5; done
if [ "$arch" = True ]; then ok "ledger-pg archives its WAL (ContinuousArchiving True)"; else bad "ContinuousArchiving '$arch'"; fi
left=
for _ in $(seq 1 $((WAIT / 5))); do
  left=$(not_at "$sha" "")
  [ -z "$left" ] && break
  sleep 5
done
if [ -z "$left" ]; then ok "every Kustomization Ready at ${sha:0:12}"; else bad "Kustomizations not Ready at ${sha:0:12}: $left"; fi
if smoke_ledger cnpg; then ok "smoke-ledger after the operator upgrade"
else bad "smoke-ledger after the operator upgrade: $(grep -E '^FAIL' "$DIR/smoke-cnpg.log" | head -3)"; fi
same_pods cnpg "$DIR/pods-before-cnpg.txt"
echo "     step 2: $((SECONDS - t2)) s"

if [ -z "$NODE_IMAGE_TO" ]; then
  echo "== 3. the node image: skipped (NODE_IMAGE_TO not set)"
else
  echo "== 3. the node image: a new cluster on $NODE_IMAGE_TO, the data restored ($(now))"
  want_k8s=$(echo "$NODE_IMAGE_TO" | sed -n 's/^[^:]*:\(v[0-9.]*\)@.*/\1/p')
  t3=$SECONDS
  if PHASE="export" scripts/k8s/restore-drill.sh > "$DIR/restore-export.log" 2>&1; then
    ok "$(grep -E '^ok +export:' "$DIR/restore-export.log" | sed 's/^ok *//') ($((SECONDS - t3)) s)"
  else
    sed 's/^/     /' "$DIR/restore-export.log" | tail -15; die "restore-drill PHASE=export failed"
  fi
  td=$SECONDS
  # shellcheck disable=SC2086 # K8S_UP_ARGS is a list of make variables
  make k8s-down $K8S_UP_ARGS SYNC_REF="$UPGRADE_TO" ${NODE_IMAGE_FROM:+NODE_IMAGE="$NODE_IMAGE_FROM"} > "$DIR/k8s-down.log" 2>&1 || { tail -15 "$DIR/k8s-down.log"; die "make k8s-down failed"; }
  ok "old cluster destroyed in $((SECONDS - td)) s (nothing left)"
  tu=$SECONDS
  # shellcheck disable=SC2086
  make k8s-up $K8S_UP_ARGS SYNC_REF="$UPGRADE_TO" NODE_IMAGE="$NODE_IMAGE_TO" > "$DIR/k8s-up.log" 2>&1 || { tail -15 "$DIR/k8s-up.log"; die "make k8s-up failed"; }
  ok "new cluster up in $((SECONDS - tu)) s"
  nodes=$(kubectl get nodes -o jsonpath='{range .items[*]}{.metadata.name}={.status.nodeInfo.kubeletVersion}{" "}{end}')
  echo "     nodes: $nodes"
  if [ -n "$want_k8s" ] && [ "$(echo "$nodes" | tr ' ' '\n' | grep -c .)" = "$(echo "$nodes" | tr ' ' '\n' | grep -c "=$want_k8s$")" ]; then
    ok "every node runs Kubernetes $want_k8s"
  else bad "nodes: $nodes; want $want_k8s on each"; fi
  tf=$SECONDS
  if scripts/k8s/flux-order.sh > "$DIR/flux-order.log" 2>&1; then ok "Flux's chain deployed everything in order in $((SECONDS - tf)) s"
  else tail -15 "$DIR/flux-order.log"; die "flux-order.sh failed on the new cluster"; fi
  tr=$SECONDS
  if PHASE="import" scripts/k8s/restore-drill.sh > "$DIR/restore-import.log" 2>&1; then
    grep -E '^(ok|FAIL)' "$DIR/restore-import.log" | sed 's/^/     /'
    ok "data restored and checked on the new cluster in $((SECONDS - tr)) s ($(grep -E '^restore:' "$DIR/restore-import.log"))"
  else
    grep -E '^(ok|FAIL)' "$DIR/restore-import.log" | sed 's/^/     /'; bad "restore-drill PHASE=import failed"
  fi
  if LEADER=0 scripts/k8s/smoke.sh > "$DIR/smoke-node.log" 2>&1; then ok "the smokes on the new cluster: $(grep -c '^ok' "$DIR/smoke-node.log" | tr -d ' ') ok"
  else bad "the smokes on the new cluster: $(grep -E '^FAIL' "$DIR/smoke-node.log" | head -5)"; fi
  echo "     step 3: $((SECONDS - t3)) s (export $((td - t3)) s, down $((tu - td)) s, up $((tf - tu)) s, Flux's chain $((tr - tf)) s, restore and checks $((SECONDS - tr)) s)"
fi

echo "upgrade-drill: ${SECONDS} s"
if [ "$fail" = 0 ]; then echo "upgrade-drill: OK (logs: $DIR)"; else echo "upgrade-drill: FAIL (logs: $DIR)"; exit 1; fi
