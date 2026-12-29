# The AWS network of a cloud environment (TRD §6.2, §11.1 layer 1): one VPC
# with a private subnet and a security group per zone, public subnets for the
# load balancers and the NAT gateway only, and subnets with no way out for the
# control plane's interfaces and RDS.
#
# The VPC CNI gives a pod an address of its node's subnet, on its node's
# network interface, so a zone's security group holds for its pods as well as
# its nodes. That is the coarse layer under the NetworkPolicies (TRD §11.3),
# which name the exact flows.

locals {
  zones = toset(["dmz", "app", "data"])

  # Of a /16: app gets a /20 (4,091 pod addresses) per availability zone, dmz
  # and data a /22, the rest a /24. Up to two availability zones.
  cidrs = {
    app    = [for i, az in var.availability_zones : cidrsubnet(var.vpc_cidr, 4, i)]
    dmz    = [for i, az in var.availability_zones : cidrsubnet(var.vpc_cidr, 6, 8 + i)]
    data   = [for i, az in var.availability_zones : cidrsubnet(var.vpc_cidr, 6, 12 + i)]
    public = [for i, az in var.availability_zones : cidrsubnet(var.vpc_cidr, 8, 64 + i)]
    intra  = [for i, az in var.availability_zones : cidrsubnet(var.vpc_cidr, 8, 68 + i)]
  }

  # Nodes live in the first availability zone only unless node_availability_zones
  # says 2: an EBS volume can't follow its pod to another one, and traffic
  # between them is billed. The control plane and RDS want two either way.
  node_subnets = merge([
    for z in local.zones : {
      for i in range(var.node_availability_zones) : "${z}-${var.availability_zones[i]}" => {
        zone = z, az = var.availability_zones[i], cidr = local.cidrs[z][i]
      }
    }
  ]...)

  tags = merge(var.tags, { Name = var.name })

  # Load balancers' security group rules are written by the AWS Load Balancer
  # Controller, into the one group of a node that carries this tag.
  cluster_tag = { "kubernetes.io/cluster/${var.name}" = "owned" }
}

resource "aws_vpc" "this" {
  cidr_block           = var.vpc_cidr
  enable_dns_support   = true
  enable_dns_hostnames = true
  tags                 = local.tags
}

# Nothing uses the VPC's default security group: emptied, so nothing gets in
# by being left in it.
resource "aws_default_security_group" "this" {
  vpc_id = aws_vpc.this.id
  tags   = merge(local.tags, { Name = "${var.name}-default-unused" })
}

# --- Subnets --------------------------------------------------------------------

resource "aws_subnet" "public" {
  for_each = { for i, az in var.availability_zones : az => local.cidrs.public[i] }

  vpc_id            = aws_vpc.this.id
  availability_zone = each.key
  cidr_block        = each.value
  # No instance gets a public address by being here: only load balancers and
  # the NAT gateway are, and they bring their own.
  map_public_ip_on_launch = false
  tags                    = merge(local.tags, { Name = "${var.name}-public-${each.key}", "kubernetes.io/role/elb" = "1" })
}

resource "aws_subnet" "zone" {
  for_each = local.node_subnets

  vpc_id                  = aws_vpc.this.id
  availability_zone       = each.value.az
  cidr_block              = each.value.cidr
  map_public_ip_on_launch = false
  tags = merge(local.tags, { Name = "${var.name}-${each.key}", zone = each.value.zone },
  each.value.zone == "dmz" ? { "kubernetes.io/role/internal-elb" = "1" } : {})
}

resource "aws_subnet" "intra" {
  for_each = { for i, az in var.availability_zones : az => local.cidrs.intra[i] }

  vpc_id                  = aws_vpc.this.id
  availability_zone       = each.key
  cidr_block              = each.value
  map_public_ip_on_launch = false
  tags                    = merge(local.tags, { Name = "${var.name}-intra-${each.key}" })
}

# --- Routes: who has a way out -----------------------------------------------------
# Every node pulls images, the data nodes too, and a pod leaves by its node's
# route, so the zones' subnets share the NAT gateway. (On GCP the data pods
# have no NAT, because there a pod range can be left out of it.) What the data
# zone may reach is held by its security group below: HTTPS, nothing else.

resource "aws_internet_gateway" "this" {
  vpc_id = aws_vpc.this.id
  tags   = local.tags
}

resource "aws_eip" "nat" {
  domain = "vpc"
  tags   = merge(local.tags, { Name = "${var.name}-nat" })
}

