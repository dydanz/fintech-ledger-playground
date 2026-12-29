output "provider_arn" {
  description = "GitHub's OIDC provider in this account."
  value       = aws_iam_openid_connect_provider.github.arn
}

output "role_arns" {
  description = "Each workflow's role: aws-actions/configure-aws-credentials' role-to-assume."
  value       = { for n, r in aws_iam_role.workflow : n => r.arn }
}
