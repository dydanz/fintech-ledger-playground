# The managed data services of an AWS environment (TRD §9, §10): RDS for
# Postgres 17 (Q4; Kafka and Redis stay in the cluster), the ledger archive's
# bucket, and the secrets External Secrets reads. data-gcp's counterpart.
#
# The secret values never enter Terraform's state or a plan file: app_env is
# an ephemeral input, written with write-only arguments, and written again
# only when secrets_revision changes.

locals {
  # Kubernetes ServiceAccounts that get a role, through EKS Pod Identity.
  pod_roles = {
    external-secrets = {
      namespace = "external-secrets"
      statements = [{
        Effect   = "Allow"
        Action   = ["secretsmanager:GetSecretValue", "secretsmanager:DescribeSecret"]
        Resource = [for s in aws_secretsmanager_secret.this : s.arn]
      }]
    }
    # Writes and reads objects; nothing that deletes one or touches a retention.
    ledger-worker = {
      namespace = "core"
      statements = [
        {
          Effect   = "Allow"
          Action   = ["s3:PutObject", "s3:GetObject"]
          Resource = ["${aws_s3_bucket.archive.arn}/*"]
        },
        {
          Effect   = "Allow"
          Action   = ["s3:ListBucket", "s3:GetBucketLocation", "s3:GetBucketObjectLockConfiguration"]
          Resource = [aws_s3_bucket.archive.arn]
        },
      ]
    }
  }
}

# --- Postgres -------------------------------------------------------------------

resource "aws_db_subnet_group" "postgres" {
  name        = "${var.name}-postgres"
  description = "Subnets with no route to the internet"
  subnet_ids  = var.subnet_ids
  tags        = var.tags
}

resource "aws_security_group" "postgres" {
  name        = "${var.name}-postgres"
  description = "Postgres, for the app zone only"
  vpc_id      = var.vpc_id
  tags        = merge(var.tags, { Name = "${var.name}-postgres" })
}

# The services and the migrations run in the app zone (TRD §11.2). No egress
# rule: Postgres calls nobody.
resource "aws_vpc_security_group_ingress_rule" "postgres_from_app" {
  security_group_id            = aws_security_group.postgres.id
  referenced_security_group_id = var.app_security_group_id
  ip_protocol                  = "tcp"
  from_port                    = 5432
  to_port                      = 5432
  description                  = "Postgres, from the app zone"
}

resource "aws_db_parameter_group" "postgres" {
  name_prefix = "${var.name}-postgres17-"
  family      = "postgres17"
  description = "TLS only, and what tells a lock wait or a refused login apart from a slow query"
  tags        = var.tags

  dynamic "parameter" {
    for_each = {
      "rds.force_ssl"    = "1"
      log_connections    = "1"
      log_disconnections = "1"
      log_lock_waits     = "1"
      log_temp_files     = "0"
    }
    content {
      name  = parameter.key
      value = parameter.value
    }
  }

  lifecycle {
    create_before_destroy = true
  }
}

resource "aws_db_instance" "postgres" {
  identifier     = "${var.name}-postgres"
  engine         = "postgres"
  engine_version = "17" # AWS picks the minor version, and keeps it current
  instance_class = var.postgres_instance_class

  # The database `auth`. RDS makes one database: `money_out` is made in the
  # cluster, before the migrations.
  db_name             = "auth"
  username            = "auth"
  password_wo         = var.app_env["POSTGRES_PASSWORD"]
  password_wo_version = var.secrets_revision

  storage_type          = "gp3"
  allocated_storage     = var.postgres_disk_gb
  max_allocated_storage = var.postgres_disk_gb * 5 # it grows by itself, up to here
  storage_encrypted     = true

  multi_az               = var.postgres_high_availability
  db_subnet_group_name   = aws_db_subnet_group.postgres.name
  vpc_security_group_ids = [aws_security_group.postgres.id]
  publicly_accessible    = false
  parameter_group_name   = aws_db_parameter_group.postgres.name

  backup_retention_period         = 7             # days; point-in-time recovery comes with it
  backup_window                   = "20:00-21:00" # UTC: 03:00 WIB
  maintenance_window              = "sat:21:00-sat:22:00"
  copy_tags_to_snapshot           = true
  auto_minor_version_upgrade      = true
  enabled_cloudwatch_logs_exports = ["postgresql"]

  deletion_protection       = var.deletion_protection
  delete_automated_backups  = !var.deletion_protection
  skip_final_snapshot       = !var.deletion_protection
  final_snapshot_identifier = var.deletion_protection ? "${var.name}-postgres-final" : null

  tags = var.tags

  # RDS makes the log group itself, without an expiry, when it isn't there.
  depends_on = [aws_cloudwatch_log_group.postgres]
}

resource "aws_cloudwatch_log_group" "postgres" {
  name              = "/aws/rds/instance/${var.name}-postgres/postgresql"
  retention_in_days = 7
  tags              = var.tags
}

# --- The ledger archive -----------------------------------------------------------
# Write once, read many (L§7.8): S3 Object Lock in compliance mode. Until its
# retention ends nobody deletes an object's version, not the account's root
# user either, and so nobody deletes the bucket once something is in it.
#
# ledger-worker signs in with its Pod Identity role (below): no access key
# exists. It reaches the bucket through the endpoint after it.

