# Plan-only tests with a mocked Google provider: no credentials, no resources.
# Computed values are mocked at plan time so that environment variables and
# commands built from them can be checked.
mock_provider "google" {
  override_during = plan

  mock_data "google_project" {
    defaults = { number = "123456789012" }
  }
  mock_resource "google_compute_network" {
    defaults = { id = "projects/contoso-costs/global/networks/vpc-ct-a-dev" }
  }
  mock_resource "google_compute_subnetwork" {
    defaults = { id = "projects/contoso-costs/regions/asia-southeast1/subnetworks/snet-ct-a-dev" }
  }
  mock_resource "google_compute_global_address" {
    defaults = { id = "projects/contoso-costs/global/addresses/ip-ct-a-dev", address = "203.0.113.10" }
  }
  mock_resource "google_sql_database_instance" {
    defaults = {
      private_ip_address = "10.61.0.3"
      connection_name    = "contoso-costs:asia-southeast1:psql-ct-a-dev"
    }
  }
  mock_resource "google_service_account" {
    defaults = { member = "serviceAccount:mock@contoso-costs.iam.gserviceaccount.com" }
  }
  mock_resource "google_compute_security_policy" {
    defaults = { id = "projects/contoso-costs/global/securityPolicies/armor-ct-a-dev" }
  }
  mock_resource "google_compute_backend_service" {
    defaults = { id = "projects/contoso-costs/global/backendServices/be-ct-a-dev-api" }
  }
  mock_resource "google_compute_region_network_endpoint_group" {
    defaults = { id = "projects/contoso-costs/regions/asia-southeast1/networkEndpointGroups/neg-ct-a-dev-api" }
  }
  mock_resource "google_compute_url_map" {
    defaults = { id = "projects/contoso-costs/global/urlMaps/um-ct-a-dev" }
  }
  mock_resource "google_compute_managed_ssl_certificate" {
    defaults = { id = "projects/contoso-costs/global/sslCertificates/cert-ct-a-dev" }
  }
  mock_resource "google_compute_ssl_policy" {
    defaults = { id = "projects/contoso-costs/global/sslPolicies/tls-ct-a-dev" }
  }
  mock_resource "google_compute_target_https_proxy" {
    defaults = { id = "projects/contoso-costs/global/targetHttpsProxies/https-ct-a-dev" }
  }
  mock_resource "google_monitoring_notification_channel" {
    defaults = { id = "projects/contoso-costs/notificationChannels/1" }
  }
}

