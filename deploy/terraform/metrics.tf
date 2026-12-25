resource "aws_security_group" "prometheus" {
  name   = "tidegate-prometheus"
  vpc_id = module.control.vpc_id
}

resource "aws_vpc_security_group_ingress_rule" "prometheus" {
  security_group_id            = aws_security_group.prometheus.id
  referenced_security_group_id = aws_security_group.control.id
  ip_protocol                  = "tcp"
  from_port                    = 9090
  to_port                      = 9090
}

resource "aws_vpc_security_group_egress_rule" "prometheus" {
  security_group_id = aws_security_group.prometheus.id
  ip_protocol       = "-1"
  cidr_ipv4         = "0.0.0.0/0"
}

resource "aws_iam_role" "prometheus" {
  name               = "tidegate-prometheus"
  assume_role_policy = data.aws_iam_policy_document.ec2_assume.json
}

data "aws_iam_policy_document" "prometheus" {
  statement {
    actions   = ["ec2:DescribeInstances", "ec2:DescribeAvailabilityZones"]
    resources = ["*"] # these actions have no resource-level permissions
  }
}

resource "aws_iam_role_policy" "prometheus" {
  role   = aws_iam_role.prometheus.id
  policy = data.aws_iam_policy_document.prometheus.json
}

resource "aws_iam_role_policy_attachment" "prometheus_ssm" {
  role       = aws_iam_role.prometheus.name
  policy_arn = "arn:aws:iam::aws:policy/AmazonSSMManagedInstanceCore"
}

resource "aws_iam_instance_profile" "prometheus" {
  name = "tidegate-prometheus"
  role = aws_iam_role.prometheus.name
}

# Also the way in for people: SSM forwards a local port through it to the API.
resource "aws_instance" "prometheus" {
  ami                         = data.aws_ssm_parameter.al2023[var.control_region].insecure_value
  instance_type               = "t4g.micro"
  subnet_id                   = module.control.subnet_ids[0]
  associate_public_ip_address = true
  vpc_security_group_ids      = [aws_security_group.prometheus.id]
  iam_instance_profile        = aws_iam_instance_profile.prometheus.name
  user_data_replace_on_change = true
  user_data = templatefile("${path.module}/templates/prometheus.sh", {
    regions = distinct([var.control_region, var.second_region])
  })
  metadata_options {
    http_tokens                 = "required"
    http_put_response_hop_limit = 2 # the container asks for credentials too
  }
  root_block_device { encrypted = true }
  tags = { Name = "tidegate-prometheus" }
  lifecycle { ignore_changes = [ami] }
}

resource "aws_route53_record" "prometheus" {
  zone_id = aws_route53_zone.internal.zone_id
  name    = "prometheus.tidegate.internal"
  type    = "A"
  ttl     = 60
  records = [aws_instance.prometheus.private_ip]
}
