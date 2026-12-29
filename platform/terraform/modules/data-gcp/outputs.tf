output "postgres_host" {
  description = "Postgres' private address: what the overlay's DATABASE_URLs point at."
  value       = google_sql_database_instance.postgres.private_ip_address
}

output "postgres_instance" {
  description = "The instance's connection name (project:region:instance)."
  value       = google_sql_database_instance.postgres.connection_name
}

output "archive_bucket" {
  description = "The archive bucket."
  value       = google_storage_bucket.archive.name
}

output "secret_ids" {
  description = "The secrets External Secrets reads."
  value       = [for s in google_secret_manager_secret.this : s.secret_id]
}
