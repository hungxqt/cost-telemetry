# ---------------------------------------------------------------- Pipeline
#
# Step Functions runs one ingest ECS task per step (ADR-0003). Logic lives in
# Go; the state machine only orders steps, retries and times out. "analyze"
# evaluates anomalies and budget thresholds and emits their events. Any failure
# runs "ingest fail", which marks the run failed and releases the tenant lease.
# EventBridge Scheduler starts a run per scheduled tenant. An execution with
# mode = "check" only tests the connection of one source (ingest check-source).
# An execution with mode = "playbook" runs one playbook operation
# (remediation.tf).
# With tenant_role isolation every task runs as the role of its tenant.

locals {
  pipeline_steps = ["collect", "transform", "mart", "reconcile", "analyze"]

  # The task role of a tenant's tasks (federation.tf), as an override.
  task_role_override = local.tenant_roles ? { "TaskRoleArn.$" = "States.Format('${local.tenant_role_arn}{}', $.tenant_id)" } : {}

  run_task = {
    Cluster        = aws_ecs_cluster.this.arn
    TaskDefinition = "arn:${local.partition}:ecs:${local.region}:${local.account_id}:task-definition/${local.name}-ingest"
    LaunchType     = "FARGATE"
    PropagateTags  = "TASK_DEFINITION"
    NetworkConfiguration = {
      AwsvpcConfiguration = {
        Subnets        = aws_subnet.private[*].id
        SecurityGroups = [aws_security_group.tasks.id]
        AssignPublicIp = "DISABLED"
      }
    }
  }

  step_states = { for i, s in local.pipeline_steps : title(s) => {
    Type     = "Task"
    Resource = "arn:${local.partition}:states:::ecs:runTask.sync"
    Parameters = merge(local.run_task, {
      Overrides = merge(local.task_role_override, {
        ContainerOverrides = [{
          Name        = "ingest"
          "Command.$" = s == "collect" ? "States.Array('/usr/local/bin/ingest', 'collect', '-tenant', $.tenant_id, '-run-id', $.run_id, '-trigger', $.trigger)" : "States.Array('/usr/local/bin/ingest', '${s}', '-tenant', $.tenant_id, '-run-id', $.run_id)"
        }]
      })
    })
    ResultPath     = null
    TimeoutSeconds = 7200
    Retry = [
      { ErrorEquals = ["ECS.AmazonECSException", "ECS.ServerException", "ECS.LimitExceededException"], IntervalSeconds = 30, MaxAttempts = 3, BackoffRate = 2 },
      { ErrorEquals = ["States.TaskFailed"], IntervalSeconds = 60, MaxAttempts = 1, BackoffRate = 2 },
    ]
    Catch = [{ ErrorEquals = ["States.ALL"], ResultPath = "$.error", Next = "MarkFailed" }]
    Next  = i == length(local.pipeline_steps) - 1 ? "Succeeded" : title(local.pipeline_steps[i + 1])
  } }

  state_machine = {
    Comment = "Ingest pipeline of cell ${local.name}"
    StartAt = "Mode"
    States = merge(local.step_states, local.playbook_states, {
      Mode = {
        Type = "Choice"
        Choices = [{
          And  = [{ Variable = "$.mode", IsPresent = true }, { Variable = "$.mode", StringEquals = "check" }]
          Next = "CheckSource"
          }, {
          And  = [{ Variable = "$.mode", IsPresent = true }, { Variable = "$.mode", StringEquals = "playbook" }]
          Next = local.playbook_entry
        }]
        Default = "Collect"
      }
      # A connection test reads nothing but the export listing; it records
      # the outcome in the source's health and holds no lease.
      CheckSource = {
        Type     = "Task"
        Resource = "arn:${local.partition}:states:::ecs:runTask.sync"
        Parameters = merge(local.run_task, {
          Overrides = merge(local.task_role_override, {
            ContainerOverrides = [{
              Name        = "ingest"
              "Command.$" = "States.Array('/usr/local/bin/ingest', 'check-source', '-tenant', $.tenant_id, '-id', $.source_id, '-run-id', $.run_id)"
            }]
          })
        })
        ResultPath     = null
        TimeoutSeconds = 900
        Retry          = [{ ErrorEquals = ["ECS.AmazonECSException", "ECS.ServerException", "ECS.LimitExceededException"], IntervalSeconds = 30, MaxAttempts = 3, BackoffRate = 2 }]
        Catch          = [{ ErrorEquals = ["States.ALL"], ResultPath = "$.error", Next = "CheckFailed" }]
        Next           = "Succeeded"
      }
      CheckFailed = { Type = "Fail", Error = "CheckFailed", Cause = "The connection test task failed; see the ingest task logs." }
      MarkFailed = {
        Type     = "Task"
        Resource = "arn:${local.partition}:states:::ecs:runTask.sync"
        Parameters = merge(local.run_task, {
          Overrides = merge(local.task_role_override, {
            ContainerOverrides = [{
              Name        = "ingest"
              "Command.$" = "States.Array('/usr/local/bin/ingest', 'fail', '-tenant', $.tenant_id, '-run-id', $.run_id, '-error', States.Format('step failed: {}', $.error.Error))"
            }]
          })
        })
        ResultPath     = null
        TimeoutSeconds = 900
        Retry          = [{ ErrorEquals = ["States.ALL"], IntervalSeconds = 30, MaxAttempts = 2, BackoffRate = 2 }]
        Next           = "Failed"
      }
      Failed    = { Type = "Fail", Error = "PipelineFailed", Cause = "A pipeline step failed; see the run record and the ingest task logs." }
      Succeeded = { Type = "Succeed" }
    })
  }
}

