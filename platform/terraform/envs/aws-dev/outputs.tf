output "cluster" {
  description = "The cluster, for `aws eks update-kubeconfig`."
  value       = { name = module.cluster.name, region = local.region, endpoint = module.cluster.endpoint }
}

output "postgres_host" {
  description = "RDS' name in the VPC."
  value       = module.data.postgres_host
}

output "archive_bucket" {
  description = "The ledger archive's bucket."
  value       = module.data.archive_bucket
}
