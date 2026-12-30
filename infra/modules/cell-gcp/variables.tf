# Inputs of a dedicated cell on GCP (ADR-0016). Names, regions and
# identities are inputs; nothing about a customer is hardcoded.

variable "name_prefix" {
  description = "Short prefix for every resource name."
  type        = string
  default     = "ct"

  validation {
    condition     = can(regex("^[a-z][a-z0-9]{1,5}$", var.name_prefix))
    error_message = "name_prefix must be 2-6 lowercase letters or digits, starting with a letter."
  }
}

variable "cell_id" {
  description = "Identifier of the cell, unique within the project and environment."
  type        = string

  validation {
    condition     = can(regex("^[a-z0-9]{1,8}$", var.cell_id))
    error_message = "cell_id must be 1-8 lowercase letters or digits (service account and job name limits)."
  }
}

variable "environment" {
  type = string

  validation {
    condition     = contains(["dev", "stg", "prod"], var.environment)
    error_message = "environment must be dev, stg or prod."
  }
}

variable "project_id" {
  type = string

  validation {
    condition     = can(regex("^[a-z][a-z0-9-]{4,28}[a-z0-9]$", var.project_id))
    error_message = "project_id must be a Google Cloud project ID."
  }
}

variable "region" {
  description = "Region of the cell, for example asia-southeast1."
  type        = string

  validation {
    condition     = can(regex("^[a-z]+-[a-z]+[0-9]+$", var.region))
    error_message = "region must be a Google Cloud region such as asia-southeast1."
  }
}

variable "labels" {
  type    = map(string)
  default = {}
}

variable "allow_destroy" {
  description = "Allow terraform destroy to delete the database, services and non-empty buckets. Only permitted in dev."
  type        = bool
  default     = false

  validation {
    condition     = !var.allow_destroy || var.environment == "dev"
    error_message = "allow_destroy is only permitted in dev."
  }
}

# --- Network and edge

variable "subnet_cidr" {
  type    = string
  default = "10.60.0.0/20"

  validation {
    condition     = can(cidrhost(var.subnet_cidr, 0))
    error_message = "subnet_cidr must be an IPv4 CIDR."
  }
}

variable "edge" {
  description = "load_balancer: the module creates a global external HTTPS load balancer with Cloud Armor and a Google-managed certificate for domain_name. external_lb: the customer's own load balancer forwards to the API. Either way the API accepts traffic from load balancers only."
  type        = string
  default     = "load_balancer"

  validation {
    condition     = contains(["load_balancer", "external_lb"], var.edge)
    error_message = "edge must be load_balancer or external_lb."
  }
}

variable "allowed_ingress_cidrs" {
  description = "When not empty, Cloud Armor admits only these client CIDRs."
  type        = list(string)
  default     = []

  validation {
    condition     = alltrue([for c in var.allowed_ingress_cidrs : can(cidrhost(c, 0)) && c != "0.0.0.0/0"])
    error_message = "allowed_ingress_cidrs must be IPv4 CIDRs other than 0.0.0.0/0."
  }
}

variable "domain_name" {
  description = "Host name users open; its DNS A record points to the load balancer address."
  type        = string

  validation {
    condition     = can(regex("^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\\.)+[a-z]{2,}$", var.domain_name))
    error_message = "domain_name must be a lowercase DNS name."
  }
}

variable "default_tenant" {
  type = string

  validation {
    condition     = can(regex("^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$", var.default_tenant))
    error_message = "default_tenant must be a tenant ID."
  }
}

variable "breakglass_enabled" {
  type    = bool
  default = true
}

# --- Images

variable "backend_image" {
  description = "Backend image pinned by digest (api, worker, migrate)."
  type        = string

  validation {
    condition     = can(regex("@sha256:[0-9a-f]{64}$", var.backend_image))
    error_message = "backend_image must be pinned by digest (...@sha256:<64 hex>)."
  }
}

variable "ingest_image" {
  description = "Ingest image pinned by digest."
  type        = string

  validation {
    condition     = can(regex("@sha256:[0-9a-f]{64}$", var.ingest_image))
    error_message = "ingest_image must be pinned by digest (...@sha256:<64 hex>)."
  }
}

# --- Database