resource "aws_s3_bucket" "archive" {
  bucket              = var.archive_bucket
  object_lock_enabled = true
  force_destroy       = false
  tags                = var.tags
}

resource "aws_s3_bucket_versioning" "archive" {
  bucket = aws_s3_bucket.archive.id
  versioning_configuration {
    status = "Enabled"
  }
}

resource "aws_s3_bucket_object_lock_configuration" "archive" {
  bucket = aws_s3_bucket.archive.id
  rule {
    default_retention {
      mode = "COMPLIANCE"
      days = var.archive_retention_days
    }
  }

  depends_on = [aws_s3_bucket_versioning.archive]
}

# S3's own key (SSE-S3): the archive must be readable for as long as it is
# kept, and a key of ours could be deleted before that.
#trivy:ignore:AWS-0132
resource "aws_s3_bucket_server_side_encryption_configuration" "archive" {
  bucket = aws_s3_bucket.archive.id
  rule {
    apply_server_side_encryption_by_default {
      sse_algorithm = "AES256"
    }
  }
}

resource "aws_s3_bucket_public_access_block" "archive" {
  bucket = aws_s3_bucket.archive.id

  block_public_acls       = true
  block_public_policy     = true
  ignore_public_acls      = true
  restrict_public_buckets = true
}

resource "aws_s3_bucket_policy" "archive" {
  bucket = aws_s3_bucket.archive.id
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Sid       = "TLSOnly"
      Effect    = "Deny"
      Principal = "*"
      Action    = "s3:*"
      Resource  = [aws_s3_bucket.archive.arn, "${aws_s3_bucket.archive.arn}/*"]
      Condition = { Bool = { "aws:SecureTransport" = "false" } }
    }]
  })

  depends_on = [aws_s3_bucket_public_access_block.archive]
}

# S3 inside the VPC, for ledger-worker: its NetworkPolicy can name these
# subnets, where S3's own addresses would mean every address there is. No
# private DNS: every other S3 name (images come from S3) keeps leaving by NAT,
# and only what is given the endpoint's own name comes here.
resource "aws_vpc_endpoint" "archive" {
  vpc_id              = var.vpc_id
  service_name        = "com.amazonaws.${var.region}.s3"
  vpc_endpoint_type   = "Interface"
  subnet_ids          = var.subnet_ids
  security_group_ids  = [aws_security_group.archive_endpoint.id]
  private_dns_enabled = false

  # Who may do what stays with the role; this only shuts out other buckets.
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Sid       = "ArchiveOnly"
      Effect    = "Allow"
      Principal = "*"
      Action    = "s3:*"
      Resource  = [aws_s3_bucket.archive.arn, "${aws_s3_bucket.archive.arn}/*"]
    }]
  })

  tags = merge(var.tags, { Name = "${var.name}-archive" })
}

resource "aws_security_group" "archive_endpoint" {
  name        = "${var.name}-archive-endpoint"
  description = "The archive's S3 endpoint, for the app zone only"
  vpc_id      = var.vpc_id
  tags        = merge(var.tags, { Name = "${var.name}-archive-endpoint" })
}

resource "aws_vpc_security_group_ingress_rule" "archive_from_app" {
  security_group_id            = aws_security_group.archive_endpoint.id
  referenced_security_group_id = var.app_security_group_id
  ip_protocol                  = "tcp"
  from_port                    = 443
  to_port                      = 443
  description                  = "ledger-worker"
  tags                         = var.tags
}

# --- Secrets ----------------------------------------------------------------------
# Two secrets, each a JSON object, under the names the ExternalSecrets use
# (deploy/k8s, `remoteRef.key`) behind the environment's prefix: an AWS
# account may hold more than one environment.

resource "aws_secretsmanager_secret" "this" {
  for_each = toset(["app-env", "money-out-keys"])

  name = "${var.name}/${each.key}"
  # A deleted secret keeps its name for the recovery window, which would fail
  # the next cloud day.
  recovery_window_in_days = var.deletion_protection ? 30 : 0
  tags                    = var.tags
}

resource "aws_secretsmanager_secret_version" "app_env" {
  secret_id                = aws_secretsmanager_secret.this["app-env"].id
  secret_string_wo         = jsonencode(var.app_env)
  secret_string_wo_version = var.secrets_revision
}

# money-out-keys has no version here: MOM's and bank A's private keys are made
# by `bank-simulator keygen` outside the cluster and added by hand (TRD §10).

# --- Pods' roles --------------------------------------------------------------------

resource "aws_iam_role" "pod" {
  for_each = local.pod_roles

  name = "${var.name}-${each.key}"
  # EKS puts the pod's cluster, namespace and ServiceAccount on the session;
  # the association below is what names them.
  assume_role_policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect    = "Allow"
      Principal = { Service = "pods.eks.amazonaws.com" }
      Action    = ["sts:AssumeRole", "sts:TagSession"]
    }]
  })
  tags = var.tags
}

resource "aws_iam_role_policy" "pod" {
  for_each = local.pod_roles

  name = each.key
  role = aws_iam_role.pod[each.key].id
  policy = jsonencode({
    Version   = "2012-10-17"
    Statement = each.value.statements
  })
}

resource "aws_eks_pod_identity_association" "pod" {
  for_each = local.pod_roles

  cluster_name    = var.cluster_name
  namespace       = each.value.namespace
  service_account = each.key
  role_arn        = aws_iam_role.pod[each.key].arn
  tags            = var.tags
}
