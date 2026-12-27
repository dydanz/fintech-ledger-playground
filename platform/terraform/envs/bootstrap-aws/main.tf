# Applied once, by hand, in K7 (TRD §6.3): what aws-dev and its workflows need
# before they can run. The state bucket and GitHub Actions' identity, with
# the policies of its roles. Its own state is a local file here, ignored by
# Git; losing it means importing a dozen resources, no more.
#
#   terraform init && terraform apply -var account_id=<12 digits>

terraform {
  required_version = ">= 1.11"

  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = "~> 6.75"
    }
  }
}

locals {
  name   = "ledger-dev"
  region = "ap-southeast-3"
  tags   = { environment = "aws-dev", managed-by = "terraform" }

  # Apply and destroy change the same things (policies.tf).
  manage = {
    ec2 = "arn:aws:iam::aws:policy/AmazonEC2FullAccess"
    rds = "arn:aws:iam::aws:policy/AmazonRDSFullAccess"
    own = aws_iam_policy.manage.arn
  }
  # Reads the account, the state included; not the secrets' values.
  read = { read = "arn:aws:iam::aws:policy/ReadOnlyAccess" }

  # GitHub's environment `cloud` asks its reviewer before each run. The other
  # one asks nobody: the plan the reviewer reads must exist before the
  # approval, and the nightly destroy is worth nothing if it waits for a
  # person. Only main runs in either.
  workflows = {
    plan    = { name = "cloud-plan-apply", environment = "cloud-unattended", policies = local.read }
    apply   = { name = "cloud-plan-apply", environment = "cloud", policies = local.manage }
    destroy = { name = "cloud-destroy", environment = "cloud-unattended", policies = local.manage }
    drift   = { name = "drift", environment = "cloud-unattended", policies = local.read }
  }
}

provider "aws" {
  region              = local.region
  allowed_account_ids = [var.account_id]
}

module "ci" {
  source = "../../modules/ci-oidc-aws"

  name                = local.name
  repository_id       = var.repository_id
  repository_owner_id = var.repository_owner_id
  workflows           = local.workflows
  tags                = local.tags
}

# --- State -------------------------------------------------------------------------
# Ten older versions kept, so a bad write or a deleted state can be undone.

resource "aws_s3_bucket" "state" {
  bucket        = "ledger-tfstate-${var.account_id}"
  force_destroy = false
  tags          = local.tags
}

resource "aws_s3_bucket_versioning" "state" {
  bucket = aws_s3_bucket.state.id
  versioning_configuration {
    status = "Enabled"
  }
}

resource "aws_s3_bucket_lifecycle_configuration" "state" {
  bucket = aws_s3_bucket.state.id
  rule {
    id     = "old-versions"
    status = "Enabled"
    filter {}
    noncurrent_version_expiration {
      newer_noncurrent_versions = 10
      noncurrent_days           = 30
    }
  }

  depends_on = [aws_s3_bucket_versioning.state]
}

# S3's own key: the state holds no secret (data-aws writes them write-only),
# and a key of ours costs money every month.
#trivy:ignore:AWS-0132
resource "aws_s3_bucket_server_side_encryption_configuration" "state" {
  bucket = aws_s3_bucket.state.id
  rule {
    apply_server_side_encryption_by_default {
      sse_algorithm = "AES256"
    }
  }
}

resource "aws_s3_bucket_public_access_block" "state" {
  bucket = aws_s3_bucket.state.id

  block_public_acls       = true
  block_public_policy     = true
  ignore_public_acls      = true
  restrict_public_buckets = true
}

resource "aws_s3_bucket_policy" "state" {
  bucket = aws_s3_bucket.state.id
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Sid       = "TLSOnly"
      Effect    = "Deny"
      Principal = "*"
      Action    = "s3:*"
      Resource  = [aws_s3_bucket.state.arn, "${aws_s3_bucket.state.arn}/*"]
      Condition = { Bool = { "aws:SecureTransport" = "false" } }
    }]
  })

  depends_on = [aws_s3_bucket_public_access_block.state]
}
