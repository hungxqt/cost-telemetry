# Container Apps: the API and worker run as apps; the pipeline, migrations
# and database bootstrap run as jobs. The worker starts the ingest job
# without overrides; the job drains the pipeline.execute queue (ADR-0015).

resource "azurerm_container_app_environment" "this" {
  name                           = "cae-${local.name}"
  location                       = azurerm_resource_group.this.location
  resource_group_name            = azurerm_resource_group.this.name
  log_analytics_workspace_id     = azurerm_log_analytics_workspace.this.id
  infrastructure_subnet_id       = azurerm_subnet.apps.id
  internal_load_balancer_enabled = var.ingress == "internal"
  zone_redundancy_enabled        = local.strict
  tags                           = local.tags

  workload_profile {
    name                  = "Consumption"
    workload_profile_type = "Consumption"
  }
}

locals {
  db_host = azurerm_postgresql_flexible_server.this.fqdn
  db_url  = { for k, v in local.db_logins : k => "postgres://${v}@${local.db_host}:5432/ct?sslmode=verify-full" }

  # Set only when the mode is not off, so that an unset variable means off.
  remediation_env = var.remediation_mode == "off" ? {} : { CT_REMEDIATION_MODE = var.remediation_mode }
  common_env = {
    for k in local.roles : k => merge({
      CT_ENVIRONMENT     = var.environment
      CT_LOG_FORMAT      = "json"
      CT_CLOUD           = "azure"
      CT_CELL_DEDICATED  = "true"
      CT_AZURE_TENANT_ID = local.tenant_id
      CT_AZURE_CLIENT_ID = azurerm_user_assigned_identity.this[k].client_id
    }, local.remediation_env)
  }
  app_db_env = {
    for k, url in local.db_url : k => { CT_DATABASE_URL = url, CT_DATABASE_AUTH = "entra" }
  }

  smtp_password_ref = var.notifications.smtp_password_secret == "" ? "" : "azure-kv:${azurerm_key_vault.this.vault_uri}secrets/${var.notifications.smtp_password_secret}"
  notify_env = merge(
    { CT_NOTIFY_EMAIL_TRANSPORT = var.notifications.email_transport, CT_NOTIFY_WEBHOOK_HOSTS = join(",", var.notifications.webhook_hosts) },
    var.notifications.email_transport == "none" ? {} : { CT_NOTIFY_EMAIL_FROM = var.notifications.email_from },
  )
  worker_notify_env = merge(local.notify_env,
    var.notifications.email_transport != "smtp" ? {} : {
      CT_NOTIFY_SMTP_ADDR         = var.notifications.smtp_address
      CT_NOTIFY_SMTP_USERNAME     = var.notifications.smtp_username
      CT_NOTIFY_SMTP_PASSWORD_REF = local.smtp_password_ref
    },
    { CT_PUBLIC_URL = "https://${var.domain_name}" },
  )

  ingest_env = merge(local.common_env["ingest"], local.app_db_env["ingest"], {
    CT_LAKE_URI            = "azblob://${azurerm_storage_account.this.name}/lake"
    CT_INGEST_WORK_DIR     = "/work"
    CT_DUCKDB_MEMORY_LIMIT = var.duckdb_memory_limit
    CT_DUCKDB_THREADS      = tostring(max(1, floor(var.task_sizes.ingest.cpu)))
  })

  apps = {
    api = {
      env = merge(local.common_env["api"], local.app_db_env["api"], {
        CT_AUTH_MODE           = "oidc"
        CT_AUTH_REDIRECT_URL   = "https://${var.domain_name}/api/v1/auth/callback"
        CT_AUTH_DEFAULT_TENANT = var.default_tenant
        CT_AUTH_BREAKGLASS     = tostring(var.breakglass_enabled)
      }, local.notify_env)
      command  = ["/usr/local/bin/api"]
      size     = var.task_sizes.api
      replicas = { min = var.api_min_replicas, max = max(var.api_min_replicas, 4) }
    }
    worker = {
      env = merge(local.common_env["worker"], local.app_db_env["worker"], {
        CT_PIPELINE_STARTER  = "containerapps"
        CT_PIPELINE_JOB_ID   = "${azurerm_resource_group.this.id}/providers/Microsoft.App/jobs/${local.name}-ingest"
        CT_AUDIT_ARCHIVE_URI = "azblob://${azurerm_storage_account.this.name}/audit"
      }, local.worker_notify_env)
      command  = ["/usr/local/bin/worker"]
      size     = var.task_sizes.worker
      replicas = { min = 1, max = 1 }
    }
  }

  jobs = merge({
    ingest = {
      identity = "ingest", image = var.ingest_image, size = var.task_sizes.ingest, env = local.ingest_env,
      command  = ["/usr/local/bin/ingest", "work", "-drain"], cron = "", timeout = var.ingest_timeout_seconds
    }
    # Runs queued runs whose start request failed.
    drain = {
      identity = "ingest", image = var.ingest_image, size = var.task_sizes.ingest, env = local.ingest_env,
      command  = ["/usr/local/bin/ingest", "work", "-drain"], cron = var.drain_cron, timeout = var.ingest_timeout_seconds
    }
    migrate = {
      identity = "migrate", image = var.backend_image, size = var.task_sizes.migrate, cron = "", timeout = 1800,
      command  = ["/usr/local/bin/migrate", "up"]
      env = merge(local.common_env["migrate"], {
        CT_MIGRATION_DATABASE_URL  = "postgres://ct_owner@${local.db_host}:5432/ct?sslmode=verify-full"
        CT_MIGRATION_DATABASE_AUTH = "entra"
      })
    }
    bootstrap = {
      identity = "bootstrap", image = var.backend_image, size = var.task_sizes.migrate, cron = "", timeout = 900,
      command = ["/usr/local/bin/migrate", "bootstrap-roles",
        "-entra-owner", azurerm_user_assigned_identity.this["migrate"].principal_id,
        "-entra-logins", join(",", [for k, role in local.db_logins : "${role}=${azurerm_user_assigned_identity.this[k].principal_id}"]),
      "-database", "ct"]
      env = merge(local.common_env["bootstrap"], {
        CT_BOOTSTRAP_DATABASE_URL  = "postgres://${azurerm_user_assigned_identity.this["bootstrap"].name}@${local.db_host}:5432/postgres?sslmode=verify-full"
        CT_BOOTSTRAP_DATABASE_AUTH = "entra"
      })
    }
    # Job names have at most 32 characters, so a scheduled run is named by a
    # hash of its tenant ID.
    }, { for t in var.scheduled_tenants : "run-${substr(md5(t), 0, 6)}" => {
      identity = "ingest", image = var.ingest_image, size = var.task_sizes.ingest, env = local.ingest_env,
      command  = ["/usr/local/bin/ingest", "run", "-tenant", t, "-trigger", "schedule"], cron = var.run_cron, timeout = var.ingest_timeout_seconds
  } })
}

