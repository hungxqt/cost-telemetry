# Creates the Terraform state bucket of one account. This stack keeps its own
# state locally because the bucket does not exist yet; store that file safely
# (it contains no secrets) or import the bucket into a remote state later.
#
#   terraform init && terraform apply -var aws_account_id=<id> -var region=<region>

terraform {
  required_version = ">= 1.10"
  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = ">= 6.0, < 7.0"
    }
  }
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

provider "aws" {
  region              = var.region
  allowed_account_ids = [var.aws_account_id]

  default_tags {
    tags = {
      Project   = "cost-telemetry"
      ManagedBy = "terraform"
    }
  }
}

module "state_backend" {
  source = "../../modules/state-backend"
}

output "state_bucket" {
  value = module.state_backend.bucket
}

# kms_key_id of the backend configuration of the other stacks, and
# state_kms_key_arn of stacks/ci-access.
output "state_kms_key_arn" {
  value = module.state_backend.kms_key_arn
}
