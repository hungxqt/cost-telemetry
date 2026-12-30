mock_provider "aws" {
  mock_data "aws_partition" {
    defaults = { partition = "aws" }
  }
  mock_data "aws_iam_policy_document" {
    defaults = { json = "{}" }
  }
}

variables {
  github_repository = "owner/repository"
  environment       = "prod"
  state_bucket_name = "state-bucket-placeholder"
  state_key_prefix  = "cells/cell-a/prod/"
  state_kms_key_arn = "arn:aws:kms:ap-southeast-1:123456789012:key/0f1e2d3c-4b5a-6978-8a9b-0c1d2e3f4a5b"
}

run "separate_plan_and_deploy_trust" {
  command = plan

  assert {
    condition     = one([for c in data.aws_iam_policy_document.trust["plan"].statement[0].condition : c.values[0] if c.variable == "token.actions.githubusercontent.com:sub"]) == "repo:owner/repository:environment:prod-plan"
    error_message = "The plan role must trust only the <env>-plan GitHub environment."
  }
  assert {
    condition     = one([for c in data.aws_iam_policy_document.trust["deploy"].statement[0].condition : c.values[0] if c.variable == "token.actions.githubusercontent.com:sub"]) == "repo:owner/repository:environment:prod"
    error_message = "The deploy role must trust only the <env> GitHub environment."
  }
  assert {
    condition     = aws_iam_role.this["plan"].name == "ct-prod-github-plan" && aws_iam_role.this["deploy"].name == "ct-prod-github-deploy"
    error_message = "Role names must be <prefix>-<env>-github-<plan|deploy>."
  }
  assert {
    condition     = aws_iam_role.this["deploy"].max_session_duration == 3600
    error_message = "Sessions must last at most one hour."
  }
}

run "existing_provider_required_when_not_created" {
  command = plan

  variables {
    create_oidc_provider = false
  }

  expect_failures = [var.existing_oidc_provider_arn]
}

run "rejects_malformed_repository" {
  command = plan

  variables {
    github_repository = "not-a-repository"
  }

  expect_failures = [var.github_repository]
}

run "roles_use_the_state_key_through_s3" {
  command = plan

  assert {
    condition = anytrue([for s in data.aws_iam_policy_document.state.statement : (
      s.sid == "UseStateKeyThroughS3" &&
      length(s.resources) == 1 && contains(s.resources, "arn:aws:kms:ap-southeast-1:123456789012:key/0f1e2d3c-4b5a-6978-8a9b-0c1d2e3f4a5b") &&
      anytrue([for c in s.condition : c.variable == "kms:ViaService" && length(c.values) == 1 && contains(c.values, "s3.ap-southeast-1.amazonaws.com")])
    )])
    error_message = "Both roles must be able to use the state key, through S3 in the key's region only."
  }
  assert {
    condition     = contains(data.aws_iam_policy_document.plan_deny_data.statement[0].not_resources, "arn:aws:kms:ap-southeast-1:123456789012:key/0f1e2d3c-4b5a-6978-8a9b-0c1d2e3f4a5b")
    error_message = "The plan role's data-plane deny must not block decrypting the state."
  }
}

run "rejects_a_state_key_that_is_not_a_kms_key" {
  command = plan

  variables {
    state_kms_key_arn = "alias/ct-tfstate"
  }

  expect_failures = [var.state_kms_key_arn]
}
