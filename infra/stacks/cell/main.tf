# Root stack for one cell in one environment. Every value that identifies an
# account, Region or customer is an input; nothing is hardcoded.
#
#   terraform init -backend-config=backend.hcl            # from backend.hcl.example
#   terraform plan -var-file=env/<env>.tfvars              # from env/*.tfvars.example

terraform {
  required_version = ">= 1.10"
  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = ">= 6.0, < 7.0"
    }
  }
  backend "s3" {}
}

variable "aws_account_id" {
  description = "Account the stack may change. The provider refuses any other account."
  type        = string

  validation {
    condition     = can(regex("^[0-9]{12}$", var.aws_account_id))
    error_message = "aws_account_id must be 12 digits."
  }
}

variable "region" {
  type    = string
  default = "ap-southeast-1"
}

variable "cell_id" {
  type = string
}

variable "environment" {
  type = string
}

variable "deployment_model" {
  type    = string
  default = "dedicated"
}

variable "audit_retention_days" {
  type    = number
  default = 1825
}

variable "allow_destroy" {
  type    = bool
  default = false
}

variable "certificate_arn" {
  description = "ACM certificate of the cell's HTTPS listener."
  type        = string
}

variable "domain_name" {
  description = "Host name of the cell, covered by certificate_arn."
  type        = string
}

variable "default_tenant" {
  description = "Tenant used for sign-in when none is given (Dedicated Cell)."
  type        = string
  default     = ""
}

variable "alarm_emails" {
  description = "E-mail addresses that receive alarms."
  type        = list(string)
  default     = []
}

variable "backend_image" {
  description = "Backend image pinned by digest; set by the deploy workflow."
  type        = string
}

variable "ingest_image" {
  description = "Ingest image pinned by digest; set by the deploy workflow."
  type        = string
}

variable "runtime" {
  description = "Optional runtime settings passed to the cell module: vpc_cidr, az_count, egress, alb_internet_facing, allowed_ingress_cidrs, db_instance_class, scheduled_tenants."
  type = object({
    vpc_cidr              = optional(string, "10.40.0.0/16")
    az_count              = optional(number, 2)
    egress                = optional(string, "nat")
    alb_internet_facing   = optional(bool, false)
    allowed_ingress_cidrs = optional(list(string), [])
    db_instance_class     = optional(string, "db.t4g.medium")
    scheduled_tenants     = optional(list(string), [])
  })
  default = {}
}

variable "notifications" {
  description = "Optional notification settings passed to the cell module: email_transport (none, ses, smtp), email_from, ses_identity_arn, ses_configuration_set, smtp_address, smtp_port, smtp_cidrs, smtp_username, smtp_password_secret_arn, webhook_hosts, event_bus_enabled, breakglass_enabled."
  type = object({
    email_transport          = optional(string, "none")
    email_from               = optional(string, "")
    ses_identity_arn         = optional(string, "")
    ses_configuration_set    = optional(string, "")
    smtp_address             = optional(string, "")
    smtp_port                = optional(number, 587)
    smtp_cidrs               = optional(list(string), [])
    smtp_username            = optional(string, "")
    smtp_password_secret_arn = optional(string, "")
    webhook_hosts            = optional(list(string), [])
    event_bus_enabled        = optional(bool, true)
    breakglass_enabled       = optional(bool, true)
  })
  default = {}
}

variable "ai" {
  description = "Optional AI assistant settings passed to the cell module (D3): enabled, model_id (in-Region model ID or ARN), cross_region_approval_ref, guardrail_enabled, price_input_per_mtok, price_output_per_mtok, user_daily_questions, tenant_monthly_budget."
  type = object({
    enabled                   = optional(bool, false)
    model_id                  = optional(string, "")
    cross_region_approval_ref = optional(string, "")
    guardrail_enabled         = optional(bool, true)
    price_input_per_mtok      = optional(string, "")
    price_output_per_mtok     = optional(string, "")
    user_daily_questions      = optional(number, 50)
    tenant_monthly_budget     = optional(string, "")
  })
  default = {}
}

