variable "name" {
  description = "Prefix of every name, and of the secrets: network-aws' name."
  type        = string

  validation {
    condition     = can(regex("^[a-z][a-z0-9-]{1,22}[a-z0-9]$", var.name))
    error_message = "name: 3 to 24 lower-case letters, digits and hyphens, starting with a letter."
  }
}

variable "region" {
  description = "The provider's region, for the name of S3's service there."
  type        = string
}

variable "cluster_name" {
  description = "eks-cluster's output name: whose ServiceAccounts get the roles."
  type        = string
}

variable "vpc_id" {
  description = "network-aws' output vpc_id."
  type        = string
}

variable "subnet_ids" {
  description = "network-aws' output intra_subnet_ids: subnets with no way out, in two availability zones."
  type        = list(string)

  validation {
    condition     = length(var.subnet_ids) >= 2
    error_message = "subnet_ids: RDS wants two availability zones."
  }
}

variable "app_security_group_id" {
  description = "The app zone's security group (network-aws' output zone_security_group_ids): the only one that reaches Postgres."
  type        = string
}

variable "postgres_instance_class" {
  description = "RDS instance class. The default has 2 GB, enough for a cloud day."
  type        = string
  default     = "db.t4g.small"
}

variable "postgres_disk_gb" {
  description = "Initial disk, 20 GB or more (gp3's minimum on RDS); it grows by itself to five times that."
  type        = number
  default     = 20

  validation {
    condition     = var.postgres_disk_gb >= 20
    error_message = "postgres_disk_gb is 20 or more."
  }
}

variable "postgres_high_availability" {
  description = "A standby in the second availability zone. Doubles the instance's price."
  type        = bool
  default     = false
}

variable "archive_bucket" {
  description = "The archive bucket's name, unique in all of AWS, e.g. ledger-dev-archive-<account id>."
  type        = string
}

variable "archive_retention_days" {
  description = "Nobody deletes an object before this age. ARCHIVE_RETENTION_DAYS' default (internal/config): 100 years. Compliance mode can't be undone: an environment that is destroyed after a day sets 1."
  type        = number
  default     = 36500

  validation {
    condition     = var.archive_retention_days >= 1 && var.archive_retention_days <= 36500 && floor(var.archive_retention_days) == var.archive_retention_days
    error_message = "archive_retention_days: 1 to 36500 whole days."
  }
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
  description = "RDS refuses to delete the instance, and a deleted secret can be restored for 30 days. A cloud day's destroy turns it off first, on purpose; then no final snapshot is kept."
  type        = bool
  default     = true
}

variable "tags" {
  description = "Tags on everything, for the bill."
  type        = map(string)
  default     = {}
}
