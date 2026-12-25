variable "cluster_name" {
  description = "The kind cluster's name: the containers carry its label io.x-k8s.kind.cluster, like every other container of the cluster, so platform/scripts/leftovers.sh finds them."
  type        = string
}

variable "network" {
  description = "The partner network (kind-cluster's output partner_network): the banks get the addresses from .11 up, in a, b, c, d order."
  type = object({
    name   = string
    cidr   = string
    dmz_ip = string
  })
}

variable "image" {
  description = "The bank simulator image (cmd/bank-simulator). GHCR's main, or a local build already on the host (bank-simulator:local), which is not pulled."
  type        = string
  default     = "ghcr.io/dydanz/bank-simulator:main"
}

variable "values" {
  description = "The dev values of the local secret store (local-secrets' output values): each bank's credentials, shared with its bank middleware."
  type        = map(string)
  sensitive   = true
}

variable "kubeconfig_path" {
  description = "The cluster's kubeconfig: bank A's partner public key is read from the generated keys Secret (only that key, into keys_dir)."
  type        = string
}

variable "context" {
  description = "The kubeconfig context."
  type        = string
}

variable "keys_namespace" {
  description = "Namespace of the generated keys Secret (local-secrets' namespace)."
  type        = string
}

variable "keys_secret_name" {
  description = "The generated keys Secret (local-secrets' keys_secret_name)."
  type        = string
}

variable "keys_dir" {
  description = "Host directory for bank A's partner public key, mounted read-only into bank-sim-a at /keys. Only the public half: the private keys never leave the cluster."
  type        = string
}

variable "host_ports" {
  description = "Host ports on 127.0.0.1 for the banks a…d (the e2e suite's /_sim API: e2e/moneyout helpers_test.go simURL). Empty: none published. On Docker Desktop a published port is reachable from every Docker network, the kind nodes' too, so envs/local publishes them only for the e2e suite (the ci overlay)."
  type        = list(number)
  default     = [18191, 18192, 18193, 18194]

  validation {
    condition     = length(var.host_ports) == 0 || length(var.host_ports) == 4
    error_message = "host_ports: four ports (banks a, b, c, d) or none."
  }
}

variable "sim_c_timings" {
  description = "bank C's timings (SIM_C_WEBHOOK_DELAY, SIM_C_ACK_TTL, SIM_C_EXEC_TTL); empty: the simulator's defaults. The e2e suite's are 100ms, 4s, 6s (deploy/e2e/money-out.yml)."
  type        = map(string)
  default     = {}
}
