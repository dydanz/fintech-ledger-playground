variable "account_id" {
  description = "The AWS account envs/bootstrap-aws prepared, 12 digits."
  type        = string

  validation {
    condition     = can(regex("^[0-9]{12}$", var.account_id))
    error_message = "account_id is 12 digits."
  }
}

variable "api_authorized_cidrs" {
  description = "Who may reach the Kubernetes API, by name, e.g. { laptop = \"203.0.113.7/32\" }. Empty: nobody outside the VPC."
  type        = map(string)
  default     = {}
}

variable "admin_principal_arns" {
  description = "Who administers the cluster, by name: IAM role or user ARNs. The CI role isn't one of them."
  type        = map(string)
}

variable "secrets_revision" {
  description = "Bump to write new values to Postgres and Secrets Manager, together. Also after an apply that failed between the two."
  type        = number
  default     = 1
}

variable "deletion_protection" {
  description = "Set to false and apply, then destroy."
  type        = bool
  default     = true
}
