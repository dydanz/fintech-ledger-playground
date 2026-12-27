output "state_bucket" {
  description = "gcp-dev's backend: terraform init -backend-config=bucket=<this>."
  value       = google_storage_bucket.state.name
}

output "workload_identity_provider" {
  description = "The workflows' google-github-actions/auth input workload_identity_provider."
  value       = module.ci.provider
}

output "service_accounts" {
  description = "Each workflow's google-github-actions/auth input service_account."
  value       = module.ci.service_accounts
}
