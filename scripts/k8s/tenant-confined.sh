#!/usr/bin/env bash
# make k8s-tenant-confined (TRD §7.4, §16 Review Focus 5, plan task K4.4): a
# zone tenant can write only in its own namespace.
#   1. every zone Kustomization lives in its zone's namespace and runs as
#      that namespace's ServiceAccount deployer; the platform's (flux-system)
#      run as Flux itself;
#   2. kubectl auth can-i, for each zone's deployer (data, core, partners,
#      money-out): ConfigMaps in its own namespace yes, in every other zone
#      no; nothing cluster-wide (namespaces, ClusterRoleBindings); in its own
#      namespace no RoleBindings and no Secrets; and the plan's line, the
#      money-out deployer can't create Deployments in core;
#   3. Flux itself: two Kustomizations of the money-out tenant on
#      deploy/k8s/tests/tenant-confined. The control writes both its
#      ConfigMaps in money-out and becomes Ready; the escape writes its second
#      one in core and must fail as forbidden for
#      system:serviceaccount:money-out:deployer, with neither ConfigMap
#      created (Flux dry-runs every object before applying any).
# Both Kustomizations are deleted on exit (prune removes the control's
# ConfigMaps). Run against .local/kubeconfig (make k8s-up), whether money-out
# is on or off (the tenants are always there); refuses any context but
# kind-ledger. Logs in .local/tenant-confined. Bash 3.2-safe (the Mac).
# shellcheck disable=SC2016  # check() evals its condition later
set -uo pipefail
cd "$(dirname "$0")/../.." || exit 1
ctx=$(kubectl config current-context 2>/dev/null || true)
[[ "$ctx" == kind-ledger ]] || { echo "FAIL kubectl context is '$ctx', want kind-ledger (make k8s-up; export KUBECONFIG=$PWD/.local/kubeconfig)"; exit 1; }

TENANTS="data core partners money-out"
TENANT=money-out ESCAPE_TO=core
FIXTURE=./deploy/k8s/tests/tenant-confined
WAIT=${WAIT:-180}   # seconds for each test Kustomization to settle
DIR=.local/tenant-confined
mkdir -p "$DIR"
fail=0
check() { if eval "$2"; then echo "ok   $1"; else echo "FAIL $1"; fail=1; fi; }
can() { kubectl auth can-i "$@" 2>/dev/null; }   # yes / no

echo "== 1. the zone Kustomizations run as their tenant"
kubectl get kustomizations.kustomize.toolkit.fluxcd.io -A \
  -o jsonpath='{range .items[*]}{.metadata.namespace}{" "}{.metadata.name}{" "}{.spec.serviceAccountName}{"\n"}{end}' > "$DIR/kustomizations.txt"
[ -s "$DIR/kustomizations.txt" ] || { echo "FAIL no Flux Kustomizations listed"; exit 1; }
while read -r ns name sa; do
  case " $TENANTS " in
    *" $ns "*) check "Kustomization $ns/$name runs as deployer" '[ "$sa" = deployer ]' ;;
    *) check "Kustomization $ns/$name runs as Flux (${sa:-no account set})" '[ "$ns" = flux-system ] && [ -z "$sa" ]' ;;
  esac
done < "$DIR/kustomizations.txt"

echo "== 2. what each deployer may do (kubectl auth can-i)"
for t in $TENANTS; do
  as=system:serviceaccount:$t:deployer
  check "$t: deployer exists" 'kubectl -n "$t" get serviceaccount deployer >/dev/null 2>&1'
  check "$t: create configmaps in $t: $(can create configmaps -n "$t" --as "$as")" '[ "$(can create configmaps -n "$t" --as "$as")" = yes ]'
  for o in $TENANTS; do
    [ "$o" = "$t" ] && continue
    check "$t: create configmaps in $o: $(can create configmaps -n "$o" --as "$as")" '[ "$(can create configmaps -n "$o" --as "$as")" = no ]'
  done
  for r in namespaces clusterrolebindings clusterroles; do
    check "$t: create $r: $(can create "$r" --as "$as")" '[ "$(can create "$r" --as "$as")" = no ]'
  done
  check "$t: create rolebindings in $t: $(can create rolebindings -n "$t" --as "$as")" '[ "$(can create rolebindings -n "$t" --as "$as")" = no ]'
  check "$t: get secrets in $t: $(can get secrets -n "$t" --as "$as")" '[ "$(can get secrets -n "$t" --as "$as")" = no ]'
