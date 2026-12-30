# Inputs of a dedicated cell on Azure (ADR-0015). Names, regions and
# identities are inputs; nothing about a customer is hardcoded.

variable "name_prefix" {
  description = "Short prefix for every resource name."
  type        = string
  default     = "ct"

  validation {
    condition     = can(regex("^[a-z][a-z0-9]{1,5}$", var.name_prefix))
    error_message = "name_prefix must be 2-6 lowercase letters or digits, starting with a letter (Azure name limits)."
  }
}

variable "cell_id" {
  description = "Identifier of the cell, unique within the subscription and environment."
  type        = string

  validation {
    condition     = can(regex("^[a-z0-9]{1,8}$", var.cell_id))
    error_message = "cell_id must be 1-8 lowercase letters or digits (Container Apps and storage name limits)."
  }
}

variable "environment" {
  type = string

  validation {
    condition     = contains(["dev", "stg", "prod"], var.environment)
    error_message = "environment must be dev, stg or prod."
  }
}

variable "location" {
  description = "Azure region of the cell, for example southeastasia."
  type        = string
}

variable "tags" {
  type    = map(string)
  default = {}
}

variable "allow_destroy" {
  description = "Allow terraform destroy to delete the resource group with data in it. Only permitted in dev."
  type        = bool
  default     = false

  validation {
    condition     = !var.allow_destroy || var.environment == "dev"
    error_message = "allow_destroy is only permitted in dev."
  }
}

# --- Network and ingress

variable "vnet_cidr" {
  type    = string
  default = "10.50.0.0/16"

  validation {
    condition     = can(cidrhost(var.vnet_cidr, 0)) && tonumber(split("/", var.vnet_cidr)[1]) <= 20
    error_message = "vnet_cidr must be an IPv4 CIDR of /20 or larger."
  }
}

variable "ingress" {
  description = "internal: the Container Apps environment is reachable only in the VNet, behind the customer's Application Gateway WAF or Front Door. external: public with allowed_ingress_cidrs (dev only)."
  type        = string
  default     = "internal"

  validation {
    condition     = contains(["internal", "external"], var.ingress)
    error_message = "ingress must be internal or external."
  }
  validation {
    condition     = var.ingress == "internal" || var.environment == "dev"
    error_message = "stg and prod require ingress = internal with the customer's WAF in front (ADR-0015)."
  }
}

variable "allowed_ingress_cidrs" {
  description = "Client CIDRs allowed to reach the API with external ingress."
  type        = list(string)
  default     = []

  validation {
    condition     = alltrue([for c in var.allowed_ingress_cidrs : can(cidrhost(c, 0)) && c != "0.0.0.0/0"])
    error_message = "allowed_ingress_cidrs must be IPv4 CIDRs other than 0.0.0.0/0."
  }
}

variable "domain_name" {
  description = "Host name users open; TLS for it ends at the customer's front door."
  type        = string

  validation {
    condition     = can(regex("^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\\.)+[a-z]{2,}$", var.domain_name))
    error_message = "domain_name must be a lowercase DNS name."
  }
}

variable "default_tenant" {
  description = "The cell's tenant, used for sign-in when none is given."
  type        = string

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

variable "registry_server" {
  description = "Login server of the registry that holds the images, for example contoso.azurecr.io."
  type        = string
}

variable "registry_id" {
  description = "Resource ID of that Azure Container Registry; when set, the cell's identities get AcrPull on it."
  type        = string
  default     = ""
}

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

variable "db_sku_name" {
  description = "Flexible server SKU, for example B_Standard_B2s (dev) or GP_Standard_D2ds_v5."
  type        = string
  default     = "GP_Standard_D2ds_v5"
}

variable "db_storage_mb" {
  type    = number
  default = 65536
}

variable "db_high_availability" {
  description = "Zone-redundant standby. Required in prod."
  type        = bool
  default     = false

  validation {
    condition     = var.db_high_availability || var.environment != "prod"
    error_message = "prod requires db_high_availability = true."
  }
}

variable "db_backup_retention_days" {
  type    = number
  default = 14

  validation {
    condition     = var.db_backup_retention_days >= 7 && var.db_backup_retention_days <= 35
    error_message = "db_backup_retention_days must be between 7 and 35."
  }
}

# --- Data retention and logs

variable "audit_retention_days" {
  description = "Time-based immutability of the audit archive. Confirm with the customer's compliance requirements."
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

variable "log_retention_days" {
  type    = number
  default = 90

  validation {
    condition     = var.log_retention_days >= 30 && var.log_retention_days <= 730
    error_message = "log_retention_days must be between 30 and 730."
  }
}

variable "alarm_emails" {
  description = "Addresses of the alert action group."
  type        = list(string)
  default     = []
}

# --- Runtime

variable "task_sizes" {
  description = "vCPU and memory of each app and job. Consumption allows at most 4 vCPU and 8Gi."
  type = object({
    api     = object({ cpu = number, memory = string })
    worker  = object({ cpu = number, memory = string })
    migrate = object({ cpu = number, memory = string })
    ingest  = object({ cpu = number, memory = string })
  })
  default = {
    api     = { cpu = 0.5, memory = "1Gi" }
    worker  = { cpu = 0.25, memory = "0.5Gi" }
    migrate = { cpu = 0.5, memory = "1Gi" }
    ingest  = { cpu = 4, memory = "8Gi" }
  }
}

variable "api_min_replicas" {
  type    = number
  default = 2
}

variable "duckdb_memory_limit" {
  type    = string
  default = "6GB"
}

variable "ingest_timeout_seconds" {
  description = "Longest run of one ingest job execution."
  type        = number
  default     = 14400
}

variable "drain_cron" {
  description = "Schedule of the job that runs queued pipeline runs whose start request failed. Each execution uses the ingest size."
  type        = string
  default     = "0 * * * *"
}

variable "scheduled_tenants" {
  description = "Tenants whose pipeline runs on run_cron (UTC)."
  type        = list(string)
  default     = []
}

variable "run_cron" {
  type    = string
  default = "0 2 * * *"
}

# --- Notifications

variable "notifications" {
  description = "email_transport (none or smtp), email_from, smtp_address (host:port), smtp_username, smtp_password_secret (name of a secret in the cell's Key Vault) and webhook_hosts."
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
    error_message = "notifications.email_transport must be none or smtp on Azure."
  }
}

# --- Optimization Playbooks

variable "remediation_mode" {
  description = "Optimization Playbooks (ADR-0017). off (default): the cell only reads. assisted: the ingest job also reads the state of resources for playbook plans and verification. A cell on Azure has one ingest identity, so it never starts customer automation: managed needs a cell on AWS."
  type        = string
  default     = "off"

  validation {
    condition     = contains(["off", "assisted"], var.remediation_mode)
    error_message = "remediation_mode must be off or assisted on Azure; managed remediation needs a cell on AWS."
  }
}