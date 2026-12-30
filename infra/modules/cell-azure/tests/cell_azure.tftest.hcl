# Plan-only tests with a mocked Azure provider: no credentials, no resources.
# Computed IDs are mocked at plan time so that environment variables and
# commands built from them can be checked.
mock_provider "azurerm" {
  override_during = plan

  mock_data "azurerm_client_config" {
    defaults = {
      tenant_id       = "66666666-7777-8888-9999-000000000000"
      subscription_id = "12345678-1234-1234-1234-123456789012"
      client_id       = "00000000-0000-0000-0000-000000000001"
      object_id       = "00000000-0000-0000-0000-000000000002"
    }
  }
  mock_resource "azurerm_resource_group" {
    defaults = { id = "/subscriptions/12345678-1234-1234-1234-123456789012/resourceGroups/rg-ct-a-dev" }
  }
  mock_resource "azurerm_user_assigned_identity" {
    defaults = {
      id           = "/subscriptions/12345678-1234-1234-1234-123456789012/resourceGroups/rg-ct-a-dev/providers/Microsoft.ManagedIdentity/userAssignedIdentities/id"
      client_id    = "11111111-2222-3333-4444-555555555555"
      principal_id = "0b1c2d3e-4f50-6172-8394-a5b6c7d8e9f0"
    }
  }
  mock_resource "azurerm_postgresql_flexible_server" {
    defaults = {
      id   = "/subscriptions/12345678-1234-1234-1234-123456789012/resourceGroups/rg-ct-a-dev/providers/Microsoft.DBforPostgreSQL/flexibleServers/psql"
      fqdn = "psql-ct-a-dev.postgres.database.azure.com"
    }
  }
  mock_resource "azurerm_key_vault" {
    defaults = {
      id        = "/subscriptions/12345678-1234-1234-1234-123456789012/resourceGroups/rg-ct-a-dev/providers/Microsoft.KeyVault/vaults/kv"
      vault_uri = "https://kvctadev123456.vault.azure.net/"
    }
  }
  mock_resource "azurerm_storage_account" {
    defaults = { id = "/subscriptions/12345678-1234-1234-1234-123456789012/resourceGroups/rg-ct-a-dev/providers/Microsoft.Storage/storageAccounts/sa" }
  }
  mock_resource "azurerm_storage_container" {
    defaults = { id = "/subscriptions/12345678-1234-1234-1234-123456789012/resourceGroups/rg-ct-a-dev/providers/Microsoft.Storage/storageAccounts/sa/blobServices/default/containers/c" }
  }
  mock_resource "azurerm_container_app_job" {
    defaults = { id = "/subscriptions/12345678-1234-1234-1234-123456789012/resourceGroups/rg-ct-a-dev/providers/Microsoft.App/jobs/ct-a-dev-ingest" }
  }
  mock_resource "azurerm_role_definition" {
    defaults = { role_definition_resource_id = "/subscriptions/12345678-1234-1234-1234-123456789012/providers/Microsoft.Authorization/roleDefinitions/00000000-0000-0000-0000-000000000003" }
  }
  mock_resource "azurerm_log_analytics_workspace" {
    defaults = { id = "/subscriptions/12345678-1234-1234-1234-123456789012/resourceGroups/rg-ct-a-dev/providers/Microsoft.OperationalInsights/workspaces/log" }
  }
  mock_resource "azurerm_monitor_action_group" {
    defaults = { id = "/subscriptions/12345678-1234-1234-1234-123456789012/resourceGroups/rg-ct-a-dev/providers/Microsoft.Insights/actionGroups/ag" }
  }
  mock_resource "azurerm_subnet" {
    defaults = { id = "/subscriptions/12345678-1234-1234-1234-123456789012/resourceGroups/rg-ct-a-dev/providers/Microsoft.Network/virtualNetworks/vnet/subnets/snet" }
  }
  mock_resource "azurerm_virtual_network" {
    defaults = { id = "/subscriptions/12345678-1234-1234-1234-123456789012/resourceGroups/rg-ct-a-dev/providers/Microsoft.Network/virtualNetworks/vnet" }
  }
  mock_resource "azurerm_private_dns_zone" {
    defaults = { id = "/subscriptions/12345678-1234-1234-1234-123456789012/resourceGroups/rg-ct-a-dev/providers/Microsoft.Network/privateDnsZones/zone" }
  }
  mock_resource "azurerm_container_app_environment" {
    defaults = { id = "/subscriptions/12345678-1234-1234-1234-123456789012/resourceGroups/rg-ct-a-dev/providers/Microsoft.App/managedEnvironments/cae" }
  }
}

