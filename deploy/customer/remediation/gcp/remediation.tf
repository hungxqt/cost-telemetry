# Cost Telemetry managed remediation in Google Cloud (Optimization Playbooks,
# ADR-0017). Opt-in. You own everything here:
#
#   - two workflows, ct-compute-stop and its rollback ct-compute-start, in a
#     project of your choice (keep it dedicated: the trigger account may start
#     every workflow in it);
#   - a trigger service account that the cell acts as. It can start, read and
#     cancel workflow executions and nothing else: it cannot change a resource;
#   - a service account the workflows run as, with a custom role that can
#     only read, stop and start Compute Engine instances in target_projects.
#
#   terraform init
#   terraform apply -var-file=remediation.tfvars
#
# Only the cell's remediation role for your tenant (remediation_subject) may
# act as the trigger account. The role that reads cost data cannot: apply
# ../../gcp/cost-read.tf with the same remediation_subject so that the pool
# provider accepts the remediation role, and keep the two accounts apart. The
# cell refuses a connection whose service account is the reader's.

terraform {
  required_version = ">= 1.10"
  required_providers {
    google = {
      source  = "hashicorp/google"
      version = ">= 6.0, < 8.0"
    }
  }
}

variable "project_id" {
  description = "Project that holds the workflows and the two service accounts."
  type        = string
}

variable "location" {
  description = "Region of the workflows, for example asia-southeast1 (location of the remediation connection)."
  type        = string

  validation {
    condition     = can(regex("^[a-z]+-[a-z]+[0-9]+$", var.location))
    error_message = "location must be a region such as asia-southeast1."
  }
}

variable "pool_project_id" {
  description = "Project of the workload identity pool created by cost-read.tf."
  type        = string
}

variable "pool_id" {
  description = "Workload identity pool ID used by cost-read.tf."
  type        = string
  default     = "cost-telemetry"
}

variable "remediation_subject" {
  description = "ARN of the cell's remediation role for your tenant (Terraform output remediation_role_arns of the cell). It is not the role that reads."
  type        = string

  validation {
    condition     = can(regex("^arn:aws[a-z-]*:iam::[0-9]{12}:role/[A-Za-z0-9+=,.@_-]+$", var.remediation_subject))
    error_message = "remediation_subject must be an IAM role ARN without a path."
  }
}

variable "target_projects" {
  description = "Projects whose Compute Engine instances the workflows may stop and start."
  type        = list(string)

  validation {
    condition     = length(var.target_projects) > 0 && alltrue([for p in var.target_projects : can(regex("^[a-z][a-z0-9-]{4,28}[a-z0-9]$", p))])
    error_message = "target_projects must list at least one project ID."
  }
}

variable "automation_state" {
  description = "Your kill switch: blocked makes every workflow stop before it changes anything."
  type        = string
  default     = "allowed"

  validation {
    condition     = contains(["allowed", "blocked"], var.automation_state)
    error_message = "automation_state must be allowed or blocked."
  }
}

variable "trigger_account_id" {
  description = "Account ID of the service account the cell acts as (service_account of the remediation connection)."
  type        = string
  default     = "ct-remediation-trigger"
}

variable "workflow_account_id" {
  description = "Account ID of the service account the workflows run as."
  type        = string
  default     = "ct-remediation-run"
}

data "google_project" "pool" {
  project_id = var.pool_project_id
}

locals {
  workflows = {
    "ct-compute-stop"  = "Stop one Compute Engine instance labelled ct-remediation=allowed."
    "ct-compute-start" = "Start one Compute Engine instance labelled ct-remediation=allowed (rollback of ct-compute-stop)."
  }
}

resource "google_service_account" "trigger" {
  project      = var.project_id
  account_id   = var.trigger_account_id
  display_name = "Cost Telemetry remediation trigger"
  description  = "Starts, reads and cancels executions of the Cost Telemetry workflows. Cannot change a resource."
}

resource "google_service_account" "workflow" {
  project      = var.project_id
  account_id   = var.workflow_account_id
  display_name = "Cost Telemetry remediation workflows"
  description  = "Identity of the Cost Telemetry workflows: reads, stops and starts instances in the target projects."
}

# Only the remediation role may act as the trigger account. The subject of
# the role that reads is not a member.
resource "google_service_account_iam_member" "trigger_federated" {
  service_account_id = google_service_account.trigger.name
  role               = "roles/iam.workloadIdentityUser"
  member             = "principal://iam.googleapis.com/projects/${data.google_project.pool.number}/locations/global/workloadIdentityPools/${var.pool_id}/subject/${var.remediation_subject}"
}

# Start, read and cancel executions. Workflows has no IAM policy per
# workflow, so the role is on the project: keep the project dedicated.
resource "google_project_iam_member" "trigger_invoker" {
  project = var.project_id
  role    = "roles/workflows.invoker"
  member  = "serviceAccount:${google_service_account.trigger.email}"
}

# What the workflows may do in a target project. No delete, no create, no
# change of machine type, disks or metadata.
resource "google_project_iam_custom_role" "power" {
  for_each    = toset(var.target_projects)
  project     = each.key
  role_id     = "costTelemetryInstancePower"
  title       = "Cost Telemetry instance power operator"
  description = "Read, stop and start Compute Engine instances. Used by the Cost Telemetry workflows."
  permissions = [
    "compute.instances.get",
    "compute.instances.start",
    "compute.instances.stop",
    "compute.zoneOperations.get",
  ]
}

resource "google_project_iam_member" "power" {
  for_each = google_project_iam_custom_role.power
  project  = each.key
  role     = each.value.id
  member   = "serviceAccount:${google_service_account.workflow.email}"
}

# Workflows writes its execution logs with the workflow's account.
resource "google_project_iam_member" "logs" {
  project = var.project_id
  role    = "roles/logging.logWriter"
  member  = "serviceAccount:${google_service_account.workflow.email}"
}

resource "google_workflows_workflow" "this" {
  for_each        = local.workflows
  project         = var.project_id
  region          = var.location
  name            = each.key
  description     = each.value
  service_account = google_service_account.workflow.id
  call_log_level  = "LOG_ERRORS_ONLY"
  source_contents = file("${path.module}/workflows/${each.key}.yaml")

  # Read by every workflow before it changes anything.
  user_env_vars = {
    CT_AUTOMATION_STATE = var.automation_state
    CT_TARGET_PROJECTS  = join(",", var.target_projects)
  }
}

output "service_account" {
  description = "service_account of the remediation connection."
  value       = google_service_account.trigger.email
}

output "location" {
  description = "location of the remediation connection."
  value       = var.location
}

output "project_id" {
  description = "Project of the remediation connection."
  value       = var.project_id
}
