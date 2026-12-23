#!/usr/bin/env bash
# Loads the locally built images (make images) into the kind nodes under the
# names the manifests use (ghcr.io/dydanz/<name>:$IMAGE_TAG), so the cluster
# runs this checkout without pulling from GHCR. `docker save` + image-archive
# rather than `kind load docker-image`, which fails on Docker Desktop's
# containerd image store for some images.
set -euo pipefail
cd "$(dirname "$0")/../.."
# K8S_CLUSTER=ledger-argo: the Argo CD cluster (K5.7).
CLUSTER=${K8S_CLUSTER:-ledger}
TAG="${IMAGE_TAG:-main}"
dir=.local/kind-load
mkdir -p "$dir"
# compose image -> GHCR name (iam-api is compose's fintech-ledger:local). The
# money-out ones only when the cluster runs the component (MONEY_OUT not 0;
# K3.6, and since K3.7 the ci overlay too). The bank simulators aren't in the
# cluster since K5.3: Terraform runs bank-simulator:local on the partner
# network (module partner-banks).
money_out=1
if [ "${MONEY_OUT:-1}" = 0 ]; then money_out=0; fi
while read -r src name mo; do
  if [ "$mo" = money-out ] && [ "$money_out" = 0 ]; then continue; fi
  [ -n "$src" ] || continue
  docker image inspect "$src" >/dev/null 2>&1 || { echo "FAIL $src not built (make images)"; exit 1; }
  docker tag "$src" "ghcr.io/dydanz/$name:$TAG"
  docker save -o "$dir/$name.tar" "ghcr.io/dydanz/$name:$TAG"
  kind load image-archive --name "$CLUSTER" "$dir/$name.tar" >/dev/null
  rm -f "$dir/$name.tar"
  echo "ok   $src -> ghcr.io/dydanz/$name:$TAG"
done <<LIST
fintech-ledger:local iam-api
ledger-api:local ledger-api
ledger-worker:local ledger-worker
fraud-engine:local fraud-engine
ledger-console:local ledger-console
ledger-migrations:local ledger-migrations
money-out-middleware:local money-out-middleware money-out
payout-adapter:local payout-adapter money-out
bank-middleware-a:local bank-middleware-a money-out
bank-middleware-b:local bank-middleware-b money-out
bank-middleware-c:local bank-middleware-c money-out
bank-middleware-d:local bank-middleware-d money-out
LIST
