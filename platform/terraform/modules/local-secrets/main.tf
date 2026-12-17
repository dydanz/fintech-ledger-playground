# The local secret store (plan K3.3, TRD §10, amendment 2): what a cloud
# secret manager holds for GKE or EKS, as plain Secrets in a namespace of
# their own, read by External Secrets' `kubernetes` provider through a
# ServiceAccount that may only get them. The ExternalSecrets in deploy/k8s
# are the same in every environment; only the ClusterSecretStore behind them
# changes.
#
# - <secret_name>: one entry per key in `keys`, the public dev values of
#   .env.example (and compose's defaults for the dev tokens .env.example
#   doesn't list). Never a real credential, so they may sit in Terraform's
#   local state.
# - <keys_secret_name>: MOM's Ed25519 pair and bank A's RSA pair, generated
#   in the cluster by `bank-simulator keygen` in a Job, once: an init container
#   writes them to a memory-backed emptyDir, and kubectl stores them as a
#   Secret unless it exists. They never reach Git, the host or Terraform's
#   state (Terraform sees only the Job).

locals {
  # KEY=value lines; a repeated key keeps its last value, as a shell would.
  dotenv_all = { for m in regexall("(?m)^([A-Z][A-Z0-9_]*)=(.*)$", var.dotenv) : m[0] => trimspace(m[1])... }
  dotenv     = { for k, v in local.dotenv_all : k => v[length(v) - 1] }

  # $${KEY:-default}; the first default wins (compose's are all the same).
  compose_all = { for m in regexall("\\$\\{([A-Z][A-Z0-9_]*):-([^}]*)\\}", var.compose) : m[0] => m[1]... }
  compose     = { for k, v in local.compose_all : k => v[0] }

  found   = merge(local.compose, local.dotenv)
  missing = [for k in var.keys : k if !contains(keys(local.found), k)]
  values  = { for k in var.keys : k => lookup(local.found, k, "") }

  labels = {
    "app.kubernetes.io/part-of"    = "local-secrets"
    "app.kubernetes.io/managed-by" = "terraform"
  }
}

resource "kubernetes_namespace_v1" "this" {
  metadata {
    name = var.namespace
    labels = merge(local.labels, {
      "pod-security.kubernetes.io/enforce" = "restricted"
    })
  }
}

resource "kubernetes_secret_v1" "env" {
  metadata {
    name      = var.secret_name
    namespace = kubernetes_namespace_v1.this.metadata[0].name
    labels    = local.labels
  }
  data = local.values

  lifecycle {
    precondition {
      condition     = length(local.missing) == 0
      error_message = "No dev value for ${join(", ", local.missing)}: add it to .env.example (or a $${KEY:-default} in docker-compose.yml)."
    }
  }
}

# --- The store's reader: get on the two Secrets, nothing else -------------

resource "kubernetes_service_account_v1" "reader" {
  metadata {
    name      = var.reader_service_account
    namespace = kubernetes_namespace_v1.this.metadata[0].name
    labels    = local.labels
  }
  automount_service_account_token = false
}

resource "kubernetes_role_v1" "reader" {
  metadata {
    name      = var.reader_service_account
    namespace = kubernetes_namespace_v1.this.metadata[0].name
    labels    = local.labels
  }
  rule {
    api_groups     = [""]
    resources      = ["secrets"]
    resource_names = [var.secret_name, var.keys_secret_name]
    verbs          = ["get"]
  }
}

resource "kubernetes_role_binding_v1" "reader" {
  metadata {
    name      = var.reader_service_account
    namespace = kubernetes_namespace_v1.this.metadata[0].name
    labels    = local.labels
  }
  role_ref {
    api_group = "rbac.authorization.k8s.io"
    kind      = "Role"
    name      = kubernetes_role_v1.reader.metadata[0].name
  }
  subject {
    kind      = "ServiceAccount"
    name      = kubernetes_service_account_v1.reader.metadata[0].name
    namespace = kubernetes_namespace_v1.this.metadata[0].name
  }
}

# --- keygen: the per-cluster keys, generated in the cluster ---------------

resource "kubernetes_service_account_v1" "keygen" {
  metadata {
    name      = "keygen"
    namespace = kubernetes_namespace_v1.this.metadata[0].name
    labels    = local.labels
  }
}

