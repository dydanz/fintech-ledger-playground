# An EKS cluster with kind's shape (TRD §6.2, §11.1): managed node groups, one
# per zone, each in the zone's own subnets and security group with its label
# and taint; NetworkPolicies enforced by the VPC CNI; EKS Pod Identity.
#
# Written with the provider's own resources rather than
# terraform-aws-modules/eks, for gke-cluster's reason: a test can read a
# wrapped module's outputs only, and that module doesn't output who may reach
# the API or which subnets and security groups the nodes are in.

locals {
  tainted = toset(["dmz", "data"]) # as kind-cluster's

  # The control plane calls admission webhooks on the pod's own port, and the
  # kubelet on 10250.
  control_plane_ports = {
    https      = { from = 443, to = 443 }
    unreserved = { from = 1025, to = 65535 }
  }

  # A pod's role, through EKS Pod Identity: only the agent can hand it out.
  pod_identity_trust = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect    = "Allow"
      Principal = { Service = "pods.eks.amazonaws.com" }
      Action    = ["sts:AssumeRole", "sts:TagSession"]
    }]
  })

  # Add-ons that call AWS, with their ServiceAccount and AWS's managed policy.
  addon_roles = {
    vpc-cni            = { service_account = "aws-node", policy = "arn:aws:iam::aws:policy/AmazonEKS_CNI_Policy" }
    aws-ebs-csi-driver = { service_account = "ebs-csi-controller-sa", policy = "arn:aws:iam::aws:policy/AmazonEBSCSIDriverPolicyV2" }
  }

  # No versions: EKS then installs its default for the cluster's Kubernetes
  # version, the combination AWS tests.
  addons_before_nodes = {
    vpc-cni = {
      enableNetworkPolicy = "true"
      # Whole /28 prefixes instead of single addresses: 110 pods on a small
      # node, where an address each would allow 17.
      env = { ENABLE_PREFIX_DELEGATION = "true" }
    }
    kube-proxy             = null
    eks-pod-identity-agent = null
  }
  addons_after_nodes = {
    coredns = null
    # EKS makes no default StorageClass; the volumes of Kafka and Redis name none.
    aws-ebs-csi-driver = { defaultStorageClass = { enabled = true } }
  }
}

# --- The control plane ---------------------------------------------------------------

resource "aws_iam_role" "cluster" {
  name = "${var.name}-cluster"
  assume_role_policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect    = "Allow"
      Principal = { Service = "eks.amazonaws.com" }
      Action    = "sts:AssumeRole"
    }]
  })
  tags = var.tags
}

resource "aws_iam_role_policy_attachment" "cluster" {
  role       = aws_iam_role.cluster.name
  policy_arn = "arn:aws:iam::aws:policy/AmazonEKSClusterPolicy"
}

# Made here, or EKS makes it without an expiry and leaves it behind.
resource "aws_cloudwatch_log_group" "cluster" {
  name              = "/aws/eks/${var.name}/cluster"
  retention_in_days = 7
  tags              = var.tags
}

# The public endpoint is on only when api_authorized_cidrs names someone, and
# answers them alone; no name can be 0.0.0.0/0 (variables.tf).
# EKS encrypts every object in etcd with a key AWS owns, since Kubernetes
# 1.28. A key of our own would add its price and stay a week after a destroy.
#trivy:ignore:AWS-0039
resource "aws_eks_cluster" "this" {
  name     = var.name
  version  = var.kubernetes_version
  role_arn = aws_iam_role.cluster.arn

  deletion_protection           = var.deletion_protection
  bootstrap_self_managed_addons = false # the add-ons below
  enabled_cluster_log_types     = ["audit", "authenticator"]

  vpc_config {
    subnet_ids              = var.control_plane_subnet_ids
    endpoint_private_access = true
    # EKS opens a public endpoint to 0.0.0.0/0 when it is given no ranges, so
    # with no range there is no public endpoint.
    endpoint_public_access = length(var.api_authorized_cidrs) > 0
    public_access_cidrs    = length(var.api_authorized_cidrs) > 0 ? values(var.api_authorized_cidrs) : null
  }

  access_config {
    authentication_mode = "API"
    # Whoever runs Terraform, CI included, isn't an admin of the cluster by
    # having made it (TRD §13.1); admins are named in admin_principal_arns.
    bootstrap_cluster_creator_admin_permissions = false
  }

  # Upgraded when a version leaves standard support, instead of billed six
  # times as much to stay.
  upgrade_policy {
    support_type = "STANDARD"
  }

  tags = var.tags

  depends_on = [aws_iam_role_policy_attachment.cluster, aws_cloudwatch_log_group.cluster]
}

