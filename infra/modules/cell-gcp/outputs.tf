output "name" {
  value = local.name
}

output "load_balancer_ip" {
  description = "Address for the A record of domain_name (edge = load_balancer)."
  value       = var.edge == "load_balancer" ? google_compute_global_address.api[0].address : null
}

output "api_neg_id" {
  description = "Serverless network endpoint group of the API, for the customer's own load balancer (edge = external_lb)."
  value       = google_compute_region_network_endpoint_group.api.id
}

output "job_names" {
  description = "Cloud Run jobs: execute bootstrap, then migrate, after the first apply."
  value       = { for k, j in google_cloud_run_v2_job.this : k => j.name }
}

output "service_accounts" {
  description = "E-mail of each role's service account. Grant the ingest account read access to the customer's FOCUS export, or roles/iam.serviceAccountTokenCreator on the source's service account."
  value       = { for k, sa in google_service_account.this : k => sa.email }
}

output "database_instance" {
  value = google_sql_database_instance.this.connection_name
}

output "lake_bucket" {
  value = google_storage_bucket.lake.name
}

output "audit_bucket" {
  value = google_storage_bucket.audit.name
}

output "secrets" {
  description = "Secret Manager secrets the operator fills (OIDC client secrets, SMTP password); breakglass is written by migrate."
  value       = { for k, s in google_secret_manager_secret.this : k => s.id }
}
