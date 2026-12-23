# The local secret store, as envs/local's (plan K3.3, K5.7): namespace
# local-secrets with the dev values and this cluster's generated keys, read
# by the ClusterSecretStore app-secrets. The keys list is envs/local's
# (scripts/k8s/secret-classes.py checks the two are the same).
module "secrets" {
  source = "../../modules/local-secrets"

  dotenv  = file("${local.repo}/.env.example")
  compose = file("${local.repo}/docker-compose.yml")
  keys = [
    # Postgres (iam-api, ledger-api, ledger-worker, migrations, CNPG's app user)
    "POSTGRES_USER", "POSTGRES_PASSWORD", "POSTGRES_DB",
    # Redis ACL users (IAM TRD §6.4) and the aclfile
    "REDIS_IAM_PASSWORD", "REDIS_GUARD_PASSWORD", "REDIS_LEDGER_PASSWORD", "REDIS_FRAUD_PASSWORD",
    # ledger-api's internal clients (token hashes) and the callers' tokens
    "LEDGER_CLIENTS", "FRAUD_CLIENT_TOKEN",
    "CONSOLE_ONBOARDING_TOKEN", "CONSOLE_PAYMENTS_TOKEN", "CONSOLE_READ_TOKEN", "CONSOLE_PROXY_TOKEN",
    # the archive bucket (ledger-worker, versitygw)
    "ARCHIVE_S3_ACCESS_KEY", "ARCHIVE_S3_SECRET_KEY",
    # money-out (K3.6): MOM's and payout-adapter's tokens, and each bank's
    # credentials, shared by its bank middleware and its simulator (compose's
    # SIM_* defaults)
    "MOM_CLIENTS", "MOM_LEDGER_TOKEN", "PAYOUT_CLIENTS", "PAYOUT_LEDGER_TOKEN",
    "SIM_A_CLIENT_KEY", "SIM_A_CLIENT_SECRET",
    "SIM_B_CLIENT_SECRET", "SIM_B_API_KEY", "SIM_B_API_SECRET",
    "SIM_C_API_KEY", "SIM_C_AAA_SECRET",
    "SIM_D_CLIENT_KEY", "SIM_D_SECRET",
    # K3.8: Grafana
    "GRAFANA_ADMIN_USER", "GRAFANA_ADMIN_PASSWORD",
  ]

  depends_on = [module.cluster]
}
