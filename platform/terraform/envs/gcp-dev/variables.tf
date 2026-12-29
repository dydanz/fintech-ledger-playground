variable "project_id" {
  description = "The Google Cloud project envs/bootstrap-gcp prepared."
  type        = string
}

variable "api_authorized_cidrs" {
  description = "Who may reach the Kubernetes API, by name, e.g. { laptop = \"203.0.113.7/32\" }. Empty: nobody outside the VPC."
  type        = map(string)
  default     = {}
}

variable "secrets_revision" {
  description = "Bump to write new values to Postgres and Secret Manager, together. Also after an apply that failed between the two."
  type        = number
  default     = 1
}

variable "deletion_protection" {
  description = "Set to false and apply, then destroy."
  type        = bool
  default     = true
}
