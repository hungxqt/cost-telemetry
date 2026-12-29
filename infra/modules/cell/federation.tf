# ---------------------------------------------------------------- Federation
#
# Azure and Google Cloud sources are read without stored secrets (ADR-0014):
# the ingest task asks STS for a short-lived JWT (sts:GetWebIdentityToken)
# whose audience is the source's own ct-src-<id>, and the customer's Entra
# managed identity or Google workload identity pool trusts that issuer,
# subject and audience.
#
# With tenant_role isolation each tenant has its own ingest role. Step
# Functions passes it as the task role of every step, so the token subject
# names the tenant, and the role can only write the tenant's lake prefix.
# federation.Guard in Go refuses to request a token for another tenant.

locals {
  tenant_roles      = var.federation.enabled && var.federation.isolation == "tenant_role"
  tenant_role_name  = "${local.name}-t-{tenant}"
  tenant_role_arn   = "arn:${local.partition}:iam::${local.account_id}:role/${local.name}-t-"
  federation_tenant = local.tenant_roles ? toset(var.federation.tenants) : toset([])

  federation_env = var.federation.enabled ? [
    { name = "CT_FEDERATION_ENABLED", value = "true" },
    { name = "CT_FEDERATION_ISSUER", value = var.federation.issuer },
    { name = "CT_FEDERATION_ISOLATION", value = var.federation.isolation },
    { name = "CT_FEDERATION_TENANT_ROLE", value = local.tenant_roles ? local.tenant_role_name : "" },
    { name = "CT_FEDERATION_SUBJECT", value = local.tenant_roles ? "${local.tenant_role_arn}{tenant}" : "arn:${local.partition}:iam::${local.account_id}:role${local.path}/${local.name}-ingest" },
    { name = "CT_FEDERATION_STS_REGION", value = local.region },
    { name = "CT_CELL_DEDICATED", value = tostring(var.deployment_model != "pooled") },
  ] : []

  # Statements of a tenant's ingest role: the ingest permissions limited to
  # the tenant's lake prefix, plus source tokens.
  tenant_ingest_policies = { for t in local.federation_tenant : t => [
    { sid = "ConnectAsApp", actions = ["rds-db:connect"], resources = ["${local.db_user_arn}/ct_app"], conditions = [] },
    { sid = "TenantLakeObjects", actions = ["s3:GetObject", "s3:PutObject", "s3:DeleteObject"], resources = ["${aws_s3_bucket.this["lake"].arn}/tenants/${t}/*"], conditions = [] },
    { sid = "TenantLakeList", actions = ["s3:ListBucket"], resources = [aws_s3_bucket.this["lake"].arn], conditions = [
      { test = "StringLike", variable = "s3:prefix", values = ["tenants/${t}/*"] },
    ] },
    { sid = "LakeKey", actions = ["kms:Decrypt", "kms:GenerateDataKey"], resources = [aws_kms_key.cell.arn], conditions = [] },
    # AWS sources of the tenant: the customer's read role must trust this role.
    { sid = "AssumeCustomerReadRoles", actions = ["sts:AssumeRole"], resources = ["arn:${local.partition}:iam::*:role/${var.customer_role_name_prefix}*"], conditions = [] },
    { sid = "SourceTokens", actions = local.token_actions, resources = ["*"], conditions = local.token_conditions },
  ] }

  # The token carries the tenant and source as request tags, which STS
  # authorizes with sts:TagGetWebIdentityToken. sts:IdentityTokenAudience is
  # multivalued: a plain StringLike never matches, so every audience must
  # match (ForAllValues) and the key must be present (Null false). Checked
  # against AWS STS on 2026-12-29.
  token_actions = ["sts:GetWebIdentityToken", "sts:TagGetWebIdentityToken"]
  token_conditions = [
    { test = "ForAllValues:StringLike", variable = "sts:IdentityTokenAudience", values = ["ct-src-*"] },
    { test = "Null", variable = "sts:IdentityTokenAudience", values = ["false"] },
    { test = "StringEquals", variable = "sts:SigningAlgorithm", values = ["RS256"] },
    { test = "NumericLessThanEquals", variable = "sts:DurationSeconds", values = ["300"] },
  ]
}

data "aws_iam_policy_document" "tenant_ingest" {
  for_each = local.tenant_ingest_policies

  dynamic "statement" {
    for_each = each.value
    content {
      sid       = statement.value.sid
      actions   = statement.value.actions
      resources = statement.value.resources
      dynamic "condition" {
        for_each = statement.value.conditions
        content {
          test     = condition.value.test
          variable = condition.value.variable
          values   = condition.value.values
        }
      }
    }
  }
}

resource "aws_iam_role" "tenant_ingest" {
  for_each = local.federation_tenant
  # No path: the role ARN is the token subject that customers configure.
  name               = "${local.name}-t-${each.key}"
  assume_role_policy = data.aws_iam_policy_document.ecs_tasks_assume.json
  tags               = { ct_tenant = each.key }
}

resource "aws_iam_role_policy" "tenant_ingest" {
  for_each = data.aws_iam_policy_document.tenant_ingest
  name     = "tenant-ingest"
  role     = aws_iam_role.tenant_ingest[each.key].id
  policy   = each.value.json
}

# With shared isolation (dev, dedicated and customer-hosted cells) the ingest
# role itself requests the tokens, with the same limits.
data "aws_iam_policy_document" "shared_tokens" {
  count = var.federation.enabled && !local.tenant_roles ? 1 : 0
  statement {
    sid       = "SourceTokens"
    actions   = local.token_actions
    resources = ["*"]
    dynamic "condition" {
      for_each = local.token_conditions
      content {
        test     = condition.value.test
        variable = condition.value.variable
        values   = condition.value.values
      }
    }
  }
}

resource "aws_iam_role_policy" "shared_tokens" {
  count  = length(data.aws_iam_policy_document.shared_tokens)
  name   = "source-tokens"
  role   = aws_iam_role.task["ingest"].id
  policy = data.aws_iam_policy_document.shared_tokens[0].json
}
