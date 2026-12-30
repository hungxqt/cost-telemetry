# A dedicated Cost Telemetry cell on GCP (ADR-0016): Cloud Run for the API,
# a worker pool for the worker and jobs for the pipeline, Cloud SQL for
# PostgreSQL 18 with IAM database authentication, Cloud Storage for the lake
# and the locked audit archive, Secret Manager, a global HTTPS load balancer
# with Cloud Armor, and one service account per role. No keys or passwords.

data "google_project" "this" {
  project_id = var.project_id
}

locals {
  name   = "${var.name_prefix}-${var.cell_id}-${var.environment}"
  strict = var.environment != "dev"
  labels = merge(var.labels, {
    project     = "cost-telemetry"
    cell        = var.cell_id
    environment = var.environment
    managed-by  = "terraform"
  })
}

resource "google_project_service" "this" {
  for_each = toset([
    "run.googleapis.com",
    "sqladmin.googleapis.com",
    "secretmanager.googleapis.com",
    "servicenetworking.googleapis.com",
    "compute.googleapis.com",
    "iamcredentials.googleapis.com",
    "cloudscheduler.googleapis.com",
    "monitoring.googleapis.com",
    "logging.googleapis.com",
  ])
  project            = var.project_id
  service            = each.value
  disable_on_destroy = false
}

# --- Network: Cloud Run reaches Cloud SQL over Direct VPC egress; Cloud SQL
# has a private IP only, through private services access.

resource "google_compute_network" "this" {
  project                 = var.project_id
  name                    = "vpc-${local.name}"
  auto_create_subnetworks = false
  depends_on              = [google_project_service.this]
}

resource "google_compute_subnetwork" "this" {
  project                  = var.project_id
  name                     = "snet-${local.name}"
  region                   = var.region
  network                  = google_compute_network.this.id
  ip_cidr_range            = var.subnet_cidr
  private_ip_google_access = true

  log_config {
    aggregation_interval = "INTERVAL_5_MIN"
    flow_sampling        = 0.5
  }
}

resource "google_compute_global_address" "services" {
  project       = var.project_id
  name          = "psa-${local.name}"
  purpose       = "VPC_PEERING"
  address_type  = "INTERNAL"
  prefix_length = 20
  network       = google_compute_network.this.id
}

resource "google_service_networking_connection" "this" {
  network                 = google_compute_network.this.id
  service                 = "servicenetworking.googleapis.com"
  reserved_peering_ranges = [google_compute_global_address.services.name]
}
