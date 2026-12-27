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

mock_provider "helm" {}
mock_provider "kubernetes" {}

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
  assert {
    condition     = output.flux.host == "https://10.0.0.1" && output.flux.runtime_vars.postgres_cidr == "10.30.0.0/20" && output.flux.runtime_vars.kind_node_cidr == "10.10.0.0/24"
    error_message = "the NetworkPolicies get the nodes' and Postgres' real ranges"
  }
}

# The interface between the two roots: this environment's output is all
# envs/cloud-flux needs.
run "gcp_dev_flux" {
  command = plan
  module {
    source = "./envs/cloud-flux"
  }
  variables {
    cluster      = run.gcp_dev.flux
    runtime_vars = { public_client_cidr = "203.0.113.0/28" }
  }

  assert {
    condition     = output.sync.path == "platform/clusters/gke-dev" && output.sync.ref == "refs/heads/main"
    error_message = "Flux follows this cluster's own folder, on main"
  }
  assert {
    condition = (
      output.runtime_info.cluster == "gke-dev" &&
      output.runtime_info.postgres_host == run.gcp_dev.postgres_host &&
      output.runtime_info.public_client_cidr == "203.0.113.0/28"
    )
    error_message = "flux-runtime-info has the environment's values and the operator's"
  }
}

run "gcp_dev_public_is_never_open_to_everyone" {
  command = plan
  module {
    source = "./envs/cloud-flux"
  }
  variables {
    cluster      = run.gcp_dev.flux
    runtime_vars = { public_client_cidr = "0.0.0.0/0" }
  }
  expect_failures = [var.runtime_vars]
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
    condition     = toset(keys(output.service_accounts)) == toset(["plan", "apply", "destroy", "drift"])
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
    condition     = local.workflows.plan.roles == local.read && local.workflows.drift.roles == local.read
    error_message = "plan and drift only read"
  }
  # The trust and the workflows name each other: a job that asks for an
  # identity from another file or environment is refused only at the cloud.
  assert {
    condition = { for n, w in local.workflows : n => w.environment } == {
      plan    = yamldecode(file("../../.github/workflows/cloud-env.yml")).jobs.plan.environment
      apply   = yamldecode(file("../../.github/workflows/cloud-env.yml")).jobs.apply.environment
      destroy = yamldecode(file("../../.github/workflows/cloud-destroy.yml")).jobs.destroy.environment
      drift   = yamldecode(file("../../.github/workflows/drift.yml")).jobs.drift.environment
    }
    error_message = "each identity's GitHub environment is its job's"
  }
  assert {
    condition     = local.workflows.apply.environment == "cloud" && length([for w in values(local.workflows) : w if w.environment == "cloud"]) == 1
    error_message = "only apply waits for the reviewer; only apply has that environment's identity"
  }
  assert {
    condition     = alltrue([for w in local.workflows : fileexists("../../.github/workflows/${w.file}")])
    error_message = "each identity's workflow file exists"
  }

  # K6.5: off means off. Every job that can reach a cloud, or promotes to
  # one, starts with the variable's guard; none runs on a pull request.
  assert {
    condition = alltrue([for j in concat(
      flatten([for f in concat(["cloud-env.yml"], values(local.workflows)[*].file) : values(yamldecode(file("../../.github/workflows/${f}")).jobs)[*].if]),
      [yamldecode(file("../../.github/workflows/images.yml")).jobs.promote.if],
    ) : startswith(j, "vars.CLOUD_ENABLED == 'true'") && !strcontains(j, "||")])
    error_message = "every cloud job is skipped unless CLOUD_ENABLED is true"
  }
  assert {
    condition     = alltrue([for f in concat(["cloud-env.yml"], values(local.workflows)[*].file) : !can(regex("(?m)^  pull_request", file("../../.github/workflows/${f}")))])
    error_message = "no workflow that logs in to a cloud runs on a pull request"
  }
  assert {
    condition = alltrue([for g in google_project_iam_member.grants :
    g.condition[0].expression == "api.getAttribute('iam.googleapis.com/modifiedGrantsByRole', []).hasOnly(['roles/container.defaultNodeServiceAccount'])"])
    error_message = "apply and destroy grant the nodes' role and no other"
  }
}
