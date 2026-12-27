# GitHub Actions' identity on GCP (TRD §6.2, §13.7): Workload Identity
# Federation, no service account key anywhere. A job gets in only when GitHub
# says all of this about it:
#   - it runs in this repository, by its immutable ids as well as its name (a
#     deleted name can be registered by someone else);
#   - on refs/heads/main, so code that was reviewed and merged;
#   - in the GitHub environment its workflow is bound to: `cloud`, whose
#     required reviewer has approved it, for one that applies.
# A pull request's job has none of the last two: no PR, from a fork or not,
# gets a cloud credential.
#
# One service account per identity, each impersonated by that workflow file in
# that environment only (GitHub's claims workflow_ref and environment), with
# that identity's roles.

locals {
  condition = join(" && ", [
    "assertion.repository == '${var.repository}'",
    "assertion.repository_id == '${var.repository_id}'",
    "assertion.repository_owner_id == '${var.repository_owner_id}'",
    "assertion.ref == '${var.ref}'",
    "assertion.environment in [${join(", ", [for e in sort(distinct(values(var.workflows)[*].environment)) : "'${e}'"])}]",
  ])

  project_roles = merge([
    for name, w in var.workflows : {
      for role in w.roles : "${name} ${role}" => { workflow = name, role = role }
    }
  ]...)
}

resource "google_iam_workload_identity_pool" "github" {
  workload_identity_pool_id = "${var.name}-github"
  display_name              = "GitHub Actions"
  description               = "Jobs of ${var.repository} on ${var.ref}"
}

resource "google_iam_workload_identity_pool_provider" "github" {
  workload_identity_pool_id          = google_iam_workload_identity_pool.github.workload_identity_pool_id
  workload_identity_pool_provider_id = "github"
  display_name                       = "GitHub Actions"

  oidc {
    issuer_uri = "https://token.actions.githubusercontent.com"
  }

  attribute_mapping = {
    "google.subject" = "assertion.sub"
    "attribute.job"  = "assertion.workflow_ref + '/' + assertion.environment"
  }
  attribute_condition = local.condition
}

resource "google_service_account" "workflow" {
  for_each = var.workflows

  account_id   = "${var.name}-ci-${each.key}"
  display_name = "GitHub Actions ${each.value.file}"
}

resource "google_service_account_iam_member" "workflow" {
  for_each = var.workflows

  service_account_id = google_service_account.workflow[each.key].name
  role               = "roles/iam.workloadIdentityUser"
  member             = "principalSet://iam.googleapis.com/${google_iam_workload_identity_pool.github.name}/attribute.job/${var.repository}/.github/workflows/${each.value.file}@${var.ref}/${each.value.environment}"
}

resource "google_project_iam_member" "workflow" {
  for_each = local.project_roles

  project = var.project_id
  role    = each.value.role
  member  = "serviceAccount:${google_service_account.workflow[each.value.workflow].email}"
}
