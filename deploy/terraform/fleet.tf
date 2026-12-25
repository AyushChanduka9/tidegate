# Fixed servers instead of an Auto Scaling group: every agent has a certificate
# for its own name, issued before it starts. A scaling group would need an
# enrolment service, which this project does not have. See docs/aws.md.
locals {
  servers = merge([
    for region, net in { (var.control_region) = module.control, (var.second_region) = module.second } : {
      for i in range(var.servers_per_region) : "edge-${region}-${i + 1}" => {
        region        = region
        vpc_id        = net.vpc_id
        subnet_id     = net.subnet_ids[i % 2]
        proxy_version = i % 3 == 0 ? "v1" : "v2"
      }
    }
  ]...)
  networks = { (var.control_region) = module.control.vpc_id, (var.second_region) = module.second.vpc_id }
}

data "aws_ssm_parameter" "al2023" {
  for_each = local.networks
  region   = each.key
  name     = "/aws/service/ami-amazon-linux-latest/al2023-ami-kernel-default-arm64"
}

resource "aws_security_group" "edge" {
  for_each = local.networks
  region   = each.key
  name     = "tidegate-edge"
  vpc_id   = each.value
}

resource "aws_vpc_security_group_ingress_rule" "edge_metrics" {
  for_each          = local.networks
  region            = each.key
  security_group_id = aws_security_group.edge[each.key].id
  cidr_ipv4         = module.control.cidr
  ip_protocol       = "tcp"
  from_port         = 9100
  to_port           = 9100
}

resource "aws_vpc_security_group_egress_rule" "edge" {
  for_each          = local.networks
  region            = each.key
  security_group_id = aws_security_group.edge[each.key].id
  ip_protocol       = "-1"
  cidr_ipv4         = "0.0.0.0/0"
}

data "aws_iam_policy_document" "ec2_assume" {
  statement {
    actions = ["sts:AssumeRole"]
    principals {
      type        = "Service"
      identifiers = ["ec2.amazonaws.com"]
    }
  }
}

# One role per server, so a broken-into server can read its own key and no
# other server's.
resource "aws_iam_role" "edge" {
  for_each           = local.servers
  name               = "tidegate-${each.key}"
  assume_role_policy = data.aws_iam_policy_document.ec2_assume.json
}

data "aws_iam_policy_document" "edge" {
  for_each = local.servers
  statement {
    actions   = ["ssm:GetParameter"]
    resources = ["arn:aws:ssm:${var.control_region}:${local.account}:parameter/tidegate/agents/${each.key}/*"]
  }
  statement {
    actions   = ["s3:GetObject"]
    resources = ["${aws_s3_bucket.artifacts.arn}/*"]
  }
}

resource "aws_iam_role_policy" "edge" {
  for_each = local.servers
  role     = aws_iam_role.edge[each.key].id
  policy   = data.aws_iam_policy_document.edge[each.key].json
}

resource "aws_iam_role_policy_attachment" "edge_ssm" {
  for_each   = local.servers
  role       = aws_iam_role.edge[each.key].name
  policy_arn = "arn:aws:iam::aws:policy/AmazonSSMManagedInstanceCore"
}

resource "aws_iam_instance_profile" "edge" {
  for_each = local.servers
  name     = "tidegate-${each.key}"
  role     = aws_iam_role.edge[each.key].name
}

resource "aws_instance" "edge" {
  for_each                    = local.servers
  region                      = each.value.region
  ami                         = data.aws_ssm_parameter.al2023[each.value.region].insecure_value
  instance_type               = "t4g.nano"
  subnet_id                   = each.value.subnet_id
  associate_public_ip_address = true
  vpc_security_group_ids      = [aws_security_group.edge[each.value.region].id]
  iam_instance_profile        = aws_iam_instance_profile.edge[each.key].name
  user_data_replace_on_change = true
  user_data = templatefile("${path.module}/templates/edge.sh", {
    instance      = each.key
    region        = each.value.region
    proxy_version = each.value.proxy_version
    param_region  = var.control_region
    artifacts     = aws_s3_bucket.artifacts.bucket
  })
  metadata_options { http_tokens = "required" }
  root_block_device { encrypted = true }
  tags = { Name = "tidegate-${each.key}", tidegate-instance = each.key }
  lifecycle { ignore_changes = [ami] }
}
