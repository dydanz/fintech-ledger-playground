terraform {
  required_version = ">= 1.11"
}

variable "dotenv" {
  type = string
}

# Its validations are the point; nothing else uses it.
# tflint-ignore: terraform_unused_declarations
variable "values" {
  type      = map(string)
  ephemeral = true
  sensitive = true

  validation {
    condition     = alltrue([for k, v in var.values : length(v) >= 32 || contains(["POSTGRES_USER", "POSTGRES_DB", "GRAFANA_ADMIN_USER"], k)])
    error_message = "every secret has 32 characters or more"
  }
  validation {
    condition     = alltrue([for k, v in var.values : v != try(one(regexall("(?m)^${k}=(.*)$", var.dotenv))[0], null) || contains(["POSTGRES_USER", "POSTGRES_DB", "GRAFANA_ADMIN_USER"], k)])
    error_message = "no secret has .env.example's public value"
  }
  validation {
    condition     = length(distinct([for k, v in var.values : v if !contains(["POSTGRES_USER", "POSTGRES_DB", "GRAFANA_ADMIN_USER"], k)])) == length(var.values) - 3
    error_message = "no two secrets are the same"
  }
  validation {
    condition = (
      sort([for c in split(";", var.values["LEDGER_CLIENTS"]) : "${split(":", c)[0]} ${split(":", c)[2]}"]) ==
      sort([for c in split(";", one(regexall("(?m)^LEDGER_CLIENTS=(.*)$", var.dotenv))[0]) : "${split(":", c)[0]} ${split(":", c)[2]}"])
    )
    error_message = "ledger-api's clients have .env.example's operations"
  }
  validation {
    condition = alltrue([for client, key in {
      fraud-engine = "FRAUD_CLIENT_TOKEN", onboarding = "CONSOLE_ONBOARDING_TOKEN", payments = "CONSOLE_PAYMENTS_TOKEN",
      console      = "CONSOLE_READ_TOKEN", money-out = "MOM_LEDGER_TOKEN", payout = "PAYOUT_LEDGER_TOKEN", ops = "OPS_TOKEN",
    } : strcontains(var.values["LEDGER_CLIENTS"], "${client}:${sha256(var.values[key])}:")])
    error_message = "each caller's token is the one whose hash ledger-api has for it"
  }
  validation {
    condition = (
      var.values["MOM_CLIENTS"] == "ops:${sha256(var.values["OPS_TOKEN"])}" &&
      var.values["PAYOUT_CLIENTS"] == "payments:${sha256(var.values["CONSOLE_PAYMENTS_TOKEN"])}"
    )
    error_message = "MOM knows ops, payout-adapter knows payments"
  }
}
