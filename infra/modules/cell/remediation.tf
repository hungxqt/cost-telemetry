# ---------------------------------------------------------------- Remediation
#
# Optimization Playbooks (ADR-0017). The default is off: the cell only reads
# customer accounts and nothing below exists.
#
#   assisted  The ingest task also inspects resources (Describe calls through
#             the customer's read role) for playbook plans and verification.
#             No role of the cell can start anything in a customer account.
#   managed   One more role, the remediation role, may assume the customer's
#             trigger role (ct-remediation-trigger*) to start automation the
#             customer owns. The change itself is made by the customer's
#             automation with the customer's execution role. No role of the
#             cell can change a customer resource.
#
# Only the task that advances an execution (ingest playbook -op execute) runs
# as the remediation role; the state machine chooses it, the worker cannot.
# The API, the worker and the ingest roles are denied the trigger roles
# outright, so a later change to their policies cannot grant it by accident.
#
# In a pooled cell, and in any cell with tenant roles, every tenant has its
# own remediation role (<cell>-r-<tenant>), and a customer's trigger role
# trusts exactly that one: tenant A cannot start tenant B's automation even
# with B's data.
#
# The remediation role also assumes the customer's read roles, to read the
# state of a resource right before and after a change; the customer adds it to
# the trust policy of those roles (deploy/customer).

