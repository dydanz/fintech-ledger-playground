#!/usr/bin/env bash
# make k8s-admission (TRD §12.5, §16 risk 3, plan task K4.5): Kyverno admits
# only what the app namespaces allow. Server-side dry runs, so nothing is
# created or pulled, except step 5's namespace.
#   0. Kyverno's HelmRelease and the Flux Kustomization `policies` are
#      Ready, with the four policies; verify-ledger-images' validationActions
#      is what the cluster asked for (runtime var image_verification in
#      flux-runtime-info: Deny where the images come from GHCR, Audit where
#      they were loaded into kind);
#   1. signed images: a pod on iam-api's running image (main@digest, signed by
#      images.yml on main) is admitted in core and money-out (the control);
#      the linux/amd64 manifest of that same index, a runnable image with no
#      signature (cosign signs the digest it is given), is refused in both
#      by verify-ledger-images (`unsigned-image-refused`). With Audit the
#      refusal isn't expected: NOT CHECKED;
#   2. tags: registry.k8s.io/pause:latest and the untagged pause are refused
#      by disallow-latest; pause:3.10 is admitted (another registry: no
#      signature asked);
#   3. resources: a pod without limits, and a Deployment without them (what
#      Flux would apply), are refused by require-requests-limits; deleting a
#      running pod is not refused;
#   4. outside the app namespaces (data) the unsigned image and :latest are
#      not Kyverno's business: admitted;
#   5. a new namespace gets the NetworkPolicy generated-default-deny (every
#      pod, Ingress and Egress, no rule), and gets it back when it is deleted.
# The namespace is deleted on exit. Run against .local/kubeconfig (make
# k8s-up); refuses any context but kind-ledger. Logs in .local/admission.
# Bash 3.2-safe (the Mac).
# shellcheck disable=SC2016  # check() evals its condition later
set -uo pipefail
cd "$(dirname "$0")/../.." || exit 1
ctx=$(kubectl config current-context 2>/dev/null || true)
[[ "$ctx" == kind-ledger ]] || { echo "FAIL kubectl context is '$ctx', want kind-ledger (make k8s-up; export KUBECONFIG=$PWD/.local/kubeconfig)"; exit 1; }

DIR=.local/admission
mkdir -p "$DIR"
WAIT=${WAIT:-60}   # seconds for the generated NetworkPolicy
PAUSE=registry.k8s.io/pause
fail=0
check() { if eval "$2"; then echo "ok   $1"; else echo "FAIL $1"; fail=1; return 1; fi; }

# pod NAMESPACE NAME IMAGE [nolimits]: a restricted pod, as JSON.
pod() {
  python3 - "$@" <<'PY'
import json, sys
ns, name, image = sys.argv[1:4]
res = {} if len(sys.argv) > 4 and sys.argv[4] == "nolimits" else {
    "requests": {"cpu": "10m", "memory": "16Mi"}, "limits": {"cpu": "100m", "memory": "64Mi"}}
print(json.dumps({"apiVersion": "v1", "kind": "Pod",
    "metadata": {"name": name, "namespace": ns, "labels": {"app.kubernetes.io/name": "admission-check"}},
    "spec": {"automountServiceAccountToken": False, "restartPolicy": "Never",
        "securityContext": {"runAsNonRoot": True, "runAsUser": 65532, "seccompProfile": {"type": "RuntimeDefault"}},
        "containers": [{"name": "app", "image": image, "resources": res,
            "securityContext": {"allowPrivilegeEscalation": False, "readOnlyRootFilesystem": True,
                                "capabilities": {"drop": ["ALL"]}}}]}}))
PY
}
# try LOG JSON: dry-run apply; prints the server's answer to $DIR/LOG, returns its status.
try() { printf '%s' "$2" | kubectl apply --dry-run=server -f - > "$DIR/$1" 2>&1; }
# admitted ROW NS NAME IMAGE [nolimits] / refused ROW POLICY NS NAME IMAGE [nolimits]
# (check() evals its condition in its own frame: locals, not $1…)
admitted() {
  local row=$1 name=$3 json
  json=$(pod "${@:2}")
  check "$row: admitted" 'try "$name.log" "$json"' || sed 's/^/     /' "$DIR/$name.log"
}
refused() {
  local row=$1 policy=$2 name=$4 json
  json=$(pod "${@:3}")
  if try "$name.log" "$json"; then
    check "$row: refused by $policy (it was admitted)" false
  else
    check "$row: refused by $policy" 'grep -q "$policy" "$DIR/$name.log"' || sed 's/^/     /' "$DIR/$name.log"
  fi
}