variables {
  cell_id         = "a"
  environment     = "dev"
  location        = "southeastasia"
  domain_name     = "costs.example.com"
  default_tenant  = "contoso"
  registry_server = "contoso.azurecr.io"
  backend_image   = "contoso.azurecr.io/cost-telemetry/backend@sha256:1111111111111111111111111111111111111111111111111111111111111111"
  ingest_image    = "contoso.azurecr.io/cost-telemetry/ingest@sha256:2222222222222222222222222222222222222222222222222222222222222222"
  db_sku_name     = "B_Standard_B2s"
}

run "data_services_are_private_and_keyless" {
  command = plan

  assert {
    condition     = azurerm_postgresql_flexible_server.this.authentication[0].password_auth_enabled == false && azurerm_postgresql_flexible_server.this.authentication[0].active_directory_auth_enabled && azurerm_postgresql_flexible_server.this.public_network_access_enabled == false
    error_message = "The database accepts only Microsoft Entra tokens over the VNet."
  }
  assert {
    condition     = azurerm_postgresql_flexible_server.this.version == "18"
    error_message = "The database runs PostgreSQL 18, like the other cells."
  }
  assert {
    condition     = azurerm_storage_account.this.shared_access_key_enabled == false && azurerm_storage_account.this.public_network_access == "Disabled" && azurerm_storage_account.this.allow_nested_items_to_be_public == false
    error_message = "Storage uses Entra identities only and has no public endpoint."
  }
  assert {
    condition     = azurerm_key_vault.this.rbac_authorization_enabled && azurerm_key_vault.this.public_network_access_enabled == false
    error_message = "Key Vault uses RBAC and has no public endpoint."
  }
  assert {
    condition     = azurerm_container_app_environment.this.internal_load_balancer_enabled
    error_message = "The environment is internal by default."
  }
  assert {
    condition     = azurerm_postgresql_flexible_server_active_directory_administrator.bootstrap.principal_type == "ServicePrincipal"
    error_message = "The bootstrap identity is the database's Entra administrator."
  }
}

run "audit_archive_is_write_once" {
  command = plan

  variables {
    audit_retention_days = 30
  }

  assert {
    condition     = azurerm_storage_container_immutability_policy.audit.immutability_period_in_days == 30 && azurerm_storage_container_immutability_policy.audit.locked == false
    error_message = "dev keeps an unlocked policy so that the cell can be removed."
  }
}

run "audit_policy_is_locked_outside_dev" {
  command = plan

  variables {
    environment          = "stg"
    audit_retention_days = 400
  }

  assert {
    condition     = azurerm_storage_container_immutability_policy.audit.locked && azurerm_key_vault.this.purge_protection_enabled && azurerm_storage_account.this.account_replication_type == "ZRS"
    error_message = "stg and prod lock the audit policy, protect the vault from purge and use zone-redundant storage."
  }
  assert {
    condition     = length(azurerm_management_lock.rg) == 1
    error_message = "The resource group is protected from deletion unless allow_destroy is set."
  }
}

run "worker_starts_the_ingest_job_without_overrides" {
  command = plan

  assert {
    condition = alltrue([for kv in [
      "CT_CLOUD=azure", "CT_CELL_DEDICATED=true", "CT_PIPELINE_STARTER=containerapps",
      "CT_PIPELINE_JOB_ID=/subscriptions/12345678-1234-1234-1234-123456789012/resourceGroups/rg-ct-a-dev/providers/Microsoft.App/jobs/ct-a-dev-ingest",
      "CT_DATABASE_AUTH=entra", "CT_DATABASE_URL=postgres://ct_app_worker@psql-ct-a-dev.postgres.database.azure.com:5432/ct?sslmode=verify-full",
    ] : contains([for e in azurerm_container_app.this["worker"].template[0].container[0].env : "${e.name}=${e.value}"], kv)])
    error_message = "The worker queues runs and starts the ingest job by its resource ID, and logs in to the database with Entra."
  }
  assert {
    condition     = toset(azurerm_role_definition.job_starter.permissions[0].actions) == toset(["Microsoft.App/jobs/read", "Microsoft.App/jobs/start/action", "Microsoft.App/jobs/executions/read"]) && length(coalesce(azurerm_role_definition.job_starter.permissions[0].data_actions, [])) == 0
    error_message = "The job starter role allows starting and reading only: no jobs/write (overrides) and no listSecrets."
  }
  assert {
    condition     = azurerm_container_app_job.this["ingest"].template[0].container[0].command == tolist(["/usr/local/bin/ingest", "work", "-drain"]) && length(azurerm_container_app_job.this["ingest"].manual_trigger_config) == 1
    error_message = "The ingest job drains the queue when the worker starts it."
  }
  assert {
    condition     = azurerm_container_app_job.this["drain"].schedule_trigger_config[0].cron_expression == "0 * * * *"
    error_message = "A scheduled drain runs queued runs whose start request failed."
  }
}

