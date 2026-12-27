#!/usr/bin/env bash
# Take a cloud environment down, whatever state it is in (TRD §15: the safety
# net behind "destroy the same day").
#
#   scripts/tf/cloud-destroy.sh gcp-dev|aws-dev
#
# After `terraform init` of platform/terraform/envs/<environment>, with its
# TF_VAR_... set. Every step is safe to repeat:
#   1. deletion protection off, on what exists;
#   2. the cluster, so that nothing in it makes load balancers any more;
#   3. what the cluster made at the cloud and Terraform doesn't know
#      (cloud-sweep.sh): a load balancer keeps the network from being deleted;
#   4. everything else;
#   5. the state is empty and the sweep finds nothing, or it fails.
set -euo pipefail
cd "$(dirname "$0")/../.."
env=${1:-}
case $env in
gcp-dev | aws-dev) ;;
*) echo "usage: $0 gcp-dev|aws-dev" >&2; exit 2 ;;
esac
dir=platform/terraform/envs/$env
state() { terraform -chdir="$dir" state list; }

if [ -z "$(state)" ]; then
  echo "== $env isn't up"
else
  # Only what exists: a plain apply would first finish a half-made environment.
  protected=()
  while IFS= read -r a; do protected+=("-target=$a"); done < <(state | grep -E '\.(google_container_cluster|google_sql_[a-z_]+|google_storage_bucket|google_secret_manager_secret|aws_eks_cluster|aws_db_instance|aws_secretsmanager_secret)\.' || true)
  if [ "${#protected[@]}" -gt 0 ]; then
    echo "== $env: deletion protection off"
    scripts/tf/apply.sh "$dir" -var deletion_protection=false "${protected[@]}"
  fi
  echo "== $env: the cluster"
  scripts/tf/apply.sh "$dir" -destroy -var deletion_protection=false -target=module.cluster
  echo "== $env: what the cluster left"
  scripts/tf/cloud-sweep.sh "$env" delete
  echo "== $env: the rest"
  scripts/tf/apply.sh "$dir" -destroy -var deletion_protection=false
fi

echo "== $env: nothing left"
if [ -n "$(state)" ]; then
  echo "still in the state:" >&2
  state >&2
  exit 1
fi
scripts/tf/cloud-sweep.sh "$env" check
echo "$env: down"
