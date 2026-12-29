# --- PostgreSQL: Microsoft Entra authentication only, private access.
# The bootstrap identity is the Entra administrator; the bootstrap job maps
# ct_owner and the application logins to managed identities and creates the
# database (migrate bootstrap-roles -entra-owner ... -entra-logins ...).

resource "azurerm_postgresql_flexible_server" "this" {
  name                          = "psql-${local.name}-${local.suffix}"
  location                      = azurerm_resource_group.this.location
  resource_group_name           = azurerm_resource_group.this.name
  version                       = "18"
  sku_name                      = var.db_sku_name
  storage_mb                    = var.db_storage_mb
  auto_grow_enabled             = true
  backup_retention_days         = var.db_backup_retention_days
  geo_redundant_backup_enabled  = local.strict
  delegated_subnet_id           = azurerm_subnet.postgres.id
  private_dns_zone_id           = azurerm_private_dns_zone.this["postgres"].id
  public_network_access_enabled = false
  zone                          = "1"
  tags                          = local.tags

  authentication {
    active_directory_auth_enabled = true
    password_auth_enabled         = false
    tenant_id                     = local.tenant_id
  }

  dynamic "high_availability" {
    for_each = var.db_high_availability ? [1] : []
    content {
      mode                      = "ZoneRedundant"
      standby_availability_zone = "2"
    }
  }

  depends_on = [azurerm_private_dns_zone_virtual_network_link.this]

  lifecycle {
    # Azure may move the primary after a failover.
    ignore_changes = [zone, high_availability[0].standby_availability_zone]
  }
}

resource "azurerm_postgresql_flexible_server_active_directory_administrator" "bootstrap" {
  server_name         = azurerm_postgresql_flexible_server.this.name
  resource_group_name = azurerm_resource_group.this.name
  tenant_id           = local.tenant_id
  object_id           = azurerm_user_assigned_identity.this["bootstrap"].principal_id
  principal_name      = azurerm_user_assigned_identity.this["bootstrap"].name
  principal_type      = "ServicePrincipal"
}

# --- Blob Storage: the lake and the write-once audit archive. Shared keys
# are disabled, so every access uses Entra identities.

resource "azurerm_storage_account" "this" {
  name                              = substr("${local.compact_name}${local.suffix}", 0, 24)
  location                          = azurerm_resource_group.this.location
  resource_group_name               = azurerm_resource_group.this.name
  account_tier                      = "Standard"
  account_replication_type          = local.strict ? "ZRS" : "LRS"
  account_kind                      = "StorageV2"
  min_tls_version                   = "TLS1_2"
  https_traffic_only_enabled        = true
  shared_access_key_enabled         = false
  allow_nested_items_to_be_public   = false
  public_network_access             = "Disabled"
  infrastructure_encryption_enabled = true
  default_to_oauth_authentication   = true
  tags                              = local.tags

  blob_properties {
    delete_retention_policy {
      days = 7
    }
    container_delete_retention_policy {
      days = 7
    }
  }

  network_rules {
    default_action = "Deny"
    bypass         = ["AzureServices"]
  }
}

resource "azurerm_storage_container" "this" {
  for_each              = toset(["lake", "audit"])
  name                  = each.key
  storage_account_id    = azurerm_storage_account.this.id
  container_access_type = "private"
}

# Every audit blob is immutable for audit_retention_days. The policy is
# locked outside dev: it can then be extended but never shortened or removed.
resource "azurerm_storage_container_immutability_policy" "audit" {
  storage_container_resource_manager_id = azurerm_storage_container.this["audit"].id
  immutability_period_in_days           = var.audit_retention_days
  protected_append_writes_enabled       = false
  locked                                = local.strict
}

# --- Key Vault: OIDC client secrets, the SMTP password and break-glass
# credentials. RBAC authorization, private access, purge protection outside dev.

resource "azurerm_key_vault" "this" {
  name                          = substr("kv${local.compact_name}${local.suffix}", 0, 24)
  location                      = azurerm_resource_group.this.location
  resource_group_name           = azurerm_resource_group.this.name
  tenant_id                     = local.tenant_id
  sku_name                      = "standard"
  rbac_authorization_enabled    = true
  purge_protection_enabled      = local.strict
  soft_delete_retention_days    = local.strict ? 90 : 7
  public_network_access_enabled = false
  tags                          = local.tags

  network_acls {
    default_action = "Deny"
    bypass         = "AzureServices"
  }
}
