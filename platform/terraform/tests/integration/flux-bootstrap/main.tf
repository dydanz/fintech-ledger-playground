# The flux-bootstrap module applied for real (plan K2.3), on a kind cluster
# from the kind-cluster module, in one apply as envs/local will do (K2.4).
# Driven by scripts/tf/flux-bootstrap-it.sh on a CI runner or the Mac; state
# stays in this directory (ignored) and the script destroys it.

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

variable "work_dir" {
  description = "Scratch directory for the kubeconfig and the registry's hosts.toml."
  type        = string
}

variable "sync_ref" {
  description = "Git ref Flux syncs; the branch under test on CI (its platform/clusters/local must exist on GitHub)."
  type        = string
  default     = null
}

variable "distribution_version" {
  description = "Flux version to bootstrap instead of the committed one (the self-upgrade check)."
  type        = string
  default     = null
}

variable "revision" {
  description = "Bootstrap revision; the script bumps it to re-run the Job."
  type        = number
  default     = 1
}

module "cluster" {
  source = "../../../modules/kind-cluster"

  name            = "ledger"
  kubeconfig_path = "${var.work_dir}/kubeconfig"
  work_dir        = var.work_dir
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

module "flux" {
  source = "../../../modules/flux-bootstrap"

  instance_yaml        = file("${path.module}/../../../../clusters/local/flux-system/flux-instance.yaml")
  sync_ref             = var.sync_ref
  distribution_version = var.distribution_version
  revision             = var.revision

  # The Job needs the cluster ready to schedule (all nodes Ready, K2.2).
  depends_on = [module.cluster]
}

output "context" {
  description = "kube context of the test cluster."
  value       = module.cluster.context
}

output "sync" {
  description = "What Flux syncs."
  value       = module.flux.sync
}

output "distribution_version" {
  description = "Flux version bootstrapped."
  value       = module.flux.distribution_version
}
