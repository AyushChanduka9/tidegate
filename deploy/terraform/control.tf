resource "aws_ecr_repository" "tidegated" {
  name         = "tidegated"
  force_delete = true
  image_scanning_configuration { scan_on_push = true }
}

resource "aws_ecr_lifecycle_policy" "tidegated" {
  repository = aws_ecr_repository.tidegated.name
  policy = jsonencode({ rules = [{
    rulePriority = 1
    selection    = { tagStatus = "any", countType = "imageCountMoreThan", countNumber = 10 }
    action       = { type = "expire" }
  }] })
}

resource "aws_cloudwatch_log_group" "control" {
  name              = "/tidegate/control"
  retention_in_days = 7
}

resource "aws_security_group" "control" {
  name   = "tidegate-control"
  vpc_id = module.control.vpc_id
}

resource "aws_vpc_security_group_egress_rule" "control" {
  security_group_id = aws_security_group.control.id
  ip_protocol       = "-1"
  cidr_ipv4         = "0.0.0.0/0"
}

# 7443 is for agents. 8080 serves the API over plain HTTP and is reachable from
# inside the VPC only; people get to it through an SSM tunnel (docs/aws.md).
resource "aws_vpc_security_group_ingress_rule" "agents" {
  for_each          = { control = module.control.cidr, second = module.second.cidr }
  security_group_id = aws_security_group.control.id
  cidr_ipv4         = each.value
  ip_protocol       = "tcp"
  from_port         = 7443
  to_port           = 7443
}

resource "aws_vpc_security_group_ingress_rule" "api" {
  security_group_id = aws_security_group.control.id
  cidr_ipv4         = module.control.cidr
  ip_protocol       = "tcp"
  from_port         = 8080
  to_port           = 8080
}

# TCP passthrough: mTLS ends in tidegated, which needs the client certificate.
resource "aws_lb" "control" {
  name                             = "tidegate-control"
  load_balancer_type               = "network"
  internal                         = true
  subnets                          = module.control.subnet_ids
  enable_cross_zone_load_balancing = true
}

resource "aws_lb_target_group" "control" {
  for_each               = { agents = 7443, api = 8080 }
  name                   = "tidegate-${each.key}"
  port                   = each.value
  protocol               = "TCP"
  target_type            = "ip"
  vpc_id                 = module.control.vpc_id
  deregistration_delay   = 30
  connection_termination = true # agents reconnect to the other task with jitter
  health_check {
    protocol = "HTTP"
    port     = 8080
    path     = "/healthz"
    interval = 10
  }
}

resource "aws_lb_listener" "control" {
  for_each          = aws_lb_target_group.control
  load_balancer_arn = aws_lb.control.arn
  port              = each.value.port
  protocol          = "TCP"
  default_action {
    type             = "forward"
    target_group_arn = each.value.arn
  }
}

data "aws_iam_policy_document" "ecs_assume" {
  statement {
    actions = ["sts:AssumeRole"]
    principals {
      type        = "Service"
      identifiers = ["ecs-tasks.amazonaws.com"]
    }
  }
}

# Used by ECS to start the task: pull, log, read secrets.
resource "aws_iam_role" "execution" {
  name               = "tidegate-execution"
  assume_role_policy = data.aws_iam_policy_document.ecs_assume.json
}

resource "aws_iam_role_policy_attachment" "execution" {
  role       = aws_iam_role.execution.name
  policy_arn = "arn:aws:iam::aws:policy/service-role/AmazonECSTaskExecutionRolePolicy"
}

data "aws_iam_policy_document" "execution" {
  statement {
    actions   = ["secretsmanager:GetSecretValue"]
    resources = concat([for s in aws_secretsmanager_secret.control : s.arn], [aws_db_instance.db.master_user_secret[0].secret_arn])
  }
}

resource "aws_iam_role_policy" "execution" {
  role   = aws_iam_role.execution.id
  policy = data.aws_iam_policy_document.execution.json
}

# Used by tidegated itself: blobs and nothing else.
resource "aws_iam_role" "control" {
  name               = "tidegate-control"
  assume_role_policy = data.aws_iam_policy_document.ecs_assume.json
}

data "aws_iam_policy_document" "control" {
  statement {
    actions   = ["s3:GetObject", "s3:PutObject"]
    resources = ["${aws_s3_bucket.blobs.arn}/*"]
  }
  statement {
    actions   = ["s3:ListBucket"] # turns "access denied" into "not found"
    resources = [aws_s3_bucket.blobs.arn]
  }
}

resource "aws_iam_role_policy" "control" {
  role   = aws_iam_role.control.id
  policy = data.aws_iam_policy_document.control.json
}

resource "aws_ecs_cluster" "this" {
  name = "tidegate"
}

resource "aws_ecs_task_definition" "control" {
  family                   = "tidegated"
  requires_compatibilities = ["FARGATE"]
  network_mode             = "awsvpc"
  cpu                      = 256
  memory                   = 512
  execution_role_arn       = aws_iam_role.execution.arn
  task_role_arn            = aws_iam_role.control.arn
  runtime_platform {
    operating_system_family = "LINUX"
    cpu_architecture        = "ARM64"
  }
  container_definitions = jsonencode([{
    name         = "tidegated"
    image        = "${aws_ecr_repository.tidegated.repository_url}:${var.image_tag}"
    essential    = true
    command      = ["--time-scale", tostring(var.time_scale)]
    portMappings = [{ containerPort = 7443 }, { containerPort = 8080 }]
    environment = [
      { name = "TIDEGATE_DSN", value = "postgres://tidegate@${aws_db_instance.db.endpoint}/tidegate?sslmode=require" },
      { name = "TIDEGATE_BLOBS", value = "s3://${aws_s3_bucket.blobs.bucket}" },
      { name = "TIDEGATE_PROMETHEUS", value = "http://prometheus.tidegate.internal:9090" },
    ]
    secrets = [
      { name = "PGPASSWORD", valueFrom = "${aws_db_instance.db.master_user_secret[0].secret_arn}:password::" },
      { name = "TIDEGATE_CA_PEM", valueFrom = aws_secretsmanager_secret.control["ca"].arn },
      { name = "TIDEGATE_SERVER_CERT_PEM", valueFrom = aws_secretsmanager_secret.control["server-cert"].arn },
      { name = "TIDEGATE_SERVER_KEY_PEM", valueFrom = aws_secretsmanager_secret.control["server-key"].arn },
      { name = "TIDEGATE_SIGNING_KEY_PEM", valueFrom = aws_secretsmanager_secret.control["signing-key"].arn },
      { name = "TIDEGATE_TOKENS", valueFrom = aws_secretsmanager_secret.control["tokens"].arn },
    ]
    logConfiguration = {
      logDriver = "awslogs"
      options = {
        awslogs-group         = aws_cloudwatch_log_group.control.name
        awslogs-region        = var.control_region
        awslogs-stream-prefix = "tidegated"
      }
    }
  }])
}

resource "aws_ecs_service" "control" {
  name            = "tidegated"
  cluster         = aws_ecs_cluster.this.id
  task_definition = aws_ecs_task_definition.control.arn
  desired_count   = 2
  launch_type     = "FARGATE"
  network_configuration {
    subnets          = module.control.subnet_ids
    security_groups  = [aws_security_group.control.id]
    assign_public_ip = true # to reach ECR and S3 without a NAT gateway
  }
  dynamic "load_balancer" {
    for_each = aws_lb_target_group.control
    content {
      target_group_arn = load_balancer.value.arn
      container_name   = "tidegated"
      container_port   = load_balancer.value.port
    }
  }
  depends_on = [aws_lb_listener.control]
}
