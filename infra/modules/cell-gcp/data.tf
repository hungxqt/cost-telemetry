# --- Cloud SQL for PostgreSQL 18: private IP, encrypted connections only, IAM
# database authentication. Every service account is an IAM login; the
# bootstrap login is in cloudsqlsuperuser and grants the group roles
# (migrate bootstrap-roles -iam-owner-logins ... -iam-app-logins ...).

resource "google_sql_database_instance" "this" {
  project             = var.project_id
  name                = "psql-${local.name}"
  region              = var.region
  database_version    = "POSTGRES_18"
  deletion_protection = !var.allow_destroy

  settings {
    tier                        = var.db_tier
    edition                     = "ENTERPRISE"
    availability_type           = var.db_high_availability ? "REGIONAL" : "ZONAL"
    disk_type                   = "PD_SSD"
    disk_size                   = var.db_disk_gib
    disk_autoresize             = true
    deletion_protection_enabled = !var.allow_destroy
    user_labels                 = local.labels

    ip_configuration {
      ipv4_enabled    = false
      private_network = google_compute_network.this.id
      ssl_mode        = "ENCRYPTED_ONLY"
      # A CA per instance: verifying it identifies the instance (TLS_CA=pem).
      server_ca_mode = "GOOGLE_MANAGED_INTERNAL_CA"
    }

    backup_configuration {
      enabled                        = true
      point_in_time_recovery_enabled = true
      start_time                     = "18:00"
      backup_retention_settings {
        retained_backups = var.db_backup_retention
      }
    }

    database_flags {
      name  = "cloudsql.iam_authentication"
      value = "on"
    }

    insights_config {
      query_insights_enabled = true
    }
  }

  depends_on = [google_service_networking_connection.this]
}

resource "google_sql_database" "ct" {
  project  = var.project_id
  name     = "ct"
  instance = google_sql_database_instance.this.name
}

locals {
  # Cloud SQL logins of service accounts drop the .gserviceaccount.com suffix
  # of <account_id>@<project>.iam.gserviceaccount.com; built from inputs so
  # that they are known at plan time.
  db_logins = { for k, sa in google_service_account.this : k => "${sa.account_id}@${sa.project}.iam" }
}

resource "google_sql_user" "this" {
  for_each = google_service_account.this
  project  = var.project_id
  instance = google_sql_database_instance.this.name
  name     = local.db_logins[each.key]
  type     = "CLOUD_IAM_SERVICE_ACCOUNT"
  # Only the bootstrap login administers roles; the others get theirs from it.
  database_roles = each.key == "bootstrap" ? ["cloudsqlsuperuser"] : null
  # Logins that hold granted roles cannot be deleted through the API.
  deletion_policy = var.allow_destroy ? "DELETE" : "ABANDON"
}

# --- Cloud Storage: the lake and the audit archive. Uniform access, no
# public access, and a retention policy on the audit bucket that is locked
# outside dev.

resource "google_storage_bucket" "lake" {
  project                     = var.project_id
  name                        = "${local.name}-lake-${data.google_project.this.number}"
  location                    = var.region
  uniform_bucket_level_access = true
  public_access_prevention    = "enforced"
  force_destroy               = var.allow_destroy
  labels                      = local.labels

  soft_delete_policy {
    retention_duration_seconds = 604800
  }
}

resource "google_storage_bucket" "audit" {
  project                     = var.project_id
  name                        = "${local.name}-audit-${data.google_project.this.number}"
  location                    = var.region
  uniform_bucket_level_access = true
  public_access_prevention    = "enforced"
  force_destroy               = var.allow_destroy
  labels                      = local.labels

  retention_policy {
    retention_period = tostring(var.audit_retention_days * 86400)
    is_locked        = local.strict
  }
}

# --- Secret Manager: the break-glass secret (written by migrate), the SMTP
# password and OIDC client secrets (values added by the operator).

locals {
  secrets = merge(
    { breakglass = { reader = "", writer = "migrate" } },
    var.notifications.smtp_password_secret == "" ? {} : { (var.notifications.smtp_password_secret) = { reader = "worker", writer = "" } },
    { for s in var.sso_client_secrets : s => { reader = "api", writer = "" } },
  )
}

resource "google_secret_manager_secret" "this" {
  for_each  = local.secrets
  project   = var.project_id
  secret_id = each.key == "breakglass" ? "${local.name}-breakglass" : each.key
  labels    = local.labels

  replication {
    user_managed {
      replicas {
        location = var.region
      }
    }
  }

  depends_on = [google_project_service.this]
}

resource "google_secret_manager_secret_iam_member" "reader" {
  for_each  = { for k, v in local.secrets : k => v if v.reader != "" }
  project   = var.project_id
  secret_id = google_secret_manager_secret.this[each.key].secret_id
  role      = "roles/secretmanager.secretAccessor"
  member    = google_service_account.this[each.value.reader].member
}

resource "google_secret_manager_secret_iam_member" "writer" {
  for_each  = { for k, v in local.secrets : k => v if v.writer != "" }
  project   = var.project_id
  secret_id = google_secret_manager_secret.this[each.key].secret_id
  role      = "roles/secretmanager.secretVersionAdder"
  member    = google_service_account.this[each.value.writer].member
}
