# What apply and destroy may do beyond EC2 and RDS: this environment's
# cluster, buckets, secrets, logs and roles, by name.
#
# The limit of it: a role made here can be given an inline policy (External
# Secrets and ledger-worker have one), so whoever controls main and passes
# the environment's reviewer could still widen CI's reach in this account.
# That is why the account holds this environment and nothing else.

locals {
  iam     = "arn:aws:iam::${var.account_id}"
  here    = "${local.region}:${var.account_id}"
  archive = "arn:aws:s3:::${local.name}-archive-${var.account_id}"

  # The policies eks-cluster attaches to the roles it makes.
  attachable = concat(
    [for p in [
      "AmazonEKSClusterPolicy", "AmazonEKSWorkerNodePolicy", "AmazonEC2ContainerRegistryPullOnly",
      "AmazonEKS_CNI_Policy", "AmazonEBSCSIDriverPolicyV2",
    ] : "arn:aws:iam::aws:policy/${p}"],
    ["${local.iam}:policy/${local.name}-aws-lbc"],
  )

  allow = {
    State = { # versioned: a delete can be undone
      actions   = ["s3:GetObject", "s3:PutObject", "s3:DeleteObject"]
      resources = ["${aws_s3_bucket.state.arn}/aws-dev/*"]
    }
    StateList = {
      actions   = ["s3:ListBucket"]
      resources = [aws_s3_bucket.state.arn]
    }
    Archive = {
      actions   = ["s3:*"]
      resources = [local.archive, "${local.archive}/*"]
    }
    Cluster = {
      actions = ["eks:*"]
      resources = concat(["arn:aws:eks:${local.here}:cluster/${local.name}"], [
        for t in ["nodegroup", "addon", "podidentityassociation", "access-entry"] : "arn:aws:eks:${local.here}:${t}/${local.name}/*"
      ])
    }
    Lists = {
      actions   = ["eks:DescribeAddonVersions", "eks:DescribeAddonConfiguration", "eks:DescribeClusterVersions", "eks:ListAccessPolicies", "logs:DescribeLogGroups"]
      resources = ["*"]
    }
    Secrets = {
      actions   = ["secretsmanager:*"]
      resources = ["arn:aws:secretsmanager:${local.here}:secret:${local.name}/*"]
    }
    Logs = {
      actions   = ["logs:*"]
      resources = [for g in ["/aws/eks/${local.name}/*", "/aws/rds/instance/${local.name}-*"] : "arn:aws:logs:${local.here}:log-group:${g}"]
    }
    Roles = {
      actions = [
        "iam:Get*", "iam:List*", "iam:CreateRole", "iam:DeleteRole", "iam:UpdateRole", "iam:UpdateRoleDescription",
        "iam:UpdateAssumeRolePolicy", "iam:TagRole", "iam:UntagRole", "iam:PutRolePolicy", "iam:DeleteRolePolicy",
      ]
      resources = ["${local.iam}:role/${local.name}-*"]
    }
    Policies = {
      actions = [
        "iam:GetPolicy", "iam:GetPolicyVersion", "iam:ListPolicyVersions", "iam:CreatePolicy", "iam:DeletePolicy",
        "iam:CreatePolicyVersion", "iam:DeletePolicyVersion", "iam:TagPolicy", "iam:UntagPolicy",
      ]
      resources = ["${local.iam}:policy/${local.name}-aws-lbc"]
    }
  }

  allow_if = [
    {
      Sid       = "AttachKnownPolicies"
      Effect    = "Allow"
      Action    = ["iam:AttachRolePolicy", "iam:DetachRolePolicy"]
      Resource  = ["${local.iam}:role/${local.name}-*"]
      Condition = { ArnEquals = { "iam:PolicyARN" = local.attachable } }
    },
    {
      Sid       = "RolesToServices"
      Effect    = "Allow"
      Action    = ["iam:PassRole"]
      Resource  = ["${local.iam}:role/${local.name}-*"]
      Condition = { StringEquals = { "iam:PassedToService" = ["eks.amazonaws.com", "ec2.amazonaws.com", "pods.eks.amazonaws.com"] } }
    },
    {
      # Made once per account, by its first cluster, node group, spot request,
      # load balancer and database.
      Sid      = "ServiceLinkedRoles"
      Effect   = "Allow"
      Action   = ["iam:CreateServiceLinkedRole"]
      Resource = ["${local.iam}:role/aws-service-role/*"]
      Condition = { StringEquals = { "iam:AWSServiceName" = [
        "eks.amazonaws.com", "eks-nodegroup.amazonaws.com", "spot.amazonaws.com",
        "autoscaling.amazonaws.com", "elasticloadbalancing.amazonaws.com", "rds.amazonaws.com",
      ] } }
    },
  ]
}

resource "aws_iam_policy" "manage" {
  name        = "${local.name}-ci-manage"
  description = "GitHub Actions: apply and destroy ${local.name}"
  tags        = local.tags

  policy = jsonencode({
    Version = "2012-10-17"
    Statement = concat(
      [for sid, s in local.allow : { Sid = sid, Effect = "Allow", Action = s.actions, Resource = s.resources }],
      local.allow_if,
      [{
        # CI's own roles have the environment's prefix too: read them, no more.
        Sid       = "NotItself"
        Effect    = "Deny"
        NotAction = ["iam:Get*", "iam:List*"]
        Resource  = ["${local.iam}:role/${local.name}-ci-*", "${local.iam}:policy/${local.name}-ci-*"]
      }],
    )
  })
}