# The same mocks with values produced at apply, for the run that applies.
mock_provider "google" {
  alias = "applied"

  mock_resource "google_service_account" {
    defaults = {
      member = "serviceAccount:mock@contoso-costs.iam.gserviceaccount.com"
      email  = "mock@contoso-costs.iam.gserviceaccount.com"
    }
  }
  mock_resource "google_sql_database_instance" {
    defaults = { private_ip_address = "10.61.0.3" }
  }
  mock_resource "google_compute_network" {
    defaults = { id = "projects/contoso-costs/global/networks/vpc-ct-a-dev" }
  }
  mock_resource "google_compute_subnetwork" {
    defaults = { id = "projects/contoso-costs/regions/asia-southeast1/subnetworks/snet-ct-a-dev" }
  }
  mock_resource "google_compute_global_address" {
    defaults = { id = "projects/contoso-costs/global/addresses/ip-ct-a-dev", address = "203.0.113.10" }
  }
  mock_resource "google_compute_security_policy" {
    defaults = { id = "projects/contoso-costs/global/securityPolicies/armor-ct-a-dev" }
  }
  mock_resource "google_compute_backend_service" {
    defaults = { id = "projects/contoso-costs/global/backendServices/be-ct-a-dev-api" }
  }
  mock_resource "google_compute_region_network_endpoint_group" {
    defaults = { id = "projects/contoso-costs/regions/asia-southeast1/networkEndpointGroups/neg-ct-a-dev-api" }
  }
  mock_resource "google_compute_url_map" {
    defaults = { id = "projects/contoso-costs/global/urlMaps/um-ct-a-dev" }
  }
  mock_resource "google_compute_managed_ssl_certificate" {
    defaults = { id = "projects/contoso-costs/global/sslCertificates/cert-ct-a-dev" }
  }
  mock_resource "google_compute_ssl_policy" {
    defaults = { id = "projects/contoso-costs/global/sslPolicies/tls-ct-a-dev" }
  }
  mock_resource "google_compute_target_https_proxy" {
    defaults = { id = "projects/contoso-costs/global/targetHttpsProxies/https-ct-a-dev" }
  }
  mock_resource "google_monitoring_notification_channel" {
    defaults = { id = "projects/contoso-costs/notificationChannels/1" }
  }
  mock_data "google_project" {
    defaults = { number = "123456789012" }
  }
  mock_data "google_sql_ca_certs" {
    defaults = {
      certs = [
        { cert = "-----BEGIN CERTIFICATE-----\nCURRENT\n-----END CERTIFICATE-----\n", common_name = "current", create_time = "", expiration_time = "", sha1_fingerprint = "a" },
        { cert = "-----BEGIN CERTIFICATE-----\nUPCOMING\n-----END CERTIFICATE-----\n", common_name = "upcoming", create_time = "", expiration_time = "", sha1_fingerprint = "b" },
      ]
    }
  }
}

variables {
  cell_id        = "a"
  environment    = "dev"
  project_id     = "contoso-costs"
  region         = "asia-southeast1"
  domain_name    = "costs.example.com"
  default_tenant = "contoso"
  backend_image  = "asia-southeast1-docker.pkg.dev/contoso-costs/ct/backend@sha256:1111111111111111111111111111111111111111111111111111111111111111"
  ingest_image   = "asia-southeast1-docker.pkg.dev/contoso-costs/ct/ingest@sha256:2222222222222222222222222222222222222222222222222222222222222222"
  db_tier        = "db-custom-1-3840"
}

run "database_is_private_and_iam_only" {
  command = plan

  assert {
    condition     = google_sql_database_instance.this.database_version == "POSTGRES_18"
    error_message = "The database runs PostgreSQL 18, like the other cells."
  }
  assert {
    condition     = google_sql_database_instance.this.settings[0].ip_configuration[0].ipv4_enabled == false && google_sql_database_instance.this.settings[0].ip_configuration[0].ssl_mode == "ENCRYPTED_ONLY"
    error_message = "The database has a private IP only and accepts encrypted connections only."
  }
  assert {
    condition     = google_sql_database_instance.this.settings[0].ip_configuration[0].server_ca_mode == "GOOGLE_MANAGED_INTERNAL_CA"
    error_message = "The instance has its own CA, so that verifying the CA identifies the instance."
  }
  assert {
    condition     = anytrue([for f in google_sql_database_instance.this.settings[0].database_flags : f.name == "cloudsql.iam_authentication" && f.value == "on"])
    error_message = "IAM database authentication is on."
  }
  assert {
    condition     = google_sql_database_instance.this.settings[0].backup_configuration[0].point_in_time_recovery_enabled && google_sql_database_instance.this.settings[0].availability_type == "ZONAL"
    error_message = "Backups with point-in-time recovery; dev may run zonal."
  }
  assert {
    condition     = alltrue([for u in google_sql_user.this : u.type == "CLOUD_IAM_SERVICE_ACCOUNT"]) && length(google_sql_user.this) == 5
    error_message = "Every role logs in as an IAM service account; there is no password user."
  }
  assert {
    condition     = google_sql_user.this["bootstrap"].database_roles == tolist(["cloudsqlsuperuser"]) && google_sql_user.this["api"].database_roles == null
    error_message = "Only the bootstrap login is in cloudsqlsuperuser."
  }
  assert {
    condition     = google_sql_user.this["api"].name == "ct-a-dev-api@contoso-costs.iam"
    error_message = "IAM logins drop the .gserviceaccount.com suffix."
  }
}

