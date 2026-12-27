# Plan task K6.2: the ci-oidc-aws module's plan, with a mock provider (no AWS
# account): who can become the CI identity (TRD §6.4).

mock_provider "aws" {
  mock_resource "aws_iam_openid_connect_provider" {
    defaults = { arn = "arn:aws:iam::123456789012:oidc-provider/token.actions.githubusercontent.com" }
  }
}

variables {
  name                = "ledger-test"
  repository_id       = "1446477913"
  repository_owner_id = "1852596"
  workflows = {
    apply = { name = "cloud-plan-apply", policies = { ec2 = "arn:aws:iam::aws:policy/AmazonEC2FullAccess", rds = "arn:aws:iam::aws:policy/AmazonRDSFullAccess" } }
    drift = { name = "drift", environment = "cloud-unattended", policies = { read = "arn:aws:iam::aws:policy/ReadOnlyAccess" } }
  }
}

run "ci_identity_main_only" {
  command = apply # against the mock provider, for the provider's ARN
  module {
    source = "./modules/ci-oidc-aws"
  }

  # The whole trust policy: one statement, exact matches, no wildcard operator.
  assert {
    condition = jsondecode(aws_iam_role.workflow["apply"].assume_role_policy)["Statement"] == [{
      Effect    = "Allow"
      Action    = "sts:AssumeRoleWithWebIdentity"
      Principal = { Federated = "arn:aws:iam::123456789012:oidc-provider/token.actions.githubusercontent.com" }
      Condition = {
        StringEquals = {
          "token.actions.githubusercontent.com:aud" = "sts.amazonaws.com"
          "token.actions.githubusercontent.com:sub" = [
            "repo:dydanz/fintech-ledger-playground:environment:cloud",
            "repo:dydanz@1852596/fintech-ledger-playground@1446477913:environment:cloud",
          ]
          "token.actions.githubusercontent.com:repository_id"       = "1446477913"
          "token.actions.githubusercontent.com:repository_owner_id" = "1852596"
          "token.actions.githubusercontent.com:ref"                 = "refs/heads/main"
          "token.actions.githubusercontent.com:environment"         = "cloud"
          "token.actions.githubusercontent.com:workflow"            = "cloud-plan-apply"
        }
      }
    }]
    error_message = "only this repository's jobs of that workflow, on refs/heads/main in the environment cloud, get in"
  }
  assert {
    condition     = aws_iam_openid_connect_provider.github.url == "https://token.actions.githubusercontent.com" && toset(aws_iam_openid_connect_provider.github.client_id_list) == toset(["sts.amazonaws.com"])
    error_message = "tokens signed by GitHub Actions, for AWS"
  }
}

run "one_identity_per_workflow" {
  command = plan
  module {
    source = "./modules/ci-oidc-aws"
  }

  assert {
    condition     = { for n, r in aws_iam_role.workflow : n => r.name } == { apply = "ledger-test-ci-apply", drift = "ledger-test-ci-drift" }
    error_message = "a role per workflow"
  }
  assert {
    condition     = [for a in aws_iam_role_policy_attachment.workflow : a.policy_arn if a.role == "ledger-test-ci-drift"] == ["arn:aws:iam::aws:policy/ReadOnlyAccess"]
    error_message = "a workflow has its own policies and no other's"
  }
}

run "no_reviewer_only_where_said" {
  command = apply # against the mock provider, for the provider's ARN
  module {
    source = "./modules/ci-oidc-aws"
  }

  assert {
    condition = [for r in [aws_iam_role.workflow["drift"]] : [
      jsondecode(r.assume_role_policy)["Statement"][0]["Condition"]["StringEquals"]["token.actions.githubusercontent.com:environment"],
      join(" ", jsondecode(r.assume_role_policy)["Statement"][0]["Condition"]["StringEquals"]["token.actions.githubusercontent.com:sub"]),
    ]][0] == ["cloud-unattended", "repo:dydanz/fintech-ledger-playground:environment:cloud-unattended repo:dydanz@1852596/fintech-ledger-playground@1446477913:environment:cloud-unattended"]
    error_message = "drift's role is for its own environment, not for `cloud`"
  }
}

run "wildcard_ref_refused" {
  command = plan
  module {
    source = "./modules/ci-oidc-aws"
  }
  variables {
    ref = "refs/heads/*"
  }
  expect_failures = [var.ref]
}

run "administrator_refused" {
  command = plan
  module {
    source = "./modules/ci-oidc-aws"
  }
  variables {
    workflows = { apply = { name = "cloud-plan-apply", policies = { admin = "arn:aws:iam::aws:policy/AdministratorAccess" } } }
  }
  expect_failures = [var.workflows]
}
