variable "region" {
  description = "Region of the instance, the bucket and the secrets."
  type        = string
}

variable "network_id" {
  description = "network-gcp's output network_id: the instance has an address in it, and no other."
  type        = string
}

variable "private_services_connection" {
  description = "network-gcp's output private_services_connection: the instance is made after the peering and destroyed before it."
  type        = string
}

variable "workload_principal_prefix" {
  description = "gke-cluster's output workload_principal_prefix: External Secrets may read the two secrets, ledger-worker may write the archive."
  type        = string

  validation {
    condition     = startswith(var.workload_principal_prefix, "principal://iam.googleapis.com/projects/") && endswith(var.workload_principal_prefix, ".svc.id.goog/subject")
    error_message = "workload_principal_prefix: a principal:// of the cluster's workload pool, up to /subject."
  }
}

variable "postgres_tier" {
  description = "Cloud SQL machine type. The default is the smallest with a core of its own."
  type        = string
  default     = "db-custom-1-3840"
}

variable "postgres_disk_gb" {
  description = "Initial disk; it grows by itself."
  type        = number
  default     = 10
}

variable "postgres_high_availability" {
  description = "A standby in a second zone. Doubles the instance's price."
  type        = bool
  default     = false
}

variable "archive_bucket" {
  description = "The archive bucket's name, unique in all of Google Cloud, e.g. ledger-dev-archive-<project>."
  type        = string
}

variable "archive_retention_days" {
  description = "No object may be deleted or overwritten before this age. ARCHIVE_RETENTION_DAYS' default (internal/config): 100 years."
  type        = number
  default     = 36500

  validation {
    condition     = var.archive_retention_days >= 1 && var.archive_retention_days <= 36500 && floor(var.archive_retention_days) == var.archive_retention_days
    error_message = "archive_retention_days: 1 to 36500 whole days."
  }
}

variable "archive_retention_locked" {
  description = "Lock the retention policy. Irreversible: not even the project's owner can shorten it, and the bucket can't be deleted while an object is retained. An environment that is destroyed the same day sets false."
  type        = bool
  default     = true
}

variable "app_env" {
  description = "The services' secrets, keyed as in .env.example (the ExternalSecrets' remoteRef.property). Ephemeral: never in the state or a plan file; written when secrets_revision changes."
  type        = map(string)
  ephemeral   = true
  sensitive   = true

  validation {
    condition     = try(var.app_env["POSTGRES_USER"] == "auth" && var.app_env["POSTGRES_DB"] == "auth" && length(var.app_env["POSTGRES_PASSWORD"]) >= 24, false)
    error_message = "app_env: POSTGRES_USER and POSTGRES_DB are auth (the user and database made here), POSTGRES_PASSWORD has 24 characters or more."
  }
}

variable "secrets_revision" {
  description = "Bump to write app_env again: Postgres' password and the secret app-env, together."
  type        = number
  default     = 1
}

variable "deletion_protection" {
  description = "Refuse to delete the instance, the bucket and the secrets. A cloud day's destroy turns it off first, on purpose."
  type        = bool
  default     = true
}

variable "labels" {
  description = "Labels, for the bill."
  type        = map(string)
  default     = {}
}
