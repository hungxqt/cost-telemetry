# Plan-only tests with a mocked Google provider: no credentials, no resources.
mock_provider "google" {
  mock_data "google_project" {
    defaults = { number = "123456789012" }
  }
  mock_resource "google_iam_workload_identity_pool_provider" {
    defaults = { name = "projects/123456789012/locations/global/workloadIdentityPools/cost-telemetry/providers/cost-telemetry-source" }
  }
  mock_resource "google_service_account" {
    defaults = {
      email = "ct-cost-read@pool-project.iam.gserviceaccount.com"
      name  = "projects/pool-project/serviceAccounts/ct-cost-read@pool-project.iam.gserviceaccount.com"
    }
  }
}

variables {
  pool_project_id    = "pool-project"
  billing_project_id = "billing-project"
  focus_dataset_id   = "gcp_billing_immutable_0d3e00_000000_00a001_us"
  job_project_id     = "billing-project"
  issuer             = "https://issuer.example.com/111122223333"
  subject            = "arn:aws:iam::111122223333:role/ct-cell-prod-t-acme"
  audience           = "ct-src-0123456789abcdef0123456789abcdef"
}

run "trusts_only_the_source" {
  command = apply

  assert {
    condition     = google_iam_workload_identity_pool_provider.this.attribute_condition == "assertion.sub == \"arn:aws:iam::111122223333:role/ct-cell-prod-t-acme\""
    error_message = "Only the tenant's role may federate."
  }
  assert {
    condition     = one(google_iam_workload_identity_pool_provider.this.oidc).allowed_audiences == tolist(["ct-src-0123456789abcdef0123456789abcdef"]) && one(google_iam_workload_identity_pool_provider.this.oidc).issuer_uri == "https://issuer.example.com/111122223333"
    error_message = "The provider accepts the cell's issuer and this source's audience only."
  }
  assert {
    condition     = google_service_account_iam_member.federated.member == "principal://iam.googleapis.com/projects/123456789012/locations/global/workloadIdentityPools/cost-telemetry/subject/arn:aws:iam::111122223333:role/ct-cell-prod-t-acme"
    error_message = "Only the federated subject may impersonate the service account."
  }
  assert {
    condition     = google_bigquery_dataset_iam_member.focus.role == "roles/bigquery.dataViewer" && google_project_iam_member.jobs.role == "roles/bigquery.jobUser" && length(google_bigquery_dataset_iam_member.standard) == 0
    error_message = "The service account reads the FOCUS dataset and runs jobs, nothing more."
  }
  assert {
    condition     = output.wif_provider == "//iam.googleapis.com/projects/123456789012/locations/global/workloadIdentityPools/cost-telemetry/providers/cost-telemetry-source"
    error_message = "wif_provider must be the full provider resource name."
  }
}

run "rejects_a_bad_audience" {
  command = plan

  variables {
    audience = "api://AzureADTokenExchange"
  }

  expect_failures = [var.audience]
}
