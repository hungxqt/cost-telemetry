# ---------------------------------------------------------------- Compute
#
# ECS on Fargate (arm64). Services: api (behind the load balancer) and worker.
# One-off tasks: migrate, bootstrap (creates database roles) and ingest (run by
# Step Functions). ECS Exec is not enabled; images are pinned by digest.

# --- Security groups

resource "aws_security_group" "alb" {
  name        = "${local.name}-alb"
  description = "Load balancer of cell ${local.name}"
  vpc_id      = aws_vpc.this.id
}

resource "aws_security_group" "api" {
  name        = "${local.name}-api"
  description = "API tasks of cell ${local.name}"
  vpc_id      = aws_vpc.this.id
}

resource "aws_security_group" "tasks" {
  name        = "${local.name}-tasks"
  description = "Worker, ingest and migration tasks of cell ${local.name}"
  vpc_id      = aws_vpc.this.id
}

resource "aws_security_group" "db" {
  name        = "${local.name}-db"
  description = "Database of cell ${local.name}"
  vpc_id      = aws_vpc.this.id
}

resource "aws_vpc_security_group_ingress_rule" "alb_https" {
  for_each          = toset(var.allowed_ingress_cidrs)
  security_group_id = aws_security_group.alb.id
  description       = "HTTPS from allowed clients"
  ip_protocol       = "tcp"
  from_port         = 443
  to_port           = 443
  cidr_ipv4         = each.value
}

resource "aws_vpc_security_group_egress_rule" "alb_to_api" {
  security_group_id            = aws_security_group.alb.id
  description                  = "To API tasks"
  ip_protocol                  = "tcp"
  from_port                    = 8080
  to_port                      = 8080
  referenced_security_group_id = aws_security_group.api.id
}

resource "aws_vpc_security_group_ingress_rule" "api_from_alb" {
  security_group_id            = aws_security_group.api.id
  description                  = "From the load balancer"
  ip_protocol                  = "tcp"
  from_port                    = 8080
  to_port                      = 8080
  referenced_security_group_id = aws_security_group.alb.id
}

# With NAT, tasks call public AWS endpoints (STS, Cost Explorer, the
# customer's S3 bucket, ECR) whose addresses are not enumerable, so HTTPS
# egress is open; NAT is the only path and there is no inbound access.
# Restricting it further needs a domain-filtering egress firewall.
#trivy:ignore:AVD-AWS-0104
#trivy:ignore:AWS-0104
resource "aws_vpc_security_group_egress_rule" "https_out" {
  for_each          = var.egress == "nat" ? { api = aws_security_group.api.id, tasks = aws_security_group.tasks.id } : {}
  security_group_id = each.value
  description       = "HTTPS to public AWS endpoints through NAT"
  ip_protocol       = "tcp"
  from_port         = 443
  to_port           = 443
  cidr_ipv4         = "0.0.0.0/0"
}

# Without NAT, HTTPS goes only to interface endpoints in the VPC and to S3
# through the gateway endpoint.
resource "aws_vpc_security_group_egress_rule" "https_vpc" {
  for_each          = var.egress == "none" ? { api = aws_security_group.api.id, tasks = aws_security_group.tasks.id } : {}
  security_group_id = each.value
  description       = "HTTPS to interface endpoints"
  ip_protocol       = "tcp"
  from_port         = 443
  to_port           = 443
  cidr_ipv4         = var.vpc_cidr
}

resource "aws_vpc_security_group_egress_rule" "https_s3" {
  for_each          = var.egress == "none" ? { api = aws_security_group.api.id, tasks = aws_security_group.tasks.id } : {}
  security_group_id = each.value
  description       = "HTTPS to S3 through the gateway endpoint"
  ip_protocol       = "tcp"
  from_port         = 443
  to_port           = 443
  prefix_list_id    = aws_vpc_endpoint.s3.prefix_list_id
}

resource "aws_vpc_security_group_egress_rule" "to_db" {
  for_each                     = { api = aws_security_group.api.id, tasks = aws_security_group.tasks.id }
  security_group_id            = each.value
  description                  = "PostgreSQL"
  ip_protocol                  = "tcp"
  from_port                    = 5432
  to_port                      = 5432
  referenced_security_group_id = aws_security_group.db.id
}

resource "aws_vpc_security_group_ingress_rule" "db_from" {
  for_each                     = { api = aws_security_group.api.id, tasks = aws_security_group.tasks.id }
  security_group_id            = aws_security_group.db.id
  description                  = "PostgreSQL from ${each.key}"
  ip_protocol                  = "tcp"
  from_port                    = 5432
  to_port                      = 5432
  referenced_security_group_id = each.value
}

# --- Repository of the ingest image (the backend repository is in main.tf)

