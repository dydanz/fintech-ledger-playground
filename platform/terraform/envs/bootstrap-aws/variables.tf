variable "account_id" {
  description = "An existing AWS account, 12 digits, for this environment alone."
  type        = string

  validation {
    condition     = can(regex("^[0-9]{12}$", var.account_id))
    error_message = "account_id is 12 digits."
  }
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