resource "aws_cloudwatch_log_group" "pipeline" {
  name              = "${local.path}/pipeline"
  retention_in_days = var.log_retention_days
  kms_key_id        = aws_kms_key.cell.arn
}

data "aws_iam_policy_document" "sfn_assume" {
  statement {
    actions = ["sts:AssumeRole"]
    principals {
      type        = "Service"
      identifiers = ["states.amazonaws.com"]
    }
    condition {
      test     = "StringEquals"
      variable = "aws:SourceAccount"
      values   = [local.account_id]
    }
  }
}

data "aws_iam_policy_document" "sfn" {
  statement {
    sid       = "RunIngestTasks"
    actions   = ["ecs:RunTask"]
    resources = ["arn:${local.partition}:ecs:${local.region}:${local.account_id}:task-definition/${local.name}-ingest:*"]
    condition {
      test     = "ArnEquals"
      variable = "ecs:cluster"
      values   = [aws_ecs_cluster.this.arn]
    }
  }
  statement {
    sid       = "TrackIngestTasks"
    actions   = ["ecs:StopTask", "ecs:DescribeTasks"]
    resources = ["arn:${local.partition}:ecs:${local.region}:${local.account_id}:task/${aws_ecs_cluster.this.name}/*"]
  }
  statement {
    sid     = "PassIngestRoles"
    actions = ["iam:PassRole"]
    resources = concat([aws_iam_role.execution.arn, aws_iam_role.task["ingest"].arn], [for r in aws_iam_role.tenant_ingest : r.arn],
    aws_iam_role.remediation[*].arn, [for r in aws_iam_role.tenant_remediation : r.arn])
    condition {
      test     = "StringEquals"
      variable = "iam:PassedToService"
      values   = ["ecs-tasks.amazonaws.com"]
    }
  }
  statement {
    sid       = "SyncIntegrationRule"
    actions   = ["events:PutTargets", "events:PutRule", "events:DescribeRule"]
    resources = ["arn:${local.partition}:events:${local.region}:${local.account_id}:rule/StepFunctionsGetEventsForECSTaskRule"]
  }
  statement {
    sid       = "EncryptExecutionData"
    actions   = ["kms:Decrypt", "kms:GenerateDataKey"]
    resources = [aws_kms_key.cell.arn]
    condition {
      test     = "StringEquals"
      variable = "kms:EncryptionContext:aws:states:stateMachineArn"
      values   = ["arn:${local.partition}:states:${local.region}:${local.account_id}:stateMachine:${local.name}-pipeline"]
    }
  }
  statement {
    sid = "DeliverLogs"
    actions = [
      "logs:CreateLogDelivery", "logs:GetLogDelivery", "logs:UpdateLogDelivery", "logs:DeleteLogDelivery",
      "logs:ListLogDeliveries", "logs:PutResourcePolicy", "logs:DescribeResourcePolicies", "logs:DescribeLogGroups",
    ]
    resources = ["*"]
  }
}

