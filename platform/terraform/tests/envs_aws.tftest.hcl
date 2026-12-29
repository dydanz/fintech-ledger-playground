# Plan task K6.3: the AWS environment and its bootstrap, planned whole with
# mock providers on every PR (no AWS account), so a change to a module that
# breaks the environment shows on the PR that makes it.

mock_provider "aws" {
  mock_resource "aws_iam_role" {
    defaults = { arn = "arn:aws:iam::123456789012:role/mock" }
  }
  mock_resource "aws_iam_policy" {
    defaults = { arn = "arn:aws:iam::123456789012:policy/mock" }
  }
  mock_resource "aws_iam_openid_connect_provider" {
    defaults = { arn = "arn:aws:iam::123456789012:oidc-provider/token.actions.githubusercontent.com" }
  }
  mock_resource "aws_launch_template" {
    defaults = { id = "lt-0123456789abcdef0", latest_version = 1 }
  }
  mock_resource "aws_eks_cluster" {
    defaults = {
      endpoint              = "https://mock.eks.amazonaws.com"
      certificate_authority = [{ data = "bW9jaw==" }]
      vpc_config            = { cluster_security_group_id = "sg-cluster" }
    }
  }
  mock_resource "aws_s3_bucket" {
    defaults = { arn = "arn:aws:s3:::mock" }
  }
  mock_resource "aws_vpc_endpoint" {
    defaults = { dns_entry = [{ dns_name = "*.vpce-0mock-abcd.s3.ap-southeast-3.vpce.amazonaws.com", hosted_zone_id = "Z0MOCK" }] }
  }
  mock_resource "aws_secretsmanager_secret" {
    defaults = { arn = "arn:aws:secretsmanager:ap-southeast-3:123456789012:secret:mock" }
  }
  mock_data "aws_iam_policy_document" {
    defaults = { json = "{\"Version\":\"2012-10-17\",\"Statement\":[]}" }
  }
  mock_data "aws_partition" {
    defaults = { partition = "aws", dns_suffix = "amazonaws.com" }
  }
}

mock_provider "helm" {}
mock_provider "kubernetes" {}

variables {
  account_id = "123456789012"
}

run "aws_dev" {
  command = apply # against the mock provider: nothing is created
  module {
    source = "./envs/aws-dev"
  }
  variables {
    admin_principal_arns = { operator = "arn:aws:iam::123456789012:role/admin" }
  }

  assert {
    condition     = output.cluster.name == "ledger-dev" && output.cluster.region == "ap-southeast-3"
    error_message = "one cluster, in Jakarta (Q12)"
  }
  assert {
    condition     = output.archive_bucket == "ledger-dev-archive-123456789012"
    error_message = "the bucket's name carries the account's, which is unique"
  }
  assert {
    condition     = output.flux.runtime_vars.postgres_cidr == "10.40.68.0/23" && output.flux.runtime_vars.kind_node_cidr == "10.40.0.0/16"
    error_message = "the NetworkPolicies get the nodes' and Postgres' real ranges"
  }
  assert {
    condition = (
      output.flux.runtime_vars.archive_bucket == output.archive_bucket && output.flux.runtime_vars.archive_cidr == "10.40.68.0/23" &&
      output.flux.runtime_vars.archive_endpoint == "bucket.vpce-0mock-abcd.s3.ap-southeast-3.vpce.amazonaws.com"
    )
    error_message = "ledger-worker gets the bucket Terraform made, and its endpoint in the VPC"
  }
}

# The interface between the two roots: this environment's output is all
# envs/cloud-flux needs.
run "aws_dev_flux" {
  command = plan
  module {
    source = "./envs/cloud-flux"
  }
  variables {
    cluster      = run.aws_dev.flux
    runtime_vars = { public_client_cidr = "203.0.113.0/28" }
  }

  assert {
    condition     = output.sync.path == "platform/clusters/eks-dev" && output.sync.ref == "refs/heads/main"
    error_message = "Flux follows this cluster's own folder, on main"
  }
  assert {
    condition = (
      output.runtime_info.cluster == "eks-dev" &&
      output.runtime_info.postgres_host == run.aws_dev.postgres_host &&
      output.runtime_info.public_client_cidr == "203.0.113.0/28"
    )
    error_message = "flux-runtime-info has the environment's values and the operator's"
  }
}

run "aws_dev_public_is_never_open_to_everyone" {
  command = plan
  module {
    source = "./envs/cloud-flux"
  }
  variables {
    cluster      = run.aws_dev.flux
    runtime_vars = { public_client_cidr = "0.0.0.0/0" }
  }
  expect_failures = [var.runtime_vars]
}

run "aws_dev_can_be_taken_down" {
  command = plan
  module {
    source = "./envs/aws-dev"
  }
  variables {
    admin_principal_arns = { operator = "arn:aws:iam::123456789012:role/admin" }
    deletion_protection  = false
  }
}

run "bootstrap_aws" {
  command = apply # against the mock provider: nothing is created
  module {
    source = "./envs/bootstrap-aws"
  }

  assert {
    condition     = aws_s3_bucket_versioning.state.versioning_configuration[0].status == "Enabled" && aws_s3_bucket_public_access_block.state.restrict_public_buckets && !aws_s3_bucket.state.force_destroy
    error_message = "the state is versioned, private and not deleted with the bucket"
  }
  assert {
    condition     = toset(keys(output.role_arns)) == toset(["plan", "apply", "destroy", "drift"]) && local.workflows.drift.policies == { read = "arn:aws:iam::aws:policy/ReadOnlyAccess" } && local.workflows.plan.policies == local.workflows.drift.policies
    error_message = "an identity per cloud workflow; plan and drift only read"
  }

  # The trust and the workflows name each other: a job that asks for an
  # identity from another file or environment is refused only at the cloud.
  assert {
    condition = { for n, w in local.workflows : n => w.environment } == {
      plan    = yamldecode(file("../../.github/workflows/cloud-env.yml")).jobs.plan.environment
      apply   = yamldecode(file("../../.github/workflows/cloud-env.yml")).jobs.apply.environment
      destroy = yamldecode(file("../../.github/workflows/cloud-destroy.yml")).jobs.destroy.environment
      drift   = yamldecode(file("../../.github/workflows/drift.yml")).jobs.drift.environment
    }
    error_message = "each identity's GitHub environment is its job's"
  }
  assert {
    condition     = local.workflows.apply.environment == "cloud" && length([for w in values(local.workflows) : w if w.environment == "cloud"]) == 1
    error_message = "only apply waits for the reviewer; only apply has that environment's identity"
  }
  assert {
    condition     = alltrue([for w in local.workflows : yamldecode(file("../../.github/workflows/${w.name}.yml")).name == w.name])
    error_message = "each role is its workflow's, by the name in the file"
  }
  assert {
    condition = alltrue([for s in jsondecode(aws_iam_policy.manage.policy)["Statement"] :
    s["Effect"] == "Deny" || !contains(s["Resource"], "*") || alltrue([for a in s["Action"] : can(regex(":(Describe|List)", a))])])
    error_message = "beyond EC2 and RDS, CI changes this environment's own resources, by name"
  }
  assert {
    condition = one([for s in jsondecode(aws_iam_policy.manage.policy)["Statement"] : s["Resource"] if s["Effect"] == "Deny"]) == [
      "arn:aws:iam::123456789012:role/ledger-dev-ci-*", "arn:aws:iam::123456789012:policy/ledger-dev-ci-*",
    ]
    error_message = "CI can't change its own roles"
  }
}