run "app_connects_with_iam_tokens_and_verifies_the_server_ca" {
  command = plan

  assert {
    condition = alltrue([for e in google_cloud_run_v2_service.api.template[0].containers[0].env : (
      e.name == "CT_DATABASE_URL" ? e.value == "postgres://ct-a-dev-api%40contoso-costs.iam@10.61.0.3:5432/ct?sslmode=require" :
      e.name == "CT_DATABASE_AUTH" ? e.value == "cloudsql_iam" :
      e.name == "CT_DATABASE_TLS_CA" ? e.value == "pem" :
      e.name == "CT_CLOUD" ? e.value == "gcp" :
      e.name == "CT_CELL_DEDICATED" ? e.value == "true" : true
    )])
    error_message = "The API logs in as its IAM login and verifies the instance's server CA."
  }
  assert {
    condition     = length([for e in google_cloud_run_v2_service.api.template[0].containers[0].env : e if contains(["CT_DATABASE_URL", "CT_DATABASE_AUTH", "CT_DATABASE_TLS_CA", "CT_DATABASE_TLS_CA_PEM", "CT_CLOUD", "CT_CELL_DEDICATED"], e.name)]) == 6
    error_message = "The API has every database and hosting variable."
  }
  assert {
    condition     = google_cloud_run_v2_service.api.ingress == "INGRESS_TRAFFIC_INTERNAL_LOAD_BALANCER"
    error_message = "The API accepts traffic from load balancers only."
  }
  assert {
    condition     = google_cloud_run_v2_service.api.invoker_iam_disabled
    error_message = "The API is invoked without the Cloud Run IAM check, and without an allUsers binding."
  }
}

run "worker_runs_the_ingest_job_without_overrides" {
  command = plan

  assert {
    condition = length([for e in google_cloud_run_v2_worker_pool.worker.template[0].containers[0].env : e if(
      (e.name == "CT_PIPELINE_STARTER" && e.value == "cloudrun") ||
      (e.name == "CT_PIPELINE_JOB_ID" && e.value == "projects/contoso-costs/locations/asia-southeast1/jobs/ct-a-dev-ingest") ||
      (e.name == "CT_AUDIT_ARCHIVE_URI" && e.value == "gs://ct-a-dev-audit-123456789012")
    )]) == 3
    error_message = "The worker starts the ingest job through Cloud Run and archives audit events to the audit bucket."
  }
  assert {
    condition     = google_cloud_run_v2_worker_pool.worker.scaling[0].manual_instance_count == 1
    error_message = "One worker instance runs."
  }
  assert {
    condition     = google_cloud_run_v2_job_iam_member.worker_ingest.name == "ct-a-dev-ingest" && google_cloud_run_v2_job_iam_member.worker_ingest.role == "roles/run.invoker"
    error_message = "The worker may run the ingest job only, without overrides."
  }
  assert {
    condition     = length([for m in google_project_iam_member.sql : m if !contains(["roles/cloudsql.client", "roles/cloudsql.instanceUser"], m.role)]) == 0
    error_message = "Project-level roles are limited to Cloud SQL login."
  }
  assert {
    condition     = google_cloud_run_v2_job.this["ingest"].template[0].template[0].containers[0].command == tolist(["/usr/local/bin/ingest"]) && google_cloud_run_v2_job.this["ingest"].template[0].template[0].containers[0].args == tolist(["work", "-drain"])
    error_message = "The ingest job drains the pipeline.execute queue."
  }
  assert {
    condition     = google_cloud_run_v2_job.this["ingest"].template[0].template[0].volumes[0].empty_dir[0].medium == "MEMORY" && google_cloud_run_v2_job.this["ingest"].template[0].template[0].volumes[0].empty_dir[0].size_limit == "8Gi"
    error_message = "The ingest job works in an in-memory volume."
  }
  assert {
    condition     = google_cloud_run_v2_job.this["ingest"].template[0].template[0].max_retries == 0
    error_message = "A failed run is retried through the queue, not by Cloud Run."
  }
  assert {
    condition     = google_storage_bucket_iam_member.worker_audit.role == "roles/storage.objectCreator"
    error_message = "The worker can only create audit objects."
  }
}

