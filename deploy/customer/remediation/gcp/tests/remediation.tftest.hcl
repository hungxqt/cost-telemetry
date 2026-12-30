# Plan-only tests with a mocked Google provider: no credentials, no resources.
mock_provider "google" {
  mock_data "google_project" {
    defaults = { number = "123456789012" }
  }
  mock_resource "google_service_account" {
    defaults = {
      email = "ct-remediation@ops-project.iam.gserviceaccount.com"
      name  = "projects/ops-project/serviceAccounts/ct-remediation@ops-project.iam.gserviceaccount.com"
      id    = "projects/ops-project/serviceAccounts/ct-remediation@ops-project.iam.gserviceaccount.com"
    }
  }
  mock_resource "google_project_iam_custom_role" {
    defaults = { id = "projects/dev-project/roles/costTelemetryInstancePower" }
  }
}

variables {
  project_id          = "ops-project"
  location            = "asia-southeast1"
  pool_project_id     = "pool-project"
  remediation_subject = "arn:aws:iam::111122223333:role/ct-cell-prod-r-acme"
  target_projects     = ["dev-project"]
}

run "only_the_remediation_role_acts_as_the_trigger_account" {
  command = apply

  assert {
    condition     = google_service_account_iam_member.trigger_federated.member == "principal://iam.googleapis.com/projects/123456789012/locations/global/workloadIdentityPools/cost-telemetry/subject/arn:aws:iam::111122223333:role/ct-cell-prod-r-acme" && google_service_account_iam_member.trigger_federated.role == "roles/iam.workloadIdentityUser"
    error_message = "Only the remediation role's subject may act as the trigger account."
  }
  assert {
    condition     = google_project_iam_member.trigger_invoker.role == "roles/workflows.invoker" && google_project_iam_member.trigger_invoker.project == "ops-project"
    error_message = "The trigger account starts workflows in the workflow project and has no other role."
  }
}

run "workflows_can_only_stop_and_start_instances" {
  command = apply

  assert {
    condition     = google_project_iam_custom_role.power["dev-project"].permissions == toset(["compute.instances.get", "compute.instances.start", "compute.instances.stop", "compute.zoneOperations.get"])
    error_message = "The workflows' role reads, stops and starts instances; it cannot delete or reconfigure them."
  }
  assert {
    condition     = keys(google_workflows_workflow.this) == ["ct-compute-start", "ct-compute-stop"] && alltrue([for w in google_workflows_workflow.this : w.service_account == google_service_account.workflow.id])
    error_message = "The two workflows run as the workflow account, with the names the playbooks use."
  }
  assert {
    condition = alltrue([for w in google_workflows_workflow.this : w.user_env_vars["CT_AUTOMATION_STATE"] == "allowed" && w.user_env_vars["CT_TARGET_PROJECTS"] == "dev-project" &&
    strcontains(w.source_contents, "CT_AUTOMATION_STATE") && strcontains(w.source_contents, "ct-protect") && strcontains(w.source_contents, "ct-remediation")])
    error_message = "Every workflow checks the kill switch, the target projects and the labels."
  }
  assert {
    condition     = alltrue([for w in google_workflows_workflow.this : !strcontains(w.source_contents, "instances.delete") && !strcontains(w.source_contents, "disks.")])
    error_message = "No workflow deletes an instance or touches a disk."
  }
}

run "kill_switch_reaches_the_workflows" {
  command = plan

  variables {
    automation_state = "blocked"
  }

  assert {
    condition     = alltrue([for w in google_workflows_workflow.this : w.user_env_vars["CT_AUTOMATION_STATE"] == "blocked"])
    error_message = "automation_state must reach every workflow."
  }
}

run "rejects_a_subject_with_a_path" {
  command = plan

  variables {
    remediation_subject = "arn:aws:iam::111122223333:role/ct/cell/ingest"
  }

  expect_failures = [var.remediation_subject]
}

run "needs_a_target_project" {
  command = plan

  variables {
    target_projects = []
  }

  expect_failures = [var.target_projects]
}
