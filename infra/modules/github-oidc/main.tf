# IAM roles that GitHub Actions assumes through OIDC for one environment.
# Two roles with separate trust (ADR-0010):
#   plan   - GitHub environment "<env>-plan": read-only, no data-plane reads
#   deploy - GitHub environment "<env>": changes resources; protect it with
#            required reviewers in the repository settings (manual approval).
# No long-lived access keys are created.

terraform {
  required_version = ">= 1.10"
  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = ">= 6.0, < 7.0"
    }
  }
}

variable "github_repository" {
  description = "Repository allowed to assume the roles, as <owner>/<name>. No default: it must be provided."
  type        = string

  validation {
    condition     = can(regex("^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$", var.github_repository))
    error_message = "github_repository must have the form <owner>/<name>."
  }
}

variable "environment" {
  description = "dev, stg or prod."
  type        = string

  validation {
    condition     = contains(["dev", "stg", "prod"], var.environment)
    error_message = "environment must be dev, stg or prod."
  }
}

variable "name_prefix" {
  type    = string
  default = "ct"
}

variable "create_oidc_provider" {
  description = "Create the GitHub OIDC provider. Set false when the account already has one and pass existing_oidc_provider_arn."
  type        = bool
  default     = true
}

variable "existing_oidc_provider_arn" {
  description = "ARN of an existing token.actions.githubusercontent.com provider."
  type        = string
  default     = null

  validation {
    condition     = var.create_oidc_provider || var.existing_oidc_provider_arn != null
    error_message = "existing_oidc_provider_arn is required when create_oidc_provider is false."
  }
}

variable "state_bucket_name" {
  description = "Terraform state bucket of this account."
  type        = string
}

variable "state_key_prefix" {
  description = "State key prefix the roles may use, for example cells/<cell_id>/<env>/."
  type        = string
}

variable "state_kms_key_arn" {
  description = "KMS key that encrypts the state (output state_kms_key_arn of stacks/state-backend)."
  type        = string

  validation {
    condition     = can(regex("^arn:aws[a-z-]*:kms:[a-z0-9-]+:[0-9]{12}:key/[0-9a-f-]{36}$", var.state_kms_key_arn))
    error_message = "state_kms_key_arn must be the ARN of a KMS key."
  }
}

variable "deploy_policy_arns" {
  description = "Managed policies granting the deploy role its resource permissions, defined per deployment."
  type        = list(string)
  default     = []
}

variable "permissions_boundary_arn" {
  description = "Optional permissions boundary for both roles."
  type        = string
  default     = null
}

data "aws_partition" "current" {}

locals {
  issuer       = "token.actions.githubusercontent.com"
  provider_arn = var.create_oidc_provider ? aws_iam_openid_connect_provider.github[0].arn : var.existing_oidc_provider_arn
  role_prefix  = "${var.name_prefix}-${var.environment}-github"
  state_bucket = "arn:${data.aws_partition.current.partition}:s3:::${var.state_bucket_name}"
  subjects = {
    plan   = "repo:${var.github_repository}:environment:${var.environment}-plan"
    deploy = "repo:${var.github_repository}:environment:${var.environment}"
  }
}

resource "aws_iam_openid_connect_provider" "github" {
  count          = var.create_oidc_provider ? 1 : 0
  url            = "https://${local.issuer}"
  client_id_list = ["sts.amazonaws.com"]
}

data "aws_iam_policy_document" "trust" {
  for_each = local.subjects

  statement {
    actions = ["sts:AssumeRoleWithWebIdentity"]
    principals {
      type        = "Federated"
      identifiers = [local.provider_arn]
    }
    condition {
      test     = "StringEquals"
      variable = "${local.issuer}:aud"
      values   = ["sts.amazonaws.com"]
    }
    condition {
      test     = "StringEquals"
      variable = "${local.issuer}:sub"
      values   = [each.value]
    }
  }
}

resource "aws_iam_role" "this" {
  for_each = local.subjects

  name                 = "${local.role_prefix}-${each.key}"
  assume_role_policy   = data.aws_iam_policy_document.trust[each.key].json
  max_session_duration = 3600
  permissions_boundary = var.permissions_boundary_arn
}

data "aws_iam_policy_document" "state" {
  statement {
    sid       = "ListStatePrefix"
    actions   = ["s3:ListBucket"]
    resources = [local.state_bucket]
    condition {
      test     = "StringLike"
      variable = "s3:prefix"
      values   = ["${var.state_key_prefix}*"]
    }
  }
  statement {
    sid       = "ReadWriteStateAndLock"
    actions   = ["s3:GetObject", "s3:PutObject", "s3:DeleteObject"]
    resources = ["${local.state_bucket}/${var.state_key_prefix}*"]
  }
  # The backend encrypts state and lock files with the state key
  # (kms_key_id); the key is usable through S3 in its own region only.
  statement {
    sid       = "UseStateKeyThroughS3"
    actions   = ["kms:Decrypt", "kms:Encrypt", "kms:GenerateDataKey"]
    resources = [var.state_kms_key_arn]
    condition {
      test     = "StringEquals"
      variable = "kms:ViaService"
      values   = ["s3.${split(":", var.state_kms_key_arn)[3]}.amazonaws.com"]
    }
  }
}

resource "aws_iam_role_policy" "state" {
  for_each = aws_iam_role.this

  name   = "terraform-state"
  role   = each.value.id
  policy = data.aws_iam_policy_document.state.json
}

# The plan role can describe infrastructure but not read customer data.
resource "aws_iam_role_policy_attachment" "plan_read_only" {
  role       = aws_iam_role.this["plan"].name
  policy_arn = "arn:${data.aws_partition.current.partition}:iam::aws:policy/ReadOnlyAccess"
}

data "aws_iam_policy_document" "plan_deny_data" {
  statement {
    sid    = "DenyDataPlaneReads"
    effect = "Deny"
    actions = [
      "s3:GetObject",
      "s3:GetObjectVersion",
      "secretsmanager:GetSecretValue",
      "kms:Decrypt",
      "rds-data:*",
      "logs:GetLogEvents",
      "logs:FilterLogEvents",
      "logs:StartQuery",
    ]
    not_resources = ["${local.state_bucket}/${var.state_key_prefix}*", var.state_kms_key_arn]
  }
}

resource "aws_iam_role_policy" "plan_deny_data" {
  name   = "deny-data-plane-reads"
  role   = aws_iam_role.this["plan"].id
  policy = data.aws_iam_policy_document.plan_deny_data.json
}

resource "aws_iam_role_policy_attachment" "deploy" {
  for_each = toset(var.deploy_policy_arns)

  role       = aws_iam_role.this["deploy"].name
  policy_arn = each.value
}

output "plan_role_arn" {
  value = aws_iam_role.this["plan"].arn
}

output "deploy_role_arn" {
  value = aws_iam_role.this["deploy"].arn
}

output "oidc_provider_arn" {
  value = local.provider_arn
}
