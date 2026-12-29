# The AWS environment (TRD §6.3, §15), plan-only until K7: EKS on spot nodes
# in Jakarta, RDS, the archive bucket and the secrets. Made for a day: small,
# and everything in it can be destroyed once deletion_protection is off and
# the archive's one-day retention has passed.
#
# Terraform stops at the cloud's APIs. Flux is installed by hand once the
# cluster is up, because CI never touches a cluster (TRD §13.1).
#
# Its state is in the bucket envs/bootstrap-aws made:
#   terraform init -backend-config=bucket=ledger-tfstate-<account id>

terraform {
  required_version = ">= 1.11"

  backend "s3" {
    key          = "aws-dev/terraform.tfstate"
    region       = "ap-southeast-3"
    encrypt      = true
    use_lockfile = true # S3's own conditional writes; no DynamoDB table
  }

  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = "~> 6.75"
    }
    random = {
      source  = "hashicorp/random"
      version = "~> 3.9"
    }
  }
}

locals {
  # platform/terraform/envs/aws-dev -> the repository root.
  repo   = abspath("${path.module}/../../../..")
  name   = "ledger-dev"
  region = "ap-southeast-3"
  tags   = { environment = "aws-dev", managed-by = "terraform" }
}

provider "aws" {
  region = local.region
  # Credentials of another account are refused before anything is planned.
  allowed_account_ids = [var.account_id]
}

module "network" {
  source = "../../modules/network-aws"

  name               = local.name
  region             = local.region
  availability_zones = ["ap-southeast-3a", "ap-southeast-3b"]
  tags               = local.tags
}

module "cluster" {
  source = "../../modules/eks-cluster"

  name                     = local.name
  control_plane_subnet_ids = module.network.intra_subnet_ids
  node_subnet_ids          = module.network.node_subnet_ids
  zone_security_group_ids  = module.network.zone_security_group_ids
  api_authorized_cidrs     = var.api_authorized_cidrs
  admin_principal_arns     = var.admin_principal_arns
  deletion_protection      = var.deletion_protection
  tags                     = local.tags
}

module "app_env" {
  source = "../../modules/app-env"

  dotenv = file("${local.repo}/.env.example")
}

module "data" {
  source = "../../modules/data-aws"

  name                  = local.name
  region                = local.region
  cluster_name          = module.cluster.name
  vpc_id                = module.network.vpc_id
  subnet_ids            = module.network.intra_subnet_ids
  app_security_group_id = module.network.zone_security_group_ids["app"]
  archive_bucket        = "${local.name}-archive-${var.account_id}"
  app_env               = module.app_env.values
  secrets_revision      = var.secrets_revision
  deletion_protection   = var.deletion_protection
  tags                  = local.tags

  # Compliance mode can't be undone: a day is the shortest S3 takes.
  archive_retention_days = 1
}
