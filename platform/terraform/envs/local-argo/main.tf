# The second laptop cluster (plan task K5.7, TRD §7.1): the same kind
# cluster and local secret store as envs/local, with Argo CD instead of Flux
# (module argocd-bootstrap). Its root Application follows
# platform/clusters/local-argo, which deploys what Flux's
# platform/clusters/local does up to the core services: the operators, the
# policies, the platform config, the data stores, the migrations and
# apps-core. Not the money-out component, the observability stack nor the
# image automation (see platform/docs/argo-vs-flux.md).
#
# `make k8s-argo-up` / `make k8s-argo-down` apply and destroy it. It can run
# beside envs/local's cluster: its own name (ledger-argo), kubeconfig
# (.local/kubeconfig-argo), local registry port (5002) and no host ports or
# partner network.

terraform {
  required_version = ">= 1.11"

  required_providers {
    kind = {
      source  = "tehcyx/kind"
      version = "~> 0.13.0"
    }
    docker = {
      source  = "kreuzwerker/docker"
      version = "~> 4.7"
    }
    local = {
      source  = "hashicorp/local"
      version = "~> 2.9"
    }
    helm = {
      source  = "hashicorp/helm"
      version = "~> 3.3"
    }
    kubernetes = {
      source  = "hashicorp/kubernetes"
      version = "~> 3.6"
    }
  }
}

locals {
  # platform/terraform/envs/local-argo -> the repository root.
  repo = abspath("${path.root}/../../../..")
  # As in envs/local: GHCR's signed images, unless they were loaded into
  # kind (the ci overlay, or LOAD_IMAGES=1).
  images_from_ghcr = var.image_automation && coalesce(var.apps_overlay, "local") == "local"
}

module "cluster" {
  source = "../../modules/kind-cluster"

  name            = "ledger-argo"
  node_image      = var.node_image
  kubeconfig_path = "${local.repo}/.local/kubeconfig-argo"
  work_dir        = "${local.repo}/.local/kind-argo"
  registry_port   = 5002
  partner_network = null
}

provider "kubernetes" {
  host                   = module.cluster.endpoint
  client_certificate     = module.cluster.client_certificate
  client_key             = module.cluster.client_key
  cluster_ca_certificate = module.cluster.cluster_ca_certificate
}

provider "helm" {
  kubernetes = {
    host                   = module.cluster.endpoint
    client_certificate     = module.cluster.client_certificate
    client_key             = module.cluster.client_key
    cluster_ca_certificate = module.cluster.cluster_ca_certificate
  }
}

module "argocd" {
  source = "../../modules/argocd-bootstrap"

  kubeconfig_path = module.cluster.kubeconfig_path
  context         = module.cluster.context
  sync_ref        = var.sync_ref
  # The same runtime values envs/local gives Flux (flux-runtime-info), as
  # the root Application's plugin variables. No image automation (Flux
  # Operator's), no money-out, so no partner network: their variables keep
  # the committed defaults.
  runtime_vars = merge(
    var.apps_overlay == null ? {} : { apps_overlay = var.apps_overlay },
    { image_verification = local.images_from_ghcr ? "Deny" : "Audit" },
    module.cluster.node_cidr == null ? {} : { kind_node_cidr = module.cluster.node_cidr },
  )

  # The secret store first: the ClusterSecretStore is valid on its first sync.
  depends_on = [module.cluster, module.secrets]
}
