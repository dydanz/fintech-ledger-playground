# The kind-cluster module applied for real (plan K2.2 step 4), by
# scripts/tf/kind-cluster-it.sh on a CI runner or the Mac. State stays in this
# directory's terraform.tfstate (ignored); the script destroys it.

terraform {
  required_version = ">= 1.7"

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
  }
}

variable "work_dir" {
  description = "Scratch directory for the kubeconfig and the registry's hosts.toml."
  type        = string
}

module "cluster" {
  source = "../../../modules/kind-cluster"

  name            = "ledger"
  kubeconfig_path = "${var.work_dir}/kubeconfig"
  work_dir        = var.work_dir
}

output "context" {
  description = "kube context of the test cluster."
  value       = module.cluster.context
}

output "registry" {
  description = "Local registry address."
  value       = module.cluster.registry
}

output "node_cidr" {
  description = "The kind network's IPv4 range."
  value       = module.cluster.node_cidr
}
