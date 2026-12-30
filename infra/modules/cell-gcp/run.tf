# Cloud Run: the API as a service reachable only through load balancers, the
# worker as a worker pool, the pipeline, migrations and bootstrap as jobs.
# The worker runs the ingest job without overrides; the job drains the
# pipeline.execute queue (ADR-0016). Cloud Scheduler runs the drain and the
# per-tenant schedules the same way.

data "google_sql_ca_certs" "this" {
  project  = var.project_id
  instance = google_sql_database_instance.this.name
}

locals {
  db_host = google_sql_database_instance.this.private_ip_address
  # Every CA of the instance, current and upcoming, so that a server CA
  # rotation does not break connections (docs/runbooks/gcp-cell.md).
  db_ca  = join("", [for c in data.google_sql_ca_certs.this.certs : c.cert])
  db_url = { for k in ["api", "worker", "ingest"] : k => "postgres://${urlencode(local.db_logins[k])}@${local.db_host}:5432/ct?sslmode=require" }

  # CT_REMEDIATION_MODE is set only when the mode is not off.
  common_env = merge({
    CT_ENVIRONMENT    = var.environment
    CT_LOG_FORMAT     = "json"
    CT_CLOUD          = "gcp"
    CT_CELL_DEDICATED = "true"
  }, var.remediation_mode == "off" ? {} : { CT_REMEDIATION_MODE = var.remediation_mode })
  db_tls = { CT_DATABASE_TLS_CA = "pem", CT_DATABASE_TLS_CA_PEM = local.db_ca }
  app_db_env = {
    for k, url in local.db_url : k => merge({ CT_DATABASE_URL = url, CT_DATABASE_AUTH = "cloudsql_iam" }, local.db_tls)
  }

  smtp_password_ref = var.notifications.smtp_password_secret == "" ? "" : "gcp-sm:projects/${var.project_id}/secrets/${var.notifications.smtp_password_secret}/versions/latest"
  notify_env = merge(
    { CT_NOTIFY_EMAIL_TRANSPORT = var.notifications.email_transport, CT_NOTIFY_WEBHOOK_HOSTS = join(",", var.notifications.webhook_hosts) },
    var.notifications.email_transport == "none" ? {} : { CT_NOTIFY_EMAIL_FROM = var.notifications.email_from },
  )

  ingest_job_name = "${local.name}-ingest"
  ingest_env = merge(local.common_env, local.app_db_env["ingest"], {
    CT_LAKE_URI            = "gs://${google_storage_bucket.lake.name}"
    CT_INGEST_WORK_DIR     = "/work"
    CT_DUCKDB_MEMORY_LIMIT = var.duckdb_memory_limit
    CT_DUCKDB_THREADS      = var.task_sizes.ingest.cpu
  })

  api_env = merge(local.common_env, local.app_db_env["api"], {
    CT_AUTH_MODE           = "oidc"
    CT_AUTH_REDIRECT_URL   = "https://${var.domain_name}/api/v1/auth/callback"
    CT_AUTH_DEFAULT_TENANT = var.default_tenant
    CT_AUTH_BREAKGLASS     = tostring(var.breakglass_enabled)
  }, local.notify_env)

  worker_env = merge(local.common_env, local.app_db_env["worker"], {
    CT_PIPELINE_STARTER  = "cloudrun"
    CT_PIPELINE_JOB_ID   = "projects/${var.project_id}/locations/${var.region}/jobs/${local.ingest_job_name}"
    CT_AUDIT_ARCHIVE_URI = "gs://${google_storage_bucket.audit.name}"
    CT_PUBLIC_URL        = "https://${var.domain_name}"
    }, local.notify_env, var.notifications.email_transport != "smtp" ? {} : {
    CT_NOTIFY_SMTP_ADDR         = var.notifications.smtp_address
    CT_NOTIFY_SMTP_USERNAME     = var.notifications.smtp_username
    CT_NOTIFY_SMTP_PASSWORD_REF = local.smtp_password_ref
  })

  jobs = merge({
    ingest = {
      sa      = "ingest", image = var.ingest_image, size = var.task_sizes.ingest, env = local.ingest_env, work = true,
      command = ["/usr/local/bin/ingest"], args = ["work", "-drain"], timeout = var.ingest_timeout_seconds, schedule = ""
    }
    # Runs queued runs whose start request failed.
    drain = {
      sa      = "ingest", image = var.ingest_image, size = var.task_sizes.ingest, env = local.ingest_env, work = true,
      command = ["/usr/local/bin/ingest"], args = ["work", "-drain"], timeout = var.ingest_timeout_seconds, schedule = var.drain_schedule
    }
    migrate = {
      sa      = "migrate", image = var.backend_image, size = var.task_sizes.migrate, work = false, timeout = 1800, schedule = "",
      command = ["/usr/local/bin/migrate"], args = ["up"]
      env = merge(local.common_env, {
        CT_MIGRATION_DATABASE_URL    = "postgres://${urlencode(local.db_logins["migrate"])}@${local.db_host}:5432/ct?sslmode=require"
        CT_MIGRATION_DATABASE_AUTH   = "cloudsql_iam"
        CT_MIGRATION_DATABASE_ROLE   = "ct_owner"
        CT_MIGRATION_DATABASE_TLS_CA = "pem", CT_MIGRATION_DATABASE_TLS_CA_PEM = local.db_ca
      })
    }
    bootstrap = {
      sa      = "bootstrap", image = var.backend_image, size = var.task_sizes.migrate, work = false, timeout = 900, schedule = "",
      command = ["/usr/local/bin/migrate"]
      args = ["bootstrap-roles", "-iam-owner-logins", local.db_logins["migrate"],
      "-iam-app-logins", join(",", [for k in ["api", "worker", "ingest"] : local.db_logins[k]])]
      env = merge(local.common_env, {
        CT_BOOTSTRAP_DATABASE_URL    = "postgres://${urlencode(local.db_logins["bootstrap"])}@${local.db_host}:5432/ct?sslmode=require"
        CT_BOOTSTRAP_DATABASE_AUTH   = "cloudsql_iam"
        CT_BOOTSTRAP_DATABASE_TLS_CA = "pem", CT_BOOTSTRAP_DATABASE_TLS_CA_PEM = local.db_ca
      })
    }
    # Job names are short; a scheduled run is named by a hash of its tenant ID.
    }, { for t in var.scheduled_tenants : "run-${substr(md5(t), 0, 6)}" => {
      sa      = "ingest", image = var.ingest_image, size = var.task_sizes.ingest, env = local.ingest_env, work = true,
      command = ["/usr/local/bin/ingest"], args = ["run", "-tenant", t, "-trigger", "schedule"], timeout = var.ingest_timeout_seconds, schedule = var.run_schedule
  } })
  scheduled_jobs = { for k, j in local.jobs : k => j if j.schedule != "" }
}