resource "azurerm_container_app" "this" {
  for_each                     = local.apps
  name                         = "${local.name}-${each.key}"
  container_app_environment_id = azurerm_container_app_environment.this.id
  resource_group_name          = azurerm_resource_group.this.name
  revision_mode                = "Single"
  workload_profile_name        = "Consumption"
  tags                         = local.tags

  identity {
    type         = "UserAssigned"
    identity_ids = [azurerm_user_assigned_identity.this[each.key].id]
  }

  registry {
    server   = var.registry_server
    identity = azurerm_user_assigned_identity.this[each.key].id
  }

  dynamic "ingress" {
    for_each = each.key == "api" ? [1] : []
    content {
      external_enabled           = true
      target_port                = 8080
      transport                  = "http"
      allow_insecure_connections = false

      traffic_weight {
        latest_revision = true
        percentage      = 100
      }

      dynamic "ip_security_restriction" {
        for_each = var.ingress == "external" ? var.allowed_ingress_cidrs : []
        content {
          name             = "allow-${replace(replace(ip_security_restriction.value, ".", "-"), "/", "-")}"
          action           = "Allow"
          ip_address_range = ip_security_restriction.value
        }
      }
    }
  }

  template {
    min_replicas = each.value.replicas.min
    max_replicas = each.value.replicas.max

    container {
      name    = each.key
      image   = var.backend_image
      command = each.value.command
      cpu     = each.value.size.cpu
      memory  = each.value.size.memory

      dynamic "env" {
        for_each = each.value.env
        content {
          name  = env.key
          value = env.value
        }
      }

      dynamic "readiness_probe" {
        for_each = each.key == "api" ? [1] : []
        content {
          transport = "HTTP"
          path      = "/readyz"
          port      = 8080
        }
      }

      dynamic "liveness_probe" {
        for_each = each.key == "api" ? [1] : []
        content {
          transport = "HTTP"
          path      = "/healthz"
          port      = 8080
        }
      }
    }
  }

  depends_on = [azurerm_role_assignment.pull]
}

resource "azurerm_container_app_job" "this" {
  for_each                     = local.jobs
  name                         = "${local.name}-${each.key}"
  location                     = azurerm_resource_group.this.location
  resource_group_name          = azurerm_resource_group.this.name
  container_app_environment_id = azurerm_container_app_environment.this.id
  workload_profile_name        = "Consumption"
  replica_timeout_in_seconds   = each.value.timeout
  replica_retry_limit          = 0
  tags                         = local.tags

  dynamic "manual_trigger_config" {
    for_each = each.value.cron == "" ? [1] : []
    content {
      parallelism              = 1
      replica_completion_count = 1
    }
  }

  dynamic "schedule_trigger_config" {
    for_each = each.value.cron == "" ? [] : [1]
    content {
      cron_expression          = each.value.cron
      parallelism              = 1
      replica_completion_count = 1
    }
  }

  identity {
    type         = "UserAssigned"
    identity_ids = [azurerm_user_assigned_identity.this[each.value.identity].id]
  }

  registry {
    server   = var.registry_server
    identity = azurerm_user_assigned_identity.this[each.value.identity].id
  }

  template {
    container {
      name    = each.key
      image   = each.value.image
      command = each.value.command
      cpu     = each.value.size.cpu
      memory  = each.value.size.memory

      dynamic "env" {
        for_each = each.value.env
        content {
          name  = env.key
          value = env.value
        }
      }

      dynamic "volume_mounts" {
        for_each = each.value.identity == "ingest" ? [1] : []
        content {
          name = "work"
          path = "/work"
        }
      }
    }

    dynamic "volume" {
      for_each = each.value.identity == "ingest" ? [1] : []
      content {
        name         = "work"
        storage_type = "EmptyDir"
      }
    }
  }

  depends_on = [azurerm_role_assignment.pull]
}
