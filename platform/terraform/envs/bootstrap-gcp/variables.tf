variable "project_id" {
  description = "An existing Google Cloud project with billing, for this environment alone."
  type        = string
}

variable "repository_id" {
  description = "gh api repos/dydanz/fintech-ledger-playground --jq .id"
  type        = string
  default     = "1446477913"
}

variable "repository_owner_id" {
  description = "gh api users/dydanz --jq .id"
  type        = string
  default     = "1852596"
}