resource "aws_eks_access_entry" "admin" {
  for_each = var.admin_principal_arns

  cluster_name  = aws_eks_cluster.this.name
  principal_arn = each.value
  tags          = var.tags
}

resource "aws_eks_access_policy_association" "admin" {
  for_each = var.admin_principal_arns

  cluster_name  = aws_eks_cluster.this.name
  principal_arn = aws_eks_access_entry.admin[each.key].principal_arn
  policy_arn    = "arn:aws:eks::aws:cluster-access-policy/AmazonEKSClusterAdminPolicy"

  access_scope {
    type = "cluster"
  }
}

# --- Control plane and nodes ------------------------------------------------------------
# EKS attaches the cluster's own security group to a node only when the launch
# template names none; ours names the zone's, so the two are introduced here.

resource "aws_vpc_security_group_ingress_rule" "nodes_from_control_plane" {
  for_each = merge([for z, sg in var.zone_security_group_ids : {
    for n, p in local.control_plane_ports : "${z}-${n}" => merge(p, { sg = sg })
  }]...)

  security_group_id            = each.value.sg
  referenced_security_group_id = aws_eks_cluster.this.vpc_config[0].cluster_security_group_id
  ip_protocol                  = "tcp"
  from_port                    = each.value.from
  to_port                      = each.value.to
  description                  = "The control plane: webhooks and the kubelet"
}

resource "aws_vpc_security_group_ingress_rule" "control_plane_from_nodes" {
  for_each = var.zone_security_group_ids

  security_group_id            = aws_eks_cluster.this.vpc_config[0].cluster_security_group_id
  referenced_security_group_id = each.value
  ip_protocol                  = "tcp"
  from_port                    = 443
  to_port                      = 443
  description                  = "The API, from the ${each.key} zone"
}

# --- Nodes ---------------------------------------------------------------------------------

resource "aws_iam_role" "nodes" {
  name = "${var.name}-nodes"
  assume_role_policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect    = "Allow"
      Principal = { Service = "ec2.amazonaws.com" }
      Action    = "sts:AssumeRole"
    }]
  })
  tags = var.tags
}

# What a node needs to join and to pull AWS's own add-on images. The CNI's
# policy is not here but on the CNI's pod (addon_roles).
resource "aws_iam_role_policy_attachment" "nodes" {
  for_each = toset(["AmazonEKSWorkerNodePolicy", "AmazonEC2ContainerRegistryPullOnly"])

  role       = aws_iam_role.nodes.name
  policy_arn = "arn:aws:iam::aws:policy/${each.key}"
}

resource "aws_launch_template" "zone" {
  for_each = var.zones

  name                   = "${var.name}-${each.key}"
  update_default_version = true
  vpc_security_group_ids = [var.zone_security_group_ids[each.key]]

  # IMDSv2 only, and no hop for a pod: a pod can't take the node's role.
  metadata_options {
    http_endpoint               = "enabled"
    http_tokens                 = "required"
    http_put_response_hop_limit = 1
  }

  block_device_mappings {
    device_name = "/dev/xvda"
    ebs {
      volume_size           = each.value.disk_gb
      volume_type           = "gp3"
      encrypted             = true
      delete_on_termination = true
    }
  }

  # EKS merges this with its own NodeConfig (Amazon Linux 2023): the pod limit
  # that goes with prefix delegation.
  user_data = base64encode(<<-EOT
    MIME-Version: 1.0
    Content-Type: multipart/mixed; boundary="BOUNDARY"

    --BOUNDARY
    Content-Type: application/node.eks.aws

    apiVersion: node.eks.aws/v1alpha1
    kind: NodeConfig
    spec:
      kubelet:
        config:
          maxPods: 110

    --BOUNDARY--
  EOT
  )

  tag_specifications {
    resource_type = "instance"
    tags          = merge(var.tags, { Name = "${var.name}-${each.key}", zone = each.key })
  }
  tag_specifications {
    resource_type = "volume"
    tags          = merge(var.tags, { Name = "${var.name}-${each.key}" })
  }
  tags = var.tags
}

