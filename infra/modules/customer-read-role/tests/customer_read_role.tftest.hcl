mock_provider "aws" {
  mock_data "aws_partition" {
    defaults = { partition = "aws" }
  }
  mock_data "aws_region" {
    defaults = { region = "us-east-1" }
  }
  mock_data "aws_iam_policy_document" {
    defaults = { json = "{}" }
  }
}

variables {
  cell_ingest_role_arn = "arn:aws:iam::111122223333:role/ct/c1/prod/ct-c1-prod-ingest"
  external_id          = "ct-0123456789abcdef0123"
  export_bucket        = "example-cur-bucket"
  export_prefix        = "cur/main-export"
}

run "least_privilege_read" {
  command = plan

  assert {
    condition     = aws_iam_role.this.name == "ct-cost-read" && aws_iam_role.this.max_session_duration == 3600
    error_message = "Role name and session duration."
  }
}

run "rejects_role_outside_the_prefix" {
  command = plan

  variables {
    role_name = "admin"
  }

  expect_failures = [var.role_name]
}

run "rejects_short_external_id" {
  command = plan

  variables {
    external_id = "short"
  }

  expect_failures = [var.external_id]
}
