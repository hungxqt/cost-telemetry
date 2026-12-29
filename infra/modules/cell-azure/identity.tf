# One user-assigned managed identity per role. Permissions follow the AWS
# task roles of infra/modules/cell (ADR-0008, ADR-0015).
#
#   api        Key Vault secrets (OIDC client secrets); DB login ct_app_api
#   worker     write the audit archive; Key Vault secrets (SMTP); start the
#              ingest job; DB login ct_app_worker
#   ingest     read and write the lake; DB login ct_app_ingest
#   migrate    write the break-glass secret; DB login ct_owner
#   bootstrap  Microsoft Entra administrator of the database server

locals {
  roles = toset(["api", "worker", "ingest", "migrate", "bootstrap"])
  # Database login role of each identity.
  db_logins = { api = "ct_app_api", worker = "ct_app_worker", ingest = "ct_app_ingest" }
}

resource "azurerm_user_assigned_identity" "this" {
  for_each            = local.roles
  name                = "id-${local.name}-${each.key}"
  location            = azurerm_resource_group.this.location
  resource_group_name = azurerm_resource_group.this.name
  tags                = local.tags
}

locals {
  role_assignments = {
    ingest_lake  = { role = "Storage Blob Data Contributor", scope = azurerm_storage_container.this["lake"].id, identity = "ingest" }
    worker_audit = { role = "Storage Blob Data Contributor", scope = azurerm_storage_container.this["audit"].id, identity = "worker" }
    api_secrets  = { role = "Key Vault Secrets User", scope = azurerm_key_vault.this.id, identity = "api" }
    worker_smtp  = { role = "Key Vault Secrets User", scope = azurerm_key_vault.this.id, identity = "worker" }
    # The break-glass secret is created by migrate breakglass-issue, so the
    # assignment cannot be scoped to it in advance.
    migrate_breakglass = { role = "Key Vault Secrets Officer", scope = azurerm_key_vault.this.id, identity = "migrate" }
  }
  pull_identities = var.registry_id == "" ? toset([]) : local.roles
}

resource "azurerm_role_assignment" "this" {
  for_each             = local.role_assignments
  scope                = each.value.scope
  role_definition_name = each.value.role
  principal_id         = azurerm_user_assigned_identity.this[each.value.identity].principal_id
  principal_type       = "ServicePrincipal"
}

resource "azurerm_role_assignment" "pull" {
  for_each             = local.pull_identities
  scope                = var.registry_id
  role_definition_name = "AcrPull"
  principal_id         = azurerm_user_assigned_identity.this[each.key].principal_id
  principal_type       = "ServicePrincipal"
}

# The worker may start the ingest job with its saved template only. The
# built-in Container Apps Jobs Operator role also grants listSecrets and,
# with jobs/write, template overrides; neither is needed.
resource "azurerm_role_definition" "job_starter" {
  name        = "${local.name}-ingest-job-starter"
  scope       = azurerm_resource_group.this.id
  description = "Start the Cost Telemetry ingest job without overrides and read its executions."

  permissions {
    actions = [
      "Microsoft.App/jobs/read",
      "Microsoft.App/jobs/start/action",
      "Microsoft.App/jobs/executions/read",
    ]
  }

  assignable_scopes = [azurerm_resource_group.this.id]
}

resource "azurerm_role_assignment" "job_starter" {
  scope              = azurerm_container_app_job.this["ingest"].id
  role_definition_id = azurerm_role_definition.job_starter.role_definition_resource_id
  principal_id       = azurerm_user_assigned_identity.this["worker"].principal_id
  principal_type     = "ServicePrincipal"
}
