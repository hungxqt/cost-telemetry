# Inputs of the phase 1 runtime: network, database, compute, load balancer and
# the ingest pipeline.

variable "vpc_cidr" {
  description = "CIDR block of the cell VPC. Choose one that does not overlap networks the cell must reach."
  type        = string
  default     = "10.40.0.0/16"

  validation {
    condition     = can(cidrhost(var.vpc_cidr, 0)) && tonumber(split("/", var.vpc_cidr)[1]) <= 20
    error_message = "vpc_cidr must be a valid IPv4 CIDR of /20 or larger."
  }
}

variable "az_count" {
  description = "Availability Zones used by the cell (2 or 3)."
  type        = number
  default     = 2

  validation {
    condition     = contains([2, 3], var.az_count)
    error_message = "az_count must be 2 or 3."
  }
}

variable "egress" {
  description = "nat: private subnets reach the Internet through NAT gateways. none: no Internet path; AWS APIs through VPC endpoints (restricted customer networks). With none, Cost Explorer reconciliation is unavailable."
  type        = string
  default     = "nat"

  validation {
    condition     = contains(["nat", "none"], var.egress)
    error_message = "egress must be nat or none."
  }
}

variable "nat_gateway_per_az" {
  description = "One NAT gateway per AZ (true) or one shared gateway (false). Default: true in prod only."
  type        = bool
  default     = null
}

variable "alb_internet_facing" {
  description = "Expose the load balancer to the Internet. Default is an internal load balancer."
  type        = bool
  default     = false
}

variable "allowed_ingress_cidrs" {
  description = "Client CIDRs allowed to reach the load balancer on HTTPS."
  type        = list(string)
  default     = []

  validation {
    condition     = alltrue([for c in var.allowed_ingress_cidrs : can(cidrhost(c, 0))])
    error_message = "allowed_ingress_cidrs must contain valid CIDRs."
  }
}

variable "certificate_arn" {
  description = "ACM certificate of the HTTPS listener."
  type        = string

  validation {
    condition     = can(regex("^arn:aws[a-z-]*:acm:[a-z0-9-]+:[0-9]{12}:certificate/[0-9a-f-]+$", var.certificate_arn))
    error_message = "certificate_arn must be an ACM certificate ARN."
  }
}

variable "backend_image" {
  description = "Backend image (api, worker, migrate) pinned by digest: <repository>@sha256:<digest>."
  type        = string

  validation {
    condition     = can(regex("^[^@\\s]+@sha256:[0-9a-f]{64}$", var.backend_image))
    error_message = "backend_image must be pinned by digest (<repository>@sha256:<64 hex>)."
  }
}

variable "ingest_image" {
  description = "Ingest image (DuckDB, CGO) pinned by digest."
  type        = string

  validation {
    condition     = can(regex("^[^@\\s]+@sha256:[0-9a-f]{64}$", var.ingest_image))
    error_message = "ingest_image must be pinned by digest (<repository>@sha256:<64 hex>)."
  }
}

variable "db_instance_class" {
  description = "RDS instance class."
  type        = string
  default     = "db.t4g.medium"
}

variable "db_engine_version" {
  description = "PostgreSQL major version."
  type        = string
  default     = "18"
}

variable "db_multi_az" {
  description = "Run the database in two AZs. Default: true in prod only (NFR-AVL)."
  type        = bool
  default     = null
}

variable "db_allocated_storage_gib" {
  description = "Initial gp3 storage; autoscaling grows it up to db_max_allocated_storage_gib."
  type        = number
  default     = 50
}

variable "db_max_allocated_storage_gib" {
  description = "Upper bound of storage autoscaling."
  type        = number
  default     = 500
}

variable "db_backup_retention_days" {
  description = "Automated backup retention (point-in-time recovery window)."
  type        = number
  default     = 14

  validation {
    condition     = var.db_backup_retention_days >= 7 && var.db_backup_retention_days <= 35
    error_message = "db_backup_retention_days must be between 7 and 35."
  }
}

variable "api_desired_count" {
  description = "API tasks. Two or more spread across AZs."
  type        = number
  default     = 2
}

variable "task_sizes" {
  description = "CPU units and memory (MiB) of each task."
  type = object({
    api     = object({ cpu = number, memory = number })
    worker  = object({ cpu = number, memory = number })
    migrate = object({ cpu = number, memory = number })
    ingest  = object({ cpu = number, memory = number })
  })
  default = {
    api     = { cpu = 512, memory = 1024 }
    worker  = { cpu = 256, memory = 512 }
    migrate = { cpu = 256, memory = 512 }
    ingest  = { cpu = 2048, memory = 8192 }
  }
}

variable "ingest_ephemeral_storage_gib" {
  description = "Fargate ephemeral storage of the ingest task, sized from the tenant's largest billing period."
  type        = number
  default     = 50

  validation {
    condition     = var.ingest_ephemeral_storage_gib >= 21 && var.ingest_ephemeral_storage_gib <= 200
    error_message = "ingest_ephemeral_storage_gib must be between 21 and 200."
  }
}

variable "duckdb_memory_limit" {
  description = "DuckDB memory_limit inside the ingest task; keep it below the task memory."
  type        = string
  default     = "6GB"
}

variable "scheduled_tenants" {
  description = "Tenants whose pipeline runs on schedule_expression."
  type        = list(string)
  default     = []

  validation {
    condition     = alltrue([for t in var.scheduled_tenants : can(regex("^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$", t))])
    error_message = "scheduled_tenants must contain tenant IDs."
  }
}

variable "schedule_expression" {
  description = "EventBridge Scheduler expression of the pipeline. Data Exports refresh CUR 2.0 at least daily."
  type        = string
  default     = "cron(30 1/6 * * ? *)"
}

variable "customer_role_name_prefix" {
  description = "Name prefix of the read-only roles that customers create (see deploy/customer). The ingest task may assume only roles with this prefix."
  type        = string
  default     = "ct-cost-read"

  validation {
    condition     = can(regex("^[A-Za-z0-9+=,.@_-]{3,40}$", var.customer_role_name_prefix))
    error_message = "customer_role_name_prefix must be 3-40 IAM name characters."
  }
}

variable "cost_explorer_region" {
  description = "Region of the Cost Explorer endpoint used for reconciliation."
  type        = string
  default     = "us-east-1"
}

# --- Phase 2: identity, edge and monitoring

variable "domain_name" {
  description = "Host name users open, for example cost.example.com; must match certificate_arn. The OIDC redirect URI is https://<domain_name>/api/v1/auth/callback."
  type        = string

  validation {
    condition     = can(regex("^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\\.)+[a-z]{2,}$", var.domain_name))
    error_message = "domain_name must be a lowercase DNS name."
  }
}

variable "default_tenant" {
  description = "Tenant used when /api/v1/auth/login has no tenant parameter (Dedicated Cell: the customer's tenant)."
  type        = string
  default     = ""

  validation {
    condition     = var.default_tenant == "" || can(regex("^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$", var.default_tenant))
    error_message = "default_tenant must be a tenant ID."
  }
}

variable "waf_rate_limit_per_5min" {
  description = "Requests per client IP per five minutes before WAF blocks it."
  type        = number
  default     = 2000

  validation {
    condition     = var.waf_rate_limit_per_5min >= 100
    error_message = "waf_rate_limit_per_5min must be at least 100."
  }
}

variable "alarm_emails" {
  description = "E-mail addresses subscribed to the alarm topic (each must confirm)."
  type        = list(string)
  default     = []
}