output "state_bucket" {
  description = "aws-dev's backend: terraform init -backend-config=bucket=<this>."
  value       = aws_s3_bucket.state.bucket
}

output "role_arns" {
  description = "Each workflow's aws-actions/configure-aws-credentials input role-to-assume."
  value       = module.ci.role_arns
}
