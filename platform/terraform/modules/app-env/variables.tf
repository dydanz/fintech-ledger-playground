variable "dotenv" {
  description = "The repository's .env.example (file(...)): ledger-api's clients and their operations are read from it, none of its values."
  type        = string

  validation {
    condition     = can(regex("(?m)^LEDGER_CLIENTS=([a-z-]+:[0-9a-f]{64}:[a-z_,]+;?)+$", var.dotenv))
    error_message = "dotenv has a LEDGER_CLIENTS line, id:sha256hex:operations;..."
  }
}