resource "google_cloud_run_v2_service" "api" {
  project             = var.project_id
  name                = "${local.name}-api"
  location            = var.region
  ingress             = "INGRESS_TRAFFIC_INTERNAL_LOAD_BALANCER"
  deletion_protection = !var.allow_destroy
  labels              = local.labels
  # Ingress is limited to load balancers, so the service is invoked without
  # the Cloud Run IAM check (no allUsers binding, which domain restricted
  # sharing refuses); Cloud Armor and the application's own authentication
  # apply.
  invoker_iam_disabled = true

  template {
    service_account = google_service_account.this["api"].email

    scaling {
      min_instance_count = var.api_min_instances
      max_instance_count = max(var.api_min_instances, 4)
    }

    vpc_access {
      egress = "PRIVATE_RANGES_ONLY"
      network_interfaces {
        network    = google_compute_network.this.id
        subnetwork = google_compute_subnetwork.this.id
      }
    }

    containers {
      image   = var.backend_image
      command = ["/usr/local/bin/api"]

      ports {
        container_port = 8080
      }

      resources {
        limits = { cpu = var.task_sizes.api.cpu, memory = var.task_sizes.api.memory }
      }

      dynamic "env" {
        for_each = local.api_env
        content {
          name  = env.key
          value = env.value
        }
      }

      # /readyz pings the database: the IAM login and the ct database exist
      # before the service (depends_on), so the first revision becomes ready
      # before bootstrap and migrate run. Direct VPC egress may take a minute
      # or more after start; the API retries its first connection for two
      # minutes, and the probe allows three.
      startup_probe {
        http_get {
          path = "/readyz"
        }
        period_seconds    = 5
        failure_threshold = 36
      }

      liveness_probe {
        http_get {
          path = "/healthz"
        }
      }
    }
  }

  depends_on = [google_project_service.this, google_project_iam_member.sql, google_sql_user.this, google_sql_database.ct]
}


