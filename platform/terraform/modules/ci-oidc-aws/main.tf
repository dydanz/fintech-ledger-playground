# GitHub Actions' identity on AWS (TRD §6.2, §13.7): GitHub's OIDC provider
# and one role per workflow, no access key anywhere. A job gets a role only
# when GitHub says all of this about it:
#   - it runs in this repository, by its immutable ids as well as its name (a
#     deleted name can be registered by someone else);
#   - on refs/heads/main, so code that was reviewed and merged;
#   - in the GitHub environment the role is bound to: `cloud`, whose required
#     reviewer has approved it, for a role that applies;
#   - in the role's own workflow, by name.
# A pull request's job has neither main nor the environment: no PR, from a
# fork or not, gets a cloud credential.

locals {
  issuer = "token.actions.githubusercontent.com"

  # AWS refuses a trust policy for GitHub that doesn't test `sub`. A job with
  # an environment has it in its sub instead of its ref, so the ref is tested
  # on its own. Repositories made since GitHub's switch to immutable subjects,
  # as this one, carry the ids in it; the other form is the older one.
  subjects = [
    "repo:${var.repository}",
    "repo:${split("/", var.repository)[0]}@${var.repository_owner_id}/${split("/", var.repository)[1]}@${var.repository_id}",
  ]

  policies = merge([
    for name, w in var.workflows : {
      for label, arn in w.policies : "${name} ${label}" => { workflow = name, arn = arn }
    }
  ]...)
}

# One per account and issuer. No thumbprint: AWS checks GitHub's certificate
# against its own list of authorities.
resource "aws_iam_openid_connect_provider" "github" {
  url            = "https://${local.issuer}"
  client_id_list = ["sts.amazonaws.com"]
  tags           = var.tags
}

resource "aws_iam_role" "workflow" {
  for_each = var.workflows

  name                 = "${var.name}-ci-${each.key}"
  description          = "GitHub Actions workflow ${each.value.name} on ${var.ref} in the environment ${each.value.environment}"
  max_session_duration = 3600
  tags                 = var.tags

  assume_role_policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect    = "Allow"
      Action    = "sts:AssumeRoleWithWebIdentity"
      Principal = { Federated = aws_iam_openid_connect_provider.github.arn }
      # Every key must match; among a key's values, any one.
      Condition = {
        StringEquals = {
          "${local.issuer}:aud"                 = "sts.amazonaws.com"
          "${local.issuer}:sub"                 = [for s in local.subjects : "${s}:environment:${each.value.environment}"]
          "${local.issuer}:repository_id"       = var.repository_id
          "${local.issuer}:repository_owner_id" = var.repository_owner_id
          "${local.issuer}:ref"                 = var.ref
          "${local.issuer}:environment"         = each.value.environment
          "${local.issuer}:workflow"            = each.value.name
        }
      }
    }]
  })
}

resource "aws_iam_role_policy_attachment" "workflow" {
  for_each = local.policies

  role       = aws_iam_role.workflow[each.value.workflow].name
  policy_arn = each.value.arn
}
