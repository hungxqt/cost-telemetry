# Read-only role in the customer account for one CUR 2.0 Data Export. Same
# permissions as deploy/customer/cost-read-role.cfn.yaml, for customers who
# use Terraform.

terraform {
  required_version = ">= 1.10"
  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = ">= 6.0, < 7.0"
    }
  }
}

variable "role_name" {
  description = "Must start with the cell's customer_role_name_prefix."
  type        = string
  default     = "ct-cost-read"

  validation {
    condition     = can(regex("^ct-cost-read[A-Za-z0-9+=,.@_-]{0,40}$", var.role_name))
    error_message = "role_name must start with ct-cost-read."
  }
}

variable "cell_ingest_role_arn" {
  description = "ingest_task_role_arn output of the cell, or the tenant's ingest role (<prefix>-<cell>-<env>-t-<tenant>) in a cell with tenant_role federation isolation."
  type        = string

  validation {
    condition     = can(regex("^arn:aws[a-z-]*:iam::[0-9]{12}:role/.+$", var.cell_ingest_role_arn))
    error_message = "cell_ingest_role_arn must be an IAM role ARN."
  }
}

variable "external_id" {
  description = "ExternalId printed by \"ingest source add\"."
  type        = string
  sensitive   = true

  validation {
    condition     = length(var.external_id) >= 16 && can(regex("^[A-Za-z0-9+=,.@:/-]+$", var.external_id))
    error_message = "external_id must be at least 16 characters."
  }
}

variable "export_bucket" {
  type = string
}

variable "export_prefix" {
  description = "Prefix up to and including the export name, without leading or trailing slash."
  type        = string

  validation {
    condition     = !startswith(var.export_prefix, "/") && !endswith(var.export_prefix, "/") && length(var.export_prefix) > 0
    error_message = "export_prefix must not start or end with a slash."
  }
}

variable "export_kms_key_arn" {
  description = "KMS key of the export bucket, if any."
  type        = string
  default     = ""
}

variable "allow_cost_optimization_hub" {
  description = "Allow reading Cost Optimization Hub recommendations (management or delegated administrator account)."
  type        = bool
  default     = true
}

variable "allow_cost_explorer" {
  description = "Allow ce:GetCostAndUsage for reconciliation and ce:GetAnomalies for Cost Anomaly Detection."
  type        = bool
  default     = true
}

data "aws_partition" "current" {}
data "aws_region" "current" {}

data "aws_iam_policy_document" "trust" {
  statement {
    actions = ["sts:AssumeRole"]
    principals {
      type        = "AWS"
      identifiers = [var.cell_ingest_role_arn]
    }
    condition {
      test     = "StringEquals"
      variable = "sts:ExternalId"
      values   = [var.external_id]
    }
  }
}

data "aws_iam_policy_document" "read" {
  statement {
    sid       = "ListExport"
    actions   = ["s3:ListBucket"]
    resources = ["arn:${data.aws_partition.current.partition}:s3:::${var.export_bucket}"]
    condition {
      test     = "StringLike"
      variable = "s3:prefix"
      values   = ["${var.export_prefix}/*"]
    }
  }
  statement {
    sid       = "ReadExport"
    actions   = ["s3:GetObject"]
    resources = ["arn:${data.aws_partition.current.partition}:s3:::${var.export_bucket}/${var.export_prefix}/*"]
  }
  dynamic "statement" {
    for_each = var.export_kms_key_arn == "" ? [] : [1]
    content {
      sid       = "DecryptExport"
      actions   = ["kms:Decrypt"]
      resources = [var.export_kms_key_arn]
      condition {
        test     = "StringEquals"
        variable = "kms:ViaService"
        values   = ["s3.${data.aws_region.current.region}.amazonaws.com"]
      }
    }
  }
  dynamic "statement" {
    for_each = var.allow_cost_explorer ? [1] : []
    content {
      sid       = "ReconcileWithCostExplorer"
      actions   = ["ce:GetCostAndUsage", "ce:GetAnomalies"]
      resources = ["*"]
    }
  }

  dynamic "statement" {
    for_each = var.allow_cost_optimization_hub ? [1] : []
    content {
      sid       = "ReadOptimizationRecommendations"
      actions   = ["cost-optimization-hub:ListRecommendations", "cost-optimization-hub:GetRecommendation"]
      resources = ["*"]
    }
  }
}

resource "aws_iam_role" "this" {
  name                 = var.role_name
  description          = "Cost Telemetry read-only access to one Data Export"
  max_session_duration = 3600
  assume_role_policy   = data.aws_iam_policy_document.trust.json
}

resource "aws_iam_role_policy" "read" {
  name   = "read-data-export"
  role   = aws_iam_role.this.id
  policy = data.aws_iam_policy_document.read.json
}

output "role_arn" {
  description = "Pass to \"ingest source add -role-arn\"."
  value       = aws_iam_role.this.arn
}