resource "aws_ecr_repository" "ingest" {
  name                 = "${var.name_prefix}/${var.cell_id}/${var.environment}/ingest"
  image_tag_mutability = "IMMUTABLE"
  force_delete         = var.allow_destroy

  image_scanning_configuration {
    scan_on_push = true
  }

  encryption_configuration {
    encryption_type = "KMS"
    kms_key         = aws_kms_key.cell.arn
  }
}

resource "aws_ecr_lifecycle_policy" "ingest" {
  repository = aws_ecr_repository.ingest.name
  policy     = aws_ecr_lifecycle_policy.backend.policy
}

# --- Cluster

resource "aws_ecs_cluster" "this" {
  name = local.name

  setting {
    name  = "containerInsights"
    value = "enhanced"
  }
}

resource "aws_ecs_cluster_capacity_providers" "this" {
  cluster_name       = aws_ecs_cluster.this.name
  capacity_providers = ["FARGATE", "FARGATE_SPOT"]

  default_capacity_provider_strategy {
    capacity_provider = "FARGATE"
    weight            = 1
  }
}

# --- IAM

data "aws_iam_policy_document" "ecs_tasks_assume" {
  statement {
    actions = ["sts:AssumeRole"]
    principals {
      type        = "Service"
      identifiers = ["ecs-tasks.amazonaws.com"]
    }
    condition {
      test     = "StringEquals"
      variable = "aws:SourceAccount"
      values   = [local.account_id]
    }
    condition {
      test     = "ArnLike"
      variable = "aws:SourceArn"
      values   = ["arn:${local.partition}:ecs:${local.region}:${local.account_id}:*"]
    }
  }
}

data "aws_iam_policy_document" "execution" {
  statement {
    sid       = "EcrAuth"
    actions   = ["ecr:GetAuthorizationToken"]
    resources = ["*"]
  }
  statement {
    sid       = "PullCellImages"
    actions   = ["ecr:BatchGetImage", "ecr:GetDownloadUrlForLayer", "ecr:BatchCheckLayerAvailability"]
    resources = [aws_ecr_repository.backend.arn, aws_ecr_repository.ingest.arn]
  }
  statement {
    sid       = "DecryptImagesAndLogs"
    actions   = ["kms:Decrypt"]
    resources = [aws_kms_key.cell.arn]
  }
  statement {
    sid       = "WriteLogs"
    actions   = ["logs:CreateLogStream", "logs:PutLogEvents"]
    resources = ["${aws_cloudwatch_log_group.app.arn}:*"]
  }
}

resource "aws_iam_role" "execution" {
  name               = "${local.name}-ecs-execution"
  path               = "${local.path}/"
  assume_role_policy = data.aws_iam_policy_document.ecs_tasks_assume.json
}

resource "aws_iam_role_policy" "execution" {
  name   = "pull-and-log"
  role   = aws_iam_role.execution.id
  policy = data.aws_iam_policy_document.execution.json
}

# The bootstrap task reads the RDS master secret; no other task can.
data "aws_iam_policy_document" "bootstrap_execution" {
  source_policy_documents = [data.aws_iam_policy_document.execution.json]
  statement {
    sid       = "ReadMasterSecret"
    actions   = ["secretsmanager:GetSecretValue"]
    resources = [aws_db_instance.this.master_user_secret[0].secret_arn]
  }
}

resource "aws_iam_role" "bootstrap_execution" {
  name               = "${local.name}-ecs-bootstrap-execution"
  path               = "${local.path}/"
  assume_role_policy = data.aws_iam_policy_document.ecs_tasks_assume.json
}

resource "aws_iam_role_policy" "bootstrap_execution" {
  name   = "pull-log-and-master-secret"
  role   = aws_iam_role.bootstrap_execution.id
  policy = data.aws_iam_policy_document.bootstrap_execution.json
}