# One NAT gateway: another per availability zone costs as much as a node.
resource "aws_nat_gateway" "this" {
  allocation_id = aws_eip.nat.id
  subnet_id     = aws_subnet.public[var.availability_zones[0]].id
  tags          = local.tags

  depends_on = [aws_internet_gateway.this]
}

resource "aws_route_table" "this" {
  for_each = toset(["public", "nodes", "intra"])

  vpc_id = aws_vpc.this.id
  tags   = merge(local.tags, { Name = "${var.name}-${each.key}" })
}

resource "aws_route" "public" {
  route_table_id         = aws_route_table.this["public"].id
  destination_cidr_block = "0.0.0.0/0"
  gateway_id             = aws_internet_gateway.this.id
}

resource "aws_route" "nodes" {
  route_table_id         = aws_route_table.this["nodes"].id
  destination_cidr_block = "0.0.0.0/0"
  nat_gateway_id         = aws_nat_gateway.this.id
}

resource "aws_route_table_association" "public" {
  for_each       = aws_subnet.public
  subnet_id      = each.value.id
  route_table_id = aws_route_table.this["public"].id
}

resource "aws_route_table_association" "zone" {
  for_each       = aws_subnet.zone
  subnet_id      = each.value.id
  route_table_id = aws_route_table.this["nodes"].id
}

resource "aws_route_table_association" "intra" {
  for_each       = aws_subnet.intra
  subnet_id      = each.value.id
  route_table_id = aws_route_table.this["intra"].id
}

# The archive and the images' layers in S3 don't go through the NAT gateway,
# which bills by the gigabyte. A gateway endpoint is free.
resource "aws_vpc_endpoint" "s3" {
  vpc_id            = aws_vpc.this.id
  service_name      = "com.amazonaws.${var.region}.s3"
  vpc_endpoint_type = "Gateway"
  route_table_ids   = [aws_route_table.this["nodes"].id]
  tags              = merge(local.tags, { Name = "${var.name}-s3" })
}

# --- A security group per zone --------------------------------------------------------

resource "aws_security_group" "zone" {
  for_each = local.zones

  name        = "${var.name}-zone-${each.key}"
  description = "Nodes and pods of the ${each.key} zone"
  vpc_id      = aws_vpc.this.id
  tags        = merge(local.tags, local.cluster_tag, { Name = "${var.name}-zone-${each.key}", zone = each.key })
}

locals {
  # Who may reach a zone's nodes and pods from inside the VPC. Not listed:
  # data and dmz never reach each other. The control plane's rules are
  # eks-cluster's, the load balancers' the controller's.
  zone_ingress = merge(
    { for z in local.zones : "${z}-from-itself" => { to = z, from = z, protocol = "-1", port = null } },
    {
      dmz-from-app  = { to = "dmz", from = "app", protocol = "-1", port = null }  # the egress gateway, metrics
      data-from-app = { to = "data", from = "app", protocol = "-1", port = null } # Kafka, Redis, the operators
    },
    merge([for from in ["dmz", "data"] : merge(
      { for p in var.app_zone_ports : "app-from-${from}-tcp-${p}" => { to = "app", from = from, protocol = "tcp", port = p } },
      { "app-from-${from}-udp-53" = { to = "app", from = from, protocol = "udp", port = 53 } },
    )]...),
  )

  # Where a zone may go: anywhere in the VPC the other side lets it, and to the
  # internet over HTTPS only (image registries, AWS's APIs, the banks).
  zone_egress = merge(
    { for z in local.zones : "${z}-to-vpc" => { zone = z, cidr = var.vpc_cidr, protocol = "-1", port = null } },
    { for z in local.zones : "${z}-to-https" => { zone = z, cidr = "0.0.0.0/0", protocol = "tcp", port = 443 } },
  )
}

resource "aws_vpc_security_group_ingress_rule" "zone" {
  for_each = local.zone_ingress

  security_group_id            = aws_security_group.zone[each.value.to].id
  referenced_security_group_id = aws_security_group.zone[each.value.from].id
  ip_protocol                  = each.value.protocol
  from_port                    = each.value.port
  to_port                      = each.value.port
  description                  = each.key
}

resource "aws_vpc_security_group_egress_rule" "zone" {
  for_each = local.zone_egress

  security_group_id = aws_security_group.zone[each.value.zone].id
  cidr_ipv4         = each.value.cidr
  ip_protocol       = each.value.protocol
  from_port         = each.value.port
  to_port           = each.value.port
  description       = each.key
}
