# The local secret store (plan K3.3, TRD §10): namespace local-secrets with
# the dev values and this cluster's generated keys, read by the
# ClusterSecretStore app-secrets (platform/infrastructure/configs/local).
# Flux starts after it, so the store is valid on its first reconcile.
#
# The keys: those a deploy/k8s ExternalSecret reads now, plus the Grafana
# ones K3.8 will read (seeded now, so that task changes no Terraform). scripts/k8s/secret-classes.py checks that every
# ExternalSecret's key is in this list.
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

# The commit-status token for Flux's GitHub provider (K3.5,
# platform/clusters/local/image-automation/notifications.yaml), from a file
# outside the repository. Write-only: Terraform sends it to the cluster and
# keeps neither the token nor a hash of it in state or plan. Only with Flux,
# whose bootstrap makes the namespace.
resource "kubernetes_secret_v1" "github_status" {
  count = var.flux && var.github_status_token_file != null ? 1 : 0

  metadata {
    name      = "github-status"
    namespace = "flux-system"
    labels = {
      "app.kubernetes.io/managed-by" = "terraform"
    }
  }
  data_wo          = { token = trimspace(file(var.github_status_token_file)) }
  data_wo_revision = var.github_status_token_revision

  depends_on = [module.flux]
}