resource "aws_eks_node_group" "zone" {
  for_each = var.zones

  cluster_name    = aws_eks_cluster.this.name
  node_group_name = each.key
  node_role_arn   = aws_iam_role.nodes.arn
  subnet_ids      = var.node_subnet_ids[each.key]
  ami_type        = "AL2023_x86_64_STANDARD"
  instance_types  = each.value.instance_types
  capacity_type   = var.spot ? "SPOT" : "ON_DEMAND"
  labels          = { zone = each.key }

  launch_template {
    id      = aws_launch_template.zone[each.key].id
    version = aws_launch_template.zone[each.key].latest_version
  }

  scaling_config {
    min_size     = each.value.nodes
    desired_size = each.value.nodes
    max_size     = each.value.nodes + 1 # room for the replacement during an update
  }
  update_config {
    max_unavailable = 1
  }

  dynamic "taint" {
    for_each = contains(local.tainted, each.key) ? [each.key] : []
    content {
      key    = "zone"
      value  = taint.value
      effect = "NO_SCHEDULE"
    }
  }

  tags = var.tags

  # A node is Ready only with its network, and the CNI has no role until the
  # policies are attached.
  depends_on = [
    aws_iam_role_policy_attachment.nodes,
    aws_eks_addon.before_nodes,
    aws_vpc_security_group_ingress_rule.control_plane_from_nodes,
    aws_vpc_security_group_ingress_rule.nodes_from_control_plane,
  ]
}

# --- Add-ons --------------------------------------------------------------------------------

resource "aws_iam_role" "addon" {
  for_each = local.addon_roles

  name               = "${var.name}-${each.key}"
  assume_role_policy = local.pod_identity_trust
  tags               = var.tags
}

resource "aws_iam_role_policy_attachment" "addon" {
  for_each = local.addon_roles

  role       = aws_iam_role.addon[each.key].name
  policy_arn = each.value.policy
}

resource "aws_eks_addon" "before_nodes" {
  for_each = local.addons_before_nodes

  cluster_name         = aws_eks_cluster.this.name
  addon_name           = each.key
  configuration_values = each.value == null ? null : jsonencode(each.value)
  tags                 = var.tags

  dynamic "pod_identity_association" {
    for_each = contains(keys(local.addon_roles), each.key) ? [local.addon_roles[each.key]] : []
    content {
      role_arn        = aws_iam_role.addon[each.key].arn
      service_account = pod_identity_association.value.service_account
    }
  }

  depends_on = [aws_iam_role_policy_attachment.addon]
}

resource "aws_eks_addon" "after_nodes" {
  for_each = local.addons_after_nodes

  cluster_name         = aws_eks_cluster.this.name
  addon_name           = each.key
  configuration_values = each.value == null ? null : jsonencode(each.value)
  tags                 = var.tags

  dynamic "pod_identity_association" {
    for_each = contains(keys(local.addon_roles), each.key) ? [local.addon_roles[each.key]] : []
    content {
      role_arn        = aws_iam_role.addon[each.key].arn
      service_account = pod_identity_association.value.service_account
    }
  }

  depends_on = [aws_eks_node_group.zone, aws_iam_role_policy_attachment.addon]
}

# The AWS Load Balancer Controller's role (the controller itself is Flux's):
# it makes the network load balancers of Istio's Gateways. The upstream module
# carries the controller's own 250-line policy, kept in step with its releases.
module "load_balancer_controller" {
  source  = "terraform-aws-modules/eks-pod-identity/aws"
  version = "2.12.0"

  name                            = "${var.name}-aws-lbc"
  use_name_prefix                 = false
  attach_aws_lb_controller_policy = true
  aws_lb_controller_policy_name   = "${var.name}-aws-lbc"

  associations = {
    this = {
      cluster_name    = aws_eks_cluster.this.name
      namespace       = "kube-system"
      service_account = "aws-load-balancer-controller"
    }
  }

  tags = var.tags
}