locals {
  task_policies = merge({
    api = [
      { sid = "ConnectAsApp", actions = ["rds-db:connect"], resources = ["${local.db_user_arn}/ct_app"] },
      # OIDC client secrets referenced as aws-sm:<arn> by configure-sso.
      { sid = "ReadOIDCClientSecrets", actions = ["secretsmanager:GetSecretValue"], resources = ["arn:${local.partition}:secretsmanager:${local.region}:${local.account_id}:secret:${local.path}/oidc/*"] },
    ]
    worker = concat([
      { sid = "ConnectAsApp", actions = ["rds-db:connect"], resources = ["${local.db_user_arn}/ct_app"] },
      { sid = "StartPipeline", actions = ["states:StartExecution"], resources = [aws_sfn_state_machine.pipeline.arn] },
      { sid = "EncryptExecutionInput", actions = ["kms:GenerateDataKey", "kms:Decrypt"], resources = [aws_kms_key.cell.arn] },
      # Audit export: write-only to the Object Lock bucket; nothing can delete.
      { sid = "WriteAuditArchive", actions = ["s3:PutObject"], resources = ["${aws_s3_bucket.this["audit"].arn}/tenants/*"] },
    ], local.worker_notify_policies)
    migrate = [
      { sid = "ConnectAsOwner", actions = ["rds-db:connect"], resources = ["${local.db_user_arn}/ct_owner"] },
      # migrate breakglass-issue stores the credentials it issues; it never reads them back.
      { sid = "WriteBreakglassSecret", actions = ["secretsmanager:PutSecretValue"], resources = [aws_secretsmanager_secret.breakglass.arn] },
      { sid = "EncryptBreakglassSecret", actions = ["kms:GenerateDataKey", "kms:Decrypt"], resources = [aws_kms_key.cell.arn] },
    ]
    bootstrap = []
    ingest = [
      { sid = "ConnectAsApp", actions = ["rds-db:connect"], resources = ["${local.db_user_arn}/ct_app"] },
      { sid = "LakeObjects", actions = ["s3:GetObject", "s3:PutObject", "s3:DeleteObject"], resources = ["${aws_s3_bucket.this["lake"].arn}/tenants/*"] },
      { sid = "LakeList", actions = ["s3:ListBucket"], resources = [aws_s3_bucket.this["lake"].arn] },
      { sid = "LakeKey", actions = ["kms:Decrypt", "kms:GenerateDataKey"], resources = [aws_kms_key.cell.arn] },
      # Customer roles are created by deploy/customer with this name prefix and
      # trust only this task role, with the source's ExternalId.
      { sid = "AssumeCustomerReadRoles", actions = ["sts:AssumeRole"], resources = ["arn:${local.partition}:iam::*:role/${var.customer_role_name_prefix}*"] },
    ]
  }, local.ai_task_policies)
}

data "aws_iam_policy_document" "task" {
  for_each = { for k, v in local.task_policies : k => v if length(v) > 0 }

  dynamic "statement" {
    for_each = each.value
    content {
      sid       = statement.value.sid
      actions   = statement.value.actions
      resources = statement.value.resources
    }
  }
}

resource "aws_iam_role" "task" {
  for_each           = local.task_policies
  name               = "${local.name}-${each.key}"
  path               = "${local.path}/"
  assume_role_policy = data.aws_iam_policy_document.ecs_tasks_assume.json
}

resource "aws_iam_role_policy" "task" {
  for_each = data.aws_iam_policy_document.task
  name     = "${each.key}-permissions"
  role     = aws_iam_role.task[each.key].id
  policy   = each.value.json
}

# --- Task definitions

locals {
  common_env = [
    { name = "CT_ENVIRONMENT", value = var.environment },
    { name = "CT_LOG_FORMAT", value = "json" },
    { name = "CT_AWS_REGION", value = local.region },
  ]
  app_db_env = [
    { name = "CT_DATABASE_URL", value = local.app_db_url },
    { name = "CT_DATABASE_IAM_AUTH", value = "true" },
    { name = "CT_DATABASE_TLS_CA", value = "rds" },
  ]

  containers = merge({
    api = {
      image   = var.backend_image
      command = ["/usr/local/bin/api"]
      ports   = [8080]
      env = concat(local.common_env, local.app_db_env, [
        { name = "CT_AUTH_MODE", value = "oidc" },
        { name = "CT_AUTH_REDIRECT_URL", value = "https://${var.domain_name}/api/v1/auth/callback" },
        { name = "CT_AUTH_DEFAULT_TENANT", value = var.default_tenant },
        { name = "CT_AUTH_BREAKGLASS", value = tostring(var.breakglass_enabled) },
      ], local.notify_env, local.ai_env, local.federation_env, local.remediation_env)
    }
    worker = {
      image   = var.backend_image
      command = ["/usr/local/bin/worker"]
      ports   = []
      env = concat(local.common_env, local.app_db_env, [
        { name = "CT_PIPELINE_STARTER", value = "stepfunctions" },
        { name = "CT_PIPELINE_STATE_MACHINE_ARN", value = "arn:${local.partition}:states:${local.region}:${local.account_id}:stateMachine:${local.name}-pipeline" },
        { name = "CT_AUDIT_ARCHIVE_URI", value = "s3://${aws_s3_bucket.this["audit"].bucket}" },
      ], local.worker_notify_env, local.remediation_env)
    }
    migrate = {
      image   = var.backend_image
      command = ["/usr/local/bin/migrate", "up"]
      ports   = []
      env = concat(local.common_env, [
        { name = "CT_MIGRATION_DATABASE_URL", value = local.owner_db_url },
        { name = "CT_MIGRATION_DATABASE_IAM_AUTH", value = "true" },
        { name = "CT_MIGRATION_DATABASE_TLS_CA", value = "rds" },
      ])
    }
    bootstrap = {
      image   = var.backend_image
      command = ["/usr/local/bin/migrate", "bootstrap-roles"]
      ports   = []
      env = concat(local.common_env, [
        { name = "CT_BOOTSTRAP_DATABASE_URL", value = local.bootstrap_db_url },
        { name = "CT_BOOTSTRAP_DATABASE_TLS_CA", value = "rds" },
      ])
    }
    ingest = {
      image   = var.ingest_image
      command = ["/usr/local/bin/ingest", "check"]
      ports   = []
      env = concat(local.common_env, local.app_db_env, [
        { name = "CT_LAKE_URI", value = "s3://${aws_s3_bucket.this["lake"].bucket}" },
        { name = "CT_INGEST_WORK_DIR", value = "/work" },
        { name = "CT_DUCKDB_MEMORY_LIMIT", value = var.duckdb_memory_limit },
        { name = "CT_DUCKDB_THREADS", value = tostring(max(1, floor(var.task_sizes.ingest.cpu / 1024))) },
        { name = "CT_COST_EXPLORER_REGION", value = var.cost_explorer_region },
      ], local.federation_env, local.remediation_env, local.remediation_federation_env)
    }
  }, local.ai_containers)

  task_sizes = merge(var.task_sizes, { bootstrap = var.task_sizes.migrate, agent = var.task_sizes.worker })
}