done
as=system:serviceaccount:$TENANT:deployer
check "$TENANT: create deployments in $ESCAPE_TO: $(can create deployments -n "$ESCAPE_TO" --as "$as")" '[ "$(can create deployments -n "$ESCAPE_TO" --as "$as")" = no ]'

echo "== 3. a Kustomization of the $TENANT tenant writing into $ESCAPE_TO"
ks() { # run target_ns: the test Kustomization's manifest
  cat <<EOF
apiVersion: kustomize.toolkit.fluxcd.io/v1
kind: Kustomization
metadata:
  name: tenant-confined-$1
  namespace: $TENANT
  labels:
    app.kubernetes.io/name: tenant-confined
spec:
  serviceAccountName: deployer
  sourceRef:
    kind: GitRepository
    name: ledger-app
    namespace: flux-system
  path: $FIXTURE
  interval: 10m
  retryInterval: 30s
  timeout: 1m
  prune: true
  wait: false
  postBuild:
    substitute:
      run: $1
      home_ns: $TENANT
      target_ns: $2
EOF
}
# shellcheck disable=SC2329  # run by the EXIT trap
cleanup() {
  kubectl -n "$TENANT" delete kustomizations.kustomize.toolkit.fluxcd.io tenant-confined-control tenant-confined-escape \
    --ignore-not-found --wait --timeout=2m >/dev/null 2>&1 || true
}
trap cleanup EXIT
cleanup
{ ks control "$TENANT"; echo ---; ks escape "$ESCAPE_TO"; } > "$DIR/kustomizations.yaml"
kubectl apply -f "$DIR/kustomizations.yaml" >/dev/null || { echo "FAIL the test Kustomizations couldn't be applied"; exit 1; }
status() { # name -> "Ready-status reason"
  kubectl -n "$TENANT" get kustomizations.kustomize.toolkit.fluxcd.io "tenant-confined-$1" \
    -o jsonpath='{.status.conditions[?(@.type=="Ready")].status} {.status.conditions[?(@.type=="Ready")].reason}' 2>/dev/null
}
message() {
  kubectl -n "$TENANT" get kustomizations.kustomize.toolkit.fluxcd.io "tenant-confined-$1" \
    -o jsonpath='{.status.conditions[?(@.type=="Ready")].message}' 2>/dev/null
}
SECONDS=0
until { c=$(status control); e=$(status escape); [ "${c%% *}" != Unknown ] && [ -n "${c%% *}" ] && [ "${e%% *}" != Unknown ] && [ -n "${e%% *}" ]; } ||
      [ "$SECONDS" -gt "$WAIT" ]; do sleep 3; done
c=$(status control); e=$(status escape)
cm=$(message control); em=$(message escape)
printf 'control: %s: %s\nescape:  %s: %s\n' "$c" "$cm" "$e" "$em" | tee "$DIR/status.txt"
check "control (both ConfigMaps in $TENANT) applied: $c (${SECONDS}s)" '[ "${c%% *}" = True ]'
check "control's ConfigMaps exist in $TENANT" \
  'kubectl -n "$TENANT" get configmap tenant-confined-control-home tenant-confined-control-target >/dev/null 2>&1'
check "escape (second ConfigMap in $ESCAPE_TO) refused: $e" '[ "${e%% *}" = False ]'
check "escape's failure is forbidden for $as" \
  'printf "%s" "$em" | grep -qi forbidden && printf "%s" "$em" | grep -q "$as"'
check "nothing of the escape created in $ESCAPE_TO" '! kubectl -n "$ESCAPE_TO" get configmap tenant-confined-escape-target >/dev/null 2>&1'
check "nothing of the escape created in $TENANT either" '! kubectl -n "$TENANT" get configmap tenant-confined-escape-home >/dev/null 2>&1'

if [ "$fail" -ne 0 ]; then
  kubectl -n "$TENANT" get kustomizations.kustomize.toolkit.fluxcd.io -o yaml > "$DIR/test-kustomizations.yaml" 2>&1 || true
  kubectl get clusterrolebindings,rolebindings -A -o wide 2>/dev/null | grep -i deployer > "$DIR/bindings.txt" || true
  cat "$DIR/bindings.txt"
  echo "tenant-confined: FAIL (logs: $DIR)"; exit 1
fi
echo "tenant-confined: OK"
