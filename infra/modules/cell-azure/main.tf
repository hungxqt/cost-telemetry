# A dedicated Cost Telemetry cell on Azure (ADR-0015): Container Apps for the
# API, worker and jobs, PostgreSQL Flexible Server with Microsoft Entra
# authentication only, Blob Storage for the lake and the write-once audit
# archive, Key Vault for secrets, and one user-assigned managed identity per
# role. Nothing uses shared keys or passwords.

data "azurerm_client_config" "current" {}

locals {
  name = "${var.name_prefix}-${var.cell_id}-${var.environment}"
  # Storage accounts and vaults have global names; a short hash of the
  # subscription keeps them unique per subscription and cell.
  suffix       = substr(md5("${data.azurerm_client_config.current.subscription_id}/${local.name}"), 0, 6)
  compact_name = "${var.name_prefix}${var.cell_id}${var.environment}"
  tenant_id    = data.azurerm_client_config.current.tenant_id
  strict       = var.environment != "dev"

  tags = merge(var.tags, {
    Project     = "cost-telemetry"
    Cell        = var.cell_id
    Environment = var.environment
    ManagedBy   = "terraform"
  })
}

resource "azurerm_resource_group" "this" {
  name     = "rg-${local.name}"
  location = var.location
  tags     = local.tags
}

# Removing a resource group that still holds data needs allow_destroy (dev).
resource "azurerm_management_lock" "rg" {
  count      = var.allow_destroy ? 0 : 1
  name       = "${local.name}-no-delete"
  scope      = azurerm_resource_group.this.id
  lock_level = "CanNotDelete"
  notes      = "Cost Telemetry cell data. Remove only with the runbook (docs/runbooks/azure-cell.md)."
}

resource "azurerm_log_analytics_workspace" "this" {
  name                = "log-${local.name}"
  location            = azurerm_resource_group.this.location
  resource_group_name = azurerm_resource_group.this.name
  sku                 = "PerGB2018"
  retention_in_days   = var.log_retention_days
  tags                = local.tags
}
