# One service account per role. Permissions follow the AWS task roles of
# infra/modules/cell (ADR-0008, ADR-0016).
#
#   api        read OIDC client secrets; Cloud SQL login (ct_app_rw)
#   worker     create audit objects; read the SMTP secret; run the ingest
#              job without overrides (roles/run.invoker has run.jobs.run but
#              not run.jobs.runWithOverrides); Cloud SQL login (ct_app_rw)
#   ingest     read and write the lake; Cloud SQL login (ct_app_rw)
#   migrate    add break-glass secret versions; Cloud SQL login (ct_owner)
#   bootstrap  Cloud SQL login in cloudsqlsuperuser; grants the group roles
#   scheduler  run the drain and scheduled jobs

locals {
  roles = toset(["api", "worker", "ingest", "migrate", "bootstrap"])
}

resource "google_service_account" "this" {
  for_each     = local.roles
  project      = var.project_id
  account_id   = "${local.name}-${each.key}"
  display_name = "Cost Telemetry ${local.name} ${each.key}"
}

resource "google_service_account" "scheduler" {
  project      = var.project_id
  account_id   = "${local.name}-scheduler"
  display_name = "Cost Telemetry ${local.name} scheduler"
}

# Connect to Cloud SQL and log in with IAM database authentication.
resource "google_project_iam_member" "sql" {
  for_each = { for p in setproduct(tolist(local.roles), ["roles/cloudsql.client", "roles/cloudsql.instanceUser"]) : "${p[0]}-${p[1]}" => { role = p[1], sa = p[0] } }
  project  = var.project_id
  role     = each.value.role
  member   = google_service_account.this[each.value.sa].member
}

resource "google_storage_bucket_iam_member" "ingest_lake" {
  bucket = google_storage_bucket.lake.name
  role   = "roles/storage.objectAdmin"
  member = google_service_account.this["ingest"].member
}

# Create only: the worker cannot replace or delete audit objects, and the
# retention policy would refuse it anyway.
resource "google_storage_bucket_iam_member" "worker_audit" {
  bucket = google_storage_bucket.audit.name
  role   = "roles/storage.objectCreator"
  member = google_service_account.this["worker"].member
}

resource "google_cloud_run_v2_job_iam_member" "worker_ingest" {
  project  = var.project_id
  location = var.region
  name     = google_cloud_run_v2_job.this["ingest"].name
  role     = "roles/run.invoker"
  member   = google_service_account.this["worker"].member
}

resource "google_cloud_run_v2_job_iam_member" "scheduler" {
  for_each = local.scheduled_jobs
  project  = var.project_id
  location = var.region
  name     = google_cloud_run_v2_job.this[each.key].name
  role     = "roles/run.invoker"
  member   = google_service_account.scheduler.member
}
