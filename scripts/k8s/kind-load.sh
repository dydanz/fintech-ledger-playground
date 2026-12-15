#!/usr/bin/env bash
# Loads the locally built images (make images) into the kind nodes under the
# names the manifests use (ghcr.io/dydanz/<name>:$IMAGE_TAG), so the cluster
# runs this checkout without pulling from GHCR. `docker save` + image-archive
# rather than `kind load docker-image`, which fails on Docker Desktop's
# containerd image store for some images.
set -euo pipefail
cd "$(dirname "$0")/../.."
CLUSTER=ledger
TAG="${IMAGE_TAG:-main}"
dir=.local/kind-load
mkdir -p "$dir"
# compose image -> GHCR name (iam-api is compose's fintech-ledger:local)
while read -r src name; do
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
LIST
