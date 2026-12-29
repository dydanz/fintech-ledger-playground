output "vpc_id" {
  description = "The VPC."
  value       = aws_vpc.this.id
}

output "vpc_cidr" {
  description = "The VPC's addresses: where load balancers' and the control plane's traffic comes from, for the NetworkPolicies."
  value       = var.vpc_cidr
}

output "node_subnet_ids" {
  description = "Each zone's private subnets, for its node group."
  value       = { for z in local.zones : z => [for k, s in aws_subnet.zone : s.id if local.node_subnets[k].zone == z] }
}

output "intra_subnet_ids" {
  description = "Subnets with no route to the internet, in two availability zones: the control plane's interfaces and RDS."
  value       = [for az in var.availability_zones : aws_subnet.intra[az].id]
}

output "zone_security_group_ids" {
  description = "Each zone's security group, for its nodes."
  value       = { for z in local.zones : z => aws_security_group.zone[z].id }
}

output "nat_public_ip" {
  description = "The address the environment calls the banks from: what a bank would put on its allowlist."
  value       = aws_eip.nat.public_ip
}

output "intra_cidr" {
  description = "The intra subnets' addresses, both of them (two adjacent /24s): where RDS is, for the NetworkPolicies."
  value       = cidrsubnet(var.vpc_cidr, 7, 34)
}
