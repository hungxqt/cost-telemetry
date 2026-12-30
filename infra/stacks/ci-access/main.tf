# GitHub Actions OIDC roles for one environment of one account. Run once per
# environment with its own state key, for example ci-access/<env>/terraform.tfstate:
#
#   terraform init -backend-config="bucket=<state_bucket>" -backend-config="key=ci-access/<env>/terraform.tfstate" \
#     -backend-config="region=<region>" -backend-config="encrypt=true" \
#     -backend-config="kms_key_id=<state_kms_key_arn>" -backend-config="use_lockfile=true"
#
# state_bucket and state_kms_key_arn are outputs of stacks/state-backend.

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
  type = string

  validation {
    condition     = can(regex("^[0-9]{12}$", var.aws_account_id))
    error_message = "aws_account_id must be 12 digits."
  }
}

variable "region" {
  type    = string
  default = "ap-southeast-1"
}

variable "github_repository" {
  type = string
}

variable "environment" {
  type = string
}

variable "create_oidc_provider" {
  description = "Only the first environment stack in an account creates the provider."
  type        = bool
  default     = true
}

variable "existing_oidc_provider_arn" {
  type    = string
  default = null
}

variable "state_bucket_name" {
  type = string
}

variable "state_kms_key_arn" {
  description = "Output state_kms_key_arn of stacks/state-backend."
  type        = string
}

variable "cell_id" {
  type = string
}

variable "deploy_policy_arns" {
  type    = list(string)
  default = []
}

provider "aws" {
  region              = var.region
  allowed_account_ids = [var.aws_account_id]

  default_tags {
    tags = {
      Project     = "cost-telemetry"
      Environment = var.environment
      ManagedBy   = "terraform"
    }
  }
}

module "github_oidc" {
  source = "../../modules/github-oidc"

  github_repository          = var.github_repository
  environment                = var.environment
  create_oidc_provider       = var.create_oidc_provider
  existing_oidc_provider_arn = var.existing_oidc_provider_arn
  state_bucket_name          = var.state_bucket_name
  state_kms_key_arn          = var.state_kms_key_arn
  state_key_prefix           = "cells/${var.cell_id}/${var.environment}/"
  deploy_policy_arns         = var.deploy_policy_arns
}

output "plan_role_arn" {
  value = module.github_oidc.plan_role_arn
}

output "deploy_role_arn" {
  value = module.github_oidc.deploy_role_arn
}
