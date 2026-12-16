variable "dotenv" {
  description = "Contents of a KEY=value file (the repository's .env.example). Its values win over compose's defaults."
  type        = string
}

variable "compose" {
  description = "Contents of docker-compose.yml: its $${KEY:-default} values fill the keys the dotenv file doesn't have (the console's and fraud-engine's dev tokens)."
  type        = string
  default     = ""
}

variable "keys" {
  description = "The keys the secret store serves, each from dotenv or compose (the dotenv wins). A key found in neither fails the plan."
  type        = list(string)

  validation {
    condition     = length(var.keys) > 0 && alltrue([for k in var.keys : can(regex("^[A-Z][A-Z0-9_]*$", k))])
    error_message = "keys are upper snake case environment names, at least one."
  }
}

variable "namespace" {
  description = "Namespace holding the store's Secrets. Nothing else runs there."
  type        = string
  default     = "local-secrets"
}

variable "secret_name" {
  description = "Secret holding the keys, one data entry per key (an ExternalSecret's remoteRef.key; the entry is its property)."
  type        = string
  default     = "app-env"
}

variable "keys_secret_name" {
  description = "Secret the keygen Job writes once (MOM's Ed25519 pair, bank A's RSA pair: files of `bank-simulator keygen`)."
  type        = string
  default     = "money-out-keys"
}

variable "reader_service_account" {
  description = "ServiceAccount the ClusterSecretStore authenticates as. It may only get the two Secrets above."
  type        = string
  default     = "eso-reader"
}

variable "keygen_image" {
  description = "Image whose `keygen DIR` writes the keys (bank-simulator)."
  type        = string
  default     = "ghcr.io/dydanz/bank-simulator:main"
}

variable "kubectl_image" {
  description = "Image with a shell and kubectl that stores the keys as a Secret, by digest. Default: the image Flux Operator's bootstrap Job runs (busybox and kubectl, nonroot), so a cluster pulls one image for both."
  type        = string
  default     = "ghcr.io/controlplaneio-fluxcd/flux-operator-bootstrap:v0.11.0@sha256:741e20d2fa1e73597e59edf1743585645bcc5894c3d2819a107dcc8215dd3202"

  validation {
    condition     = can(regex("@sha256:[0-9a-f]{64}$", var.kubectl_image))
    error_message = "kubectl_image must be pinned by digest: it runs with the right to create Secrets."
  }
}

variable "keygen_timeout" {
  description = "How long apply waits for the keygen Job (image pulls included)."
  type        = string
  default     = "5m"
}
