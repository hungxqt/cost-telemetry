package config

import (
	"net/url"
	"regexp"
	"strings"
	"time"
)

// Auth holds API authentication settings. "oidc" signs users in with their
// tenant's identity provider; "none" denies every non-public route; "local"
// grants a fixed development principal and is refused outside
// CT_ENVIRONMENT=local.
type Auth struct {
	Mode          string // "none", "local" or "oidc"
	LocalTenant   string
	RedirectURL   string // absolute URL of /api/v1/auth/callback
	DefaultTenant string // tenant of /api/v1/auth/login without ?tenant=
	CookieSecure  bool
	SessionIdle   time.Duration
	SessionMaxAge time.Duration
	// Breakglass enables POST /api/v1/auth/breakglass with oidc. Without
	// issued credentials (migrate breakglass-issue) it accepts nobody.
	Breakglass bool
}

var tenantPattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// LoadAuth reads CT_AUTH_MODE and CT_AUTH_LOCAL_TENANT.
func LoadAuth(lookup LookupFunc, env Environment) (Auth, error) {
	r := reader{lookup: lookup}
	a := Auth{
		Mode:          r.oneOf("CT_AUTH_MODE", "none", "none", "local", "oidc"),
		LocalTenant:   r.str("CT_AUTH_LOCAL_TENANT", ""),
		RedirectURL:   r.str("CT_AUTH_REDIRECT_URL", ""),
		DefaultTenant: r.str("CT_AUTH_DEFAULT_TENANT", ""),
		CookieSecure:  r.boolean("CT_AUTH_COOKIE_SECURE", true),
		SessionIdle:   r.duration("CT_SESSION_IDLE_TIMEOUT", 30*time.Minute),
		SessionMaxAge: r.duration("CT_SESSION_MAX_AGE", 12*time.Hour),
		Breakglass:    r.boolean("CT_AUTH_BREAKGLASS", true),
	}
	if a.Mode == "oidc" {
		u, err := url.Parse(a.RedirectURL)
		switch {
		case err != nil || u.Host == "" || !strings.HasSuffix(u.Path, "/api/v1/auth/callback"):
			r.fail("CT_AUTH_REDIRECT_URL", "must be the absolute URL of /api/v1/auth/callback")
		case u.Scheme != "https" && env != EnvLocal:
			r.fail("CT_AUTH_REDIRECT_URL", "must use https outside CT_ENVIRONMENT=local")
		}
		if a.DefaultTenant != "" && !tenantPattern.MatchString(a.DefaultTenant) {
			r.fail("CT_AUTH_DEFAULT_TENANT", "must be a tenant ID")
		}
	}
	if !a.CookieSecure && env != EnvLocal {
		r.fail("CT_AUTH_COOKIE_SECURE", "may only be false when CT_ENVIRONMENT=local")
	}
	if a.SessionIdle < time.Minute || a.SessionIdle > 24*time.Hour {
		r.fail("CT_SESSION_IDLE_TIMEOUT", "must be between 1m and 24h")
	}
	if a.SessionMaxAge < a.SessionIdle || a.SessionMaxAge > 7*24*time.Hour {
		r.fail("CT_SESSION_MAX_AGE", "must be at least the idle timeout and at most 168h")
	}
	if a.Mode == "local" {
		if env != EnvLocal {
			r.fail("CT_AUTH_MODE", "local is only allowed when CT_ENVIRONMENT=local")
		}
		if !tenantPattern.MatchString(a.LocalTenant) {
			r.fail("CT_AUTH_LOCAL_TENANT", "must be a tenant ID when CT_AUTH_MODE=local")
		}
	}
	return a, r.err()
}
