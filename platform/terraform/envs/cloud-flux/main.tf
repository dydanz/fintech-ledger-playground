# Flux on a cloud cluster (TRD §7.2, plan task K6.4): the module every
# environment uses, on the cluster envs/gcp-dev or envs/aws-dev made. A root
# of its own because CI applies those two and never touches a cluster (TRD
# §13.1): a person applies this one, once, as an administrator of the
# cluster. From then on Flux follows Git.
#
# The cluster comes from that environment's own output, and the providers get
# its address, its CA and a login from it. No kubeconfig is read, so this
# can't land on whichever cluster kubectl points at.
#
#   cd platform/terraform/envs
#   mkdir -p ../../../.local/cloud-flux
#   terraform -chdir=gcp-dev output -json flux | jq '{cluster: .}' > ../../../.local/cloud-flux/gcp-dev.tfvars.json
#   terraform -chdir=cloud-flux init -reconfigure -backend-config=path=../../../../.local/cloud-flux/gcp-dev.tfstate
#   terraform -chdir=cloud-flux apply -var-file=../../../../.local/cloud-flux/gcp-dev.tfvars.json
#
# The state is a file on that person's machine and worth nothing once the
# cluster is gone: before envs/gcp-dev is destroyed there is nothing to
# destroy here but the load balancers and volumes Flux's workloads made
# (platform/README.md).

terraform {
  required_version = ">= 1.11"

  # path comes from -backend-config: one state per cluster.
  backend "local" {}

  required_providers {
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
  # platform/terraform/envs/cloud-flux -> the repository root.
  repo = abspath("${path.module}/../../../..")
}

provider "kubernetes" {
  host                   = var.cluster.host
  cluster_ca_certificate = base64decode(var.cluster.ca)

  exec {
    api_version = "client.authentication.k8s.io/v1beta1"
    command     = var.cluster.login.command
    args        = var.cluster.login.args
  }
}

provider "helm" {
  kubernetes = {
    host                   = var.cluster.host
    cluster_ca_certificate = base64decode(var.cluster.ca)

    exec = {
      api_version = "client.authentication.k8s.io/v1beta1"
      command     = var.cluster.login.command
      args        = var.cluster.login.args
    }
  }
}

module "flux" {
  source = "../../modules/flux-bootstrap"

  instance_yaml = file("${local.repo}/platform/clusters/${var.cluster.instance}/flux-system/flux-instance.yaml")
  sync_ref      = var.sync_ref
  runtime_vars  = merge(var.cluster.runtime_vars, var.runtime_vars)
}
