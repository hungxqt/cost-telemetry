# ---------------------------------------------------------------- AI assistant
#
# Phase 5 (ADR-0006, D3): cmd/agent answers questions with Amazon Bedrock
# Converse in the cell's Region. Off by default; core FinOps features never
# depend on it. A Bedrock guardrail filters input and output, and the task
# role may invoke only the configured model.

variable "ai_enabled" {
  description = "Run the AI assistant (cmd/agent)."
  type        = bool
  default     = false
}

variable "ai_model_id" {
  description = "Bedrock model ID (in-Region foundation model, for example <provider>.<model>) or model ARN. Required with ai_enabled."
  type        = string
  default     = ""

  validation {
    condition     = !var.ai_enabled || var.ai_model_id != ""
    error_message = "ai_model_id is required when ai_enabled is true."
  }
}

variable "ai_cross_region_approval_ref" {
  description = "Reference to the written approval for a cross-Region or global inference profile; empty keeps inference in the Region."
  type        = string
  default     = ""
}

variable "ai_guardrail_enabled" {
  description = "Create a Bedrock guardrail and apply it to every model call (required in stg and prod)."
  type        = bool
  default     = true

  validation {
    condition     = var.ai_guardrail_enabled || !contains(["stg", "prod"], var.environment)
    error_message = "stg and prod require the Bedrock guardrail."
  }
}

variable "ai_price_input_per_mtok" {
  description = "Price per million input tokens, a decimal string, for cost estimates; empty: unknown."
  type        = string
  default     = ""
}

variable "ai_price_output_per_mtok" {
  description = "Price per million output tokens, a decimal string; empty: unknown."
  type        = string
  default     = ""
}

variable "ai_user_daily_questions" {
  description = "Questions per user per UTC day."
  type        = number
  default     = 50
}

variable "ai_tenant_monthly_budget" {
  description = "Estimated AI cost cap per tenant per month (needs prices); empty: none."
  type        = string
  default     = ""
}

locals {
  ai_model_arn = startswith(var.ai_model_id, "arn:") ? var.ai_model_id : "arn:${local.partition}:bedrock:${local.region}::foundation-model/${var.ai_model_id}"
  ai_guardrail = var.ai_enabled && var.ai_guardrail_enabled

  ai_env = concat(
    [{ name = "CT_AI_ENABLED", value = tostring(var.ai_enabled) }],
    var.ai_enabled ? [
      { name = "CT_AI_REGION", value = local.region },
      { name = "CT_AI_MODEL_ID", value = var.ai_model_id },
      { name = "CT_AI_USER_DAILY_QUESTIONS", value = tostring(var.ai_user_daily_questions) },
    ] : [],
    local.ai_guardrail ? [
      { name = "CT_AI_GUARDRAIL_ID", value = aws_bedrock_guardrail.ai[0].guardrail_id },
      { name = "CT_AI_GUARDRAIL_VERSION", value = aws_bedrock_guardrail_version.ai[0].version },
    ] : [],
    var.ai_enabled && var.ai_cross_region_approval_ref != "" ? [
      { name = "CT_AI_ALLOW_CROSS_REGION", value = "true" },
      { name = "CT_AI_CROSS_REGION_APPROVAL_REF", value = var.ai_cross_region_approval_ref },
    ] : [],
    var.ai_enabled && var.ai_price_input_per_mtok != "" ? [
      { name = "CT_AI_PRICE_INPUT_PER_MTOK", value = var.ai_price_input_per_mtok },
      { name = "CT_AI_PRICE_OUTPUT_PER_MTOK", value = var.ai_price_output_per_mtok },
    ] : [],
    var.ai_enabled && var.ai_tenant_monthly_budget != "" ? [
      { name = "CT_AI_TENANT_MONTHLY_BUDGET", value = var.ai_tenant_monthly_budget },
    ] : [],
  )

  ai_task_policies = var.ai_enabled ? {
    agent = concat([
      { sid = "ConnectAsApp", actions = ["rds-db:connect"], resources = ["${local.db_user_arn}/ct_app"] },
      # Converse needs bedrock:InvokeModel on the configured model only.
      { sid = "InvokeConfiguredModel", actions = ["bedrock:InvokeModel"], resources = [local.ai_model_arn] },
      ], local.ai_guardrail ? [
      { sid = "ApplyGuardrail", actions = ["bedrock:ApplyGuardrail"], resources = [aws_bedrock_guardrail.ai[0].guardrail_arn] },
      # A guardrail encrypted with a customer managed key needs kms:Decrypt
      # for the role that uses it during inference.
      { sid = "DecryptGuardrail", actions = ["kms:Decrypt"], resources = [aws_kms_key.cell.arn] },
    ] : [])
  } : {}

  ai_containers = var.ai_enabled ? {
    agent = {
      image   = var.backend_image
      command = ["/usr/local/bin/agent"]
      ports   = []
      env     = concat(local.common_env, local.app_db_env, local.ai_env)
    }
  } : {}
}

resource "aws_bedrock_guardrail" "ai" {
  count                     = local.ai_guardrail ? 1 : 0
  name                      = "${local.name}-assistant"
  description               = "Input and output filter of the Cost Telemetry assistant"
  blocked_input_messaging   = "This request cannot be processed by the assistant."
  blocked_outputs_messaging = "The answer was blocked by the content filter."
  kms_key_arn               = aws_kms_key.cell.arn

  content_policy_config {
    dynamic "filters_config" {
      for_each = ["HATE", "INSULTS", "SEXUAL", "VIOLENCE", "MISCONDUCT"]
      content {
        type            = filters_config.value
        input_strength  = "HIGH"
        output_strength = "HIGH"
      }
    }
    filters_config {
      type            = "PROMPT_ATTACK"
      input_strength  = "HIGH"
      output_strength = "NONE"
    }
  }

  sensitive_information_policy_config {
    dynamic "pii_entities_config" {
      for_each = { EMAIL = "ANONYMIZE", PHONE = "ANONYMIZE", NAME = "ANONYMIZE", AWS_ACCESS_KEY = "BLOCK", AWS_SECRET_KEY = "BLOCK",
      PASSWORD = "BLOCK", CREDIT_DEBIT_CARD_NUMBER = "BLOCK" }
      content {
        type   = pii_entities_config.key
        action = pii_entities_config.value
      }
    }
  }
}

resource "aws_bedrock_guardrail_version" "ai" {
  count         = local.ai_guardrail ? 1 : 0
  guardrail_arn = aws_bedrock_guardrail.ai[0].guardrail_arn
  description   = "Version used by cmd/agent"
}

resource "aws_ecs_service" "agent" {
  count                  = var.ai_enabled ? 1 : 0
  name                   = "agent"
  cluster                = aws_ecs_cluster.this.id
  task_definition        = aws_ecs_task_definition.this["agent"].arn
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
