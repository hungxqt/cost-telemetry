# Root stack for one dedicated cell on GCP (ADR-0016). Every value that
# identifies a project, region or customer is an input.
#
#   terraform init -backend-config=backend.hcl        # from backend.hcl.example
#   terraform plan -var-file=env/<env>.tfvars         # from env/*.tfvars.example
#
# First deployment and operations: docs/runbooks/gcp-cell.md.

terraform {
  required_version = ">= 1.10"
  required_providers {
    google = {
      source  = "hashicorp/google"
      version = ">= 8.12, < 9.0"
    }
  }
  backend "gcs" {}
}

variable "project_id" {
  description = "Project the stack may change; it holds the whole cell."
  type        = string
}

variable "region" {
  type = string
}

variable "cell_id" {
  type = string
}

variable "environment" {
  type = string
}

variable "allow_destroy" {
  type    = bool
  default = false
}

variable "domain_name" {
  type = string
}

variable "default_tenant" {
  type = string
}

variable "backend_image" {
  description = "Backend image pinned by digest."
  type        = string
}

variable "ingest_image" {
  description = "Ingest image pinned by digest."
  type        = string
}

variable "alarm_emails" {
  type    = list(string)
  default = []
}

variable "audit_retention_days" {
  type    = number
  default = 1825
}

variable "runtime" {
  description = "Optional runtime settings: subnet_cidr, edge (load_balancer or external_lb), allowed_ingress_cidrs, db_tier, db_disk_gib, db_high_availability, api_min_instances, scheduled_tenants, run_schedule, sso_client_secrets."
  type = object({
    subnet_cidr           = optional(string, "10.60.0.0/20")
    edge                  = optional(string, "load_balancer")
    allowed_ingress_cidrs = optional(list(string), [])
    db_tier               = optional(string, "db-custom-2-7680")
    db_disk_gib           = optional(number, 50)
    db_high_availability  = optional(bool, false)
    api_min_instances     = optional(number, 1)
    scheduled_tenants     = optional(list(string), [])
    run_schedule          = optional(string, "0 2 * * *")
    sso_client_secrets    = optional(list(string), [])
  })
  default = {}
}

variable "remediation_mode" {
  description = "Optimization Playbooks (ADR-0017): off or assisted. Managed remediation needs a cell on AWS."
  type        = string
  default     = "off"
}

variable "notifications" {
  description = "Optional notification settings: email_transport (none or smtp), email_from, smtp_address, smtp_username, smtp_password_secret (Secret Manager secret ID created by the cell), webhook_hosts."
  type = object({
    email_transport      = optional(string, "none")
    email_from           = optional(string, "")
    smtp_address         = optional(string, "")
    smtp_username        = optional(string, "")
    smtp_password_secret = optional(string, "")
    webhook_hosts        = optional(list(string), [])
  })
  default = {}
}

variable "labels" {
  type    = map(string)
  default = {}
}

provider "google" {
  project = var.project_id
  region  = var.region
}

module "cell" {
  source = "../../modules/cell-gcp"

  project_id           = var.project_id
  region               = var.region
  cell_id              = var.cell_id
  environment          = var.environment
  allow_destroy        = var.allow_destroy
  domain_name          = var.domain_name
  default_tenant       = var.default_tenant
  backend_image        = var.backend_image
  ingest_image         = var.ingest_image
  alarm_emails         = var.alarm_emails
  audit_retention_days = var.audit_retention_days
  labels               = var.labels

  subnet_cidr           = var.runtime.subnet_cidr
  edge                  = var.runtime.edge
  allowed_ingress_cidrs = var.runtime.allowed_ingress_cidrs
  db_tier               = var.runtime.db_tier
  db_disk_gib           = var.runtime.db_disk_gib
  db_high_availability  = var.runtime.db_high_availability
  api_min_instances     = var.runtime.api_min_instances
  scheduled_tenants     = var.runtime.scheduled_tenants
  run_schedule          = var.runtime.run_schedule
  sso_client_secrets    = var.runtime.sso_client_secrets

  notifications = var.notifications

  remediation_mode = var.remediation_mode
}

output "cell" {
  value = {
    name              = module.cell.name
    load_balancer_ip  = module.cell.load_balancer_ip
    api_neg_id        = module.cell.api_neg_id
    job_names         = module.cell.job_names
    service_accounts  = module.cell.service_accounts
    database_instance = module.cell.database_instance
    lake_bucket       = module.cell.lake_bucket
    audit_bucket      = module.cell.audit_bucket
    secrets           = module.cell.secrets
  }
}