run "bootstrap_grants_group_roles_to_iam_logins" {
  command = plan

  assert {
    condition = google_cloud_run_v2_job.this["bootstrap"].template[0].template[0].containers[0].args == tolist([
      "bootstrap-roles",
      "-iam-owner-logins", "ct-a-dev-migrate@contoso-costs.iam",
      "-iam-app-logins", "ct-a-dev-api@contoso-costs.iam,ct-a-dev-worker@contoso-costs.iam,ct-a-dev-ingest@contoso-costs.iam",
    ])
    error_message = "bootstrap grants ct_owner to the migrate login and ct_app_rw to the app logins."
  }
  assert {
    condition     = google_cloud_run_v2_job.this["migrate"].template[0].template[0].containers[0].command == tolist(["/usr/local/bin/migrate"]) && google_cloud_run_v2_job.this["migrate"].template[0].template[0].containers[0].args == tolist(["up"])
    error_message = "migrate runs migrate up; operators override args only for admin commands."
  }
  assert {
    condition     = anytrue([for e in google_cloud_run_v2_job.this["migrate"].template[0].template[0].containers[0].env : e.name == "CT_MIGRATION_DATABASE_ROLE" && e.value == "ct_owner"])
    error_message = "migrate sets the ct_owner role so that objects belong to the group."
  }
  assert {
    condition     = google_secret_manager_secret_iam_member.writer["breakglass"].role == "roles/secretmanager.secretVersionAdder"
    error_message = "migrate can add break-glass secret versions and nothing more."
  }
  assert {
    condition     = length(google_secret_manager_secret_iam_member.reader) == 0
    error_message = "No identity reads the break-glass secret."
  }
}

run "buckets_are_private" {
  command = plan

  assert {
    condition     = google_storage_bucket.lake.public_access_prevention == "enforced" && google_storage_bucket.lake.uniform_bucket_level_access && google_storage_bucket.audit.public_access_prevention == "enforced"
    error_message = "Buckets are private with uniform access."
  }
  assert {
    condition     = google_storage_bucket.audit.retention_policy[0].is_locked == false && google_storage_bucket.audit.retention_policy[0].retention_period == "157680000"
    error_message = "dev keeps an unlocked retention policy so that the cell can be removed."
  }
}

run "audit_retention_is_locked_outside_dev" {
  command = plan

  variables {
    environment          = "stg"
    audit_retention_days = 365
  }

  assert {
    condition     = google_storage_bucket.audit.retention_policy[0].is_locked && google_storage_bucket.audit.retention_policy[0].retention_period == "31536000"
    error_message = "stg and prod lock the audit retention policy."
  }
  assert {
    condition     = google_sql_database_instance.this.deletion_protection && google_cloud_run_v2_service.api.deletion_protection && google_storage_bucket.lake.force_destroy == false
    error_message = "Deletion protection is on by default."
  }
}