echo "== 0. Kyverno and its policies"
check "HelmRelease kyverno/kyverno Ready" '[ "$(kubectl -n kyverno get helmrelease kyverno -o jsonpath="{.status.conditions[?(@.type==\"Ready\")].status}" 2>/dev/null)" = True ]'
check "Kustomization flux-system/policies Ready" '[ "$(kubectl -n flux-system get kustomization policies -o jsonpath="{.status.conditions[?(@.type==\"Ready\")].status}" 2>/dev/null)" = True ]'
for p in clusterpolicy/require-requests-limits clusterpolicy/disallow-latest clusterpolicy/generate-default-deny imagevalidatingpolicy.policies.kyverno.io/verify-ledger-images; do
  check "$p exists" 'kubectl get "$p" >/dev/null 2>&1'
done
want=$(kubectl -n flux-system get configmap flux-runtime-info -o jsonpath='{.data.image_verification}' 2>/dev/null)
want=${want:-Deny}
action=$(kubectl get imagevalidatingpolicy.policies.kyverno.io verify-ledger-images -o jsonpath='{.spec.validationActions[*]}' 2>/dev/null)
check "verify-ledger-images: validationActions $action, the cluster's image_verification is $want" '[ "$action" = "$want" ]'

echo "== 1. signed images (verify-ledger-images)"
signed=$(kubectl -n core get deployment iam-api -o jsonpath='{.spec.template.spec.containers[0].image}' 2>/dev/null)
echo "   iam-api runs $signed"
for ns in core money-out; do
  admitted "$ns, the running iam-api image" "$ns" "admission-signed-$ns" "$signed"
