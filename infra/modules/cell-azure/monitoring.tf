# Alerts on the Log Analytics workspace that Container Apps writes to, and
# on database metrics. They mirror the AWS cell's alarms where Azure has an
# equivalent signal.

resource "azurerm_monitor_action_group" "this" {
  name                = "ag-${local.name}"
  resource_group_name = azurerm_resource_group.this.name
  short_name          = substr(replace(local.name, "-", ""), 0, 12)
  tags                = local.tags

  dynamic "email_receiver" {
    for_each = toset(var.alarm_emails)
    content {
      name                    = "email-${index(var.alarm_emails, email_receiver.value)}"
      email_address           = email_receiver.value
      use_common_alert_schema = true
    }
  }
}

locals {
  # Kusto queries over the console logs of the cell's apps and jobs.
  log_alerts = {
    errors = {
      description = "Error logs from the API, worker or jobs"
      severity    = 2
      query       = <<-KQL
        ContainerAppConsoleLogs_CL
        | where Log_s has '"level":"ERROR"'
        | summarize count() by bin(TimeGenerated, 5m)
      KQL
      threshold   = 0
    }
    breakglass = {
      description = "Break-glass credentials were issued, used or revoked"
      severity    = 1
      query       = <<-KQL
        ContainerAppConsoleLogs_CL
        | where Log_s has '"alarm":"breakglass_used"'
        | summarize count() by bin(TimeGenerated, 5m)
      KQL
      threshold   = 0
    }
    job_failed = {
      description = "A pipeline, migrate or bootstrap job execution failed"
      severity    = 2
      query       = <<-KQL
        ContainerAppSystemLogs_CL
        | where Reason_s in ('BackOff', 'Failed') or Log_s has 'failed'
        | where JobName_s != ''
        | summarize count() by bin(TimeGenerated, 5m)
      KQL
      threshold   = 0
    }
  }
}

resource "azurerm_monitor_scheduled_query_rules_alert_v2" "this" {
  for_each             = local.log_alerts
  name                 = "${local.name}-${each.key}"
  location             = azurerm_resource_group.this.location
  resource_group_name  = azurerm_resource_group.this.name
  description          = each.value.description
  severity             = each.value.severity
  scopes               = [azurerm_log_analytics_workspace.this.id]
  evaluation_frequency = "PT5M"
  window_duration      = "PT5M"
  tags                 = local.tags

  criteria {
    query                   = each.value.query
    time_aggregation_method = "Count"
    operator                = "GreaterThan"
    threshold               = each.value.threshold

    failing_periods {
      minimum_failing_periods_to_trigger_alert = 1
      number_of_evaluation_periods             = 1
    }
  }

  action {
    action_groups = [azurerm_monitor_action_group.this.id]
  }
}

resource "azurerm_monitor_metric_alert" "postgres" {
  for_each = {
    cpu     = { metric = "cpu_percent", threshold = 80, description = "Database CPU above 80%" }
    storage = { metric = "storage_percent", threshold = 80, description = "Database storage above 80%" }
  }
  name                = "${local.name}-db-${each.key}"
  resource_group_name = azurerm_resource_group.this.name
  scopes              = [azurerm_postgresql_flexible_server.this.id]
  description         = each.value.description
  severity            = 2
  frequency           = "PT5M"
  window_size         = "PT15M"
  tags                = local.tags

  criteria {
    metric_namespace = "Microsoft.DBforPostgreSQL/flexibleServers"
    metric_name      = each.value.metric
    aggregation      = "Average"
    operator         = "GreaterThan"
    threshold        = each.value.threshold
  }

  action {
    action_group_id = azurerm_monitor_action_group.this.id
  }
}
