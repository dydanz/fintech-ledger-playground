# The services' secrets of a cloud environment (TRD §10): what .env.example
# holds for a laptop, with every value random. The input app_env of data-gcp
# and data-aws.
#
# Everything here is ephemeral: new values on every run, in no state and no
# plan file. The data modules write them, to Postgres and the secret manager,
# only when their secrets_revision changes.

locals {
  # Who may do what is .env.example's: `id:sha256(token):operations;...`.
  # Only the tokens are made here.
  clients = {
    for c in split(";", one(regexall("(?m)^LEDGER_CLIENTS=(.*)$", var.dotenv))[0]) :
    split(":", c)[0] => split(":", c)[2]
  }

  passwords = toset([
    "POSTGRES_PASSWORD",
    "REDIS_IAM_PASSWORD", "REDIS_GUARD_PASSWORD", "REDIS_LEDGER_PASSWORD", "REDIS_FRAUD_PASSWORD",
    "CONSOLE_PROXY_TOKEN",
    "ARCHIVE_S3_ACCESS_KEY", "ARCHIVE_S3_SECRET_KEY",
    "SIM_A_CLIENT_KEY", "SIM_A_CLIENT_SECRET",
    "SIM_B_CLIENT_SECRET", "SIM_B_API_KEY", "SIM_B_API_SECRET",
    "SIM_C_API_KEY", "SIM_C_AAA_SECRET",
    "SIM_D_CLIENT_KEY", "SIM_D_SECRET",
    "GRAFANA_ADMIN_PASSWORD",
  ])

  token = { for id, t in ephemeral.random_password.token : id => t.result }
}

# Letters and digits only: they go into URLs, Redis' ACL file and headers.
ephemeral "random_password" "password" {
  for_each = local.passwords
  length   = 32
  special  = false
}

# One bearer token per client of ledger-api.
ephemeral "random_password" "token" {
  for_each = local.clients
  length   = 40
  special  = false
}
