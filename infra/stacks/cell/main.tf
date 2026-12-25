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
}

output "cell" {
  value = {
    name               = module.cell.name
    lake_bucket        = module.cell.lake_bucket
    audit_bucket       = module.cell.audit_bucket
    ecr_repository_url = module.cell.ecr_repository_url
    log_group_name     = module.cell.log_group_name
  }
}