resource "google_cloud_run_v2_worker_pool" "worker" {
  project             = var.project_id
  name                = "${local.name}-worker"
  location            = var.region
  deletion_protection = !var.allow_destroy
  labels              = local.labels

  scaling {
    manual_instance_count = 1
  }

  template {
    service_account = google_service_account.this["worker"].email

    vpc_access {
      egress = "PRIVATE_RANGES_ONLY"
      network_interfaces {
        network    = google_compute_network.this.id
        subnetwork = google_compute_subnetwork.this.id
      }
    }

    containers {
      image   = var.backend_image
      command = ["/usr/local/bin/worker"]

      resources {
        limits = { cpu = var.task_sizes.worker.cpu, memory = var.task_sizes.worker.memory }
      }

      dynamic "env" {
        for_each = local.worker_env
        content {
          name  = env.key
          value = env.value
        }
      }
    }
  }

  depends_on = [google_project_service.this, google_project_iam_member.sql, google_sql_user.this, google_sql_database.ct]
}

resource "google_cloud_run_v2_job" "this" {
  for_each            = local.jobs
  project             = var.project_id
  name                = "${local.name}-${each.key}"
  location            = var.region
  deletion_protection = !var.allow_destroy
  labels              = local.labels

  template {
    task_count  = 1
    parallelism = 1

    template {
      service_account = google_service_account.this[each.value.sa].email
      timeout         = "${each.value.timeout}s"
      max_retries     = 0

      vpc_access {
        egress = "PRIVATE_RANGES_ONLY"
        network_interfaces {
          network    = google_compute_network.this.id
          subnetwork = google_compute_subnetwork.this.id
        }
      }

      containers {
        image   = each.value.image
        command = each.value.command
        # Operators override args, never command, to run admin commands with the
        # migrate job (docs/runbooks/gcp-cell.md).
        args = each.value.args

        resources {
          limits = { cpu = each.value.size.cpu, memory = each.value.size.memory }
        }

        dynamic "env" {
          for_each = each.value.env
          content {
            name  = env.key
            value = env.value
          }
        }

        dynamic "volume_mounts" {
          for_each = each.value.work ? [1] : []
          content {
            name       = "work"
            mount_path = "/work"
          }
        }
      }

      dynamic "volumes" {
        for_each = each.value.work ? [1] : []
        content {
          name = "work"
          empty_dir {
            medium     = "MEMORY"
            size_limit = "${var.ingest_work_gib}Gi"
          }
        }
      }
    }
  }

  depends_on = [google_project_service.this, google_project_iam_member.sql, google_sql_user.this, google_sql_database.ct]
}

resource "google_cloud_scheduler_job" "this" {
  for_each  = local.scheduled_jobs
  project   = var.project_id
  region    = var.region
  name      = "${local.name}-${each.key}"
  schedule  = each.value.schedule
  time_zone = "Etc/UTC"

  http_target {
    http_method = "POST"
    uri         = "https://run.googleapis.com/v2/projects/${var.project_id}/locations/${var.region}/jobs/${google_cloud_run_v2_job.this[each.key].name}:run"
    body        = base64encode("{}")
    headers     = { "Content-Type" = "application/json" }

    oauth_token {
      service_account_email = google_service_account.scheduler.email
      scope                 = "https://www.googleapis.com/auth/cloud-platform"
    }
  }

  depends_on = [google_project_service.this]
}
