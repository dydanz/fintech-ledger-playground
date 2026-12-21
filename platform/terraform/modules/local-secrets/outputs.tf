output "namespace" {
  description = "Namespace of the store (the ClusterSecretStore's remoteNamespace)."
  value       = kubernetes_namespace_v1.this.metadata[0].name
}

output "secret_name" {
  description = "Secret with the dev values (remoteRef.key)."
  value       = kubernetes_secret_v1.env.metadata[0].name
}

output "keys_secret_name" {
  description = "Secret with the generated keys (remoteRef.key), known once the keygen Job has written it."
  value       = var.keys_secret_name
  # A static name: without this, a reader of the Secret (partner-banks copies
  # bank A's public key) would run before the Job has created it.
  depends_on = [kubernetes_job_v1.keygen]
}

output "reader_service_account" {
  description = "ServiceAccount the ClusterSecretStore authenticates as."
  value       = kubernetes_service_account_v1.reader.metadata[0].name
}

output "keys" {
  description = "The keys the store serves, sorted."
  value       = sort(var.keys)
}

output "values" {
  description = "The value of each key (public dev values only)."
  value       = local.values
}
