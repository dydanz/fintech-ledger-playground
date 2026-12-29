# Plan task K6.2: the data-aws module's plan, with a mock provider (no AWS
# account): TRD §6.4's assertions for the database, the archive bucket and
# the secrets.

mock_provider "aws" {
  mock_resource "aws_iam_role" {
    defaults = { arn = "arn:aws:iam::123456789012:role/mock" }
  }
  mock_resource "aws_s3_bucket" {
    defaults = { arn = "arn:aws:s3:::ledger-test-archive" }
  }
  mock_resource "aws_vpc_endpoint" {
    defaults = { dns_entry = [{ dns_name = "*.vpce-0mock-abcd.s3.ap-southeast-3.vpce.amazonaws.com", hosted_zone_id = "Z0MOCK" }] }
  }
  mock_resource "aws_security_group" {
    defaults = { id = "sg-mock" }
  }
  mock_resource "aws_secretsmanager_secret" {
    defaults = { arn = "arn:aws:secretsmanager:ap-southeast-3:123456789012:secret:mock" }
  }
}

variables {
  name                  = "ledger-test"
  region                = "ap-southeast-3"
  cluster_name          = "ledger-test"
  vpc_id                = "vpc-test"
  subnet_ids            = ["subnet-intra-a", "subnet-intra-b"]
  app_security_group_id = "sg-app"
  archive_bucket        = "ledger-test-archive"
  app_env = {
    POSTGRES_USER     = "auth"
    POSTGRES_DB       = "auth"
    POSTGRES_PASSWORD = "not-a-real-password-just-a-test"
  }
}

run "no_public_ips" {
  command = plan
  module {
    source = "./modules/data-aws"
  }

  assert {
    condition     = aws_db_instance.postgres.publicly_accessible == false && toset(aws_db_subnet_group.postgres.subnet_ids) == toset(["subnet-intra-a", "subnet-intra-b"])
    error_message = "Postgres has a private address, in the subnets with no route out"
  }
  assert {
    condition = (
      aws_vpc_security_group_ingress_rule.postgres_from_app.referenced_security_group_id == "sg-app" &&
      aws_vpc_security_group_ingress_rule.postgres_from_app.cidr_ipv4 == null &&
      aws_vpc_security_group_ingress_rule.postgres_from_app.from_port == 5432 &&
      aws_vpc_security_group_ingress_rule.postgres_from_app.to_port == 5432
    )
    error_message = "the app zone reaches Postgres on 5432, and nothing else does"
  }
  assert {
    condition     = one([for p in aws_db_parameter_group.postgres.parameter : p.value if p.name == "rds.force_ssl"]) == "1"
    error_message = "Postgres refuses connections without TLS"
  }
}

run "postgres_as_the_app_expects" {
  command = plan
  module {
    source = "./modules/data-aws"
  }

  assert {
    condition     = aws_db_instance.postgres.engine == "postgres" && aws_db_instance.postgres.engine_version == "17" && aws_db_parameter_group.postgres.family == "postgres17"
    error_message = "Postgres 17, as compose and CNPG"
  }
  assert {
    condition     = aws_db_instance.postgres.db_name == "auth" && aws_db_instance.postgres.username == "auth"
    error_message = "database and user auth, as deploy/k8s/data/postgres.yaml"
  }
  assert {
    condition     = aws_db_instance.postgres.storage_encrypted && aws_db_instance.postgres.backup_retention_period == 7
    error_message = "encrypted, with a week of backups"
  }
}

run "deletion_protection_on" {
  command = plan
  module {
    source = "./modules/data-aws"
  }

  assert {
    condition     = aws_db_instance.postgres.deletion_protection && !aws_db_instance.postgres.skip_final_snapshot && !aws_db_instance.postgres.delete_automated_backups
    error_message = "RDS doesn't delete the database unless told otherwise, and then keeps a snapshot"
  }
  assert {
    condition     = aws_s3_bucket.archive.force_destroy == false
    error_message = "Terraform doesn't delete the objects of the archive"
  }
  assert {
    condition     = alltrue([for s in aws_secretsmanager_secret.this : s.recovery_window_in_days == 30])
    error_message = "a deleted secret can be restored"
  }
}

run "archive_bucket_is_worm" {
  command = plan
  module {
    source = "./modules/data-aws"
  }

  assert {
    condition = (
      aws_s3_bucket.archive.object_lock_enabled &&
      aws_s3_bucket_versioning.archive.versioning_configuration[0].status == "Enabled" &&
      aws_s3_bucket_object_lock_configuration.archive.rule[0].default_retention[0].mode == "COMPLIANCE" &&
      aws_s3_bucket_object_lock_configuration.archive.rule[0].default_retention[0].days == 36500
    )
    error_message = "the ledger archive must be WORM (L§7.8): compliance mode, at ARCHIVE_RETENTION_DAYS' default of 36500 days"
  }
  assert {
    condition = (
      aws_s3_bucket_public_access_block.archive.block_public_acls && aws_s3_bucket_public_access_block.archive.ignore_public_acls &&
      aws_s3_bucket_public_access_block.archive.block_public_policy && aws_s3_bucket_public_access_block.archive.restrict_public_buckets
    )
    error_message = "the archive can't be made public, by a bucket policy or an object's ACL"
  }
}

