#!/usr/bin/env bash
# make k8s-lint: the manifest checks (plan §2, task K1.3).
#   1. kustomize build of every overlay, validated by kubeconform -strict
#      against the Kubernetes version kind runs (K8S_VERSION);
#   2. kyverno test deploy/k8s/policies/tests (the policy unit checks);
#   3. scripts/k8s/parity.py (every compose service has a counterpart);
#   4. scripts/k8s/secret-classes.py (secrets only from External Secrets,
#      configuration only in ConfigMaps, K3.3).
# Needs kustomize, kubeconform, kyverno, flux-operator (K3.5) and python3 with PyYAML on PATH;
# .github/workflows/k8s-manifests.yml installs the pinned versions.
set -euo pipefail
cd "$(dirname "$0")/../.."

K8S_VERSION="${K8S_VERSION:-1.37.0}"   # kind v0.33.0's default node image
# Custom resources (Gateway API, later Flux, CNPG, …) validate against the
# datree CRDs catalog; anything still without a schema fails (no -ignore-missing-schemas).
CRD_SCHEMAS='https://raw.githubusercontent.com/datreeio/CRDs-catalog/main/{{.Group}}/{{.ResourceKind}}_{{.ResourceAPIVersion}}.json'
fail=0

echo "== kubeconform (Kubernetes $K8S_VERSION)"
# The app overlays, their test fixtures (deploy/k8s/tests, K3.2), each
# cluster's Flux entry point (platform/clusters/<env>,
# K2.3) and the platform's own folders (platform/infrastructure, K3.1).
mapfile -t overlays < <(find deploy/k8s/overlays deploy/k8s/tests platform/clusters platform/infrastructure -name kustomization.yaml -printf '%h\n' 2>/dev/null | sort)
for o in "${overlays[@]}"; do
  if out=$(kustomize build "$o" | kubeconform -strict -summary -kubernetes-version "$K8S_VERSION" -schema-location default -schema-location "$CRD_SCHEMAS" 2>&1); then
    echo "ok   $o: ${out##*$'\n'}"
  else
    echo "FAIL $o"; echo "$out"; fail=1
  fi
done

echo "== kyverno test"
kyverno test deploy/k8s/policies/tests || fail=1

echo "== parity"
python3 scripts/k8s/parity.py || fail=1

echo "== secret classes"
python3 scripts/k8s/secret-classes.py || fail=1

echo "== image automation (the ResourceSet apps rendered offline, K3.5)"
CRD_SCHEMAS="$CRD_SCHEMAS" K8S_VERSION="$K8S_VERSION" python3 scripts/k8s/render-apps.py || fail=1

if [ "$fail" -ne 0 ]; then echo "k8s-lint: FAIL"; exit 1; fi
echo "k8s-lint: OK"
