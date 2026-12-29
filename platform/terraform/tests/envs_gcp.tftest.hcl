# Plan task K6.3: the GCP environment and its bootstrap, planned whole with
# mock providers on every PR (no Google account), so a change to a module that
# breaks the environment shows on the PR that makes it.

mock_provider "google" {
  mock_resource "google_service_account" {
    defaults = {
      name  = "projects/ledger-test-project/serviceAccounts/mock@ledger-test-project.iam.gserviceaccount.com"
      email = "mock@ledger-test-project.iam.gserviceaccount.com"
    }
  }
  mock_resource "google_compute_network" {
    defaults = { id = "projects/ledger-test-project/global/networks/ledger-dev" }
  }
  mock_resource "google_container_cluster" {
    defaults = { endpoint = "10.0.0.1", master_auth = { cluster_ca_certificate = "bW9jaw==" } }
  }
  mock_data "google_project" {
    defaults = { number = "123456789012" }
  }
}

variables {
  project_id = "ledger-test-project"
}

run "gcp_dev" {
  command = apply # against the mock provider: nothing is created
  module {
    source = "./envs/gcp-dev"
  }

  assert {
    condition     = output.cluster.name == "ledger-dev" && output.cluster.location == "asia-southeast2-a"
    error_message = "one zonal cluster, in Jakarta (Q11, Q12)"
  }
  assert {
    condition     = output.archive_bucket == "ledger-dev-archive-ledger-test-project"
    error_message = "the bucket's name carries the project's, which is unique"
  }
}

run "gcp_dev_can_be_taken_down" {
  command = plan
  module {
    source = "./envs/gcp-dev"
  }
  variables {
    deletion_protection = false
  }
}

run "bootstrap_gcp" {
  command = apply # against the mock provider: nothing is created
  module {
    source = "./envs/bootstrap-gcp"
  }

  assert {
    condition     = google_storage_bucket.state.versioning[0].enabled && google_storage_bucket.state.public_access_prevention == "enforced" && !google_storage_bucket.state.force_destroy
    error_message = "the state is versioned, private and not deleted with the bucket"
  }
  assert {
    condition     = toset(keys(output.service_accounts)) == toset(["apply", "destroy", "drift"])
    error_message = "an identity per cloud workflow"
  }
  assert {
    condition = (
      length(setintersection(local.manage, ["roles/container.admin", "roles/container.developer", "roles/resourcemanager.projectIamAdmin"])) == 0 &&
      toset(local.read) == toset(["roles/viewer", "roles/iam.securityReviewer"])
    )
    error_message = "CI has no role inside the cluster (TRD §13.1), none that grants roles freely, and drift only reads"
  }
  assert {
    condition = alltrue([for g in google_project_iam_member.grants :
    g.condition[0].expression == "api.getAttribute('iam.googleapis.com/modifiedGrantsByRole', []).hasOnly(['roles/container.defaultNodeServiceAccount'])"])
    error_message = "apply and destroy grant the nodes' role and no other"
  }
}
