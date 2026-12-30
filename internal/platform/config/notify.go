package config

import (
	"net"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// Notify holds the settings of notification channels and the event bus,
// shared by the API (channel validation) and the worker (delivery).
type Notify struct {
	// EmailTransport is "none", "ses", "smtp", or "log" (local only).
	EmailTransport      string
	EmailFrom           string
	SESConfigurationSet string
	SMTPAddr            string // host:port
	SMTPUsername        string
	SMTPPasswordRef     string // env:<VAR>, aws-sm:<ARN> or azure-kv:<secret URL>
	// WebhookHosts are the hosts that webhook and Teams URLs may use: exact
	// names or "*.<suffix>". Empty disables both channel kinds.
	WebhookHosts []string
	// PublicURL is the HTTPS address of the SPA, used for links in messages.
	PublicURL string
	// EventBusARN, when set, makes the worker publish every event to this
	// EventBridge bus as well.
	EventBusARN      string
	DispatchInterval time.Duration
	AWSRegion        string
}

var (
	hostPatternRe = regexp.MustCompile(`^(\*\.)?[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)*$`)
	emailRe       = regexp.MustCompile(`^[^@\s]{1,64}@[A-Za-z0-9.-]{1,255}\.[A-Za-z]{2,}$`)
	secretRefRe   = regexp.MustCompile(`^(env:[A-Z][A-Z0-9_]*|aws-sm:arn:aws[a-z-]*:secretsmanager:[a-z0-9-]+:[0-9]{12}:secret:[A-Za-z0-9/_+=.@-]+|azure-kv:https://[a-z0-9-]{3,24}\.vault\.azure\.net/secrets/[A-Za-z0-9-]{1,127}(/[0-9a-f]{32})?|gcp-sm:projects/[a-z][a-z0-9-]{4,28}[a-z0-9]/secrets/[A-Za-z0-9_-]{1,255}/versions/(latest|[1-9][0-9]{0,9}))$`)
	eventBusARNRe = regexp.MustCompile(`^arn:aws[a-z-]*:events:[a-z0-9-]+:[0-9]{12}:event-bus/[A-Za-z0-9._-]{1,256}$`)
)

// LoadNotify reads the CT_NOTIFY_*, CT_PUBLIC_URL and CT_EVENT_BUS_ARN variables.
func LoadNotify(lookup LookupFunc, env Environment) (Notify, error) {
	r := reader{lookup: lookup}
	n := Notify{
		EmailTransport:      r.oneOf("CT_NOTIFY_EMAIL_TRANSPORT", "none", "none", "ses", "smtp", "log"),
		EmailFrom:           r.str("CT_NOTIFY_EMAIL_FROM", ""),
		SESConfigurationSet: r.str("CT_NOTIFY_SES_CONFIGURATION_SET", ""),
		SMTPAddr:            r.str("CT_NOTIFY_SMTP_ADDR", ""),
		SMTPUsername:        r.str("CT_NOTIFY_SMTP_USERNAME", ""),
		SMTPPasswordRef:     r.str("CT_NOTIFY_SMTP_PASSWORD_REF", ""),
		PublicURL:           r.str("CT_PUBLIC_URL", ""),
		EventBusARN:         r.str("CT_EVENT_BUS_ARN", ""),
		DispatchInterval:    r.duration("CT_EVENTS_DISPATCH_INTERVAL", time.Minute),
		AWSRegion:           r.str("CT_AWS_REGION", ""),
	}
	for _, h := range strings.Split(r.str("CT_NOTIFY_WEBHOOK_HOSTS", ""), ",") {
		if h = strings.ToLower(strings.TrimSpace(h)); h == "" {
			continue
		}
		if !hostPatternRe.MatchString(h) {
			r.fail("CT_NOTIFY_WEBHOOK_HOSTS", "%q is not a host name or *.<suffix>", h)
			continue
		}
		n.WebhookHosts = append(n.WebhookHosts, h)
	}
	switch n.EmailTransport {
	case "log":
		if env != EnvLocal {
			r.fail("CT_NOTIFY_EMAIL_TRANSPORT", "log is only allowed when CT_ENVIRONMENT=local")
		}
	case "ses":
		if !ValidRegion(n.AWSRegion) {
			r.fail("CT_AWS_REGION", "is required with CT_NOTIFY_EMAIL_TRANSPORT=ses")
		}
	case "smtp":
		if _, port, err := net.SplitHostPort(n.SMTPAddr); err != nil || port == "" {
			r.fail("CT_NOTIFY_SMTP_ADDR", "must be host:port with CT_NOTIFY_EMAIL_TRANSPORT=smtp")
		}
		if n.SMTPPasswordRef != "" && !secretRefRe.MatchString(n.SMTPPasswordRef) {
			r.fail("CT_NOTIFY_SMTP_PASSWORD_REF", "must be env:<VARIABLE>, aws-sm:<secret ARN>, azure-kv:<secret URL> or gcp-sm:<secret version>")
		}
		if (n.SMTPPasswordRef == "") != (n.SMTPUsername == "") {
			r.fail("CT_NOTIFY_SMTP_USERNAME", "and CT_NOTIFY_SMTP_PASSWORD_REF must be set together")
		}
	}
	if n.EmailTransport != "none" && !emailRe.MatchString(n.EmailFrom) {
		r.fail("CT_NOTIFY_EMAIL_FROM", "must be the sender address when an e-mail transport is set")
	}
	if n.PublicURL != "" {
		u, err := url.Parse(n.PublicURL)
		if err != nil || u.Host == "" || (u.Scheme != "https" && env != EnvLocal) {
			r.fail("CT_PUBLIC_URL", "must be an absolute https URL")
		}
	}
	if n.EventBusARN != "" {
		if !eventBusARNRe.MatchString(n.EventBusARN) {
			r.fail("CT_EVENT_BUS_ARN", "must be an EventBridge event bus ARN")
		}
		if !ValidRegion(n.AWSRegion) {
			r.fail("CT_AWS_REGION", "is required with CT_EVENT_BUS_ARN")
		}
	}
	return n, r.err()
}
