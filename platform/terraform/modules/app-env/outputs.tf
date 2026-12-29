# scripts/k8s/secret-classes.py checks that every key a deploy/k8s
# ExternalSecret reads is served here.
output "values" {
  description = "The secrets, keyed as in .env.example."
  ephemeral   = true
  sensitive   = true
  value = merge(
    { for k, p in ephemeral.random_password.password : k => p.result },
    {
      POSTGRES_USER      = "auth"
      POSTGRES_DB        = "auth"
      GRAFANA_ADMIN_USER = "admin"

      # The tokens' hashes, for the services that check them.
      LEDGER_CLIENTS = join(";", [for id, ops in local.clients : "${id}:${sha256(local.token[id])}:${ops}"])
      MOM_CLIENTS    = "ops:${sha256(local.token["ops"])}"
      PAYOUT_CLIENTS = "payments:${sha256(local.token["payments"])}"

      # The tokens, for the services that send them.
      FRAUD_CLIENT_TOKEN       = local.token["fraud-engine"]
      CONSOLE_ONBOARDING_TOKEN = local.token["onboarding"]
      CONSOLE_PAYMENTS_TOKEN   = local.token["payments"]
      CONSOLE_READ_TOKEN       = local.token["console"]
      MOM_LEDGER_TOKEN         = local.token["money-out"]
      PAYOUT_LEDGER_TOKEN      = local.token["payout"]

      # No service reads this one: the operator's, for the smoke tests.
      OPS_TOKEN = local.token["ops"]
    },
  )
}
