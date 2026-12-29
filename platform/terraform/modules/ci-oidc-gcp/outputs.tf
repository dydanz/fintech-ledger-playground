output "provider" {
  description = "The provider's full name: google-github-actions/auth's workload_identity_provider."
  value       = google_iam_workload_identity_pool_provider.github.name
}

output "service_accounts" {
  description = "Each workflow's service account: google-github-actions/auth's service_account."
  value       = { for n, sa in google_service_account.workflow : n => sa.email }
}
