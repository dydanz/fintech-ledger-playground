# shellcheck shell=bash
# The namespace of each Flux Kustomization on the local cluster (K4.4,
# platform/clusters/local/apps.yaml): the zone tenants' live in their zone's
# namespace, the platform's in flux-system. Sourced by scripts/k8s/*.sh.
ks_ns() {
  case "$1" in
    data) echo data ;;
    migrations|apps-core) echo core ;;
    partners) echo partners ;;
    apps-money-out) echo money-out ;;
    *) echo flux-system ;;
  esac
}
