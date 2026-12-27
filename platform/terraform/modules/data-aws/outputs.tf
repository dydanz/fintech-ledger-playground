output "postgres_host" {
  description = "Postgres' name in the VPC. It takes TLS only."
  value       = aws_db_instance.postgres.address
}

output "archive_bucket" {
  description = "The ledger archive's bucket."
  value       = aws_s3_bucket.archive.bucket
}

output "secret_names" {
  description = "The secrets External Secrets reads, by the key the ExternalSecrets use."
  value       = { for k, s in aws_secretsmanager_secret.this : k => s.name }
}

output "pod_role_arns" {
  description = "The roles of External Secrets and ledger-worker."
  value       = { for k, r in aws_iam_role.pod : k => r.arn }
}
