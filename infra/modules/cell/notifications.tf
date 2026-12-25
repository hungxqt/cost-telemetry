# ---------------------------------------------------------------- Events and notifications
#
# Phase 3 (ADR-0003 §2): business events leave PostgreSQL through the outbox.
# The worker delivers them to the tenants' notification channels (e-mail,
# webhook, Teams) and, when enabled, publishes them to this cell's EventBridge
# bus, where rules can forward them to a customer's ITSM or another account.

locals {
  event_bus_name = "${local.name}-events"
  event_bus_arn  = "arn:${local.partition}:events:${local.region}:${local.account_id}:event-bus/${local.event_bus_name}"

  # Settings read by both the API (channel validation) and the worker (delivery).
  notify_env = concat(
    [
      { name = "CT_NOTIFY_EMAIL_TRANSPORT", value = var.notify_email_transport },
      { name = "CT_NOTIFY_WEBHOOK_HOSTS", value = join(",", var.notify_webhook_hosts) },
    ],
    var.notify_email_transport == "none" ? [] : [{ name = "CT_NOTIFY_EMAIL_FROM", value = var.notify_email_from }],
    var.notify_email_transport == "ses" && var.notify_ses_configuration_set != "" ? [
      { name = "CT_NOTIFY_SES_CONFIGURATION_SET", value = var.notify_ses_configuration_set },
    ] : [],
    var.notify_email_transport == "smtp" ? concat(
      [{ name = "CT_NOTIFY_SMTP_ADDR", value = var.notify_smtp_address }],
      var.notify_smtp_password_secret_arn == "" ? [] : [
        { name = "CT_NOTIFY_SMTP_USERNAME", value = var.notify_smtp_username },
        { name = "CT_NOTIFY_SMTP_PASSWORD_REF", value = "aws-sm:${var.notify_smtp_password_secret_arn}" },
      ],
    ) : [],
  )

  worker_notify_env = concat(local.notify_env,
    [{ name = "CT_PUBLIC_URL", value = "https://${var.domain_name}" }],
    var.event_bus_enabled ? [{ name = "CT_EVENT_BUS_ARN", value = local.event_bus_arn }] : [],
  )

  worker_notify_policies = concat(
    var.event_bus_enabled ? [
      { sid = "PublishEvents", actions = ["events:PutEvents"], resources = [local.event_bus_arn] },
    ] : [],
    var.notify_email_transport == "ses" ? [
      { sid = "SendEmail", actions = ["ses:SendEmail"], resources = compact([
        var.notify_ses_identity_arn,
        var.notify_ses_configuration_set == "" ? "" : "arn:${local.partition}:ses:${local.region}:${local.account_id}:configuration-set/${var.notify_ses_configuration_set}",
      ]) },
    ] : [],
    var.notify_email_transport == "smtp" && var.notify_smtp_password_secret_arn != "" ? [
      { sid = "ReadSMTPPassword", actions = ["secretsmanager:GetSecretValue"], resources = [var.notify_smtp_password_secret_arn] },
    ] : [],
  )
}

resource "aws_cloudwatch_event_bus" "events" {
  count              = var.event_bus_enabled ? 1 : 0
  name               = local.event_bus_name
  description        = "Business events of cell ${local.name} (anomalies, budgets, approvals)"
  kms_key_identifier = aws_kms_key.cell.arn
}

# migrate breakglass-issue writes emergency credentials here instead of the
# task log; operators read them with their own IAM identity (CloudTrail).
resource "aws_secretsmanager_secret" "breakglass" {
  name                    = "${local.path}/breakglass"
  description             = "Break-glass credentials of cell ${local.name}; written by migrate breakglass-issue"
  kms_key_id              = aws_kms_key.cell.arn
  recovery_window_in_days = 7
}

# SMTP relays outside the VPC (for example the customer's relay in a
# Customer-Hosted Cell) need an explicit egress rule.
resource "aws_vpc_security_group_egress_rule" "smtp" {
  for_each          = var.notify_email_transport == "smtp" ? toset(var.notify_smtp_cidrs) : toset([])
  security_group_id = aws_security_group.tasks.id
  description       = "SMTP relay for notifications"
  ip_protocol       = "tcp"
  from_port         = var.notify_smtp_port
  to_port           = var.notify_smtp_port
  cidr_ipv4         = each.value
}
