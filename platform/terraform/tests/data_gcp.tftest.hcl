# Plan task K6.1: the data-gcp module's plan, with a mock provider (no Google
# account): TRD §6.4's assertions for the database, the archive bucket and
# the secrets.

mock_provider "google" {}

variables {
  region                      = "asia-southeast2"
  network_id                  = "projects/ledger-test-project/global/networks/ledger-test"
  private_services_connection = "projects/ledger-test-project/global/networks/ledger-test:servicenetworking.googleapis.com"
  workload_principal_prefix   = "principal://iam.googleapis.com/projects/123456789012/locations/global/workloadIdentityPools/ledger-test-project.svc.id.goog/subject"
  archive_bucket              = "ledger-test-archive"
  app_env = {
    POSTGRES_USER     = "auth"
    POSTGRES_DB       = "auth"
    POSTGRES_PASSWORD = "not-a-real-password-just-a-test"
  }
}

run "no_public_ips" {
  command = plan
  module {
    source = "./modules/data-gcp"
  }

  assert {
    condition = (
      google_sql_database_instance.postgres.settings[0].ip_configuration[0].ipv4_enabled == false &&
      google_sql_database_instance.postgres.settings[0].ip_configuration[0].private_network == var.network_id &&
      length(google_sql_database_instance.postgres.settings[0].ip_configuration[0].authorized_networks) == 0
    )
    error_message = "Postgres has a private address in the VPC and no other"
  }
  assert {
    condition     = google_sql_database_instance.postgres.settings[0].ip_configuration[0].ssl_mode == "ENCRYPTED_ONLY"
    error_message = "Postgres refuses connections without TLS"
  }
}

run "postgres_as_the_app_expects" {
  command = plan
  module {
    source = "./modules/data-gcp"
  }

  assert {
    condition     = google_sql_database_instance.postgres.database_version == "POSTGRES_17"
    error_message = "Postgres 17, as compose and CNPG"
  }
  assert {
    condition     = toset(keys(google_sql_database.this)) == toset(["auth", "money_out"]) && google_sql_user.app.name == "auth"
    error_message = "databases auth and money_out, user auth, as deploy/k8s/data/postgres.yaml"
  }
  assert {
    condition     = google_sql_database_instance.postgres.settings[0].backup_configuration[0].enabled && google_sql_database_instance.postgres.settings[0].backup_configuration[0].point_in_time_recovery_enabled
    error_message = "daily backups and point-in-time recovery"
  }
}

run "deletion_protection_on" {
  command = plan
  module {
    source = "./modules/data-gcp"
  }

  assert {
    condition     = google_sql_database_instance.postgres.deletion_protection && google_sql_database_instance.postgres.settings[0].deletion_protection_enabled
    error_message = "neither Terraform nor the API deletes the database unless told otherwise"
  }
  assert {
    condition     = google_storage_bucket.archive.deletion_policy == "PREVENT" && google_storage_bucket.archive.force_destroy == false
    error_message = "Terraform deletes neither the archive bucket nor the objects in it"
  }
  assert {
    condition     = alltrue([for s in google_secret_manager_secret.this : s.deletion_protection])
    error_message = "Terraform doesn't delete the secrets"
  }
}

run "archive_bucket_is_worm" {
  command = plan
  module {
    source = "./modules/data-gcp"
  }

  assert {
    condition     = google_storage_bucket.archive.retention_policy[0].is_locked == true && google_storage_bucket.archive.retention_policy[0].retention_period == "3153600000"
    error_message = "the archive's retention policy is locked, at ARCHIVE_RETENTION_DAYS' default of 36500 days (L§7.8)"
  }
  assert {
    condition     = google_storage_bucket.archive.public_access_prevention == "enforced" && google_storage_bucket.archive.uniform_bucket_level_access == true
    error_message = "the archive can't be made public, by a bucket policy or an object's ACL"
  }
  assert {
    condition = (
      toset([for m in google_storage_bucket_iam_member.ledger_worker : m.role]) == toset(["roles/storage.objectCreator", "roles/storage.objectViewer", "roles/storage.legacyBucketReader"]) &&
      alltrue([for m in google_storage_bucket_iam_member.ledger_worker : endswith(m.member, "/subject/ns/core/sa/ledger-worker")])
    )
    error_message = "only ledger-worker writes the archive, with no role that deletes"
  }
}

run "secrets_for_external_secrets_only" {
  command = plan
  module {
    source = "./modules/data-gcp"
  }

  assert {
    condition     = toset(output.secret_ids) == toset(["app-env", "money-out-keys"])
    error_message = "the names the ExternalSecrets in deploy/k8s read"
  }
  assert {
    condition = alltrue([for m in google_secret_manager_secret_iam_member.external_secrets :
    m.role == "roles/secretmanager.secretAccessor" && endswith(m.member, "/subject/ns/external-secrets/sa/external-secrets")])
    error_message = "External Secrets' ServiceAccount reads these secrets, and has no role on the project"
  }
  assert {
    condition     = alltrue([for s in google_secret_manager_secret.this : [for r in s.replication[0].user_managed[0].replicas : r.location] == [var.region]])
    error_message = "the secrets stay in the environment's region"
  }
}

run "secret_values_not_in_state" {
  command = apply # against the mock provider: nothing is created
  module {
    source = "./modules/data-gcp"
  }

  assert {
    condition     = google_secret_manager_secret_version.app_env.secret_data_wo == null && google_secret_manager_secret_version.app_env.secret_data == null
    error_message = "the secret's value isn't kept in the state"
  }
  assert {
    condition     = google_sql_user.app.password_wo == null && google_sql_user.app.password == null
    error_message = "Postgres' password isn't kept in the state"
  }
  assert {
    condition     = tonumber(google_secret_manager_secret_version.app_env.secret_data_wo_version) == tonumber(google_sql_user.app.password_wo_version)
    error_message = "the password changes in Postgres and in Secret Manager together"
  }
}

run "weak_password_refused" {
  command = plan
  module {
    source = "./modules/data-gcp"
  }
  variables {
    app_env = { POSTGRES_USER = "auth", POSTGRES_DB = "auth", POSTGRES_PASSWORD = "auth" }
  }
  expect_failures = [var.app_env]
}