resource "kubernetes_role_v1" "keygen" {
  metadata {
    name      = "keygen"
    namespace = kubernetes_namespace_v1.this.metadata[0].name
    labels    = local.labels
  }
  # get only its own Secret (to keep existing keys); create can't be narrowed
  # by name, and the namespace holds nothing but the store.
  rule {
    api_groups     = [""]
    resources      = ["secrets"]
    resource_names = [var.keys_secret_name]
    verbs          = ["get"]
  }
  rule {
    api_groups = [""]
    resources  = ["secrets"]
    verbs      = ["create"]
  }
}

resource "kubernetes_role_binding_v1" "keygen" {
  metadata {
    name      = "keygen"
    namespace = kubernetes_namespace_v1.this.metadata[0].name
    labels    = local.labels
  }
  role_ref {
    api_group = "rbac.authorization.k8s.io"
    kind      = "Role"
    name      = kubernetes_role_v1.keygen.metadata[0].name
  }
  subject {
    kind      = "ServiceAccount"
    name      = kubernetes_service_account_v1.keygen.metadata[0].name
    namespace = kubernetes_namespace_v1.this.metadata[0].name
  }
}

resource "kubernetes_job_v1" "keygen" {
  metadata {
    name      = "keygen"
    namespace = kubernetes_namespace_v1.this.metadata[0].name
    labels    = local.labels
  }

  spec {
    backoff_limit = 2

    template {
      metadata {
        labels = merge(local.labels, { "app.kubernetes.io/name" = "keygen" })
      }

      spec {
        service_account_name = kubernetes_service_account_v1.keygen.metadata[0].name
        restart_policy       = "Never"

        security_context {
          run_as_non_root = true
          run_as_user     = 65532
          run_as_group    = 65532
          seccomp_profile {
            type = "RuntimeDefault"
          }
        }

        # Writes bank-a-partner.key/.pub, mom-signing.key, mom-public.keys.
        init_container {
          name  = "keygen"
          image = var.keygen_image
          args  = ["keygen", "/keys"]
          volume_mount {
            name       = "keys"
            mount_path = "/keys"
          }
          # Every field set: the provider sends an unset bool as false, and
          # runAsNonRoot=false fails the namespace's restricted level.
          security_context {
            run_as_non_root            = true
            allow_privilege_escalation = false
            read_only_root_filesystem  = true
            capabilities {
              drop = ["ALL"]
            }
          }
        }

        # Prints names and counts only, never a key.
        container {
          name    = "store"
          image   = var.kubectl_image
          command = ["/busybox/sh", "-c"]
          args = [<<-EOT
            set -eu
            k=/usr/local/bin/kubectl
            existing=$($k -n "$NAMESPACE" get secret "$NAME" --ignore-not-found -o name)
            if [ -n "$existing" ]; then
              echo "$NAME: exists, kept"
              exit 0
            fi
            $k -n "$NAMESPACE" create secret generic "$NAME" --from-file=/keys >/dev/null
            echo "$NAME: created from $(ls /keys | tr '\n' ' ')"
          EOT
          ]
          env {
            name  = "NAMESPACE"
            value = kubernetes_namespace_v1.this.metadata[0].name
          }
          env {
            name  = "NAME"
            value = var.keys_secret_name
          }
          env {
            name  = "HOME"
            value = "/tmp"
          }
          volume_mount {
            name       = "keys"
            mount_path = "/keys"
            read_only  = true
          }
          volume_mount {
            name       = "tmp"
            mount_path = "/tmp"
          }
          # Every field set: the provider sends an unset bool as false, and
          # runAsNonRoot=false fails the namespace's restricted level.
          security_context {
            run_as_non_root            = true
            allow_privilege_escalation = false
            read_only_root_filesystem  = true
            capabilities {
              drop = ["ALL"]
            }
          }
        }

        volume {
          name = "keys"
          empty_dir {
            medium     = "Memory"
            size_limit = "1Mi"
          }
        }
        volume {
          name = "tmp"
          empty_dir {
            size_limit = "16Mi"
          }
        }
      }
    }
  }

  wait_for_completion = true

  timeouts {
    create = var.keygen_timeout
    update = var.keygen_timeout
  }

  depends_on = [kubernetes_role_binding_v1.keygen]
}
