# Global external HTTPS load balancer in front of the API with Cloud Armor:
# OWASP preconfigured rules, a per-client rate limit and, when set, an
# allow-list of client CIDRs. With edge = external_lb the customer's own load
# balancer uses the serverless network endpoint group instead.

resource "google_compute_region_network_endpoint_group" "api" {
  project               = var.project_id
  name                  = "neg-${local.name}-api"
  region                = var.region
  network_endpoint_type = "SERVERLESS"

  cloud_run {
    service = google_cloud_run_v2_service.api.name
  }
}

locals {
  lb = var.edge == "load_balancer" ? 1 : 0
  waf_rules = {
    "sqli" = { priority = 1000, expression = "evaluatePreconfiguredWaf('sqli-v33-stable', {'sensitivity': 1})" }
    "xss"  = { priority = 1001, expression = "evaluatePreconfiguredWaf('xss-v33-stable', {'sensitivity': 1})" }
    "lfi"  = { priority = 1002, expression = "evaluatePreconfiguredWaf('lfi-v33-stable', {'sensitivity': 1})" }
    "rce"  = { priority = 1003, expression = "evaluatePreconfiguredWaf('rce-v33-stable', {'sensitivity': 1})" }
  }
}

resource "google_compute_security_policy" "api" {
  count   = local.lb
  project = var.project_id
  name    = "armor-${local.name}"

  dynamic "rule" {
    for_each = local.waf_rules
    content {
      action      = "deny(403)"
      priority    = rule.value.priority
      description = "OWASP ${rule.key}"
      match {
        expr {
          expression = rule.value.expression
        }
      }
    }
  }

  rule {
    action      = "throttle"
    priority    = 2000
    description = "At most 600 requests per minute from one client"
    match {
      versioned_expr = "SRC_IPS_V1"
      config {
        src_ip_ranges = ["*"]
      }
    }
    rate_limit_options {
      conform_action = "allow"
      exceed_action  = "deny(429)"
      enforce_on_key = "IP"
      rate_limit_threshold {
        count        = 600
        interval_sec = 60
      }
    }
  }

  dynamic "rule" {
    for_each = length(var.allowed_ingress_cidrs) > 0 ? [1] : []
    content {
      action      = "allow"
      priority    = 3000
      description = "Allowed client CIDRs"
      match {
        versioned_expr = "SRC_IPS_V1"
        config {
          src_ip_ranges = var.allowed_ingress_cidrs
        }
      }
    }
  }

  rule {
    action      = length(var.allowed_ingress_cidrs) > 0 ? "deny(403)" : "allow"
    priority    = 2147483647
    description = "Default"
    match {
      versioned_expr = "SRC_IPS_V1"
      config {
        src_ip_ranges = ["*"]
      }
    }
  }
}

resource "google_compute_backend_service" "api" {
  count                 = local.lb
  project               = var.project_id
  name                  = "be-${local.name}-api"
  load_balancing_scheme = "EXTERNAL_MANAGED"
  security_policy       = google_compute_security_policy.api[0].id

  backend {
    group = google_compute_region_network_endpoint_group.api.id
  }

  log_config {
    enable      = true
    sample_rate = 1
  }
}

resource "google_compute_url_map" "api" {
  count           = local.lb
  project         = var.project_id
  name            = "um-${local.name}"
  default_service = google_compute_backend_service.api[0].id
}

resource "google_compute_managed_ssl_certificate" "api" {
  count   = local.lb
  project = var.project_id
  name    = "cert-${local.name}"

  managed {
    domains = [var.domain_name]
  }
}

resource "google_compute_ssl_policy" "api" {
  count           = local.lb
  project         = var.project_id
  name            = "tls-${local.name}"
  profile         = "RESTRICTED"
  min_tls_version = "TLS_1_2"
}

resource "google_compute_target_https_proxy" "api" {
  count            = local.lb
  project          = var.project_id
  name             = "https-${local.name}"
  url_map          = google_compute_url_map.api[0].id
  ssl_certificates = [google_compute_managed_ssl_certificate.api[0].id]
  ssl_policy       = google_compute_ssl_policy.api[0].id
}

resource "google_compute_global_address" "api" {
  count   = local.lb
  project = var.project_id
  name    = "ip-${local.name}"
}

resource "google_compute_global_forwarding_rule" "api" {
  count                 = local.lb
  project               = var.project_id
  name                  = "fr-${local.name}-https"
  load_balancing_scheme = "EXTERNAL_MANAGED"
  ip_address            = google_compute_global_address.api[0].id
  port_range            = "443"
  target                = google_compute_target_https_proxy.api[0].id
}
