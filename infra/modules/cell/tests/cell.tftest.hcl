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
  mock_data "aws_availability_zones" {
    defaults = { names = ["ap-southeast-1a", "ap-southeast-1b", "ap-southeast-1c"] }
  }
  # Realistic ARNs for resources whose ARNs other resources validate.
  mock_resource "aws_kms_key" {
    defaults = { arn = "arn:aws:kms:ap-southeast-1:111122223333:key/00000000-0000-0000-0000-000000000000" }
  }
  mock_resource "aws_lb" {
    defaults = { arn = "arn:aws:elasticloadbalancing:ap-southeast-1:111122223333:loadbalancer/app/ct-test/0000000000000000" }
  }
  mock_resource "aws_lb_target_group" {
    defaults = { arn = "arn:aws:elasticloadbalancing:ap-southeast-1:111122223333:targetgroup/ct-test/0000000000000000" }
  }
  mock_resource "aws_cloudwatch_log_group" {
    defaults = { arn = "arn:aws:logs:ap-southeast-1:111122223333:log-group:/ct/test-cell/dev/app" }
  }
  mock_resource "aws_iam_role" {
    defaults = { arn = "arn:aws:iam::111122223333:role/ct/test-cell/dev/ct-test-cell-dev-role" }
  }
  mock_resource "aws_ecs_cluster" {
    defaults = { arn = "arn:aws:ecs:ap-southeast-1:111122223333:cluster/ct-test-cell-dev" }
  }
  mock_resource "aws_ecs_task_definition" {
    defaults = { arn = "arn:aws:ecs:ap-southeast-1:111122223333:task-definition/ct-test-cell-dev-api:1" }
  }
  mock_resource "aws_sfn_state_machine" {
    defaults = { arn = "arn:aws:states:ap-southeast-1:111122223333:stateMachine:ct-test-cell-dev-pipeline" }
  }
  mock_resource "aws_ecr_repository" {
    defaults = { arn = "arn:aws:ecr:ap-southeast-1:111122223333:repository/ct/test-cell/dev/backend" }
  }
  mock_resource "aws_bedrock_guardrail" {
    defaults = {
      guardrail_arn = "arn:aws:bedrock:ap-southeast-1:111122223333:guardrail/abcdefgh0123"
      guardrail_id  = "abcdefgh0123"
    }
  }
  mock_resource "aws_bedrock_guardrail_version" {
    defaults = { version = "1" }
  }
  mock_data "aws_elb_service_account" {
    defaults = { arn = "arn:aws:iam::114774131450:root" }
  }
  mock_resource "aws_wafv2_web_acl" {
    defaults = { arn = "arn:aws:wafv2:ap-southeast-1:111122223333:regional/webacl/ct-test-cell-dev/00000000-0000-0000-0000-000000000000" }
  }
  mock_resource "aws_sns_topic" {
    defaults = { arn = "arn:aws:sns:ap-southeast-1:111122223333:ct-test-cell-dev-alarms" }
  }
  mock_resource "aws_s3_bucket" {
    defaults = { arn = "arn:aws:s3:::ct-test-cell-dev-lake-111122223333" }
  }
  mock_resource "aws_db_instance" {
    defaults = {
      address     = "ct-test-cell-dev.example.ap-southeast-1.rds.amazonaws.com"
      resource_id = "db-TESTRESOURCEID"
      master_user_secret = [{
        secret_arn    = "arn:aws:secretsmanager:ap-southeast-1:111122223333:secret:rds!db-test-AbCdEf"
        kms_key_id    = "arn:aws:kms:ap-southeast-1:111122223333:key/00000000-0000-0000-0000-000000000000"
        secret_status = "active"
      }]
    }
  }
}

