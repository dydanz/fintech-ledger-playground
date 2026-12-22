variable "name" {
  description = "Cluster name. The kube context is kind-<name>; the registry and cloud-provider-kind containers are <name>-registry and <name>-cloud-provider-kind."
  type        = string
  default     = "ledger"

  validation {
    condition     = can(regex("^[a-z][a-z0-9-]{1,30}$", var.name))
    error_message = "name must be 2-31 characters of a-z, 0-9 and '-', starting with a letter."
  }
}

variable "kubeconfig_path" {
  description = "File the cluster's kubeconfig is written to. Keep it apart from ~/.kube/config, whose current context may be a real cluster."
  type        = string

  validation {
    condition     = !can(regex("(^|/)\\.kube/config$", var.kubeconfig_path))
    error_message = "kubeconfig_path must not be ~/.kube/config: use a file of its own (TRD §5.2)."
  }
}

variable "work_dir" {
  description = "Directory for files the nodes mount (the registry's containerd hosts.toml). Must be shared with Docker (any path under the home directory on Docker Desktop)."
  type        = string
}

variable "node_image" {
  description = "kind node image, by version and digest (TRD Appendix B). The default is kind v0.33.0's own."
  type        = string
  default     = "kindest/node:v1.37.0@sha256:a1ed56cfb0e7b93589bdf97c8cd566405a265939e3620fc4f5de89adff580ae5"
  # null (envs/local without NODE_IMAGE) means the default.
  nullable = false

  validation {
    condition     = can(regex("@sha256:[0-9a-f]{64}$", var.node_image))
    error_message = "node_image must be pinned by digest."
  }
}

variable "registry_port" {
  description = "Port of the local registry on 127.0.0.1 (push to localhost:<port>/...)."
  type        = number
  default     = 5001
}

variable "registry_image" {
  description = "Image of the local registry, by version and digest."
  type        = string
  default     = "registry:3@sha256:478f5cb50b0be69cec368703677c25cfc92f69b47dc35ad0d79f797f461f00d2"
}

variable "cloud_provider_kind_image" {
  description = "cloud-provider-kind, run as a container with the Docker socket (no sudo on the host); it serves LoadBalancer Services and Gateways (TRD §5.4)."
  type        = string
  default     = "registry.k8s.io/cloud-provider-kind/cloud-controller-manager:v0.12.0@sha256:1b97632e5dfec8f83c7e970cf18cedb9e6b707e272011d712cabf6ab59d323c9"
}

variable "data_ports" {
  description = "Host ports on 127.0.0.1 mapped to NodePorts of the data node, so tests on the host reach the data stores without kubectl port-forward (which dies on the first connection the server resets). Empty: none. Changing it recreates the cluster."
  type = list(object({
    host_port = number
    node_port = number
  }))
  default = []

  validation {
    condition     = alltrue([for p in var.data_ports : p.node_port >= 30000 && p.node_port <= 32767 && p.host_port > 1024 && p.host_port < 65536])
    error_message = "data_ports: node_port in 30000-32767 (NodePort range), host_port above 1024."
  }
}

variable "partner_network" {
  description = "The partner network (TRD §11.5, plan K5.3): a Docker bridge network for the bank simulators, with only the dmz node attached, at dmz_ip. Docker drops traffic between bridge networks, so the app and data nodes have no route to it. The egress waypoint on the dmz node is the only way out to the banks, and bank C's callbacks come in at dmz_ip. null: none."
  type = object({
    name   = string
    cidr   = string
    dmz_ip = string
  })
  default = {
    name   = "partners"
    cidr   = "172.29.0.0/24"
    dmz_ip = "172.29.0.2"
  }

  validation {
    condition     = var.partner_network == null || (can(cidrnetmask(var.partner_network.cidr)) && can(cidrhost("${var.partner_network.dmz_ip}/32", 0)) && cidrhost(var.partner_network.cidr, 0) == cidrhost("${var.partner_network.dmz_ip}/${split("/", var.partner_network.cidr)[1]}", 0))
    error_message = "partner_network: cidr an IPv4 range, dmz_ip an address inside it."
  }
}
