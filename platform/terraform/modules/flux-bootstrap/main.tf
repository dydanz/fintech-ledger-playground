# Flux on any cluster (plan K2.3, TRD §6.2, §7.2): the same module for every
# environment. It wraps Flux Operator's own bootstrap module, which is the
# pattern the TRD describes: Terraform owns only a bootstrap namespace, a
# temporary ServiceAccount and cluster-admin ClusterRoleBinding, a ConfigMap
# with the manifests, and a Job (a Helm post-install hook) that
#   - installs Flux Operator only if it is missing (or not yet adopted by Flux),
#   - applies the FluxInstance only if it is missing (or not yet adopted),
#   - waits until the FluxInstance is Ready,
#   - deletes the ServiceAccount, ClusterRoleBinding and ConfigMap on exit.
# From then on Flux reconciles the FluxInstance from Git (it lives under the
# cluster's sync path), so upgrading Flux needs no Terraform run. The Job runs
# again only when an input or `revision` changes. No Git credential: the
# repository is public (TRD §7.2).
#
# Runtime info: the Job also writes the ConfigMap flux-runtime-info in
# flux-system (cluster = the environment, sync_ref when set, and any
# runtime_vars, e.g. apps_overlay for CI). It substitutes
# its values into the FluxInstance before applying it, and the FluxInstance
# patches its sync Kustomization to substitute the same ConfigMap, so the
# value stays the same after Flux takes over (the bootstrap module's
# documented pattern).

locals {
  instance = yamldecode(var.instance_yaml)

  environment = basename(local.instance.spec.sync.path)

  runtime_info = merge(
    { cluster = local.environment },
    var.sync_ref == null ? {} : { sync_ref = var.sync_ref },
    var.runtime_vars,
  )

  # Only the bootstrap copy's version can be overridden; the rest is the
  # committed manifest.
  instance_override = merge(local.instance, {
    spec = merge(local.instance.spec, {
      distribution = merge(local.instance.spec.distribution,
      var.distribution_version == null ? {} : { version = var.distribution_version })
    })
  })

  # Without an override the Job applies the file byte for byte, so Flux's
  # first reconcile of the same file changes nothing.
  bootstrap_yaml = var.distribution_version == null ? var.instance_yaml : yamlencode(local.instance_override)

  # What $${sync_ref:=refs/heads/main} resolves to.
  sync_ref = coalesce(var.sync_ref, "refs/heads/main")
}

module "flux_operator_bootstrap" {
  source  = "controlplaneio-fluxcd/flux-operator-bootstrap/kubernetes"
  version = "0.11.0"

  gitops_resources = {
    instance_yaml = local.bootstrap_yaml
    operator_chart = {
      version = var.operator_version
    }
  }

  managed_resources = {
    runtime_info = {
      data = local.runtime_info
    }
  }

  revision = var.revision
  timeout  = var.timeout
}