variables {
  cell_id         = "test-cell"
  environment     = "dev"
  certificate_arn = "arn:aws:acm:ap-southeast-1:111122223333:certificate/00000000-0000-0000-0000-000000000000"
  backend_image   = "111122223333.dkr.ecr.ap-southeast-1.amazonaws.com/ct/test-cell/dev/backend@sha256:0000000000000000000000000000000000000000000000000000000000000000"
  ingest_image    = "111122223333.dkr.ecr.ap-southeast-1.amazonaws.com/ct/test-cell/dev/ingest@sha256:1111111111111111111111111111111111111111111111111111111111111111"
  domain_name     = "cost.example.com"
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

run "runtime_defaults_are_private_and_encrypted" {
  # apply against the mocked provider so that computed JSON documents are known.
  command = apply

  assert {
    condition     = length(aws_subnet.private) == 2 && length(aws_subnet.db) == 2 && length(aws_nat_gateway.this) == 1
    error_message = "dev uses two AZs and one shared NAT gateway."
  }
  assert {
    condition     = aws_lb.this.internal && aws_lb.this.drop_invalid_header_fields
    error_message = "The load balancer must be internal by default and drop invalid headers."
  }
  assert {
    condition     = aws_lb_listener.https.protocol == "HTTPS" && startswith(aws_lb_listener.https.ssl_policy, "ELBSecurityPolicy-TLS13")
    error_message = "The listener must be HTTPS with a TLS 1.3 policy."
  }
  assert {
    condition     = aws_db_instance.this.storage_encrypted && !aws_db_instance.this.publicly_accessible && aws_db_instance.this.iam_database_authentication_enabled && aws_db_instance.this.manage_master_user_password
    error_message = "The database must be encrypted, private, use IAM authentication and a managed master secret."
  }
  assert {
    condition     = !aws_db_instance.this.multi_az && !aws_db_instance.this.deletion_protection
    error_message = "dev runs a single-AZ database without deletion protection."
  }
  assert {
    condition     = !aws_ecs_service.api.enable_execute_command && !aws_ecs_service.worker.enable_execute_command
    error_message = "ECS Exec must stay disabled."
  }
  assert {
    condition     = alltrue([for k, v in aws_ecs_task_definition.this : jsondecode(v.container_definitions)[0].readonlyRootFilesystem])
    error_message = "Every container must have a read-only root file system."
  }
  assert {
    condition     = aws_ecs_task_definition.this["ingest"].runtime_platform[0].cpu_architecture == "ARM64" && one(aws_ecs_task_definition.this["ingest"].ephemeral_storage).size_in_gib == 50
    error_message = "Ingest runs on arm64 with sized ephemeral storage."
  }
  assert {
    condition     = length([for k, v in aws_ecs_task_definition.this : k if can(jsondecode(v.container_definitions)[0].secrets)]) == 1
    error_message = "Only the bootstrap task may receive the database master secret."
  }
  assert {
    condition     = length(aws_vpc_endpoint.interface) == 0 && aws_vpc_endpoint.s3.vpc_endpoint_type == "Gateway"
    error_message = "With NAT egress only the S3 gateway endpoint is created."
  }
  assert {
    condition     = length(jsondecode(aws_sfn_state_machine.pipeline.definition).States) == 12 && jsondecode(aws_sfn_state_machine.pipeline.definition).States.Reconcile.Next == "Analyze" && jsondecode(aws_sfn_state_machine.pipeline.definition).StartAt == "Mode"
    error_message = "The state machine has five steps (analyze last), a failure handler, the connection test, the refusal of playbook operations and the terminal states."
  }
  assert {
    condition     = length(aws_scheduler_schedule.pipeline) == 0
    error_message = "No schedule without scheduled tenants."
  }
  assert {
    condition     = aws_lb.this.access_logs[0].enabled && aws_wafv2_web_acl_association.alb.resource_arn == aws_lb.this.arn
    error_message = "The load balancer must log access and sit behind WAF."
  }
  assert {
    condition     = length(aws_wafv2_web_acl.this.rule) == 5 && length(aws_wafv2_web_acl_logging_configuration.this.redacted_fields) == 2
    error_message = "WAF has a rate limit and four managed rule groups, and redacts cookies and authorization."
  }
  assert {
    condition     = contains([for e in jsondecode(aws_ecs_task_definition.this["api"].container_definitions)[0].environment : "${e.name}=${e.value}"], "CT_AUTH_REDIRECT_URL=https://cost.example.com/api/v1/auth/callback")
    error_message = "The API signs users in with OIDC at the cell's domain."
  }
  assert {
    condition     = alltrue([for k in ["api", "worker", "ingest"] : contains([for e in jsondecode(aws_ecs_task_definition.this[k].container_definitions)[0].environment : "${e.name}=${e.value}"], "CT_DATABASE_TLS_CA=rds")])
    error_message = "Application tasks verify the database certificate."
  }
  assert {
    condition     = length(aws_cloudwatch_metric_alarm.log) == 10 && length(aws_cloudwatch_metric_alarm.metric) == 6
    error_message = "Security and health alarms exist, including failed notifications, break-glass use and remediation."
  }
  assert {
    condition     = aws_cloudwatch_event_bus.events[0].kms_key_identifier == aws_kms_key.cell.arn && aws_secretsmanager_secret.breakglass.kms_key_id == aws_kms_key.cell.arn
    error_message = "The event bus and the break-glass secret are encrypted with the cell key."
  }
  assert {
    condition     = contains([for e in jsondecode(aws_ecs_task_definition.this["worker"].container_definitions)[0].environment : "${e.name}=${e.value}"], "CT_EVENT_BUS_ARN=arn:aws:events:ap-southeast-1:111122223333:event-bus/ct-test-cell-dev-events") && contains([for e in jsondecode(aws_ecs_task_definition.this["api"].container_definitions)[0].environment : "${e.name}=${e.value}"], "CT_NOTIFY_EMAIL_TRANSPORT=none")
    error_message = "The worker publishes to the cell's bus; e-mail is off by default."
  }
  assert {
    condition     = contains([for s in data.aws_iam_policy_document.task["worker"].statement : s.sid], "PublishEvents") && !contains([for s in data.aws_iam_policy_document.task["worker"].statement : s.sid], "SendEmail") && contains([for s in data.aws_iam_policy_document.task["migrate"].statement : s.sid], "WriteBreakglassSecret")
    error_message = "The worker may publish events but not send e-mail by default; migrate may store break-glass credentials."
  }
  assert {
    condition     = length(aws_ecs_service.agent) == 0 && length(aws_bedrock_guardrail.ai) == 0 && !contains(keys(aws_iam_role.task), "agent") && contains([for e in jsondecode(aws_ecs_task_definition.this["api"].container_definitions)[0].environment : "${e.name}=${e.value}"], "CT_AI_ENABLED=false")
    error_message = "The AI assistant is off by default and has no role, service or guardrail."
  }
}

run "ses_notifications_without_internet" {
  command = plan

  variables {
    deployment_model        = "customer_hosted"
    egress                  = "none"
    notify_email_transport  = "ses"
    notify_email_from       = "cost@example.com"
    notify_ses_identity_arn = "arn:aws:ses:ap-southeast-1:111122223333:identity/example.com"
    notify_webhook_hosts    = ["*.webhook.example.com"]
  }

  assert {
    condition     = contains(keys(aws_vpc_endpoint.interface), "email") && contains(keys(aws_vpc_endpoint.interface), "events")
    error_message = "Without NAT, SES and EventBridge are reached through interface endpoints."
  }
  assert {
    condition     = contains([for s in data.aws_iam_policy_document.task["worker"].statement : s.sid], "SendEmail")
    error_message = "The worker may send e-mail with SES."
  }
}

run "rejects_ses_without_identity" {
  command = plan

  variables {
    notify_email_transport = "ses"
    notify_email_from      = "cost@example.com"
  }

  expect_failures = [var.notify_ses_identity_arn]
}

run "prod_runtime_is_highly_available" {
  command = plan

  variables {
    environment = "prod"
    az_count    = 3
  }

  assert {
    condition     = aws_db_instance.this.multi_az && aws_db_instance.this.deletion_protection && !aws_db_instance.this.skip_final_snapshot
    error_message = "prod runs Multi-AZ with deletion protection and a final snapshot."
  }
  assert {
    condition     = length(aws_nat_gateway.this) == 3 && aws_lb.this.enable_deletion_protection
    error_message = "prod has one NAT gateway per AZ and a protected load balancer."
  }
}

run "restricted_network_uses_endpoints" {
  command = plan

  variables {
    deployment_model  = "customer_hosted"
    egress            = "none"
    scheduled_tenants = ["tenant-a"]
  }

  assert {
    condition     = length(aws_nat_gateway.this) == 0 && length(aws_internet_gateway.this) == 0 && length(aws_route.private_nat) == 0
    error_message = "A restricted cell has no Internet path."
  }
  assert {
    condition     = length(aws_vpc_security_group_egress_rule.https_out) == 0 && length(aws_vpc_security_group_egress_rule.https_vpc) == 2
    error_message = "A restricted cell allows HTTPS egress only inside the VPC and to S3."
  }
  assert {
    condition     = contains(keys(aws_vpc_endpoint.interface), "ecr.dkr") && contains(keys(aws_vpc_endpoint.interface), "sts") && contains(keys(aws_vpc_endpoint.interface), "states")
    error_message = "A restricted cell reaches AWS APIs through interface endpoints."
  }
  assert {
    condition     = length(aws_scheduler_schedule.pipeline) == 1
    error_message = "Each scheduled tenant gets a schedule."
  }
}

run "rejects_mutable_image_reference" {
  command = plan

  variables {
    backend_image = "111122223333.dkr.ecr.ap-southeast-1.amazonaws.com/ct/test-cell/dev/backend:latest"
  }

  expect_failures = [var.backend_image]
}
run "ai_assistant_stays_in_region" {
  command = apply

  variables {
    deployment_model = "customer_hosted"
    egress           = "none"
    ai_enabled       = true
    ai_model_id      = "<in-region-model-id>"
  }

  assert {
    condition     = length(aws_ecs_service.agent) == 1 && jsondecode(aws_ecs_task_definition.this["agent"].container_definitions)[0].command == ["/usr/local/bin/agent"]
    error_message = "With AI enabled the cell runs one agent service."
  }
  assert {
    condition     = contains(keys(aws_vpc_endpoint.interface), "bedrock-runtime")
    error_message = "Without NAT, Bedrock is reached through its runtime endpoint."
  }
  assert {
    condition     = one([for s in data.aws_iam_policy_document.task["agent"].statement : s.resources if s.sid == "InvokeConfiguredModel"]) == toset(["arn:aws:bedrock:ap-southeast-1::foundation-model/<in-region-model-id>"])
    error_message = "The agent may invoke only the configured in-Region model."
  }
  assert {
    condition     = alltrue([for sid in ["ConnectAsApp", "ApplyGuardrail", "DecryptGuardrail"] : contains([for s in data.aws_iam_policy_document.task["agent"].statement : s.sid], sid)])
    error_message = "The agent connects as ct_app and may use the encrypted guardrail."
  }
  assert {
    condition     = aws_bedrock_guardrail.ai[0].kms_key_arn == aws_kms_key.cell.arn && contains([for e in jsondecode(aws_ecs_task_definition.this["agent"].container_definitions)[0].environment : "${e.name}=${e.value}"], "CT_AI_GUARDRAIL_ID=abcdefgh0123")
    error_message = "The guardrail is encrypted with the cell key and applied by the agent."
  }
  assert {
    condition     = !contains([for e in jsondecode(aws_ecs_task_definition.this["agent"].container_definitions)[0].environment : e.name], "CT_AI_ALLOW_CROSS_REGION") && contains([for e in jsondecode(aws_ecs_task_definition.this["api"].container_definitions)[0].environment : "${e.name}=${e.value}"], "CT_AI_ENABLED=true")
    error_message = "Inference stays in the Region unless an approval reference is given."
  }
  assert {
    condition     = !contains([for s in data.aws_iam_policy_document.task["api"].statement : s.sid], "InvokeConfiguredModel")
    error_message = "Only the agent may call the model."
  }
}

run "rejects_ai_without_model" {
  command = plan

  variables {
    ai_enabled = true
  }

  expect_failures = [var.ai_model_id]
}

run "prod_requires_ai_guardrail" {
  command = plan

  variables {
    environment          = "prod"
    ai_enabled           = true
    ai_model_id          = "<in-region-model-id>"
    ai_guardrail_enabled = false
  }

  expect_failures = [var.ai_guardrail_enabled]
}

run "federation_runs_each_tenant_as_its_own_role" {
  command = apply

  variables {
    deployment_model  = "pooled"
    scheduled_tenants = ["acme"]
    federation = {
      enabled = true
      issuer  = "https://issuer.example.com/111122223333"
      tenants = ["acme", "globex"]
    }
  }

  assert {
    condition     = aws_iam_role.tenant_ingest["acme"].name == "ct-test-cell-dev-t-acme" && length(aws_iam_role.tenant_ingest) == 2 && length(aws_iam_role_policy.shared_tokens) == 0
    error_message = "Every tenant gets its own ingest role, and the shared ingest role gets no token permission."
  }
  assert {
    condition     = jsondecode(aws_sfn_state_machine.pipeline.definition).States.Collect.Parameters.Overrides["TaskRoleArn.$"] == "States.Format('arn:aws:iam::111122223333:role/ct-test-cell-dev-t-{}', $.tenant_id)"
    error_message = "Every step must run as the tenant's role."
  }
  assert {
    condition     = jsondecode(aws_sfn_state_machine.pipeline.definition).States.CheckSource.Parameters.Overrides["TaskRoleArn.$"] != null && jsondecode(aws_sfn_state_machine.pipeline.definition).States.MarkFailed.Parameters.Overrides["TaskRoleArn.$"] != null
    error_message = "Connection tests and failure handling also run as the tenant's role."
  }
  assert {
    condition = alltrue([for kv in ["CT_FEDERATION_ISOLATION=tenant_role", "CT_FEDERATION_SUBJECT=arn:aws:iam::111122223333:role/ct-test-cell-dev-t-{tenant}", "CT_FEDERATION_STS_REGION=ap-southeast-1", "CT_CELL_DEDICATED=false"] :
    contains([for e in jsondecode(aws_ecs_task_definition.this["ingest"].container_definitions)[0].environment : "${e.name}=${e.value}"], kv)])
    error_message = "The ingest task must know the issuer, isolation and subject template."
  }
  assert {
    condition     = contains([for e in jsondecode(aws_ecs_task_definition.this["api"].container_definitions)[0].environment : "${e.name}=${e.value}"], "CT_FEDERATION_ISSUER=https://issuer.example.com/111122223333")
    error_message = "The API shows the issuer to customers."
  }
  assert {
    condition     = one([for s in data.aws_iam_policy_document.tenant_ingest["acme"].statement : s.actions if s.sid == "SourceTokens"]) == toset(["sts:GetWebIdentityToken", "sts:TagGetWebIdentityToken"])
    error_message = "Tokens carry the tenant and source as request tags, so the tenant role also needs sts:TagGetWebIdentityToken."
  }
  assert {
    condition = length(setintersection(toset([for c in one([for s in data.aws_iam_policy_document.tenant_ingest["acme"].statement : s.condition if s.sid == "SourceTokens"]) : "${c.test} ${c.variable} ${join(",", c.values)}"]),
    toset(["ForAllValues:StringLike sts:IdentityTokenAudience ct-src-*", "Null sts:IdentityTokenAudience false"]))) == 2
    error_message = "sts:IdentityTokenAudience is multivalued: the audience condition needs ForAllValues and a Null check."
  }
}

run "federation_off_by_default" {
  command = plan

  assert {
    condition     = length(aws_iam_role.tenant_ingest) == 0 && length(aws_iam_role_policy.shared_tokens) == 0 && !contains([for e in jsondecode(aws_ecs_task_definition.this["ingest"].container_definitions)[0].environment : e.name], "CT_FEDERATION_ENABLED")
    error_message = "Without federation no role may request tokens."
  }
}

run "dedicated_cell_may_share_the_ingest_role" {
  command = plan

  variables {
    environment      = "prod"
    deployment_model = "dedicated"
    federation = {
      enabled   = true
      issuer    = "https://issuer.example.com/111122223333"
      isolation = "shared"
    }
  }

  assert {
    condition     = length(aws_iam_role_policy.shared_tokens) == 1 && length(aws_iam_role.tenant_ingest) == 0
    error_message = "A dedicated cell's ingest role requests the tokens itself."
  }
  assert {
    condition = one([for s in data.aws_iam_policy_document.shared_tokens[0].statement : s.actions if s.sid == "SourceTokens"]) == toset(["sts:GetWebIdentityToken", "sts:TagGetWebIdentityToken"]) && length(setintersection(
      toset([for c in one([for s in data.aws_iam_policy_document.shared_tokens[0].statement : s.condition if s.sid == "SourceTokens"]) : "${c.test} ${c.variable} ${join(",", c.values)}"]),
    toset(["ForAllValues:StringLike sts:IdentityTokenAudience ct-src-*", "Null sts:IdentityTokenAudience false"]))) == 2
    error_message = "The shared ingest role gets the same token permissions and conditions as a tenant role."
  }
}

run "pooled_prod_rejects_shared_isolation" {
  command = plan

  variables {
    environment      = "prod"
    deployment_model = "pooled"
    federation = {
      enabled   = true
      issuer    = "https://issuer.example.com/111122223333"
      isolation = "shared"
    }
  }

  expect_failures = [var.federation]
}

run "scheduled_tenant_needs_a_role" {
  command = plan

  variables {
    deployment_model  = "pooled"
    scheduled_tenants = ["acme"]
    federation = {
      enabled = true
      issuer  = "https://issuer.example.com/111122223333"
      tenants = ["globex"]
    }
  }

  expect_failures = [var.federation]
}

run "rejects_plain_http_issuer" {
  command = plan

  variables {
    federation = {
      enabled = true
      issuer  = "http://issuer.example.com"
    }
  }

  expect_failures = [var.federation]
}
run "remediation_off_by_default" {
  command = plan

  assert {
    condition     = length(aws_iam_role.remediation) == 0 && length(aws_iam_role.tenant_remediation) == 0 && length(data.aws_iam_policy_document.remediation) == 0
    error_message = "By default no role of the cell can assume a customer's trigger role."
  }
  assert {
    condition = one([for c in jsondecode(aws_sfn_state_machine.pipeline.definition).States.Mode.Choices : c.Next if c.And[1].StringEquals == "playbook"]) == "PlaybookRefused" && alltrue([
    for s in ["Playbook", "PlaybookRead", "PlaybookExecute"] : !contains(keys(jsondecode(aws_sfn_state_machine.pipeline.definition).States), s)])
    error_message = "With remediation off a playbook execution is refused before any task runs."
  }
  assert {
    condition = alltrue([for t in ["api", "worker", "ingest"] :
    !contains([for e in jsondecode(aws_ecs_task_definition.this[t].container_definitions)[0].environment : e.name], "CT_REMEDIATION_MODE")])
    error_message = "The tasks must not be told a remediation mode unless it is set."
  }
  assert {
    condition = length(aws_iam_role_policy.deny_trigger_roles) == length(aws_iam_role.task) && one(data.aws_iam_policy_document.deny_trigger_roles.statement).effect == "Deny" && one(
    data.aws_iam_policy_document.deny_trigger_roles.statement).resources == toset(["arn:aws:iam::*:role/ct-remediation-trigger*"])
    error_message = "Every task role is denied the customers' trigger roles, whatever the mode."
  }
  assert {
    condition     = alltrue([for a in ["remediation_unknown", "remediation_failed", "remediation_kill_switch"] : aws_cloudwatch_metric_alarm.log[a].threshold == 1])
    error_message = "An unknown outcome, a failed execution and a kill switch change must raise an alarm."
  }
}

run "assisted_remediation_only_reads" {
  command = plan

  variables {
    remediation = { mode = "assisted" }
  }

  assert {
    condition     = length(aws_iam_role.remediation) == 0 && length(aws_iam_role.tenant_remediation) == 0
    error_message = "Assisted mode must not create a role that can start customer automation."
  }
  assert {
    condition = jsondecode(aws_sfn_state_machine.pipeline.definition).States.Playbook.Choices[0].Next == "PlaybookRead" && jsondecode(
      aws_sfn_state_machine.pipeline.definition).States.Playbook.Choices[1].Next == "PlaybookRefused" && !contains(keys(jsondecode(
    aws_sfn_state_machine.pipeline.definition).States), "PlaybookExecute")
    error_message = "Assisted mode inspects and verifies; an execute operation is refused."
  }
  assert {
    condition     = jsondecode(aws_sfn_state_machine.pipeline.definition).States.PlaybookRead.Parameters.Overrides.ContainerOverrides[0]["Command.$"] == "States.Array('/usr/local/bin/ingest', 'playbook', '-tenant', $.tenant_id, '-op', $.op, '-id', $.id)"
    error_message = "A playbook task runs ingest playbook with the tenant, the operation and the ID."
  }
  assert {
    condition = alltrue([for t in ["api", "worker", "ingest"] :
    contains([for e in jsondecode(aws_ecs_task_definition.this[t].container_definitions)[0].environment : "${e.name}=${e.value}"], "CT_REMEDIATION_MODE=assisted")])
    error_message = "The API, the worker and the ingest task must agree on the mode."
  }
}

run "managed_dedicated_cell_has_one_remediation_role" {
  command = apply

  variables {
    environment      = "prod"
    deployment_model = "dedicated"
    remediation      = { mode = "managed" }
  }

  assert {
    condition     = aws_iam_role.remediation[0].name == "ct-test-cell-prod-remediate" && length(aws_iam_role.tenant_remediation) == 0
    error_message = "A dedicated cell has one remediation role."
  }
  assert {
    condition = toset([for s in data.aws_iam_policy_document.remediation[0].statement : s.sid]) == toset(["ConnectAsApp", "AssumeCustomerReadRoles", "AssumeCustomerTriggerRoles"]) && one([
    for s in data.aws_iam_policy_document.remediation[0].statement : s.resources if s.sid == "AssumeCustomerTriggerRoles"]) == toset(["arn:aws:iam::*:role/ct-remediation-trigger*"])
    error_message = "The remediation role connects to the database and assumes customer read and trigger roles; it has no access to the lake."
  }
  assert {
    condition = jsondecode(aws_sfn_state_machine.pipeline.definition).States.Playbook.Choices[1].Next == "PlaybookExecute" && jsondecode(
    aws_sfn_state_machine.pipeline.definition).States.PlaybookExecute.Parameters.Overrides.TaskRoleArn == aws_iam_role.remediation[0].arn
    error_message = "Only the execute task runs as the remediation role."
  }
  assert {
    condition     = !contains(keys(jsondecode(aws_sfn_state_machine.pipeline.definition).States.PlaybookRead.Parameters.Overrides), "TaskRoleArn")
    error_message = "Inspect and verify keep the ingest role."
  }
  assert {
    condition     = contains(one([for s in data.aws_iam_policy_document.sfn.statement : s.resources if s.sid == "PassIngestRoles"]), aws_iam_role.remediation[0].arn)
    error_message = "The state machine must be allowed to pass the remediation role to ECS."
  }
  assert {
    condition     = output.remediation_role_arns["*"] == aws_iam_role.remediation[0].arn
    error_message = "The role ARN customers trust must be an output."
  }
}

run "managed_pooled_cell_has_a_remediation_role_per_tenant" {
  command = apply

  variables {
    deployment_model = "pooled"
    federation = {
      enabled = true
      issuer  = "https://issuer.example.com/111122223333"
      tenants = ["acme", "globex"]
    }
    remediation = { mode = "managed", tenants = ["acme"] }
  }

  assert {
    condition     = length(aws_iam_role.remediation) == 0 && keys(aws_iam_role.tenant_remediation) == ["acme"] && aws_iam_role.tenant_remediation["acme"].name == "ct-test-cell-dev-r-acme"
    error_message = "Only tenants that opted in get a remediation role, named <cell>-r-<tenant>."
  }
  assert {
    condition     = jsondecode(aws_sfn_state_machine.pipeline.definition).States.PlaybookExecute.Parameters.Overrides["TaskRoleArn.$"] == "States.Format('arn:aws:iam::111122223333:role/ct-test-cell-dev-r-{}', $.tenant_id)"
    error_message = "The execute task of a tenant runs as that tenant's remediation role."
  }
  assert {
    condition     = jsondecode(aws_sfn_state_machine.pipeline.definition).States.PlaybookRead.Parameters.Overrides["TaskRoleArn.$"] == "States.Format('arn:aws:iam::111122223333:role/ct-test-cell-dev-t-{}', $.tenant_id)"
    error_message = "Inspect and verify run as the tenant's ingest role."
  }
  assert {
    condition     = contains([for e in jsondecode(aws_ecs_task_definition.this["ingest"].container_definitions)[0].environment : "${e.name}=${e.value}"], "CT_FEDERATION_REMEDIATION_ROLE=ct-test-cell-dev-r-{tenant}")
    error_message = "The federation guard must accept the tenant's remediation role."
  }
  assert {
    condition     = contains([for s in data.aws_iam_policy_document.remediation[0].statement : s.sid], "SourceTokens") && length(aws_iam_role_policy.tenant_deny_trigger_roles) == 2
    error_message = "The remediation role requests source tokens under the same limits, and every tenant ingest role is denied the trigger roles."
  }
}

run "rejects_unknown_remediation_mode" {
  command = plan

  variables {
    remediation = { mode = "auto" }
  }

  expect_failures = [var.remediation]
}

run "remediation_tenants_need_managed_mode" {
  command = plan

  variables {
    remediation = { mode = "assisted", tenants = ["acme"] }
  }

  expect_failures = [var.remediation]
}
