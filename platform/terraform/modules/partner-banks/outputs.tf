output "addresses" {
  description = "Each bank's address on the partner network (a…d): the egress ServiceEntries' endpoints."
  value       = local.ip
}

output "containers" {
  description = "The containers' names."
  value       = { for b, c in docker_container.bank : b => c.name }
}