run "bootstrap_maps_every_login_to_its_identity" {
  command = plan

  assert {
    condition = azurerm_container_app_job.this["bootstrap"].template[0].container[0].command == tolist([
      "/usr/local/bin/migrate", "bootstrap-roles", "-entra-owner", "0b1c2d3e-4f50-6172-8394-a5b6c7d8e9f0",
      "-entra-logins", "ct_app_api=0b1c2d3e-4f50-6172-8394-a5b6c7d8e9f0,ct_app_ingest=0b1c2d3e-4f50-6172-8394-a5b6c7d8e9f0,ct_app_worker=0b1c2d3e-4f50-6172-8394-a5b6c7d8e9f0",
      "-database", "ct",
    ])
    error_message = "The bootstrap job maps ct_owner and the three application logins."
  }
  assert {
    condition     = contains([for e in azurerm_container_app_job.this["bootstrap"].template[0].container[0].env : "${e.name}=${e.value}"], "CT_BOOTSTRAP_DATABASE_URL=postgres://id-ct-a-dev-bootstrap@psql-ct-a-dev.postgres.database.azure.com:5432/postgres?sslmode=verify-full")
    error_message = "The bootstrap job connects to the postgres database as the Entra administrator."
  }
  assert {
    condition     = contains([for e in azurerm_container_app_job.this["ingest"].template[0].container[0].env : "${e.name}=${e.value}"], "CT_LAKE_URI=azblob://ctadev${substr(md5("12345678-1234-1234-1234-123456789012/ct-a-dev"), 0, 6)}/lake")
    error_message = "The ingest job writes the lake container."
  }
}

run "external_ingress_is_limited_to_client_cidrs" {
  command = plan

  variables {
    ingress               = "external"
    allowed_ingress_cidrs = ["203.0.113.0/24"]
    scheduled_tenants     = ["contoso"]
    alarm_emails          = ["ops@example.com"]
  }

  assert {
    condition     = azurerm_container_app_environment.this.internal_load_balancer_enabled == false && length(azurerm_container_app.this["api"].ingress[0].ip_security_restriction) == 1
    error_message = "External ingress allows only the listed client CIDRs."
  }
  assert {
    condition     = alltrue([for k, j in azurerm_container_app_job.this : length(j.name) <= 32]) && length([for k, j in azurerm_container_app_job.this : k if startswith(k, "run-")]) == 1
    error_message = "Scheduled runs get a job each, within the 32-character name limit."
  }
  assert {
    condition     = length(azurerm_monitor_action_group.this.email_receiver) == 1
    error_message = "Alerts go to the alarm addresses."
  }
}

run "prod_requires_internal_ingress" {
  command = plan

  variables {
    environment          = "prod"
    ingress              = "external"
    db_high_availability = true
  }

  expect_failures = [var.ingress]
}

run "prod_requires_high_availability" {
  command = plan

  variables {
    environment = "prod"
  }

  expect_failures = [var.db_high_availability]
}

run "images_must_be_pinned" {
  command = plan

  variables {
    backend_image = "contoso.azurecr.io/cost-telemetry/backend:latest"
  }

  expect_failures = [var.backend_image]
}

run "destroy_only_in_dev" {
  command = plan

  variables {
    environment          = "stg"
    allow_destroy        = true
    audit_retention_days = 400
  }

  expect_failures = [var.allow_destroy]
}
run "remediation_is_off_by_default" {
  command = plan

  assert {
    condition = alltrue([for e in azurerm_container_app.this["api"].template[0].container[0].env : e.name != "CT_REMEDIATION_MODE"]) && alltrue([
    for e in azurerm_container_app_job.this["ingest"].template[0].container[0].env : e.name != "CT_REMEDIATION_MODE"])
    error_message = "Without a remediation mode the cell only reads."
  }
}

run "assisted_remediation_reaches_every_app" {
  command = plan

  variables {
    remediation_mode = "assisted"
  }

  assert {
    condition = alltrue([for app in ["api", "worker"] : contains([for e in azurerm_container_app.this[app].template[0].container[0].env : "${e.name}=${e.value}"], "CT_REMEDIATION_MODE=assisted")]) && contains(
    [for e in azurerm_container_app_job.this["ingest"].template[0].container[0].env : "${e.name}=${e.value}"], "CT_REMEDIATION_MODE=assisted")
    error_message = "The API, the worker and the ingest job must agree on the mode."
  }
}

run "managed_remediation_needs_a_cell_on_aws" {
  command = plan

  variables {
    remediation_mode = "managed"
  }

  expect_failures = [var.remediation_mode]
}
