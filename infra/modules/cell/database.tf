# ---------------------------------------------------------------- Database
#
# PostgreSQL on RDS. The master password is managed by RDS in Secrets Manager
# and used only by the one-off bootstrap task. Migrations (ct_owner) and the
# application (ct_app) authenticate with IAM database authentication, so no
# application password exists.

locals {
  db_multi_az = coalesce(var.db_multi_az, var.environment == "prod")
  db_name     = "ct"
}

resource "aws_db_subnet_group" "this" {
  name       = local.name
  subnet_ids = aws_subnet.db[*].id
}

resource "aws_db_parameter_group" "this" {
  name   = "${local.name}-pg${var.db_engine_version}"
  family = "postgres${var.db_engine_version}"

  parameter {
    name  = "rds.force_ssl"
    value = "1"
  }
  parameter {
    name  = "log_min_duration_statement"
    value = "2000"
  }
  parameter {
    name  = "log_connections"
    value = "1"
  }

  lifecycle {
    create_before_destroy = true
  }
}

resource "aws_db_instance" "this" {
  identifier     = local.name
  engine         = "postgres"
  engine_version = var.db_engine_version
  instance_class = var.db_instance_class
  db_name        = local.db_name
  port           = 5432

  username                      = "ct_admin"
  manage_master_user_password   = true
  master_user_secret_kms_key_id = aws_kms_key.cell.arn

  iam_database_authentication_enabled = true
  ca_cert_identifier                  = "rds-ca-rsa2048-g1"

  db_subnet_group_name   = aws_db_subnet_group.this.name
  vpc_security_group_ids = [aws_security_group.db.id]
  parameter_group_name   = aws_db_parameter_group.this.name
  publicly_accessible    = false
  multi_az               = local.db_multi_az

  storage_type          = "gp3"
  allocated_storage     = var.db_allocated_storage_gib
  max_allocated_storage = var.db_max_allocated_storage_gib
  storage_encrypted     = true
  kms_key_id            = aws_kms_key.cell.arn

  backup_retention_period   = var.db_backup_retention_days
  copy_tags_to_snapshot     = true
  deletion_protection       = var.environment != "dev"
  skip_final_snapshot       = var.environment == "dev"
  final_snapshot_identifier = var.environment == "dev" ? null : "${local.name}-final"

  performance_insights_enabled    = true
  performance_insights_kms_key_id = aws_kms_key.cell.arn
  enabled_cloudwatch_logs_exports = ["postgresql", "upgrade"]

  auto_minor_version_upgrade = true
  apply_immediately          = var.environment == "dev"
}

locals {
  db_host     = aws_db_instance.this.address
  db_user_arn = "arn:${local.partition}:rds-db:${local.region}:${local.account_id}:dbuser:${aws_db_instance.this.resource_id}"
  # IAM authentication requires TLS. Certificate verification needs the RDS CA
  # bundle in the images (phase 2, ADR-0008).
  app_db_url       = "postgres://ct_app@${local.db_host}:5432/${local.db_name}?sslmode=require"
  owner_db_url     = "postgres://ct_owner@${local.db_host}:5432/${local.db_name}?sslmode=require"
  bootstrap_db_url = "postgres://ct_admin@${local.db_host}:5432/${local.db_name}?sslmode=require"
}
