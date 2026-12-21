# The local cluster (TRD §5.2–§5.4, plan K2.2): one control plane and one
# worker per zone, a local registry on 127.0.0.1, and cloud-provider-kind.
# Replaced scripts/k8s/kind-up.sh (removed in K2.4); platform/terraform/envs/local
# uses it for `make k8s-up`.

locals {
  context      = "kind-${var.name}"
  registry     = "${var.name}-registry"
  registry_dir = "${var.work_dir}/certs.d"

  # Zones (TRD §11): dmz holds the gateways, data the data stores; both are
  # tainted. Load balancers send traffic only through the dmz node.
  zones = {
    dmz  = { taint = true, lb = true }
    app  = { taint = false, lb = false }
    data = { taint = true, lb = false }
  }

  taint_patch = {
    for z, c in local.zones : z => yamlencode({
      kind = "JoinConfiguration"
      nodeRegistration = {
        taints = [{ key = "zone", value = z, effect = "NoSchedule" }]
      }
    }) if c.taint
  }
}

# One hosts.toml for localhost:<port>, mounted into every node, so containerd
# pulls localhost:<port>/... from the registry container on the kind network
# (kind's nodes read /etc/containerd/certs.d; no containerd patch needed).
resource "local_file" "registry_hosts" {
  filename        = "${local.registry_dir}/localhost:${var.registry_port}/hosts.toml"
  content         = "[host.\"http://${local.registry}:5000\"]\n"
  file_permission = "0644"
}

resource "kind_cluster" "this" {
  name            = var.name
  node_image      = var.node_image
  kubeconfig_path = var.kubeconfig_path
  wait_for_ready  = true

  kind_config {
    kind        = "Cluster"
    api_version = "kind.x-k8s.io/v1alpha4"

    node {
      role = "control-plane"

      extra_mounts {
        host_path      = local.registry_dir
        container_path = "/etc/containerd/certs.d"
        read_only      = true
      }
    }

    dynamic "node" {
      for_each = local.zones
      content {
        role = "worker"
        labels = merge(
          { zone = node.key },
          node.value.lb ? {} : { "node.kubernetes.io/exclude-from-external-load-balancers" = "" },
        )
        kubeadm_config_patches = node.value.taint ? [local.taint_patch[node.key]] : []

        # Loopback only, like the registry (TRD §5.3).
        dynamic "extra_port_mappings" {
          for_each = node.key == "data" ? var.data_ports : []
          content {
            container_port = extra_port_mappings.value.node_port
            host_port      = extra_port_mappings.value.host_port
            listen_address = "127.0.0.1"
            protocol       = "TCP"
          }
        }

        extra_mounts {
          host_path      = local.registry_dir
          container_path = "/etc/containerd/certs.d"
          read_only      = true
        }
      }
    }
  }

  depends_on = [local_file.registry_hosts]
}

resource "docker_image" "registry" {
  name         = var.registry_image
  keep_locally = true
}

resource "docker_container" "registry" {
  name    = local.registry
  image   = docker_image.registry.image_id
  restart = "always"

  ports {
    internal = 5000
    external = var.registry_port
    ip       = "127.0.0.1"
  }

  # The network kind made, so nodes reach it as <name>-registry:5000.
  networks_advanced {
    name = "kind"
  }

  labels {
    label = "io.x-k8s.kind.cluster"
    value = var.name
  }

  depends_on = [kind_cluster.this]
}

# The partner network (TRD §11.5, plan K5.3): only the dmz node is attached,
# at a fixed address (bank C's callbacks come in at it, on the partner
# Gateway's NodePort). Docker drops forwarding between bridge networks, so
# the other nodes, and every pod on them, have no route to the banks; only
# the egress waypoint on the dmz node does. Probe #271: true on a runner's
# Docker 28; Docker Desktop is checked at the end-of-K5 gate.
resource "docker_network" "partners" {
  count = var.partner_network == null ? 0 : 1

  name = var.partner_network.name
  ipam_config {
    subnet = var.partner_network.cidr
  }

  labels {
    label = "io.x-k8s.kind.cluster"
    value = var.name
  }
}