run "archive_reached_inside_the_vpc" {
  command = apply # against the mock provider, for the ARNs and the name: nothing is created
  module {
    source = "./modules/data-aws"
  }

  assert {
    condition = (
      aws_vpc_endpoint.archive.vpc_endpoint_type == "Interface" && aws_vpc_endpoint.archive.service_name == "com.amazonaws.ap-southeast-3.s3" &&
      toset(aws_vpc_endpoint.archive.subnet_ids) == toset(["subnet-intra-a", "subnet-intra-b"]) && aws_vpc_endpoint.archive.private_dns_enabled == false
    )
    error_message = "S3 has an address in the subnets with no route out, under its own name only"
  }
  assert {
    condition = (
      toset(aws_vpc_endpoint.archive.security_group_ids) == toset([aws_security_group.archive_endpoint.id]) &&
      aws_vpc_security_group_ingress_rule.archive_from_app.referenced_security_group_id == "sg-app" &&
      aws_vpc_security_group_ingress_rule.archive_from_app.cidr_ipv4 == null &&
      aws_vpc_security_group_ingress_rule.archive_from_app.from_port == 443 && aws_vpc_security_group_ingress_rule.archive_from_app.to_port == 443
    )
    error_message = "the app zone reaches the endpoint on 443, and nothing else does"
  }
  assert {
    condition     = toset(flatten([for s in jsondecode(aws_vpc_endpoint.archive.policy)["Statement"] : s["Resource"]])) == toset(["arn:aws:s3:::ledger-test-archive", "arn:aws:s3:::ledger-test-archive/*"])
    error_message = "the endpoint leads to the archive bucket and no other"
  }
  assert {
    condition     = output.archive_endpoint == "bucket.vpce-0mock-abcd.s3.ap-southeast-3.vpce.amazonaws.com"
    error_message = "the name S3 answers bucket requests at, which minio-go knows as AWS' (internal/archive)"
  }
}

run "pods_get_only_their_own" {
  command = apply # against the mock provider, for the ARNs: nothing is created
  module {
    source = "./modules/data-aws"
  }

  assert {
    condition     = toset([for a in aws_eks_pod_identity_association.pod : "${a.cluster_name} ${a.namespace}/${a.service_account}"]) == toset(["ledger-test external-secrets/external-secrets", "ledger-test core/ledger-worker"])
    error_message = "two ServiceAccounts have a role here, by name"
  }
  assert {
    condition = toset(flatten([for s in jsondecode(aws_iam_role_policy.pod["ledger-worker"].policy)["Statement"] : [for a in s["Action"] : [for r in s["Resource"] : "${a} ${r}"]]])) == toset([
      "s3:PutObject arn:aws:s3:::ledger-test-archive/*",
      "s3:GetObject arn:aws:s3:::ledger-test-archive/*",
      "s3:ListBucket arn:aws:s3:::ledger-test-archive",
      "s3:GetBucketLocation arn:aws:s3:::ledger-test-archive",
      "s3:GetBucketObjectLockConfiguration arn:aws:s3:::ledger-test-archive",
    ])
    error_message = "ledger-worker writes and reads the archive, and nothing deletes or unlocks"
  }
  assert {
    condition = (
      toset(flatten([for s in jsondecode(aws_iam_role_policy.pod["external-secrets"].policy)["Statement"] : s["Action"]])) == toset(["secretsmanager:GetSecretValue", "secretsmanager:DescribeSecret"]) &&
      toset(flatten([for s in jsondecode(aws_iam_role_policy.pod["external-secrets"].policy)["Statement"] : s["Resource"]])) == toset([for s in aws_secretsmanager_secret.this : s.arn])
    )
    error_message = "External Secrets reads the environment's two secrets, and no other of the account's"
  }
  assert {
    condition     = output.secret_names == { app-env = "ledger-test/app-env", money-out-keys = "ledger-test/money-out-keys" }
    error_message = "the names the ExternalSecrets in deploy/k8s read, behind the environment's prefix"
  }
  assert {
    condition = (
      jsondecode(aws_s3_bucket_policy.archive.policy)["Statement"][0]["Effect"] == "Deny" &&
      jsondecode(aws_s3_bucket_policy.archive.policy)["Statement"][0]["Condition"]["Bool"]["aws:SecureTransport"] == "false"
    )
    error_message = "the archive refuses requests without TLS"
  }
}

run "secret_values_not_in_state" {
  command = apply # against the mock provider: nothing is created
  module {
    source = "./modules/data-aws"
  }

  assert {
    condition     = aws_secretsmanager_secret_version.app_env.secret_string_wo == null && !strcontains(coalesce(nonsensitive(aws_secretsmanager_secret_version.app_env.secret_string), "-"), "not-a-real-password")
    error_message = "the secret's value isn't kept in the state"
  }
  assert {
    condition     = aws_db_instance.postgres.password_wo == null && aws_db_instance.postgres.password == null
    error_message = "Postgres' password isn't kept in the state"
  }
  assert {
    condition     = tonumber(aws_secretsmanager_secret_version.app_env.secret_string_wo_version) == tonumber(aws_db_instance.postgres.password_wo_version)
    error_message = "the password changes in Postgres and in Secrets Manager together"
  }
}

run "weak_password_refused" {
  command = plan
  module {
    source = "./modules/data-aws"
  }
  variables {
    app_env = { POSTGRES_USER = "auth", POSTGRES_DB = "auth", POSTGRES_PASSWORD = "auth" }
  }
  expect_failures = [var.app_env]
}
