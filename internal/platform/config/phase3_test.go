package config

import (
	"strings"
	"testing"
)

func vars(m map[string]string) LookupFunc {
	return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
}

func TestLoadNotifyDefaults(t *testing.T) {
	n, err := LoadNotify(vars(nil), EnvProd)
	if err != nil {
		t.Fatal(err)
	}
	if n.EmailTransport != "none" || len(n.WebhookHosts) != 0 || n.DispatchInterval.String() != "1m0s" {
		t.Errorf("defaults = %+v", n)
	}
}

func TestLoadNotifyValid(t *testing.T) {
	n, err := LoadNotify(vars(map[string]string{
		"CT_NOTIFY_EMAIL_TRANSPORT": "ses", "CT_NOTIFY_EMAIL_FROM": "cost@example.com", "CT_AWS_REGION": "ap-southeast-1",
		"CT_NOTIFY_WEBHOOK_HOSTS": "Hooks.Example.com, *.webhook.example.net",
		"CT_PUBLIC_URL":           "https://cost.example.com",
		"CT_EVENT_BUS_ARN":        "arn:aws:events:ap-southeast-1:123456789012:event-bus/ct-dev-events",
	}), EnvProd)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(n.WebhookHosts, ",") != "hooks.example.com,*.webhook.example.net" {
		t.Errorf("hosts = %v", n.WebhookHosts)
	}
}

func TestLoadNotifyRejects(t *testing.T) {
	cases := map[string]map[string]string{
		"log outside local": {"CT_NOTIFY_EMAIL_TRANSPORT": "log", "CT_NOTIFY_EMAIL_FROM": "a@example.com"},
		"missing from":      {"CT_NOTIFY_EMAIL_TRANSPORT": "ses", "CT_AWS_REGION": "ap-southeast-1"},
		"smtp address":      {"CT_NOTIFY_EMAIL_TRANSPORT": "smtp", "CT_NOTIFY_EMAIL_FROM": "a@example.com", "CT_NOTIFY_SMTP_ADDR": "relay"},
		"smtp secret":       {"CT_NOTIFY_EMAIL_TRANSPORT": "smtp", "CT_NOTIFY_EMAIL_FROM": "a@example.com", "CT_NOTIFY_SMTP_ADDR": "relay:587", "CT_NOTIFY_SMTP_USERNAME": "u", "CT_NOTIFY_SMTP_PASSWORD_REF": "plain"},
		"host pattern":      {"CT_NOTIFY_WEBHOOK_HOSTS": "https://hooks.example.com"},
		"wildcard inside":   {"CT_NOTIFY_WEBHOOK_HOSTS": "hooks.*.example.com"},
		"public url":        {"CT_PUBLIC_URL": "http://cost.example.com"},
		"bus":               {"CT_EVENT_BUS_ARN": "ct-events", "CT_AWS_REGION": "ap-southeast-1"},
	}
	for name, v := range cases {
		if _, err := LoadNotify(vars(v), EnvProd); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
