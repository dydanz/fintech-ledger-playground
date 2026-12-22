# Argo CD on the second kind cluster (plan task K5.7, TRD §7.1): the
# learning exercise next to Flux. Argo CD from its Helm chart, then what Git
# can't hold for it: the AppProject `platform`, the account it syncs as, and
# the root Application (platform/clusters/<env>), whose children are the
# cluster's operators, tenants and apps in Flux's order (sync waves).
#
# Three things Flux does that Argo CD needs set up here:
#   - substitution: Argo CD has no postBuild. The Config Management Plugin
#     kustomize-envsubst (envsubst.sh, in a sidecar of the repo-server) does
#     kustomize build and Flux's $${name:=default} substitution; the root's
#     plugin variables are this cluster's runtime values (Flux's
#     flux-runtime-info);
#   - order: sync waves only wait for a child Application's health if Argo
#     CD reads it (application-health.lua);
#   - tenants: sync impersonation (beta since 3.5) applies each zone's
#     Applications as that zone's deployer ServiceAccount, the one Flux's
#     zone Kustomizations run as (AppProjects data and core, in Git). Every
#     destination then needs an account: the platform's is argocd:platform,
#     cluster-admin, as Flux's own controllers are.

locals {
  namespace  = "argocd"
  sync_ref   = coalesce(var.sync_ref, "refs/heads/main")
  in_cluster = "https://kubernetes.default.svc"

  values = {
    dex           = { enabled = false }
    notifications = { enabled = false }
    configs = {
      cm = {
        "application.sync.impersonation.enabled"                 = "true"
        "resource.customizations.health.argoproj.io_Application" = file("${path.module}/application-health.lua")
      }
      cmp = {
        create = true
        plugins = {
          "kustomize-envsubst" = {
            generate = {
              command = ["sh", "-c"]
              args    = [file("${path.module}/envsubst.sh")]
            }
          }
        }
      }
    }
    repoServer = {
      # The plugin's sidecar: Argo CD's own image (kustomize, sh, sed), with
      # the CMP server the chart's copyutil init container copies in.
      extraContainers = [{
        name    = "kustomize-envsubst"
        image   = "{{ .Values.global.image.repository }}:{{ include \"argo-cd.defaultTag\" . }}"
        command = ["/var/run/argocd/argocd-cmp-server"]
        securityContext = {
          runAsNonRoot             = true
          runAsUser                = 999
          allowPrivilegeEscalation = false
          readOnlyRootFilesystem   = true
          capabilities             = { drop = ["ALL"] }
          seccompProfile           = { type = "RuntimeDefault" }
        }
        volumeMounts = [
          { name = "var-files", mountPath = "/var/run/argocd" },
          { name = "plugins", mountPath = "/home/argocd/cmp-server/plugins" },
          { name = "argocd-cmp-cm", mountPath = "/home/argocd/cmp-server/config/plugin.yaml", subPath = "kustomize-envsubst.yaml" },
          { name = "cmp-tmp", mountPath = "/tmp" },
        ]
      }]
      volumes = [
        { name = "argocd-cmp-cm", configMap = { name = "argocd-cmp-cm" } },
        { name = "cmp-tmp", emptyDir = {} },
      ]
    }
  }

  # The platform's account: what Flux's controllers can do (cluster-admin).
  platform_account = [
    {
      apiVersion = "v1"
      kind       = "ServiceAccount"
      metadata   = { name = "platform", namespace = local.namespace }
    },
    {
      apiVersion = "rbac.authorization.k8s.io/v1"
      kind       = "ClusterRoleBinding"
      metadata   = { name = "argocd-platform" }
      roleRef    = { apiGroup = "rbac.authorization.k8s.io", kind = "ClusterRole", name = "cluster-admin" }
      subjects   = [{ kind = "ServiceAccount", name = "platform", namespace = local.namespace }]
    },
  ]

  project = {
    apiVersion = "argoproj.io/v1alpha1"
    kind       = "AppProject"
    metadata   = { name = "platform", namespace = local.namespace }
    spec = {
      description                = "The platform: operators, namespaces, policies, Gateways and the root Application (Flux's own Kustomizations)."
      sourceRepos                = ["*"]
      destinations               = [{ server = local.in_cluster, namespace = "*" }]
      clusterResourceWhitelist   = [{ group = "*", kind = "*" }]
      destinationServiceAccounts = [{ server = local.in_cluster, namespace = "*", defaultServiceAccount = "${local.namespace}:platform" }]
    }
  }

  root = {
    apiVersion = "argoproj.io/v1alpha1"
    kind       = "Application"
    metadata   = { name = "root", namespace = local.namespace }
    spec = {
      project = "platform"
      source = {
        repoURL        = var.repo_url
        targetRevision = local.sync_ref
        path           = var.path
        plugin = {
          name = "kustomize-envsubst"
          env  = [for k, v in merge(var.runtime_vars, { sync_ref = local.sync_ref }) : { name = k, value = v }]
        }
      }
      destination = { server = local.in_cluster, namespace = local.namespace }
      syncPolicy = {
        automated = { prune = true, selfHeal = true }
        retry     = { limit = 10, backoff = { duration = "10s", factor = 2, maxDuration = "3m" } }
      }
    }
  }

  bootstrap_yaml = join("---\n", [for o in concat(local.platform_account, [local.project, local.root]) : yamlencode(o)])
}

resource "helm_release" "argocd" {
  name             = "argocd"
  repository       = "oci://ghcr.io/argoproj/argo-helm"
  chart            = "argo-cd"
  version          = var.chart_version
  namespace        = local.namespace
  create_namespace = true
  wait             = true
  timeout          = 600
  values           = [yamlencode(local.values)]
}

# The AppProject and the root Application need Argo CD's CRDs, which the
# release above installs: kubectl applies them after it (the kubernetes
# provider's manifests are planned against CRDs that don't exist yet).
resource "terraform_data" "bootstrap" {
  triggers_replace = [helm_release.argocd.id, sha256(local.bootstrap_yaml)]

  provisioner "local-exec" {
    interpreter = ["bash", "-c"]
    command     = "printf '%s' \"$MANIFEST\" | kubectl --kubeconfig \"$KUBECONFIG_PATH\" --context \"$CONTEXT\" apply -f -"
    environment = {
      MANIFEST        = local.bootstrap_yaml
      KUBECONFIG_PATH = var.kubeconfig_path
      CONTEXT         = var.context
    }
  }
}
