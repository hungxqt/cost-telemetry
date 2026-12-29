output "name" {
  value = local.name
}

output "resource_group_name" {
  value = azurerm_resource_group.this.name
}

output "api_fqdn" {
  description = "Host name of the API inside the environment; the customer's front door forwards domain_name to it."
  value       = azurerm_container_app.this["api"].ingress[0].fqdn
}

output "job_names" {
  description = "Container Apps jobs: start bootstrap, then migrate, after the first apply."
  value       = { for k, j in azurerm_container_app_job.this : k => j.name }
}

output "ingest_job_id" {
  value = azurerm_container_app_job.this["ingest"].id
}

output "identities" {
  description = "Client and principal (object) IDs of each role's managed identity. Grant the ingest principal read access to the customer's FOCUS export and Cost Management scope."
  value       = { for k, i in azurerm_user_assigned_identity.this : k => { client_id = i.client_id, principal_id = i.principal_id } }
}

output "postgres_fqdn" {
  value = azurerm_postgresql_flexible_server.this.fqdn
}

output "storage_account_name" {
  value = azurerm_storage_account.this.name
}

output "key_vault_uri" {
  value = azurerm_key_vault.this.vault_uri
}

output "log_analytics_workspace_id" {
  value = azurerm_log_analytics_workspace.this.id
}

output "tenant_id" {
  value = local.tenant_id
}