# kind has no setting for a node's second network: docker network connect,
# and a disconnect before the network goes on destroy (Docker refuses to
# remove a network with endpoints).
resource "terraform_data" "partners_dmz" {
  count = var.partner_network == null ? 0 : 1

  triggers_replace = [kind_cluster.this.id, docker_network.partners[0].id]
  input            = docker_network.partners[0].name

  # The node labelled zone=dmz (its container has the node's name).
  provisioner "local-exec" {
    interpreter = ["/bin/sh", "-c"]
    environment = {
      KUBECONFIG = kind_cluster.this.kubeconfig_path
    }
    command = <<-SH
      set -e
      node=$(kubectl --context ${local.context} get nodes -l zone=dmz -o jsonpath='{.items[0].metadata.name}')
      [ -n "$node" ] || { echo "no node labelled zone=dmz" >&2; exit 1; }
      docker network connect --ip ${var.partner_network.dmz_ip} ${self.input} "$node"
      # MUTANT (K5.3): the app node on the partner network too, as Docker
      # Desktop's VM routing might make it; make k8s-egress must fail.
      docker network connect ${self.input} "$(kubectl --context ${local.context} get nodes -l zone=app -o jsonpath='{.items[0].metadata.name}')"
    SH
  }

  provisioner "local-exec" {
    when        = destroy
    interpreter = ["/bin/sh", "-c"]
    command     = "for c in $(docker network inspect -f '{{range .Containers}}{{.Name}} {{end}}' ${self.input} 2>/dev/null); do docker network disconnect -f ${self.input} \"$c\" 2>/dev/null || true; done"
  }

  depends_on = [terraform_data.ready]
}

# The kind network's IPv4 range, for the NetworkPolicies (K4.2): traffic from
# outside the pod network reaches the pods from a node's address on it.
# cloud-provider-kind's Gateway proxies arrive from the control-plane node and
# a NodePort from the host from the network's gateway or a node, and node
# addresses change from one cluster to the next, so the policies take the
# whole range (output node_cidr, Flux variable kind_node_cidr).
data "docker_network" "kind" {
  name = "kind"

  depends_on = [kind_cluster.this]
}

resource "docker_image" "cloud_provider_kind" {
  name         = var.cloud_provider_kind_image
  keep_locally = true
}

resource "docker_container" "cloud_provider_kind" {
  name    = "${var.name}-cloud-provider-kind"
  image   = docker_image.cloud_provider_kind.image_id
  restart = "unless-stopped"
  # Gateways and LoadBalancer Services get a localhost port, on macOS too.
  command = ["--enable-lb-port-mapping"]

  networks_advanced {
    name = "kind"
  }

  volumes {
    host_path      = "/var/run/docker.sock"
    container_path = "/var/run/docker.sock"
  }

  labels {
    label = "io.x-k8s.kind.cluster"
    value = var.name
  }

  depends_on = [kind_cluster.this]
}

# cloud-provider-kind starts one Envoy container per Gateway or LoadBalancer
# Service; they outlive the cluster unless removed. Destroy-time only.
resource "terraform_data" "lb_proxies" {
  input = var.name

  provisioner "local-exec" {
    when        = destroy
    interpreter = ["/bin/sh", "-c"]
    command     = "ids=$(docker ps -aq --filter label=io.x-k8s.cloud-provider-kind.cluster=${self.input}); [ -z \"$ids\" ] || docker rm -f $ids >/dev/null"
  }

  depends_on = [docker_container.cloud_provider_kind]
}

# What the old kind-up.sh did after the cluster came up: a wait until every node is
# Ready (kind returns while the workers are still NotReady and carry the
# node.kubernetes.io/not-ready taint), the KEP-1755 ConfigMap that tells
# tools where the local registry is, and a wait until cloud-provider-kind has
# accepted its GatewayClass, so an apply returns a cluster that can schedule
# pods and serve Gateways. Needs kubectl (platform/mise.toml).
resource "terraform_data" "ready" {
  triggers_replace = [kind_cluster.this.id, docker_container.cloud_provider_kind.id]

  provisioner "local-exec" {
    interpreter = ["/bin/sh", "-c"]
    environment = {
      KUBECONFIG = kind_cluster.this.kubeconfig_path
    }
    command = <<-SH
      set -e
      kubectl --context ${local.context} wait --for=condition=Ready nodes --all --timeout=180s
      kubectl --context ${local.context} apply -f - <<YAML
      apiVersion: v1
      kind: ConfigMap
      metadata:
        name: local-registry-hosting
        namespace: kube-public
      data:
        localRegistryHosting.v1: |
          host: "localhost:${var.registry_port}"
          help: "https://kind.sigs.k8s.io/docs/user/local-registry/"
      YAML
      for _ in $(seq 1 60); do
        kubectl --context ${local.context} get gatewayclass cloud-provider-kind >/dev/null 2>&1 && break
        sleep 2
      done
      kubectl --context ${local.context} wait --for=condition=Accepted gatewayclass/cloud-provider-kind --timeout=120s
    SH
  }
}
