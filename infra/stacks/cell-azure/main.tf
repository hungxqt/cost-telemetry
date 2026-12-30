# Root stack for one dedicated cell on Azure (ADR-0015). Every value that
# identifies a subscription, region or customer is an input.
#
#   terraform init -backend-config=backend.hcl        # from backend.hcl.example
#   terraform plan -var-file=env/<env>.tfvars         # from env/*.tfvars.example
#
# First deployment and operations: docs/runbooks/azure-cell.md.

terraform {
  required_version = ">= 1.10"
  required_providers {
    azurerm = {
      source  = "hashicorp/azurerm"
      version = ">= 5.16, < 6.0"
    }
  }
  backend "azurerm" {}
}

variable "subscription_id" {
  description = "Subscription the stack may change."
  type        = string

  validation {
    condition     = can(regex("^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$", var.subscription_id))
    error_message = "subscription_id must be a lowercase GUID."
  }
}

variable "location" {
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

variable "registry_server" {
  type = string
}

variable "registry_id" {
  type    = string
  default = ""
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
  description = "Optional runtime settings: vnet_cidr, ingress (internal or external), allowed_ingress_cidrs, db_sku_name, db_storage_mb, db_high_availability, api_min_replicas, scheduled_tenants, run_cron."
  type = object({
    vnet_cidr             = optional(string, "10.50.0.0/16")
    ingress               = optional(string, "internal")
    allowed_ingress_cidrs = optional(list(string), [])
    db_sku_name           = optional(string, "GP_Standard_D2ds_v5")
    db_storage_mb         = optional(number, 65536)
    db_high_availability  = optional(bool, false)
    api_min_replicas      = optional(number, 2)
    scheduled_tenants     = optional(list(string), [])
    run_cron              = optional(string, "0 2 * * *")
  })
  default = {}
}

variable "remediation_mode" {
  description = "Optimization Playbooks (ADR-0017): off or assisted. Managed remediation needs a cell on AWS."
  type        = string
  default     = "off"
}

variable "notifications" {
  description = "Optional notification settings: email_transport (none or smtp), email_from, smtp_address, smtp_username, smtp_password_secret (secret name in the cell's Key Vault), webhook_hosts."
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

variable "tags" {
  type    = map(string)
  default = {}
}

provider "azurerm" {
  subscription_id     = var.subscription_id
  storage_use_azuread = true

  features {
    resource_group {
      # The management lock and allow_destroy decide; a non-empty group is
      # never deleted by accident.
      prevent_deletion_if_contains_resources = !var.allow_destroy
    }
    key_vault {
      purge_soft_delete_on_destroy = var.allow_destroy
    }
  }
}

module "cell" {
  source = "../../modules/cell-azure"

  cell_id              = var.cell_id
  environment          = var.environment
  location             = var.location
  allow_destroy        = var.allow_destroy
  domain_name          = var.domain_name
  default_tenant       = var.default_tenant
  registry_server      = var.registry_server
  registry_id          = var.registry_id
  backend_image        = var.backend_image
  ingest_image         = var.ingest_image
  alarm_emails         = var.alarm_emails
  audit_retention_days = var.audit_retention_days
  tags                 = var.tags

  vnet_cidr             = var.runtime.vnet_cidr
  ingress               = var.runtime.ingress
  allowed_ingress_cidrs = var.runtime.allowed_ingress_cidrs
  db_sku_name           = var.runtime.db_sku_name
  db_storage_mb         = var.runtime.db_storage_mb
  db_high_availability  = var.runtime.db_high_availability
  api_min_replicas      = var.runtime.api_min_replicas
  scheduled_tenants     = var.runtime.scheduled_tenants
  run_cron              = var.runtime.run_cron

  notifications = var.notifications

  remediation_mode = var.remediation_mode
}

output "cell" {
  value = {
    name                 = module.cell.name
    resource_group_name  = module.cell.resource_group_name
    api_fqdn             = module.cell.api_fqdn
    job_names            = module.cell.job_names
    ingest_job_id        = module.cell.ingest_job_id
    identities           = module.cell.identities
    postgres_fqdn        = module.cell.postgres_fqdn
    storage_account_name = module.cell.storage_account_name
    key_vault_uri        = module.cell.key_vault_uri
    tenant_id            = module.cell.tenant_id
  }
}
