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

output "ingest_repository_url" {
  description = "Repository for the ingest image."
  value       = aws_ecr_repository.ingest.repository_url
}

output "vpc_id" {
  description = "VPC of the cell."
  value       = aws_vpc.this.id
}

output "private_subnet_ids" {
  description = "Subnets of the tasks."
  value       = aws_subnet.private[*].id
}

output "task_security_group_id" {
  description = "Security group for one-off tasks (migrate, bootstrap, ingest)."
  value       = aws_security_group.tasks.id
}

output "cluster_name" {
  description = "ECS cluster."
  value       = aws_ecs_cluster.this.name
}

output "task_definition_arns" {
  description = "Task definitions by name: api, worker, migrate, bootstrap, ingest."
  value       = { for k, v in aws_ecs_task_definition.this : k => v.arn }
}

output "alb_dns_name" {
  description = "DNS name of the load balancer; point the cell's domain at it."
  value       = aws_lb.this.dns_name
}

output "db_endpoint" {
  description = "Database host name."
  value       = aws_db_instance.this.address
}

output "pipeline_state_machine_arn" {
  description = "Step Functions state machine of the ingest pipeline."
  value       = aws_sfn_state_machine.pipeline.arn
}

output "ingest_task_role_arn" {
  description = "Role that customer read-only roles must trust (deploy/customer)."
  value       = aws_iam_role.task["ingest"].arn
}

output "breakglass_secret_arn" {
  description = "Secret that migrate breakglass-issue writes emergency credentials to (-secret-arn)."
  value       = aws_secretsmanager_secret.breakglass.arn
}

output "event_bus_arn" {
  description = "EventBridge bus that receives the cell's business events; empty when disabled."
  value       = var.event_bus_enabled ? aws_cloudwatch_event_bus.events[0].arn : ""
}

output "tenant_ingest_role_arns" {
  description = "Ingest role of each tenant (tenant_role federation isolation): the token subject for its Azure and Google Cloud sources and the principal its AWS customer roles trust."
  value       = { for t, r in aws_iam_role.tenant_ingest : t => r.arn }
}

output "federation_subject_template" {
  description = "Token subject that customers trust, with {tenant}; empty when federation is off."
  value       = one([for e in local.federation_env : e.value if e.name == "CT_FEDERATION_SUBJECT"])
}
output "remediation_role_arns" {
  description = "Remediation roles (managed Optimization Playbooks): the only principals a customer's trigger role trusts. Keyed by tenant, or \"*\" for the single role of a dedicated or customer-hosted cell. Empty unless remediation.mode is managed."
  value = merge(
    { for t, r in aws_iam_role.tenant_remediation : t => r.arn },
    { for r in aws_iam_role.remediation : "*" => r.arn },
  )
}
