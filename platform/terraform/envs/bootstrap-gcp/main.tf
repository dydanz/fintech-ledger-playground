# Applied once, by hand, in K7 (TRD §6.3): what gcp-dev and its workflows need
# before they can run. The state bucket, GitHub Actions' identity, and the
# APIs a new project has off. Its own state is a local file here, ignored by
# Git; losing it means importing a dozen resources, no more.
#
#   terraform init && terraform apply -var project_id=<project id>

terraform {
  required_version = ">= 1.11"

  required_providers {
    google = {
      source  = "hashicorp/google"
      version = "~> 8.12"
    }
  }
}

locals {
  name   = "ledger-dev"
  region = "asia-southeast2"
  labels = { environment = "gcp-dev", managed-by = "terraform" }

  # Apply and destroy change the same things. Never a role that reaches into
  # the cluster: roles/container.clusterAdmin manages clusters, and has no
  # permission on Kubernetes objects (TRD §13.1).
  manage = [
    "roles/compute.networkAdmin",
    "roles/compute.securityAdmin",
    "roles/container.clusterAdmin",
    "roles/cloudsql.admin",
    "roles/iam.serviceAccountAdmin",
    "roles/iam.serviceAccountUser",
    "roles/secretmanager.admin",
    "roles/servicenetworking.networksAdmin",
    "roles/storage.admin",
  ]

  # Reads everything but the secrets' values.
  read = ["roles/viewer", "roles/iam.securityReviewer"]

  # The disks and the parts of load balancers that the cluster's controllers
  # leave behind (scripts/tf/cloud-sweep.sh).
  sweep = ["roles/compute.storageAdmin", "roles/compute.loadBalancerAdmin"]

  # GitHub's environment `cloud` asks its reviewer before each run. The other
  # one asks nobody: the plan the reviewer reads must exist before the
  # approval, and the nightly destroy is worth nothing if it waits for a
  # person. Only main runs in either.
  workflows = {
    plan    = { file = "cloud-plan-apply.yml", environment = "cloud-unattended", roles = local.read }
    apply   = { file = "cloud-plan-apply.yml", environment = "cloud", roles = local.manage }
    destroy = { file = "cloud-destroy.yml", environment = "cloud-unattended", roles = concat(local.manage, local.sweep) }
    drift   = { file = "drift.yml", environment = "cloud-unattended", roles = local.read }
  }

  # The project roles gke-cluster gives the nodes' service account, the only
  # ones apply and destroy may grant or take away.
  grantable = ["roles/container.defaultNodeServiceAccount"]
}

provider "google" {
  project = var.project_id
  region  = local.region
}

resource "google_project_service" "this" {
  for_each = toset([
    "cloudresourcemanager.googleapis.com",
    "compute.googleapis.com",
    "container.googleapis.com",
    "iam.googleapis.com",
    "iamcredentials.googleapis.com",
    "secretmanager.googleapis.com",
    "servicenetworking.googleapis.com",
    "sqladmin.googleapis.com",
    "storage.googleapis.com",
    "sts.googleapis.com",
  ])

  service            = each.key
  disable_on_destroy = false # something else in the project may use it
}

# --- State -------------------------------------------------------------------------
# Every version kept until ten newer ones exist, so a bad write or a deleted
# state can be undone.

resource "google_storage_bucket" "state" {
  name                        = "ledger-tfstate-${var.project_id}"
  location                    = local.region
  uniform_bucket_level_access = true
  public_access_prevention    = "enforced"
  force_destroy               = false
  labels                      = local.labels

  versioning {
    enabled = true
  }
  lifecycle_rule {
    condition {
      num_newer_versions = 10
    }
    action {
      type = "Delete"
    }
  }

  depends_on = [google_project_service.this]
}

# plan and drift don't take the lock, so they only read. The other two have
# the bucket through roles/storage.admin.
resource "google_storage_bucket_iam_member" "readers" {
  for_each = toset(["plan", "drift"])

  bucket = google_storage_bucket.state.name
  role   = "roles/storage.objectViewer"
  member = "serviceAccount:${module.ci.service_accounts[each.key]}"
}

# --- CI --------------------------------------------------------------------------------

module "ci" {
  source = "../../modules/ci-oidc-gcp"

  project_id          = var.project_id
  name                = local.name
  repository_id       = var.repository_id
  repository_owner_id = var.repository_owner_id
  workflows           = local.workflows

  depends_on = [google_project_service.this]
}

# Granting project roles is how an identity makes itself owner, so CI may
# grant and take away the listed ones only.
resource "google_project_iam_member" "grants" {
  for_each = toset(["apply", "destroy"])

  project = var.project_id
  role    = "roles/resourcemanager.projectIamAdmin"
  member  = "serviceAccount:${module.ci.service_accounts[each.key]}"

  condition {
    title      = "only-the-nodes-role"
    expression = "api.getAttribute('iam.googleapis.com/modifiedGrantsByRole', []).hasOnly([${join(", ", [for r in local.grantable : "'${r}'"])}])"
  }
}
