output "postgres_host" {
  description = "Postgres' name in the VPC. It takes TLS only."
  value       = aws_db_instance.postgres.address
}

output "archive_bucket" {
  description = "The ledger archive's bucket."
  value       = aws_s3_bucket.archive.bucket
}

output "archive_endpoint" {
  description = "The archive bucket's S3 host inside the VPC (ARCHIVE_S3_ENDPOINT)."
  # AWS lists the regional name first, as *.vpce-…; `bucket` is the label for
  # requests about buckets and objects.
  value = replace(aws_vpc_endpoint.archive.dns_entry[0].dns_name, "/^\\*/", "bucket")
}

output "secret_names" {
  description = "The secrets External Secrets reads, by the key the ExternalSecrets use."
  value       = { for k, s in aws_secretsmanager_secret.this : k => s.name }
}

output "pod_role_arns" {
  description = "The roles of External Secrets and ledger-worker."
  value       = { for k, r in aws_iam_role.pod : k => r.arn }
}
