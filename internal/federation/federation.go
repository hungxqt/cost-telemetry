// Package federation gives the cell short-lived credentials for Azure and
// Google Cloud without storing any secret (ADR-0014):
//
//	AWS IAM outbound identity federation: sts:GetWebIdentityToken returns a
//	JWT signed by the cell account's issuer (RS256, 5 minutes)
//	  -> Microsoft Entra workload identity federation: the JWT is a client
//	     assertion for a managed identity or app registration of the customer
//	  -> Google Cloud Workload Identity Federation: the JWT is exchanged at
//	     the Security Token Service, then optionally for a service account
//
// Three controls keep one tenant from using another tenant's trust:
//
//  1. Execution boundary: in a shared cell, ingest tasks of a tenant run
//     with that tenant's IAM role, so the token's subject names the tenant
//     (Guard checks it before every token).
//  2. Audience: every source has a server-generated audience that the
//     customer's federated credential must accept.
//  3. Server-managed binding: tenant, source and audience come from the
//     tenant's own rows under row level security, never from a request.
//
// Tokens are cached per tenant, source, audience and target, never logged,
// and expire within the hour.
package federation

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/hungxqt/cost-telemetry/internal/provider"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

// Token is a short-lived bearer credential. It never prints its value.
type Token struct {
	value  string
	Expiry time.Time
}

// NewToken wraps a credential.
func NewToken(value string, expiry time.Time) Token { return Token{value: value, Expiry: expiry} }

// Value returns the credential, for an Authorization header only.
func (t Token) Value() string { return t.value }

// String implements fmt.Stringer without the value.
func (t Token) String() string { return "[redacted token]" }

// GoString implements fmt.GoStringer without the value.
func (t Token) GoString() string { return "federation.Token{[redacted]}" }

// MarshalJSON never writes the value.
func (t Token) MarshalJSON() ([]byte, error) { return json.Marshal("[redacted]") }

// LogValue keeps the value out of structured logs.
func (t Token) LogValue() string { return "[redacted]" }

func (t Token) valid(now time.Time, skew time.Duration) bool {
	return t.value != "" && now.Add(skew).Before(t.Expiry)
}

// AudiencePattern is the format of a source's federation audience.
var AudiencePattern = regexp.MustCompile(`^ct-src-[0-9a-f]{32}$`)

// Request identifies the source a token is for.
type Request struct {
	Tenant   tenancy.ID
	SourceID string
	Audience string
}

func (r Request) validate() error {
	if _, err := tenancy.ParseID(r.Tenant.String()); err != nil {
		return err
	}
	if r.SourceID == "" {
		return fmt.Errorf("federation: source is required")
	}
	if !AudiencePattern.MatchString(r.Audience) {
		return provider.Errorf(provider.StatusNotConfigured, "audience", "federation: source %s has no valid federation audience", r.SourceID)
	}
	return nil
}

// Issuer issues outbound identity tokens for a source.
type Issuer interface {
	IdentityToken(ctx context.Context, req Request) (Token, error)
}

// Cache holds tokens per tenant, source, audience and target until shortly
// before they expire. Entries of different keys never mix.
type Cache struct {
	Skew time.Duration // default 60s
	Now  func() time.Time
	mu   sync.Mutex
	m    map[cacheKey]Token
}

type cacheKey struct {
	tenant, source, audience, target string
}

func (c *Cache) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c *Cache) skew() time.Duration {
	if c.Skew <= 0 {
		return time.Minute
	}
	return c.Skew
}

// Get returns a cached token or fetches a new one.
func (c *Cache) Get(ctx context.Context, req Request, target string, fetch func(context.Context) (Token, error)) (Token, error) {
	if c == nil {
		return fetch(ctx)
	}
	k := cacheKey{req.Tenant.String(), req.SourceID, req.Audience, target}
	c.mu.Lock()
	t, ok := c.m[k]
	c.mu.Unlock()
	if ok && t.valid(c.now(), c.skew()) {
		return t, nil
	}
	t, err := fetch(ctx)
	if err != nil {
		return Token{}, err
	}
	c.mu.Lock()
	if c.m == nil {
		c.m = map[cacheKey]Token{}
	}
	c.m[k] = t
	c.mu.Unlock()
	return t, nil
}

// Forget drops the tokens of a source, for example when it is disabled.
func (c *Cache) Forget(tenant tenancy.ID, sourceID string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for k := range c.m {
		if k.tenant == tenant.String() && k.source == sourceID {
			delete(c.m, k)
		}
	}
}

// Len returns the number of cached tokens.
func (c *Cache) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.m)
}

// NewHTTPClient returns a client for identity and cloud APIs: bounded time,
// no redirects (an endpoint cannot send credentials elsewhere).
func NewHTTPClient(timeout time.Duration) *http.Client {
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.ResponseHeaderTimeout = timeout
	return &http.Client{
		Timeout:   timeout,
		Transport: t,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

var (
	jwtPattern    = regexp.MustCompile(`eyJ[A-Za-z0-9_-]{4,}\.[A-Za-z0-9_-]{4,}\.[A-Za-z0-9_-]+`)
	secretPattern = regexp.MustCompile(`(?i)("?(access_token|id_token|client_assertion|subject_token|refresh_token)"?\s*[:=]\s*"?)[^"&\s,}]+`)
)

// Redact removes anything that looks like a token from a message, so that
// provider error bodies can be logged and stored.
func Redact(s string) string {
	s = jwtPattern.ReplaceAllString(s, "[redacted]")
	s = secretPattern.ReplaceAllString(s, "${1}[redacted]")
	if len(s) > 500 {
		s = s[:500] + "..."
	}
	return strings.TrimSpace(s)
}