resource "aws_iam_role" "sfn" {
  name               = "${local.name}-pipeline"
  path               = "${local.path}/"
  assume_role_policy = data.aws_iam_policy_document.sfn_assume.json
}

resource "aws_iam_role_policy" "sfn" {
  name   = "run-ingest-tasks"
  role   = aws_iam_role.sfn.id
  policy = data.aws_iam_policy_document.sfn.json
}

resource "aws_sfn_state_machine" "pipeline" {
  name       = "${local.name}-pipeline"
  role_arn   = aws_iam_role.sfn.arn
  type       = "STANDARD"
  definition = jsonencode(local.state_machine)

  logging_configuration {
    log_destination        = "${aws_cloudwatch_log_group.pipeline.arn}:*"
    include_execution_data = false
    level                  = "ERROR"
  }

  encryption_configuration {
    type                              = "CUSTOMER_MANAGED_KMS_KEY"
    kms_key_id                        = aws_kms_key.cell.arn
    kms_data_key_reuse_period_seconds = 300
  }
}

data "aws_iam_policy_document" "scheduler_assume" {
  statement {
    actions = ["sts:AssumeRole"]
    principals {
      type        = "Service"
      identifiers = ["scheduler.amazonaws.com"]
    }
    condition {
      test     = "StringEquals"
      variable = "aws:SourceAccount"
      values   = [local.account_id]
    }
  }
}

data "aws_iam_policy_document" "scheduler" {
  statement {
    actions   = ["states:StartExecution"]
    resources = [aws_sfn_state_machine.pipeline.arn]
  }
  statement {
    sid       = "EncryptExecutionInput"
    actions   = ["kms:GenerateDataKey", "kms:Decrypt"]
    resources = [aws_kms_key.cell.arn]
  }
}

resource "aws_iam_role" "scheduler" {
  count              = length(var.scheduled_tenants) > 0 ? 1 : 0
  name               = "${local.name}-scheduler"
  path               = "${local.path}/"
  assume_role_policy = data.aws_iam_policy_document.scheduler_assume.json
}

resource "aws_iam_role_policy" "scheduler" {
  count  = length(var.scheduled_tenants) > 0 ? 1 : 0
  name   = "start-pipeline"
  role   = aws_iam_role.scheduler[0].id
  policy = data.aws_iam_policy_document.scheduler.json
}

resource "aws_scheduler_schedule" "pipeline" {
  for_each                     = toset(var.scheduled_tenants)
  name                         = substr("${local.name}-${each.key}", 0, 64)
  schedule_expression          = var.schedule_expression
  schedule_expression_timezone = "UTC"

  flexible_time_window {
    mode                      = "FLEXIBLE"
    maximum_window_in_minutes = 15
  }

  target {
    arn      = aws_sfn_state_machine.pipeline.arn
    role_arn = aws_iam_role.scheduler[0].arn
    # <aws.scheduler.execution-id> is unique per invocation, so every run has its own ID.
    input = jsonencode({ tenant_id = each.key, run_id = "sched-<aws.scheduler.execution-id>", trigger = "schedule" })

    retry_policy {
      maximum_retry_attempts       = 3
      maximum_event_age_in_seconds = 3600
    }
  }
}
