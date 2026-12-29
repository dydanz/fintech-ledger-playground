#!/usr/bin/env bash
# make k8s-lint: the manifest checks (plan §2, task K1.3).
#   1. kustomize build of every overlay, validated by kubeconform -strict
#      against the Kubernetes version kind runs (K8S_VERSION);
#   2. kyverno test deploy/k8s/policies/tests (the policy unit checks);
#   3. scripts/k8s/parity.py (every compose service has a counterpart);
#   4. scripts/k8s/secret-classes.py (secrets only from External Secrets,
#      configuration only in ConfigMaps, K3.3);
#   5. scripts/k8s/render-apps.py (the ResourceSet apps, K3.5 and K3.6);
#   6. the partner Gateway's address in bank-middleware-c's callback URL (K3.6,
#      K5.1);
#   7. scripts/k8s/zones.py (zone namespaces restricted, every workload on its
#      zone's nodes, K4.1), and Pod Security restricted on every rendered pod
#      template in a zone namespace (kyverno apply of
#      deploy/k8s/policies/pod-security-restricted.yaml);
#   8. Kyverno's requests/limits and no-latest rules over every rendered
#      overlay (kyverno apply of deploy/k8s/policies/kyverno, K4.5; step 2
#      runs their unit tests, and the signed-image rule's, which reads GHCR);
#   9. scripts/k8s/netpol.py (the NetworkPolicies allow exactly the flows in
#      scripts/k8s/flows.yaml and refuse the negative rows, K4.2);
#  10. scripts/k8s/authz.py (every Service of a meshed zone has
#      AuthorizationPolicies naming its callers, and the calls of
#      scripts/k8s/authz.yaml are allowed or denied as it says, K5.2);
#  11. scripts/k8s/argo-render.py (the Argo CD cluster's Applications: Flux's
#      operators and chain, rendered through the plugin kustomize-envsubst,
#      the zone projects confined, K5.7);
#  12. scripts/k8s/cloud.py (the cloud clusters: their chain, digests and
#      variables, and that they differ from the local cluster only where TRD
#      §3 P3 lets them, K6.4).
# Needs kustomize, kubeconform, kyverno, flux-operator (K3.5) and python3 with PyYAML on PATH;
# platform/mise.toml pins them (`mise -C platform bin-paths`), and
# .github/workflows/k8s-manifests.yml installs the same versions.
set -euo pipefail
cd "$(dirname "$0")/../.."

K8S_VERSION="${K8S_VERSION:-1.37.0}"   # kind v0.33.0's default node image
# The Python checks read YAML. Without PyYAML (macOS's python3 has none), a
# repo-local venv .local/venv gets the version CI's runner image has.
PYYAML_VERSION="${PYYAML_VERSION:-6.0.1}"
if ! python3 -c 'import yaml' 2>/dev/null; then
  if ! .local/venv/bin/python3 -c 'import yaml' 2>/dev/null; then
    echo "== PyYAML not found: creating .local/venv with PyYAML $PYYAML_VERSION"
    python3 -m venv .local/venv && .local/venv/bin/pip install -q --disable-pip-version-check "PyYAML==$PYYAML_VERSION"
  fi
  PATH="$PWD/.local/venv/bin:$PATH"
fi
# Custom resources (Gateway API, later Flux, CNPG, …) validate against the
# datree CRDs catalog; anything still without a schema fails (no -ignore-missing-schemas).
CRD_SCHEMAS='https://raw.githubusercontent.com/datreeio/CRDs-catalog/main/{{.Group}}/{{.ResourceKind}}_{{.ResourceAPIVersion}}.json'
fail=0

echo "== kubeconform (Kubernetes $K8S_VERSION)"
# The app overlays, their test fixtures (deploy/k8s/tests, K3.2), each
# cluster's Flux entry point (platform/clusters/<env>,
# K2.3), the platform's own folders (platform/infrastructure, K3.1) and
# Kyverno's policies (deploy/k8s/policies/kyverno, K4.5).
# (A read loop and dirname, not mapfile and find -printf: the Mac's bash 3.2
# and BSD find have neither.)
overlays=()
# The Argo CD cluster's own folders (platform/clusters/local-argo/*, K5.7)
# need its plugin's substitution and files outside them: step 11 renders them.
while IFS= read -r o; do overlays+=("$o"); done < <(find deploy/k8s/overlays deploy/k8s/tests deploy/k8s/policies platform/clusters platform/infrastructure -name kustomization.yaml 2>/dev/null | sed 's#/kustomization\.yaml$##' | grep -v '^platform/clusters/local-argo/' | sort)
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

