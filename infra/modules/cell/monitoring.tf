# ---------------------------------------------------------------- Monitoring
#
# Application events that need a person are logged with an "alarm" field
# (for example alarm=login_failure). Metric filters count them; alarms notify
# an encrypted SNS topic. A dashboard shows the health of the cell.

resource "aws_sns_topic" "alarms" {
  name              = "${local.name}-alarms"
  kms_master_key_id = aws_kms_key.cell.arn
}

resource "aws_sns_topic_subscription" "email" {
  for_each  = toset(var.alarm_emails)
  topic_arn = aws_sns_topic.alarms.arn
  protocol  = "email"
  endpoint  = each.value
}

locals {
  # alarm field -> threshold per 5 minutes and description
  log_alarms = {
    login_failure                   = { threshold = 20, description = "Many failed sign-ins (possible attack or misconfigured identity provider)" }
    permission_denied               = { threshold = 50, description = "Spike of permission denials" }
    job_dead                        = { threshold = 1, description = "A background job failed permanently" }
    audit_chain_broken              = { threshold = 1, description = "The audit hash chain does not verify" }
    reconciliation_out_of_tolerance = { threshold = 1, description = "Mart differs from Cost Explorer by more than 0.5%" }
    notification_failed             = { threshold = 1, description = "A notification could not be delivered after every retry" }
    breakglass_used                 = { threshold = 1, description = "Break-glass credentials were issued, used or revoked" }
    remediation_unknown             = { threshold = 1, description = "A playbook execution ended with an unknown outcome; a person must check the resource and resolve it" }
    remediation_failed              = { threshold = 1, description = "A playbook execution failed or timed out" }
    remediation_kill_switch         = { threshold = 1, description = "The remediation kill switch of a tenant was turned on or off" }
  }
}

resource "aws_cloudwatch_log_metric_filter" "alarm" {
  for_each       = local.log_alarms
  name           = "${local.name}-${each.key}"
  log_group_name = aws_cloudwatch_log_group.app.name
  pattern        = "{ $.alarm = \"${each.key}\" }"

  metric_transformation {
    name          = each.key
    namespace     = "CostTelemetry/${local.name}"
    value         = "1"
    default_value = "0"
  }
}

resource "aws_cloudwatch_metric_alarm" "log" {
  for_each            = local.log_alarms
  alarm_name          = "${local.name}-${each.key}"
  alarm_description   = each.value.description
  namespace           = "CostTelemetry/${local.name}"
  metric_name         = each.key
  statistic           = "Sum"
  period              = 300
  evaluation_periods  = 1
  threshold           = each.value.threshold
  comparison_operator = "GreaterThanOrEqualToThreshold"
  treat_missing_data  = "notBreaching"
  alarm_actions       = [aws_sns_topic.alarms.arn]

  depends_on = [aws_cloudwatch_log_metric_filter.alarm]
}

