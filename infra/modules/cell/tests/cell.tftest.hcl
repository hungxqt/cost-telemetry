# Plan-only tests with a mocked AWS provider: no credentials, no resources.
mock_provider "aws" {
  mock_data "aws_caller_identity" {
    defaults = { account_id = "111122223333" }
  }
  mock_data "aws_partition" {
    defaults = { partition = "aws" }
  }
  mock_data "aws_region" {
    defaults = { region = "ap-southeast-1" }
  }
  mock_data "aws_iam_policy_document" {
    defaults = { json = "{}" }
  }
}

variables {
  cell_id     = "test-cell"
  environment = "dev"
}

run "dev_baseline" {
  command = plan

  assert {
    condition     = aws_kms_key.cell.enable_key_rotation
    error_message = "KMS key rotation must be enabled."
  }
  assert {
    condition     = alltrue([for b in aws_s3_bucket_public_access_block.this : b.block_public_acls && b.block_public_policy && b.ignore_public_acls && b.restrict_public_buckets])
    error_message = "Every bucket must block public access."
  }
  assert {
    condition     = alltrue([for v in aws_s3_bucket_versioning.this : v.versioning_configuration[0].status == "Enabled"])
    error_message = "Every bucket must be versioned."
  }
  assert {
    condition     = alltrue([for e in aws_s3_bucket_server_side_encryption_configuration.this : one(one(e.rule).apply_server_side_encryption_by_default).sse_algorithm == "aws:kms"])
    error_message = "Every bucket must use SSE-KMS."
  }
  assert {
    condition     = aws_s3_bucket.this["lake"].bucket == "ct-test-cell-dev-lake-111122223333"
    error_message = "Bucket names must follow <prefix>-<cell>-<env>-<purpose>-<account>."
  }
  assert {
    condition     = aws_s3_bucket.this["audit"].object_lock_enabled
    error_message = "The audit bucket must enable Object Lock."
  }
  assert {
    condition     = one(one(aws_s3_bucket_object_lock_configuration.audit.rule).default_retention).mode == "GOVERNANCE"
    error_message = "dev uses GOVERNANCE mode so that test data can be removed."
  }
  assert {
    condition     = aws_ecr_repository.backend.image_tag_mutability == "IMMUTABLE"
    error_message = "Image tags must be immutable."
  }
  assert {
    condition     = aws_cloudwatch_log_group.app.name == "/ct/test-cell/dev/app"
    error_message = "Log group path must be /<prefix>/<cell>/<env>/app."
  }
}

run "prod_is_strict" {
  command = plan

  variables {
    environment = "prod"
  }

  assert {
    condition     = one(one(aws_s3_bucket_object_lock_configuration.audit.rule).default_retention).mode == "COMPLIANCE"
    error_message = "stg and prod must use COMPLIANCE mode for the audit archive."
  }
  assert {
    condition     = alltrue([for b in aws_s3_bucket.this : !b.force_destroy]) && !aws_ecr_repository.backend.force_delete
    error_message = "prod must not allow forced deletion."
  }
}

run "prod_rejects_allow_destroy" {
  command = plan

  variables {
    environment   = "prod"
    allow_destroy = true
  }

  expect_failures = [var.allow_destroy]
}

run "stg_requires_one_year_audit_retention" {
  command = plan

  variables {
    environment          = "stg"
    audit_retention_days = 30
  }

  expect_failures = [var.audit_retention_days]
}

run "rejects_invalid_cell_id" {
  command = plan

  variables {
    cell_id = "Bad_ID"
  }

  expect_failures = [var.cell_id]
}
