#!/bin/bash
# make tf-check (plan K2.1, TRD §6.4, §13.7): every Terraform check that needs
# no cloud account and no cluster.
#   1. terraform fmt -check -recursive
#   2. terraform validate in every module, environment and integration root
#   3. tflint --recursive (platform/terraform/.tflint.hcl)
#   4. trivy config (HIGH and CRITICAL misconfigurations fail)
#   5. terraform test (platform/terraform/tests, mock providers)
# Tools: platform/mise.toml (`cd platform && mise install`).
set -euo pipefail
cd "$(dirname "$0")/../.." || exit 1
root=platform/terraform
export CHECKPOINT_DISABLE=1 TF_IN_AUTOMATION=1 TF_INPUT=0

for t in terraform tflint trivy; do
  command -v "$t" >/dev/null || { echo "tf-check: $t not found (cd platform && mise install)" >&2; exit 1; }
done

# Each module is initialized on its own, and the google provider alone is
# over 100 MB: one download per version, linked from every .terraform/. The
# second variable is for the modules, which commit no lock file (the cache is
# skipped without one); where a lock file is committed its checksums hold.
export TF_PLUGIN_CACHE_DIR=${TF_PLUGIN_CACHE_DIR:-$PWD/.local/tf-plugin-cache} TF_PLUGIN_CACHE_MAY_BREAK_DEPENDENCY_LOCK_FILE=1
mkdir -p "$TF_PLUGIN_CACHE_DIR"

echo "== terraform fmt"
terraform fmt -check -recursive -diff "$root"
echo "ok   formatted"

echo "== terraform validate"
dirs=() # a read loop, not mapfile: the Mac's bash 3.2 has none
while IFS= read -r d; do dirs+=("$d"); done < <(find "$root/modules" "$root/envs" "$root/tests/integration" -mindepth 1 -maxdepth 1 -type d 2>/dev/null | sort)
for d in "${dirs[@]}"; do
  # validate treats a module as a root, which may not output an ephemeral
  # value. Such a module is checked by terraform test, through its callers.
  if grep -qsE '^ *ephemeral *= *true' "$d/outputs.tf"; then
    echo "$d: ephemeral output, checked by terraform test"
    continue
  fi
  terraform -chdir="$d" init -backend=false -no-color >/dev/null
  terraform -chdir="$d" validate -no-color | sed -e '/^$/d' -e "s#^#$d: #"
done

echo "== tflint"
tflint --chdir="$root" --init --config="$PWD/$root/.tflint.hcl"
tflint --chdir="$root" --recursive --config="$PWD/$root/.tflint.hcl" --format=compact
echo "ok   tflint"

echo "== trivy config"
# Our code only: .terraform/ holds downloaded third-party modules (Flux
# Operator's bootstrap module ships its image's Dockerfile, flagged DS-0002
# although its distroless :debug-nonroot base already runs as nonroot).
trivy config --quiet --skip-version-check --exit-code 1 --severity HIGH,CRITICAL \
  --skip-dirs '**/.terraform' ${TRIVY_SKIP_CHECK_UPDATE:+--skip-check-update} "$root"
echo "ok   trivy config"

echo "== terraform test"
terraform -chdir="$root" init -backend=false -no-color >/dev/null
out=$(terraform -chdir="$root" test -no-color) || { echo "$out"; exit 1; }
echo "$out"
grep -Eq '^Success! [1-9][0-9]* passed, 0 failed' <<<"$out" || { echo "tf-check: no test ran" >&2; exit 1; }

echo "tf-check: OK"