done
index=${signed##*@}
if [ "$want" = Audit ]; then
  echo "NOT CHECKED unsigned-image-refused: image_verification is Audit (images loaded into kind carry no signature; nightly-local and the Mac check Deny)"
elif [[ "$index" != sha256:* ]]; then
  check "iam-api runs by digest (image automation), so its unsigned platform manifest can be named: $signed" false
else
  repo=${signed%@*}; repo=${repo%:*}; path=${repo#ghcr.io/}
  token=$(curl -fsS "https://ghcr.io/token?scope=repository:$path:pull" | python3 -c 'import json,sys; print(json.load(sys.stdin)["token"])')
  amd64=$(curl -fsS -H "Authorization: Bearer $token" -H 'Accept: application/vnd.oci.image.index.v1+json' "https://ghcr.io/v2/$path/manifests/$index" |
    python3 -c 'import json,sys; print(next(m["digest"] for m in json.load(sys.stdin)["manifests"] if m.get("platform") == {"architecture": "amd64", "os": "linux"}))')
  # Its sigstore bundle would be the referrers tag sha256-<digest>.
  sig() { curl -s -o /dev/null -w '%{http_code}' -H "Authorization: Bearer $token" -H 'Accept: application/vnd.oci.image.index.v1+json' "https://ghcr.io/v2/$path/manifests/sha256-${1#sha256:}"; }
  echo "   index $index (signature tag: HTTP $(sig "$index")), its linux/amd64 manifest $amd64 (signature tag: HTTP $(sig "$amd64"))"
  check "the linux/amd64 manifest has no signature on GHCR" '[ "$(sig "$amd64")" = 404 ]'
  for ns in core money-out; do
    refused "unsigned-image-refused in $ns" verify-ledger-images "$ns" "admission-unsigned-$ns" "$repo@$amd64"
  done
  admitted "data (outside the app namespaces), the unsigned image" data admission-unsigned-data "$repo@$amd64"
fi

echo "== 2. tags (disallow-latest)"
refused "core, $PAUSE:latest" disallow-latest core admission-latest "$PAUSE:latest"
refused "money-out, $PAUSE untagged" disallow-latest money-out admission-untagged "$PAUSE"
admitted "core, $PAUSE:3.10 (another registry, a tag)" core admission-tagged "$PAUSE:3.10"
admitted "data (outside the app namespaces), $PAUSE:latest" data admission-latest-data "$PAUSE:latest"

echo "== 3. requests and limits (require-requests-limits)"
refused "core, a pod without limits" require-requests-limits core admission-nolimits "$PAUSE:3.10" nolimits
deployment=$(pod core x "$PAUSE:3.10" nolimits | python3 -c '
import json, sys
p = json.load(sys.stdin)
print(json.dumps({"apiVersion": "apps/v1", "kind": "Deployment",
    "metadata": {"name": "admission-nolimits", "namespace": "core"},
    "spec": {"replicas": 1, "selector": {"matchLabels": {"app.kubernetes.io/name": "admission-check"}},
             "template": {"metadata": {"labels": {"app.kubernetes.io/name": "admission-check"}},
                          "spec": dict(p["spec"], restartPolicy="Always")}}}))')
if try deployment-nolimits.log "$deployment"; then
  check "core, a Deployment without limits (as Flux would apply it): refused by require-requests-limits (it was admitted)" false
else
  check "core, a Deployment without limits (as Flux would apply it): refused by require-requests-limits" 'grep -q require-requests-limits "$DIR/deployment-nolimits.log"' || sed 's/^/     /' "$DIR/deployment-nolimits.log"
fi

# Deleting stays allowed: a validate rule matched on DELETE judges no object
# and would deny it, and then a ReplicaSet can't remove its pods (K4.5 dry
# run: leader-once's killed leader stayed).
victim=$(kubectl -n core get pods -l app.kubernetes.io/name=iam-api -o jsonpath='{.items[0].metadata.name}' 2>/dev/null)
check "core, deleting pod $victim is admitted (dry run)" 'kubectl -n core delete pod "$victim" --dry-run=server > "$DIR/delete.log" 2>&1' || sed 's/^/     /' "$DIR/delete.log"

echo "== 4. a new namespace starts closed (generate-default-deny)"
ns=admission-check-$$
# shellcheck disable=SC2329  # run by the EXIT trap
cleanup() { kubectl delete namespace "$ns" --wait=false >/dev/null 2>&1 || true; }
trap cleanup EXIT
kubectl create namespace "$ns" >/dev/null
np() { kubectl -n "$ns" get networkpolicy generated-default-deny -o jsonpath='{.spec.podSelector} {.spec.policyTypes} {.spec.ingress}{.spec.egress}' 2>/dev/null; }
SECONDS=0
until [ -n "$(np)" ] || [ "$SECONDS" -gt "$WAIT" ]; do sleep 2; done
got=$(np)
echo "   $ns: generated-default-deny after ${SECONDS}s: ${got:-none}"
check "$ns has generated-default-deny: every pod, Ingress and Egress, no rule" '[ "$got" = "{} [\"Ingress\",\"Egress\"] " ]'
if [ -n "$got" ]; then
  kubectl -n "$ns" delete networkpolicy generated-default-deny >/dev/null
  SECONDS=0
  until [ -n "$(np)" ] || [ "$SECONDS" -gt "$WAIT" ]; do sleep 2; done
  check "deleted, it is back after ${SECONDS}s (synchronize)" '[ -n "$(np)" ]'
fi

if [ "$fail" -ne 0 ]; then
  kubectl -n kyverno get events --sort-by=.lastTimestamp 2>/dev/null | tail -10 || true
  echo "admission: FAIL (logs: $DIR)"; exit 1
fi
echo "admission: OK (logs: $DIR)"