locals {
  lb_dimension = { LoadBalancer = aws_lb.this.arn_suffix }
  metric_alarms = {
    api_5xx = {
      namespace   = "AWS/ApplicationELB", metric = "HTTPCode_Target_5XX_Count", statistic = "Sum", threshold = 10,
      dimensions  = local.lb_dimension, comparison = "GreaterThanOrEqualToThreshold",
      description = "API returns server errors"
    }
    api_unhealthy = {
      namespace   = "AWS/ApplicationELB", metric = "UnHealthyHostCount", statistic = "Maximum", threshold = 1,
      dimensions  = { LoadBalancer = aws_lb.this.arn_suffix, TargetGroup = aws_lb_target_group.api.arn_suffix },
      comparison  = "GreaterThanOrEqualToThreshold",
      description = "An API task fails its readiness check"
    }
    db_cpu = {
      namespace   = "AWS/RDS", metric = "CPUUtilization", statistic = "Average", threshold = 80,
      dimensions  = { DBInstanceIdentifier = aws_db_instance.this.identifier }, comparison = "GreaterThanOrEqualToThreshold",
      description = "Database CPU above 80%"
    }
    db_storage = {
      namespace   = "AWS/RDS", metric = "FreeStorageSpace", statistic = "Minimum", threshold = 10 * 1024 * 1024 * 1024,
      dimensions  = { DBInstanceIdentifier = aws_db_instance.this.identifier }, comparison = "LessThanThreshold",
      description = "Less than 10 GiB of database storage left"
    }
    pipeline_failed = {
      namespace   = "AWS/States", metric = "ExecutionsFailed", statistic = "Sum", threshold = 1,
      dimensions  = { StateMachineArn = aws_sfn_state_machine.pipeline.arn }, comparison = "GreaterThanOrEqualToThreshold",
      description = "An ingest pipeline run failed"
    }
    waf_blocked = {
      namespace   = "AWS/WAFV2", metric = "BlockedRequests", statistic = "Sum", threshold = 500,
      dimensions  = { WebACL = aws_wafv2_web_acl.this.name, Region = local.region, Rule = "ALL" },
      comparison  = "GreaterThanOrEqualToThreshold",
      description = "WAF blocks many requests"
    }
  }
}

resource "aws_cloudwatch_metric_alarm" "metric" {
  for_each            = local.metric_alarms
  alarm_name          = "${local.name}-${each.key}"
  alarm_description   = each.value.description
  namespace           = each.value.namespace
  metric_name         = each.value.metric
  dimensions          = each.value.dimensions
  statistic           = each.value.statistic
  period              = 300
  evaluation_periods  = 2
  threshold           = each.value.threshold
  comparison_operator = each.value.comparison
  treat_missing_data  = "notBreaching"
  alarm_actions       = [aws_sns_topic.alarms.arn]
  ok_actions          = [aws_sns_topic.alarms.arn]
}

resource "aws_cloudwatch_dashboard" "this" {
  dashboard_name = local.name
  dashboard_body = jsonencode({
    widgets = [
      {
        type = "metric", x = 0, y = 0, width = 12, height = 6
        properties = {
          title = "API requests and errors", region = local.region, stat = "Sum", period = 300
          metrics = [
            ["AWS/ApplicationELB", "RequestCount", "LoadBalancer", aws_lb.this.arn_suffix],
            [".", "HTTPCode_Target_5XX_Count", ".", "."],
            [".", "HTTPCode_Target_4XX_Count", ".", "."],
          ]
        }
      },
      {
        type = "metric", x = 12, y = 0, width = 12, height = 6
        properties = {
          title   = "API latency (p95)", region = local.region, stat = "p95", period = 300
          metrics = [["AWS/ApplicationELB", "TargetResponseTime", "LoadBalancer", aws_lb.this.arn_suffix]]
        }
      },
      {
        type = "metric", x = 0, y = 6, width = 12, height = 6
        properties = {
          title = "Database", region = local.region, stat = "Average", period = 300
          metrics = [
            ["AWS/RDS", "CPUUtilization", "DBInstanceIdentifier", aws_db_instance.this.identifier],
            [".", "DatabaseConnections", ".", "."],
          ]
        }
      },
      {
        type = "metric", x = 12, y = 6, width = 12, height = 6
        properties = {
          title = "Pipeline runs", region = local.region, stat = "Sum", period = 3600
          metrics = [
            ["AWS/States", "ExecutionsSucceeded", "StateMachineArn", aws_sfn_state_machine.pipeline.arn],
            [".", "ExecutionsFailed", ".", "."],
          ]
        }
      },
      {
        type = "metric", x = 0, y = 12, width = 24, height = 6
        properties = {
          title   = "Security events", region = local.region, stat = "Sum", period = 300
          metrics = [for k in keys(local.log_alarms) : ["CostTelemetry/${local.name}", k]]
        }
      },
    ]
  })
}