locals {
  remediation_on      = var.remediation.mode != "off"
  remediation_managed = var.remediation.mode == "managed"
  # Per-tenant roles in a pooled cell or with tenant roles; otherwise one
  # role (dedicated and customer-hosted cells).
  remediation_per_tenant = local.remediation_managed && (var.deployment_model == "pooled" || local.tenant_roles)
  remediation_tenants    = local.remediation_per_tenant ? toset(var.remediation.tenants) : toset([])
  remediation_role_name  = "${local.name}-r-{tenant}"
  remediation_role_arn   = "arn:${local.partition}:iam::${local.account_id}:role/${local.name}-r-"
  # The name prefix is fixed: the executor refuses any other role name.
  trigger_role_arns = "arn:${local.partition}:iam::*:role/ct-remediation-trigger*"

  remediation_env = local.remediation_on ? [{ name = "CT_REMEDIATION_MODE", value = var.remediation.mode }] : []
  # The federation guard accepts the tenant's remediation role besides its
  # ingest role; tokens issued under it have that role as their subject.
  remediation_federation_env = local.remediation_per_tenant && local.tenant_roles ? [
    { name = "CT_FEDERATION_REMEDIATION_ROLE", value = local.remediation_role_name },
  ] : []

  # What a remediation role may do: connect to the database, read through
  # the customer's read roles (the state before and after a change) and
  # assume the customer's trigger roles. It has no access to the lake.
  remediation_statements = concat([
    { sid = "ConnectAsApp", actions = ["rds-db:connect"], resources = ["${local.db_user_arn}/ct_app"], conditions = [] },
    { sid = "AssumeCustomerReadRoles", actions = ["sts:AssumeRole"], resources = ["arn:${local.partition}:iam::*:role/${var.customer_role_name_prefix}*"], conditions = [] },
    { sid = "AssumeCustomerTriggerRoles", actions = ["sts:AssumeRole"], resources = [local.trigger_role_arns], conditions = [] },
    ], var.federation.enabled ? [
    { sid = "SourceTokens", actions = local.token_actions, resources = ["*"], conditions = local.token_conditions },
  ] : [])

  # The role of the task that advances an execution, as an override.
  remediation_role_override = local.remediation_per_tenant ? {
    "TaskRoleArn.$" = "States.Format('${local.remediation_role_arn}{}', $.tenant_id)"
    } : local.remediation_managed ? {
    TaskRoleArn = aws_iam_role.remediation[0].arn
  } : {}

  playbook_command = "States.Array('/usr/local/bin/ingest', 'playbook', '-tenant', $.tenant_id, '-op', $.op, '-id', $.id)"
  playbook_retry   = [{ ErrorEquals = ["ECS.AmazonECSException", "ECS.ServerException", "ECS.LimitExceededException"], IntervalSeconds = 30, MaxAttempts = 3, BackoffRate = 2 }]

  # mode = "playbook" never reaches the pipeline steps. Inspect and verify
  # run as the ingest role of the tenant; execute runs as the remediation
  # role, and only in a managed cell. With remediation off the Mode state
  # goes straight to PlaybookRefused.
  playbook_entry = local.remediation_on ? "Playbook" : "PlaybookRefused"
  playbook_enabled = {
    Playbook        = local.remediation_on
    PlaybookRefused = true
    PlaybookFailed  = local.remediation_on
    PlaybookRead    = local.remediation_on
    PlaybookExecute = local.remediation_managed
  }
  playbook_states = { for k, v in local.playbook_all : k => v if local.playbook_enabled[k] }
  playbook_all = {
    Playbook = {
      Type = "Choice"
      Choices = [{
        And = [{ Variable = "$.op", IsPresent = true }, { Variable = "$.id", IsPresent = true },
        { Or = [{ Variable = "$.op", StringEquals = "inspect" }, { Variable = "$.op", StringEquals = "verify" }] }]
        Next = "PlaybookRead"
        }, {
        And = [{ Variable = "$.op", IsPresent = true }, { Variable = "$.id", IsPresent = true },
        { Or = [{ Variable = "$.op", StringEquals = "execute" }] }]
        Next = local.remediation_managed ? "PlaybookExecute" : "PlaybookRefused"
      }]
      Default = "PlaybookRefused"
    }
    PlaybookRefused = {
      Type  = "Fail"
      Error = "PlaybookRefused"
      Cause = "This cell does not run this playbook operation (remediation mode ${var.remediation.mode})."
    }
    PlaybookFailed = { Type = "Fail", Error = "PlaybookFailed", Cause = "The playbook task failed; see the ingest task logs. The engine continues from the database when it runs again." }
    PlaybookRead = {
      Type     = "Task"
      Resource = "arn:${local.partition}:states:::ecs:runTask.sync"
      Parameters = merge(local.run_task, {
        Overrides = merge(local.task_role_override, {
          ContainerOverrides = [{ Name = "ingest", "Command.$" = local.playbook_command }]
        })
      })
      ResultPath     = null
      TimeoutSeconds = 900
      Retry          = local.playbook_retry
      Catch          = [{ ErrorEquals = ["States.ALL"], ResultPath = "$.error", Next = "PlaybookFailed" }]
      Next           = "Succeeded"
    }
    PlaybookExecute = {
      Type     = "Task"
      Resource = "arn:${local.partition}:states:::ecs:runTask.sync"
      Parameters = merge(local.run_task, {
        Overrides = merge(local.remediation_role_override, {
          ContainerOverrides = [{ Name = "ingest", "Command.$" = local.playbook_command }]
        })
      })
      ResultPath = null
      # One task run watches an automation for at most ten minutes; the
      # worker's sweep starts the next run.
      TimeoutSeconds = 1800
      # Only a task that could not be launched is retried. A task that
      # failed is not: the engine decides what is safe to repeat.
      Retry = local.playbook_retry
      Catch = [{ ErrorEquals = ["States.ALL"], ResultPath = "$.error", Next = "PlaybookFailed" }]
      Next  = "Succeeded"
    }
  }
}
data "aws_iam_policy_document" "remediation" {
  count = local.remediation_managed ? 1 : 0

  dynamic "statement" {
    for_each = local.remediation_statements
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

# Dedicated and customer-hosted cells: one remediation role.
resource "aws_iam_role" "remediation" {
  count = local.remediation_managed && !local.remediation_per_tenant ? 1 : 0
  # No path: customers put this ARN in the trust policy of their trigger role.
  name               = "${local.name}-remediate"
  assume_role_policy = data.aws_iam_policy_document.ecs_tasks_assume.json
  tags               = { ct_purpose = "remediation" }
}

resource "aws_iam_role_policy" "remediation" {
  count  = length(aws_iam_role.remediation)
  name   = "start-customer-automation"
  role   = aws_iam_role.remediation[0].id
  policy = data.aws_iam_policy_document.remediation[0].json
}

# Pooled cells: one remediation role per tenant.
resource "aws_iam_role" "tenant_remediation" {
  for_each           = local.remediation_tenants
  name               = "${local.name}-r-${each.key}"
  assume_role_policy = data.aws_iam_policy_document.ecs_tasks_assume.json
  tags               = { ct_tenant = each.key, ct_purpose = "remediation" }
}

resource "aws_iam_role_policy" "tenant_remediation" {
  for_each = local.remediation_tenants
  name     = "start-customer-automation"
  role     = aws_iam_role.tenant_remediation[each.key].id
  policy   = data.aws_iam_policy_document.remediation[0].json
}

# Every other role of the cell is denied the customers' trigger roles. An
# explicit deny cannot be undone by an allow added to these roles later.
data "aws_iam_policy_document" "deny_trigger_roles" {
  statement {
    sid       = "NeverAssumeTriggerRoles"
    effect    = "Deny"
    actions   = ["sts:AssumeRole"]
    resources = [local.trigger_role_arns]
  }
}

resource "aws_iam_role_policy" "deny_trigger_roles" {
  for_each = aws_iam_role.task
  name     = "deny-customer-trigger-roles"
  role     = each.value.id
  policy   = data.aws_iam_policy_document.deny_trigger_roles.json
}

resource "aws_iam_role_policy" "tenant_deny_trigger_roles" {
  for_each = aws_iam_role.tenant_ingest
  name     = "deny-customer-trigger-roles"
  role     = each.value.id
  policy   = data.aws_iam_policy_document.deny_trigger_roles.json
}