echo "== partner Gateway address (K3.6, K5.3)"
# bank-sim-c, a container on the partner network, calls bank-middleware-c
# back through the Gateway partner's NodePort on the dmz node's partner
# address (deploy/k8s/overlays/local/money-out): the URL's port must be the
# NodePort gateway-partner pins, its host Flux's partner_dmz_ip, which
# apps-money-out substitutes and Terraform sets (envs/local).
got=$(kustomize build deploy/k8s/overlays/local/money-out | python3 -c 'import sys,yaml
for d in yaml.safe_load_all(sys.stdin):
    if d and d["kind"] == "ConfigMap" and d["metadata"]["name"] == "bank-middleware-c":
        print(d["data"]["BANK_C_CALLBACK_BASE_URL"])')
np=$(python3 -c 'import sys,yaml
d=yaml.safe_load(open(sys.argv[1]))
print(yaml.safe_load(d["data"]["service"])["spec"]["ports"][0]["nodePort"])' platform/infrastructure/configs/local/edge/gateway-partner.yaml)
want="http://\${partner_dmz_ip:=192.0.2.2}:$np/callbacks/bank-c"
if [ "$got" = "$want" ]; then
  echo "ok   BANK_C_CALLBACK_BASE_URL $got (gateway-partner nodePort $np)"
else
  echo "FAIL BANK_C_CALLBACK_BASE_URL is $got, want $want"; fail=1
fi
# shellcheck disable=SC2016  # a literal Flux variable
if grep -q 'partner_dmz_ip: "\${partner_dmz_ip:=192.0.2.2}"' platform/clusters/local/apps.yaml \
   && grep -q 'partner_dmz_ip *= module.cluster.partner_network.dmz_ip' platform/terraform/envs/local/main.tf; then
  echo "ok   partner_dmz_ip: Terraform sets it, apps-money-out substitutes it"
else
  echo "FAIL partner_dmz_ip not set by platform/terraform/envs/local or not substituted by apps-money-out"; fail=1
fi

echo "== zones (K4.1)"
python3 scripts/k8s/zones.py || fail=1

echo "== Pod Security restricted (K4.1)"
# Each overlay and platform folder rendered to a file under .local (one apply
# each: kyverno's fake client refuses the same object twice), then the
# restricted profile over it; it matches the zone namespaces only.
mkdir -p .local/k8s-lint
for o in "${overlays[@]}"; do
  f=".local/k8s-lint/$(printf '%s' "$o" | tr '/' '_').yaml"
  kustomize build "$o" > "$f"
  if out=$(kyverno apply deploy/k8s/policies/pod-security-restricted.yaml --resource "$f" --remove-color 2>&1); then
    echo "ok   $o: $(printf '%s\n' "$out" | grep -E '^pass: ' | sed 's/ *$//')"
  else
    printf '%s\n' "$out" | grep -vE 'deprecated|^$'; echo "FAIL $o: Pod Security restricted"; fail=1
  fi
done

echo "== Kyverno admission rules (K4.5)"
# The rules Kyverno enforces in the app namespaces that need no registry
# (requests and limits, no latest tag), over the files the Pod Security step
# rendered: a workload that breaks them would be refused when Flux applies
# it. The signed-image rule reads GHCR: its unit test is
# deploy/k8s/policies/tests/kyverno-images, its cluster test make
# k8s-admission.
for o in "${overlays[@]}"; do
  f=".local/k8s-lint/$(printf '%s' "$o" | tr '/' '_').yaml"
  if out=$(kyverno apply deploy/k8s/policies/kyverno/require-requests-limits.yaml deploy/k8s/policies/kyverno/disallow-latest.yaml --resource "$f" --remove-color 2>&1); then
    echo "ok   $o: $(printf '%s\n' "$out" | grep -E '^pass: ' | sed 's/ *$//')"
  else
    printf '%s\n' "$out" | grep -vE 'deprecated|^$'; echo "FAIL $o: Kyverno admission rules"; fail=1
  fi
done

echo "== NetworkPolicies (K4.2)"
python3 scripts/k8s/netpol.py || fail=1

echo "== AuthorizationPolicies (K5.2)"
python3 scripts/k8s/authz.py || fail=1

echo "== The Argo CD cluster (K5.7)"
CRD_SCHEMAS="$CRD_SCHEMAS" K8S_VERSION="$K8S_VERSION" python3 scripts/k8s/argo-render.py || fail=1

echo "== The cloud clusters (K6.4)"
python3 scripts/k8s/cloud.py || fail=1

if [ "$fail" -ne 0 ]; then echo "k8s-lint: FAIL"; exit 1; fi
echo "k8s-lint: OK"
