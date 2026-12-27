output "cluster" {
  description = "The cluster, for `gcloud container clusters get-credentials`."
  value       = { name = module.cluster.name, location = module.cluster.location, endpoint = module.cluster.endpoint }
}

output "postgres_host" {
  description = "Cloud SQL's private address."
  value       = module.data.postgres_host
}

output "archive_bucket" {
  description = "The ledger archive's bucket."
  value       = module.data.archive_bucket
}