variable "federation" {
  description = "Optional outbound identity federation for Azure and Google Cloud sources (ADR-0014): enabled, issuer, isolation (tenant_role or shared), tenants. See docs/runbooks/multicloud-sources.md."
  type = object({
    enabled   = optional(bool, false)
    issuer    = optional(string, "")
    isolation = optional(string, "tenant_role")
    tenants   = optional(list(string), [])
  })
  default = {}
}

variable "remediation" {
  description = "Optional Optimization Playbooks (ADR-0017): mode (off, assisted or managed) and, for a cell with per-tenant roles, the tenants that opted in to managed remediation. See docs/runbooks/optimization-playbooks.md."
  type = object({
    mode    = optional(string, "off")
    tenants = optional(list(string), [])
  })
  default = {}
}

variable "tags" {
  description = "Extra tags, for example Owner and CostCenter."
  type        = map(string)
  default     = {}
}

provider "aws" {
  region              = var.region
  allowed_account_ids = [var.aws_account_id]

  default_tags {
    tags = merge(var.tags, {
      Project     = "cost-telemetry"
      Cell        = var.cell_id
      Environment = var.environment
      ManagedBy   = "terraform"
    })
  }
}

module "cell" {
  source = "../../modules/cell"

  cell_id              = var.cell_id
  environment          = var.environment
  deployment_model     = var.deployment_model
  audit_retention_days = var.audit_retention_days
  allow_destroy        = var.allow_destroy

  certificate_arn       = var.certificate_arn
  domain_name           = var.domain_name
  default_tenant        = var.default_tenant
  alarm_emails          = var.alarm_emails
  backend_image         = var.backend_image
  ingest_image          = var.ingest_image
  vpc_cidr              = var.runtime.vpc_cidr
  az_count              = var.runtime.az_count
  egress                = var.runtime.egress
  alb_internet_facing   = var.runtime.alb_internet_facing
  allowed_ingress_cidrs = var.runtime.allowed_ingress_cidrs
  db_instance_class     = var.runtime.db_instance_class
  scheduled_tenants     = var.runtime.scheduled_tenants

  notify_email_transport          = var.notifications.email_transport
  notify_email_from               = var.notifications.email_from
  notify_ses_identity_arn         = var.notifications.ses_identity_arn
  notify_ses_configuration_set    = var.notifications.ses_configuration_set
  notify_smtp_address             = var.notifications.smtp_address
  notify_smtp_port                = var.notifications.smtp_port
  notify_smtp_cidrs               = var.notifications.smtp_cidrs
  notify_smtp_username            = var.notifications.smtp_username
  notify_smtp_password_secret_arn = var.notifications.smtp_password_secret_arn
  notify_webhook_hosts            = var.notifications.webhook_hosts
  event_bus_enabled               = var.notifications.event_bus_enabled
  breakglass_enabled              = var.notifications.breakglass_enabled

  ai_enabled                   = var.ai.enabled
  ai_model_id                  = var.ai.model_id
  ai_cross_region_approval_ref = var.ai.cross_region_approval_ref
  ai_guardrail_enabled         = var.ai.guardrail_enabled
  ai_price_input_per_mtok      = var.ai.price_input_per_mtok
  ai_price_output_per_mtok     = var.ai.price_output_per_mtok

  federation               = var.federation
  remediation              = var.remediation
  ai_user_daily_questions  = var.ai.user_daily_questions
  ai_tenant_monthly_budget = var.ai.tenant_monthly_budget
}

output "cell" {
  value = {
    name                       = module.cell.name
    lake_bucket                = module.cell.lake_bucket
    audit_bucket               = module.cell.audit_bucket
    ecr_repository_url         = module.cell.ecr_repository_url
    ingest_repository_url      = module.cell.ingest_repository_url
    log_group_name             = module.cell.log_group_name
    cluster_name               = module.cell.cluster_name
    task_definition_arns       = module.cell.task_definition_arns
    private_subnet_ids         = module.cell.private_subnet_ids
    task_security_group_id     = module.cell.task_security_group_id
    alb_dns_name               = module.cell.alb_dns_name
    pipeline_state_machine_arn = module.cell.pipeline_state_machine_arn
    ingest_task_role_arn       = module.cell.ingest_task_role_arn
    remediation_role_arns      = module.cell.remediation_role_arns
  }
}