run "edge_has_cloud_armor" {
  command = plan

  assert {
    condition     = length([for r in google_compute_security_policy.api[0].rule : r if r.action == "deny(403)" && can(regex("^evaluatePreconfiguredWaf\\('(sqli|xss|lfi|rce)-v33-stable'", r.match[0].expr[0].expression))]) == 4
    error_message = "Cloud Armor applies the OWASP sqli, xss, lfi and rce rules."
  }
  assert {
    condition     = anytrue([for r in google_compute_security_policy.api[0].rule : r.action == "throttle" && r.rate_limit_options[0].rate_limit_threshold[0].count == 600 && r.rate_limit_options[0].exceed_action == "deny(429)"])
    error_message = "Clients are limited to 600 requests per minute."
  }
  assert {
    condition     = anytrue([for r in google_compute_security_policy.api[0].rule : r.priority == 2147483647 && r.action == "allow"])
    error_message = "Without an allow-list the default rule admits clients."
  }
  assert {
    condition     = google_compute_ssl_policy.api[0].min_tls_version == "TLS_1_2" && google_compute_backend_service.api[0].load_balancing_scheme == "EXTERNAL_MANAGED"
    error_message = "The load balancer requires TLS 1.2 or later."
  }
  assert {
    condition     = output.load_balancer_ip == "203.0.113.10"
    error_message = "The A record of domain_name points to the load balancer address."
  }
}

run "allow_list_denies_other_clients" {
  command = plan

  variables {
    allowed_ingress_cidrs = ["198.51.100.0/24"]
  }

  assert {
    condition     = anytrue([for r in google_compute_security_policy.api[0].rule : r.priority == 3000 && r.action == "allow" && r.match[0].config[0].src_ip_ranges == toset(["198.51.100.0/24"])])
    error_message = "Listed CIDRs are allowed."
  }
  assert {
    condition     = anytrue([for r in google_compute_security_policy.api[0].rule : r.priority == 2147483647 && r.action == "deny(403)"])
    error_message = "Other clients are denied."
  }
}

run "external_load_balancer" {
  command = plan

  variables {
    edge = "external_lb"
  }

  assert {
    condition     = length(google_compute_security_policy.api) == 0 && length(google_compute_global_forwarding_rule.api) == 0
    error_message = "With external_lb the module creates no load balancer."
  }
  assert {
    condition     = output.load_balancer_ip == null && output.api_neg_id != ""
    error_message = "The customer's load balancer uses the serverless network endpoint group."
  }
  assert {
    condition     = google_cloud_run_v2_service.api.ingress == "INGRESS_TRAFFIC_INTERNAL_LOAD_BALANCER"
    error_message = "The API still accepts traffic from load balancers only."
  }
}

run "scheduled_tenants_get_their_own_job" {
  command = plan

  variables {
    scheduled_tenants = ["contoso"]
  }

  assert {
    condition     = google_cloud_run_v2_job.this["run-${substr(md5("contoso"), 0, 6)}"].template[0].template[0].containers[0].args == tolist(["run", "-tenant", "contoso", "-trigger", "schedule"])
    error_message = "A scheduled tenant has a job that runs its pipeline."
  }
  assert {
    condition     = length(google_cloud_scheduler_job.this) == 2 && google_cloud_scheduler_job.this["drain"].schedule == "0 * * * *"
    error_message = "Cloud Scheduler runs the drain job and the tenant's job."
  }
  assert {
    condition     = google_cloud_scheduler_job.this["drain"].http_target[0].uri == "https://run.googleapis.com/v2/projects/contoso-costs/locations/asia-southeast1/jobs/ct-a-dev-drain:run" && google_cloud_scheduler_job.this["drain"].http_target[0].body == base64encode("{}")
    error_message = "Scheduler runs the job without overrides."
  }
  assert {
    condition     = length(google_cloud_run_v2_job_iam_member.scheduler) == 2
    error_message = "The scheduler may run only the scheduled jobs."
  }
}

