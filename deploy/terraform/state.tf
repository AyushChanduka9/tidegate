data "aws_caller_identity" "me" {}

locals {
  account = data.aws_caller_identity.me.account_id
}

# Content-addressed config blobs. Losing one that is stable somewhere would be
# bad, so versioning is on; aws-down still removes everything.
resource "aws_s3_bucket" "blobs" {
  bucket        = "tidegate-blobs-${local.account}"
  force_destroy = true
}

resource "aws_s3_bucket_versioning" "blobs" {
  bucket = aws_s3_bucket.blobs.id
  versioning_configuration { status = "Enabled" }
}

# Binaries for the fleet servers.
resource "aws_s3_bucket" "artifacts" {
  bucket        = "tidegate-artifacts-${local.account}"
  force_destroy = true
}

resource "aws_s3_bucket_public_access_block" "private" {
  for_each                = { blobs = aws_s3_bucket.blobs.id, artifacts = aws_s3_bucket.artifacts.id }
  bucket                  = each.value
  block_public_acls       = true
  block_public_policy     = true
  ignore_public_acls      = true
  restrict_public_buckets = true
}

resource "aws_db_subnet_group" "db" {
  name       = "tidegate"
  subnet_ids = module.control.subnet_ids
}

resource "aws_security_group" "db" {
  name   = "tidegate-db"
  vpc_id = module.control.vpc_id
}

resource "aws_vpc_security_group_ingress_rule" "db" {
  security_group_id            = aws_security_group.db.id
  referenced_security_group_id = aws_security_group.control.id
  ip_protocol                  = "tcp"
  from_port                    = 5432
  to_port                      = 5432
}

# One zone. If it fails, no rollout moves, and every server keeps the config
# it has. See docs/decisions/0002-postgres-is-the-coordinator.md.
resource "aws_db_instance" "db" {
  identifier                  = "tidegate"
  engine                      = "postgres"
  engine_version              = "16"
  instance_class              = "db.t4g.micro"
  allocated_storage           = 20
  storage_type                = "gp3"
  storage_encrypted           = true
  db_name                     = "tidegate"
  username                    = "tidegate"
  manage_master_user_password = true
  multi_az                    = false
  publicly_accessible         = false
  db_subnet_group_name        = aws_db_subnet_group.db.name
  vpc_security_group_ids      = [aws_security_group.db.id]
  backup_retention_period     = 1
  skip_final_snapshot         = true # a demo: aws-down must leave nothing behind
}

# Terraform creates these empty, so no key material ends up in its state.
# scripts/aws-secrets.sh fills them.
resource "aws_secretsmanager_secret" "control" {
  for_each                = toset(["ca", "server-cert", "server-key", "signing-key", "tokens"])
  name                    = "tidegate/${each.key}"
  recovery_window_in_days = 0
}