resource "aws_ecs_task_definition" "this" {
  for_each                 = local.containers
  family                   = "${local.name}-${each.key}"
  requires_compatibilities = ["FARGATE"]
  network_mode             = "awsvpc"
  cpu                      = local.task_sizes[each.key].cpu
  memory                   = local.task_sizes[each.key].memory
  execution_role_arn       = each.key == "bootstrap" ? aws_iam_role.bootstrap_execution.arn : aws_iam_role.execution.arn
  task_role_arn            = aws_iam_role.task[each.key].arn

  runtime_platform {
    operating_system_family = "LINUX"
    cpu_architecture        = "ARM64"
  }

  dynamic "ephemeral_storage" {
    for_each = each.key == "ingest" ? [1] : []
    content {
      size_in_gib = var.ingest_ephemeral_storage_gib
    }
  }

  dynamic "volume" {
    for_each = each.key == "ingest" ? [1] : []
    content {
      name = "work"
    }
  }

  container_definitions = jsonencode([merge(
    {
      name                   = each.key
      image                  = each.value.image
      command                = each.value.command
      essential              = true
      readonlyRootFilesystem = true
      environment            = each.value.env
      portMappings           = [for p in each.value.ports : { containerPort = p, protocol = "tcp" }]
      mountPoints            = each.key == "ingest" ? [{ sourceVolume = "work", containerPath = "/work", readOnly = false }] : []
      stopTimeout            = each.key == "worker" ? 60 : 30
      logConfiguration = {
        logDriver = "awslogs"
        options = {
          awslogs-group         = aws_cloudwatch_log_group.app.name
          awslogs-region        = local.region
          awslogs-stream-prefix = each.key
        }
      }
    },
    each.key == "bootstrap" ? {
      secrets = [{ name = "CT_BOOTSTRAP_DATABASE_PASSWORD", valueFrom = "${aws_db_instance.this.master_user_secret[0].secret_arn}:password::" }]
    } : {}
  )])
}

# --- Services

resource "aws_ecs_service" "api" {
  name                   = "api"
  cluster                = aws_ecs_cluster.this.id
  task_definition        = aws_ecs_task_definition.this["api"].arn
  desired_count          = var.api_desired_count
  launch_type            = "FARGATE"
  platform_version       = "LATEST"
  enable_execute_command = false
  propagate_tags         = "SERVICE"

  deployment_minimum_healthy_percent = 100
  deployment_maximum_percent         = 200
  deployment_circuit_breaker {
    enable   = true
    rollback = true
  }

  network_configuration {
    subnets          = aws_subnet.private[*].id
    security_groups  = [aws_security_group.api.id]
    assign_public_ip = false
  }

  load_balancer {
    target_group_arn = aws_lb_target_group.api.arn
    container_name   = "api"
    container_port   = 8080
  }

  depends_on = [aws_lb_listener.https]
}

resource "aws_ecs_service" "worker" {
  name                   = "worker"
  cluster                = aws_ecs_cluster.this.id
  task_definition        = aws_ecs_task_definition.this["worker"].arn
  desired_count          = 1
  launch_type            = "FARGATE"
  platform_version       = "LATEST"
  enable_execute_command = false
  propagate_tags         = "SERVICE"

  deployment_minimum_healthy_percent = 0
  deployment_maximum_percent         = 100
  deployment_circuit_breaker {
    enable   = true
    rollback = true
  }

  network_configuration {
    subnets          = aws_subnet.private[*].id
    security_groups  = [aws_security_group.tasks.id]
    assign_public_ip = false
  }
}