run "smtp_password_is_read_by_the_worker" {
  command = plan

  variables {
    notifications = {
      email_transport      = "smtp"
      email_from           = "costs@example.com"
      smtp_address         = "smtp.example.com:587"
      smtp_username        = "costs"
      smtp_password_secret = "ct-smtp-password"
    }
  }

  assert {
    condition     = anytrue([for e in google_cloud_run_v2_worker_pool.worker.template[0].containers[0].env : e.name == "CT_NOTIFY_SMTP_PASSWORD_REF" && e.value == "gcp-sm:projects/contoso-costs/secrets/ct-smtp-password/versions/latest"])
    error_message = "The worker reads the SMTP password from Secret Manager."
  }
  assert {
    condition     = google_secret_manager_secret_iam_member.reader["ct-smtp-password"].role == "roles/secretmanager.secretAccessor"
    error_message = "Only the worker reads the SMTP password."
  }
}

run "dev_may_allow_destroy" {
  command = plan

  variables {
    allow_destroy = true
  }

  assert {
    condition     = google_sql_database_instance.this.deletion_protection == false && google_storage_bucket.audit.force_destroy && google_sql_user.this["api"].deletion_policy == "DELETE"
    error_message = "allow_destroy lets terraform destroy remove the dev cell."
  }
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
    backend_image = "asia-southeast1-docker.pkg.dev/contoso-costs/ct/backend:latest"
  }

  expect_failures = [var.backend_image]
}

run "allow_destroy_only_in_dev" {
  command = plan

  variables {
    environment   = "stg"
    allow_destroy = true
  }

  expect_failures = [var.allow_destroy]
}

run "audit_retention_has_a_floor_outside_dev" {
  command = plan

  variables {
    environment          = "stg"
    audit_retention_days = 30
  }

  expect_failures = [var.audit_retention_days]
}

run "ses_is_not_available" {
  command = plan

  variables {
    notifications = { email_transport = "ses" }
  }

  expect_failures = [var.notifications]
}

run "allow_list_cannot_admit_everyone" {
  command = plan

  variables {
    allowed_ingress_cidrs = ["0.0.0.0/0"]
  }

  expect_failures = [var.allowed_ingress_cidrs]
}

# The CA bundle comes from a data source that is read after the instance
# exists, so this run applies against the mocked provider.
run "server_ca_bundle_has_every_ca_of_the_instance" {
  command = apply

  providers = {
    google = google.applied
  }

  assert {
    condition = alltrue([for e in google_cloud_run_v2_service.api.template[0].containers[0].env : (
      strcontains(e.value, "CURRENT") && strcontains(e.value, "UPCOMING")
    ) if e.name == "CT_DATABASE_TLS_CA_PEM"])
    error_message = "The API trusts the instance's current and upcoming server CAs, so that a CA rotation does not break connections."
  }
  assert {
    condition     = length([for e in google_cloud_run_v2_job.this["migrate"].template[0].template[0].containers[0].env : e if e.name == "CT_MIGRATION_DATABASE_TLS_CA_PEM" && strcontains(e.value, "UPCOMING")]) == 1
    error_message = "migrate trusts the same CA bundle."
  }
}
run "remediation_is_off_by_default" {
  command = plan

  assert {
    condition = alltrue([for e in google_cloud_run_v2_service.api.template[0].containers[0].env : e.name != "CT_REMEDIATION_MODE"]) && alltrue([
    for e in google_cloud_run_v2_job.this["ingest"].template[0].template[0].containers[0].env : e.name != "CT_REMEDIATION_MODE"])
    error_message = "Without a remediation mode the cell only reads."
  }
}

run "assisted_remediation_reaches_every_service" {
  command = plan

  variables {
    remediation_mode = "assisted"
  }

  assert {
    condition = anytrue([for e in google_cloud_run_v2_service.api.template[0].containers[0].env : e.name == "CT_REMEDIATION_MODE" && e.value == "assisted"]) && anytrue([
      for e in google_cloud_run_v2_worker_pool.worker.template[0].containers[0].env : e.name == "CT_REMEDIATION_MODE" && e.value == "assisted"]) && anytrue([
    for e in google_cloud_run_v2_job.this["ingest"].template[0].template[0].containers[0].env : e.name == "CT_REMEDIATION_MODE" && e.value == "assisted"])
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
