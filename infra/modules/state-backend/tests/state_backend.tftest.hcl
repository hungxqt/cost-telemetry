mock_provider "aws" {
  mock_data "aws_caller_identity" {
    defaults = { account_id = "111122223333" }
  }
  mock_data "aws_region" {
    defaults = { region = "ap-southeast-1" }
  }
  mock_data "aws_iam_policy_document" {
    defaults = { json = "{}" }
  }
}

run "state_bucket_baseline" {
  command = plan

  assert {
    condition     = aws_s3_bucket.state.bucket == "ct-tfstate-111122223333-ap-southeast-1"
    error_message = "State bucket name must include account and Region."
  }
  assert {
    condition     = aws_s3_bucket_versioning.state.versioning_configuration[0].status == "Enabled"
    error_message = "State must be versioned."
  }
  assert {
    condition     = aws_s3_bucket_public_access_block.state.restrict_public_buckets
    error_message = "State bucket must block public access."
  }
  assert {
    condition     = aws_kms_key.state.enable_key_rotation
    error_message = "State must be encrypted with a rotating customer managed key."
  }
}