variable "db_tier" {
  description = "Cloud SQL machine type, for example db-custom-1-3840 (dev) or db-custom-2-7680."
  type        = string
  default     = "db-custom-2-7680"
}

variable "db_disk_gib" {
  type    = number
  default = 50
}

variable "db_high_availability" {
  description = "Regional instance with a standby in another zone. Required in prod."
  type        = bool
  default     = false

  validation {
    condition     = var.db_high_availability || var.environment != "prod"
    error_message = "prod requires db_high_availability = true."
  }
}

variable "db_backup_retention" {
  description = "Number of daily backups kept."
  type        = number
  default     = 14

  validation {
    condition     = var.db_backup_retention >= 7 && var.db_backup_retention <= 365
    error_message = "db_backup_retention must be between 7 and 365."
  }
}

# --- Data retention

variable "audit_retention_days" {
  description = "Retention policy of the audit bucket. Confirm with the customer's compliance requirements."
  type        = number
  default     = 1825

  validation {
    condition     = var.audit_retention_days >= 1 && floor(var.audit_retention_days) == var.audit_retention_days
    error_message = "audit_retention_days must be a positive whole number."
  }
  validation {
    condition     = var.environment == "dev" || var.audit_retention_days >= 365
    error_message = "audit_retention_days must be at least 365 in stg and prod."
  }
}

variable "alarm_emails" {
  type    = list(string)
  default = []
}

# --- Runtime

variable "task_sizes" {
  description = "CPU and memory of each workload. A job's in-memory work volume counts against its memory."
  type = object({
    api     = object({ cpu = string, memory = string })
    worker  = object({ cpu = string, memory = string })
    migrate = object({ cpu = string, memory = string })
    ingest  = object({ cpu = string, memory = string })
  })
  default = {
    api     = { cpu = "1", memory = "1Gi" }
    worker  = { cpu = "1", memory = "512Mi" }
    migrate = { cpu = "1", memory = "1Gi" }
    ingest  = { cpu = "8", memory = "32Gi" }
  }
}

variable "ingest_work_gib" {
  description = "Size of the in-memory /work volume of the ingest job, taken from its memory."
  type        = number
  default     = 8
}

variable "duckdb_memory_limit" {
  type    = string
  default = "16GB"
}

variable "api_min_instances" {
  type    = number
  default = 1
}

variable "ingest_timeout_seconds" {
  type    = number
  default = 14400
}

variable "drain_schedule" {
  description = "Cloud Scheduler cron (UTC) of the job that runs queued runs whose start request failed."
  type        = string
  default     = "0 * * * *"
}

variable "scheduled_tenants" {
  description = "Tenants whose pipeline runs on run_schedule (UTC)."
  type        = list(string)
  default     = []
}

variable "run_schedule" {
  type    = string
  default = "0 2 * * *"
}

# --- Secrets and notifications

variable "sso_client_secrets" {
  description = "Secret Manager secret IDs the API may read, for OIDC client secrets (configure-sso -client-secret-ref gcp-sm:...)."
  type        = list(string)
  default     = []
}

variable "notifications" {
  description = "email_transport (none or smtp), email_from, smtp_address (host:port), smtp_username, smtp_password_secret (Secret Manager secret ID created by this module) and webhook_hosts."
  type = object({
    email_transport      = optional(string, "none")
    email_from           = optional(string, "")
    smtp_address         = optional(string, "")
    smtp_username        = optional(string, "")
    smtp_password_secret = optional(string, "")
    webhook_hosts        = optional(list(string), [])
  })
  default = {}

  validation {
    condition     = contains(["none", "smtp"], var.notifications.email_transport)
    error_message = "notifications.email_transport must be none or smtp on GCP."
  }
}

# --- Optimization Playbooks

variable "remediation_mode" {
  description = "Optimization Playbooks (ADR-0017). off (default): the cell only reads. assisted: the ingest job also reads the state of resources for playbook plans and verification. A cell on Google Cloud has one ingest identity, so it never starts customer automation: managed needs a cell on AWS."
  type        = string
  default     = "off"

  validation {
    condition     = contains(["off", "assisted"], var.remediation_mode)
    error_message = "remediation_mode must be off or assisted on Google Cloud; managed remediation needs a cell on AWS."
  }
}