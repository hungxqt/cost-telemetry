# Read-only access of one Cost Telemetry source to a Cloud Billing FOCUS
# export in BigQuery (ADR-0014). Apply it in the customer's organization:
#
#   terraform init
#   terraform apply -var-file=source.tfvars
#
# issuer, subject and audience are printed by "ingest source add". No key is
# created: the cell exchanges a short-lived AWS-signed token at Google STS,
# which accepts it only from this pool provider with this subject and
# audience, and then impersonates a service account that can only read.

terraform {
  required_version = ">= 1.10"
  required_providers {
    google = {
      source  = "hashicorp/google"
      version = ">= 6.0, < 8.0"
    }
  }
}

variable "pool_project_id" {
  description = "Project that holds the workload identity pool and the service account."
  type        = string
}

variable "billing_project_id" {
  description = "Project of the FOCUS export dataset."
  type        = string
}

variable "focus_dataset_id" {
  description = "Dataset of the FOCUS export, for example gcp_billing_immutable_<billing account>_<location>."
  type        = string
}

variable "standard_export_dataset_id" {
  description = "Dataset of the standard usage cost export, for the same-origin cross-check; empty to skip."
  type        = string
  default     = ""
}

variable "job_project_id" {
  description = "Project that runs and pays for the cell's BigQuery queries (bounded by maximumBytesBilled)."
  type        = string
}

variable "issuer" {
  description = "Issuer URL of the Cost Telemetry cell (outbound identity federation of its AWS account)."
  type        = string

  validation {
    condition     = startswith(var.issuer, "https://")
    error_message = "issuer must be an https URL."
  }
}

variable "subject" {
  description = "Token subject: the ARN of the IAM role that signs the tokens of your tenant."
  type        = string

  validation {
    condition     = can(regex("^arn:aws[a-z-]*:iam::[0-9]{12}:role/.+$", var.subject))
    error_message = "subject must be an IAM role ARN."
  }
}

variable "audience" {
  description = "Audience of this source, ct-src-<32 hex>. Every source has its own."
  type        = string

  validation {
    condition     = can(regex("^ct-src-[0-9a-f]{32}$", var.audience))
    error_message = "audience must be ct-src-<32 hex>."
  }
}

variable "pool_id" {
  description = "Workload identity pool ID."
  type        = string
  default     = "cost-telemetry"
}

variable "provider_id" {
  description = "Pool provider ID; one per source."
  type        = string
  default     = "cost-telemetry-source"
}

variable "service_account_id" {
  description = "Account ID of the read-only service account."
  type        = string
  default     = "ct-cost-read"
}

variable "remediation_subject" {
  description = "Only for managed remediation (ADR-0017): the ARN of the cell's remediation role for your tenant. The pool provider then also accepts it, and it may read as this service account right before and after it starts your workflow. It gets no other access here; the trigger account is in remediation/gcp."
  type        = string
  default     = ""

  validation {
    condition     = var.remediation_subject == "" || can(regex("^arn:aws[a-z-]*:iam::[0-9]{12}:role/[A-Za-z0-9+=,.@_-]+$", var.remediation_subject))
    error_message = "remediation_subject must be empty or an IAM role ARN without a path."
  }
}

variable "inspection_projects" {
  description = "Projects whose Compute Engine instances the cell may describe for Optimization Playbooks (roles/compute.viewer, read-only)."
  type        = list(string)
  default     = []
}

variable "recommender_projects" {
  description = "Projects whose Recommender cost recommendations and Cloud Monitoring CPU metrics the cell may read."
  type        = list(string)
  default     = []
}

data "google_project" "pool" {
  project_id = var.pool_project_id
}

locals {
  # Subjects the pool provider accepts: the role that reads and, with managed
  # remediation, the remediation role.
  subjects = compact([var.subject, var.remediation_subject])
}

resource "google_iam_workload_identity_pool" "this" {
  project                   = var.pool_project_id
  workload_identity_pool_id = var.pool_id
  display_name              = "Cost Telemetry"
  description               = "Short-lived tokens of the Cost Telemetry cell; no keys."
}

# Only tokens from the cell's issuer, for this source's audience and with the
# tenant's role as subject, are accepted.
resource "google_iam_workload_identity_pool_provider" "this" {
  project                            = var.pool_project_id
  workload_identity_pool_id          = google_iam_workload_identity_pool.this.workload_identity_pool_id
  workload_identity_pool_provider_id = var.provider_id
  display_name                       = "Cost Telemetry source"

  attribute_mapping = {
    "google.subject" = "assertion.sub"
  }
  attribute_condition = join(" || ", [for s in local.subjects : "assertion.sub == \"${s}\""])

  oidc {
    issuer_uri        = var.issuer
    allowed_audiences = [var.audience]
  }
}

resource "google_service_account" "read" {
  project      = var.pool_project_id
  account_id   = var.service_account_id
  display_name = "Cost Telemetry read-only"
}

# The federated subject may impersonate the service account, nothing else.
resource "google_service_account_iam_member" "federated" {
  service_account_id = google_service_account.read.name
  role               = "roles/iam.workloadIdentityUser"
  member             = "principal://iam.googleapis.com/projects/${data.google_project.pool.number}/locations/global/workloadIdentityPools/${google_iam_workload_identity_pool.this.workload_identity_pool_id}/subject/${var.subject}"
}

# Managed remediation: the remediation role reads the state of a resource
# with the same read-only account.
resource "google_service_account_iam_member" "remediation" {
  count              = var.remediation_subject == "" ? 0 : 1
  service_account_id = google_service_account.read.name
  role               = "roles/iam.workloadIdentityUser"
  member             = "principal://iam.googleapis.com/projects/${data.google_project.pool.number}/locations/global/workloadIdentityPools/${google_iam_workload_identity_pool.this.workload_identity_pool_id}/subject/${var.remediation_subject}"
}

resource "google_project_iam_member" "inspection" {
  for_each = toset(var.inspection_projects)
  project  = each.key
  role     = "roles/compute.viewer"
  member   = "serviceAccount:${google_service_account.read.email}"
}

resource "google_bigquery_dataset_iam_member" "focus" {
  project    = var.billing_project_id
  dataset_id = var.focus_dataset_id
  role       = "roles/bigquery.dataViewer"
  member     = "serviceAccount:${google_service_account.read.email}"
}

resource "google_bigquery_dataset_iam_member" "standard" {
  count      = var.standard_export_dataset_id == "" ? 0 : 1
  project    = var.billing_project_id
  dataset_id = var.standard_export_dataset_id
  role       = "roles/bigquery.dataViewer"
  member     = "serviceAccount:${google_service_account.read.email}"
}

resource "google_project_iam_member" "jobs" {
  project = var.job_project_id
  role    = "roles/bigquery.jobUser"
  member  = "serviceAccount:${google_service_account.read.email}"
}

resource "google_project_iam_member" "recommender" {
  for_each = toset(var.recommender_projects)
  project  = each.key
  role     = "roles/recommender.viewer"
  member   = "serviceAccount:${google_service_account.read.email}"
}

resource "google_project_iam_member" "monitoring" {
  for_each = toset(var.recommender_projects)
  project  = each.key
  role     = "roles/monitoring.viewer"
  member   = "serviceAccount:${google_service_account.read.email}"
}

output "wif_provider" {
  description = "wif_provider of the source."
  value       = "//iam.googleapis.com/${google_iam_workload_identity_pool_provider.this.name}"
}

output "service_account" {
  description = "service_account of the source."
  value       = google_service_account.read.email
}
