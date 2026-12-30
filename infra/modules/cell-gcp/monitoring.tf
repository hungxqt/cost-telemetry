# Alerts from log-based metrics of the cell's Cloud Run resources, the
# built-in job execution metric and Cloud SQL metrics. They mirror the AWS
# cell's alarms where GCP has an equivalent signal.

resource "google_monitoring_notification_channel" "email" {
  for_each     = toset(var.alarm_emails)
  project      = var.project_id
  display_name = "${local.name} ${each.value}"
  type         = "email"
  labels       = { email_address = each.value }
}

locals {
  # Log entries of this cell's service, worker pool and jobs.
  run_resources = "resource.labels.service_name=~\"^${local.name}-\" OR resource.labels.job_name=~\"^${local.name}-\" OR resource.labels.worker_pool_name=~\"^${local.name}-\""
  log_metrics = {
    errors     = { filter = "(${local.run_resources}) AND jsonPayload.level=\"ERROR\"", description = "Error logs from the API, worker or jobs" }
    breakglass = { filter = "(${local.run_resources}) AND jsonPayload.alarm=\"breakglass_used\"", description = "Break-glass credentials were issued, used or revoked" }
  }
  channels = [for c in google_monitoring_notification_channel.email : c.id]
}

resource "google_logging_metric" "this" {
  for_each    = local.log_metrics
  project     = var.project_id
  name        = "${local.name}-${each.key}"
  description = each.value.description
  filter      = each.value.filter

  metric_descriptor {
    metric_kind = "DELTA"
    value_type  = "INT64"
  }
}

resource "google_monitoring_alert_policy" "logs" {
  for_each              = local.log_metrics
  project               = var.project_id
  display_name          = "${local.name} ${each.key}"
  combiner              = "OR"
  notification_channels = local.channels

  conditions {
    display_name = each.value.description
    condition_threshold {
      filter          = "metric.type=\"logging.googleapis.com/user/${google_logging_metric.this[each.key].name}\""
      comparison      = "COMPARISON_GT"
      threshold_value = 0
      duration        = "0s"
      aggregations {
        alignment_period   = "300s"
        per_series_aligner = "ALIGN_SUM"
      }
    }
  }
}

resource "google_monitoring_alert_policy" "metrics" {
  for_each = {
    job_failed = { filter = "metric.type=\"run.googleapis.com/job/completed_execution_count\" AND metric.labels.result=\"failed\" AND resource.type=\"cloud_run_job\" AND resource.labels.job_name=starts_with(\"${local.name}-\")", threshold = 0, aligner = "ALIGN_SUM", description = "A pipeline, migrate or bootstrap job execution failed" }
    db_cpu     = { filter = "metric.type=\"cloudsql.googleapis.com/database/cpu/utilization\" AND resource.type=\"cloudsql_database\" AND resource.labels.database_id=\"${var.project_id}:${google_sql_database_instance.this.name}\"", threshold = 0.8, aligner = "ALIGN_MEAN", description = "Database CPU above 80%" }
    db_disk    = { filter = "metric.type=\"cloudsql.googleapis.com/database/disk/utilization\" AND resource.type=\"cloudsql_database\" AND resource.labels.database_id=\"${var.project_id}:${google_sql_database_instance.this.name}\"", threshold = 0.8, aligner = "ALIGN_MEAN", description = "Database disk above 80%" }
  }
  project               = var.project_id
  display_name          = "${local.name} ${each.key}"
  combiner              = "OR"
  notification_channels = local.channels

  conditions {
    display_name = each.value.description
    condition_threshold {
      filter          = each.value.filter
      comparison      = "COMPARISON_GT"
      threshold_value = each.value.threshold
      duration        = "0s"
      aggregations {
        alignment_period   = "300s"
        per_series_aligner = each.value.aligner
      }
    }
  }
}
