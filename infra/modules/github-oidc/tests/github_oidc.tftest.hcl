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
