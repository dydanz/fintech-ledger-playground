# The managed data services of a GCP environment (TRD §9, §10): Cloud SQL for
# Postgres 17 (Q4; Kafka and Redis stay in the cluster), the ledger archive's
# bucket, and the secrets External Secrets reads.
#
# The secret values never enter Terraform's state or a plan file: app_env is
# an ephemeral input, written with write-only arguments, and written again
# only when secrets_revision changes.

locals {
  # The IAM member of a Kubernetes ServiceAccount (gke-cluster's output).
  external_secrets = "${var.workload_principal_prefix}/ns/external-secrets/sa/external-secrets"
  ledger_worker    = "${var.workload_principal_prefix}/ns/core/sa/ledger-worker"
}

# --- Postgres -------------------------------------------------------------------

resource "google_sql_database_instance" "postgres" {
  # No name: Google keeps a deleted instance's name for a week, so a fixed one
  # would fail the next cloud day. Terraform makes one up and keeps it.
  region           = var.region
  database_version = "POSTGRES_17"

  # Twice, because they guard different doors: this one refuses a Terraform
  # destroy, settings.deletion_protection_enabled the console and the API.
  deletion_protection = var.deletion_protection

  settings {
    edition                     = "ENTERPRISE"
    tier                        = var.postgres_tier
    availability_type           = var.postgres_high_availability ? "REGIONAL" : "ZONAL"
    disk_type                   = "PD_SSD"
    disk_size                   = var.postgres_disk_gb
    disk_autoresize             = true
    deletion_protection_enabled = var.deletion_protection
    user_labels                 = var.labels

    ip_configuration {
      ipv4_enabled    = false
      private_network = var.network_id
      ssl_mode        = "ENCRYPTED_ONLY"
    }

    backup_configuration {
      enabled                        = true
      start_time                     = "20:00" # UTC: 03:00 WIB
      location                       = var.region
      point_in_time_recovery_enabled = true
      transaction_log_retention_days = 7
      backup_retention_settings {
        retained_backups = 7
      }
    }

    # What tells a lock wait or a refused login apart from a slow query.
    dynamic "database_flags" {
      for_each = {
        log_connections    = "on"
        log_disconnections = "on"
        log_lock_waits     = "on"
        log_checkpoints    = "on"
        log_temp_files     = "0"
      }
      content {
        name  = database_flags.key
        value = database_flags.value
      }
    }
  }

  lifecycle {
    precondition {
      condition     = var.private_services_connection != ""
      error_message = "private_services_connection: network-gcp's output, so the peering exists before the instance."
    }
  }
}

# The databases compose and CNPG make (deploy/k8s/data/postgres.yaml).
resource "google_sql_database" "this" {
  for_each = toset(["auth", "money_out"])

  name     = each.key
  instance = google_sql_database_instance.postgres.name
}

resource "google_sql_user" "app" {
  name                = "auth"
  instance            = google_sql_database_instance.postgres.name
  password_wo         = var.app_env["POSTGRES_PASSWORD"]
  password_wo_version = var.secrets_revision
  # Postgres won't drop a role that owns tables; it goes with the instance.
  deletion_policy = "ABANDON"
}

# --- The ledger archive -----------------------------------------------------------
# Write once, read many (L§7.8). On GCS that is a bucket retention policy,
# which nobody can shorten or remove once locked. The archiver's own check
# speaks S3's lock headers, which GCS doesn't answer (TRD §16 R2), so until
# there is a GCS adapter the environment archives to versitygw (Q5), and this
# bucket is what the adapter is tested against.

resource "google_storage_bucket" "archive" {
  name                        = var.archive_bucket
  location                    = var.region
  storage_class               = "STANDARD"
  uniform_bucket_level_access = true
  public_access_prevention    = "enforced"
  force_destroy               = false
  deletion_policy             = var.deletion_protection ? "PREVENT" : "DELETE"
  labels                      = var.labels

  retention_policy {
    is_locked        = var.archive_retention_locked
    retention_period = tostring(var.archive_retention_days * 86400)
  }
}

# ledger-worker writes and reads objects; it has no role that deletes one.
resource "google_storage_bucket_iam_member" "ledger_worker" {
  for_each = toset(["roles/storage.objectCreator", "roles/storage.objectViewer", "roles/storage.legacyBucketReader"])

  bucket = google_storage_bucket.archive.name
  role   = each.key
  member = local.ledger_worker
}

# --- Secrets ----------------------------------------------------------------------
# Two secrets, each a JSON object, under the names the ExternalSecrets use
# (deploy/k8s, `remoteRef.key`): one Google Cloud project per environment.

resource "google_secret_manager_secret" "this" {
  for_each = toset(["app-env", "money-out-keys"])

  secret_id           = each.key
  deletion_protection = var.deletion_protection
  labels              = var.labels

  replication {
    user_managed {
      replicas {
        location = var.region
      }
    }
  }
}

resource "google_secret_manager_secret_version" "app_env" {
  secret                 = google_secret_manager_secret.this["app-env"].id
  secret_data_wo         = jsonencode(var.app_env)
  secret_data_wo_version = var.secrets_revision
}

# money-out-keys has no version here: MOM's and bank A's private keys are made
# by `bank-simulator keygen` outside the cluster and added by hand (TRD §10).

resource "google_secret_manager_secret_iam_member" "external_secrets" {
  for_each = google_secret_manager_secret.this

  secret_id = each.value.id
  role      = "roles/secretmanager.secretAccessor"
  member    = local.external_secrets
}
