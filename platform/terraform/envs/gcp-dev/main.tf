# The GCP environment (TRD §6.3, §15), plan-only until K7: a zonal GKE
# cluster on spot nodes in Jakarta, Cloud SQL, the archive bucket and the
# secrets. Made for a day: small, and everything in it can be destroyed once
# deletion_protection is off.
#
# Terraform stops at the cloud's APIs. Flux is installed by hand once the
# cluster is up, because CI never touches a cluster (TRD §13.1).
#
# Its state is in the bucket envs/bootstrap-gcp made:
#   terraform init -backend-config=bucket=ledger-tfstate-<project id>

terraform {
  required_version = ">= 1.11"

  backend "gcs" {
    prefix = "gcp-dev"
  }

  required_providers {
    google = {
      source  = "hashicorp/google"
      version = "~> 8.12"
    }
    random = {
      source  = "hashicorp/random"
      version = "~> 3.9"
    }
  }
}

locals {
  # platform/terraform/envs/gcp-dev -> the repository root.
  repo   = abspath("${path.module}/../../../..")
  name   = "ledger-dev"
  region = "asia-southeast2"
  zone   = "asia-southeast2-a"
  labels = { environment = "gcp-dev", managed-by = "terraform" }
}

provider "google" {
  project = var.project_id
  region  = local.region
}

module "network" {
  source = "../../modules/network-gcp"

  name   = local.name
  region = local.region
}

module "cluster" {
  source = "../../modules/gke-cluster"

  project_id           = var.project_id
  name                 = local.name
  location             = local.zone
  network_id           = module.network.network_id
  subnetwork_id        = module.network.subnetwork_id
  pod_range_names      = module.network.pod_range_names
  service_range_name   = module.network.service_range_name
  node_tags            = module.network.node_tags
  api_authorized_cidrs = var.api_authorized_cidrs
  deletion_protection  = var.deletion_protection
  labels               = local.labels
}

module "app_env" {
  source = "../../modules/app-env"

  dotenv = file("${local.repo}/.env.example")
}

module "data" {
  source = "../../modules/data-gcp"

  region                      = local.region
  network_id                  = module.network.network_id
  private_services_connection = module.network.private_services_connection
  workload_principal_prefix   = module.cluster.workload_principal_prefix
  archive_bucket              = "${local.name}-archive-${var.project_id}"
  app_env                     = module.app_env.values
  secrets_revision            = var.secrets_revision
  deletion_protection         = var.deletion_protection
  labels                      = local.labels

  # A locked policy can't be undone, and would outlive the environment.
  archive_retention_locked = false
  archive_retention_days   = 1
}
