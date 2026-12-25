variable "name_prefix" {
  description = "Short prefix for every resource name."
  type        = string
  default     = "ct"

  validation {
    condition     = can(regex("^[a-z][a-z0-9]{1,9}$", var.name_prefix))
    error_message = "name_prefix must be 2-10 lowercase letters or digits, starting with a letter."
  }
}

variable "cell_id" {
  description = "Identifier of the cell, unique within the AWS account and environment."
  type        = string

  validation {
    condition     = can(regex("^[a-z0-9]([a-z0-9-]{0,18}[a-z0-9])?$", var.cell_id))
    error_message = "cell_id must be 1-20 lowercase letters, digits or hyphens, not starting or ending with a hyphen."
  }
}

variable "environment" {
  description = "Deployment environment: dev, stg or prod."
  type        = string

  validation {
    condition     = contains(["dev", "stg", "prod"], var.environment)
    error_message = "environment must be dev, stg or prod."
  }
}

variable "deployment_model" {
  description = "dedicated (one customer per cell, provider-managed account), pooled (several tenants) or customer_hosted (customer's account)."
  type        = string
  default     = "dedicated"

  validation {
    condition     = contains(["dedicated", "pooled", "customer_hosted"], var.deployment_model)
    error_message = "deployment_model must be dedicated, pooled or customer_hosted."
  }
}

variable "allow_destroy" {
  description = "Allow terraform destroy to delete non-empty buckets and repositories. Only permitted in dev."
  type        = bool
  default     = false

  validation {
    condition     = !var.allow_destroy || var.environment == "dev"
    error_message = "allow_destroy is only permitted in dev."
  }
}

variable "audit_retention_days" {
  description = "S3 Object Lock retention for the audit archive. Confirm with the customer's compliance requirements."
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
  description = "CloudWatch Logs retention for application logs."
  type        = number
  default     = 365

  validation {
    condition     = contains([1, 3, 5, 7, 14, 30, 60, 90, 120, 150, 180, 365, 400, 545, 731, 1096, 1827, 2192, 2557, 2922, 3288, 3653], var.log_retention_days)
    error_message = "log_retention_days must be a value accepted by CloudWatch Logs."
  }
}

variable "kms_deletion_window_days" {
  description = "Waiting period before a scheduled KMS key deletion completes."
  type        = number
  default     = 30

  validation {
    condition     = var.kms_deletion_window_days >= 7 && var.kms_deletion_window_days <= 30
    error_message = "kms_deletion_window_days must be between 7 and 30."
  }
}

variable "ecr_keep_images" {
  description = "Number of images kept in the backend repository; older images expire."
  type        = number
  default     = 50

  validation {
    condition     = var.ecr_keep_images >= 10
    error_message = "ecr_keep_images must be at least 10 so that rollback targets remain available."
  }
}
