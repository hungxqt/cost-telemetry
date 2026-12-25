output "name" {
  description = "Base name of the cell resources."
  value       = local.name
}

output "kms_key_arn" {
  description = "Customer managed key that encrypts the cell's data."
  value       = aws_kms_key.cell.arn
}

output "lake_bucket" {
  description = "Bucket holding bronze, silver and gold data."
  value       = aws_s3_bucket.this["lake"].bucket
}

output "audit_bucket" {
  description = "Object Lock bucket holding the audit archive."
  value       = aws_s3_bucket.this["audit"].bucket
}

output "ecr_repository_url" {
  description = "Repository for the backend image."
  value       = aws_ecr_repository.backend.repository_url
}

output "log_group_name" {
  description = "Application log group."
  value       = aws_cloudwatch_log_group.app.name
}
