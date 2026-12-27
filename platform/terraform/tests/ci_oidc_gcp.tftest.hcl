# Plan task K6.1: the ci-oidc-gcp module's plan, with a mock provider (no
# Google account): who can become the CI identity (TRD §6.4).

mock_provider "google" {
  mock_resource "google_service_account" {
    defaults = {
      name = "projects/ledger-test-project/serviceAccounts/ci@ledger-test-project.iam.gserviceaccount.com"
    }
  }
  mock_resource "google_iam_workload_identity_pool" {
    defaults = {
      name = "projects/123456789012/locations/global/workloadIdentityPools/ledger-test-github"
    }
  }
}

variables {
  project_id          = "ledger-test-project"
  name                = "ledger-test"
  repository_id       = "1446477913"
  repository_owner_id = "1852596"
  workflows = {
    apply = { file = "cloud-plan-apply.yml", roles = ["roles/container.admin", "roles/cloudsql.admin"] }
    drift = { file = "drift.yml", environment = "cloud-unattended", roles = ["roles/viewer"] }
  }
}

run "ci_identity_main_only" {
  command = plan
  module {
    source = "./modules/ci-oidc-gcp"
  }

  # Every clause, joined by && and nothing else: a job on another branch, in
  # another environment or in another repository fails at least one.
  assert {
    condition = toset(split(" && ", google_iam_workload_identity_pool_provider.github.attribute_condition)) == toset([
      "assertion.repository == 'dydanz/fintech-ledger-playground'",
      "assertion.repository_id == '1446477913'",
      "assertion.repository_owner_id == '1852596'",
      "assertion.ref == 'refs/heads/main'",
      "assertion.environment in ['cloud', 'cloud-unattended']",
    ])
    error_message = "only this repository's jobs on refs/heads/main in one of its two environments get in"
  }
  assert {
    condition     = google_iam_workload_identity_pool_provider.github.oidc[0].issuer_uri == "https://token.actions.githubusercontent.com"
    error_message = "tokens signed by GitHub Actions"
  }
}

run "one_identity_per_workflow" {
  command = apply # against the mock provider, for the pool's name
  module {
    source = "./modules/ci-oidc-gcp"
  }

  assert {
    condition = { for n, m in google_service_account_iam_member.workflow : n => m.member } == {
      apply = "principalSet://iam.googleapis.com/projects/123456789012/locations/global/workloadIdentityPools/ledger-test-github/attribute.job/dydanz/fintech-ledger-playground/.github/workflows/cloud-plan-apply.yml@refs/heads/main/cloud"
      drift = "principalSet://iam.googleapis.com/projects/123456789012/locations/global/workloadIdentityPools/ledger-test-github/attribute.job/dydanz/fintech-ledger-playground/.github/workflows/drift.yml@refs/heads/main/cloud-unattended"
    }
    error_message = "each service account is one workflow file's, on main, in one environment"
  }
  assert {
    condition     = google_iam_workload_identity_pool_provider.github.attribute_mapping["attribute.job"] == "assertion.workflow_ref + '/' + assertion.environment"
    error_message = "the workflow and the environment come from GitHub's own claims"
  }
  assert {
    condition     = toset([for r in google_project_iam_member.workflow : r.role if r.member == "serviceAccount:${google_service_account.workflow["drift"].email}"]) == toset(["roles/viewer"])
    error_message = "a workflow has its own roles and no other's"
  }
}

run "wildcard_ref_refused" {
  command = plan
  module {
    source = "./modules/ci-oidc-gcp"
  }
  variables {
    ref = "refs/heads/*"
  }
  expect_failures = [var.ref]
}

run "project_owner_refused" {
  command = plan
  module {
    source = "./modules/ci-oidc-gcp"
  }
  variables {
    workflows = { apply = { file = "cloud-plan-apply.yml", roles = ["roles/owner"] } }
  }
  expect_failures = [var.workflows]
}
