// Package azureid gets access tokens of a user-assigned managed identity in
// Azure Container Apps (ADR-0015). The platform sets IDENTITY_ENDPOINT, a
// local URL, and IDENTITY_HEADER, a value it rotates; both are read on every
// request. Tokens are cached per resource until shortly before they expire
// and never printed.
package azureid

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Resources used by the cell. The token endpoint takes a resource URI, not
// an OAuth scope.
const (
	ResourceStorage    = "https://storage.azure.com"
	ResourceKeyVault   = "https://vault.azure.net"
	ResourcePostgres   = "https://ossrdbms-aad.database.windows.net"
	ResourceManagement = "https://management.azure.com"
)

// apiVersion is the Container Apps identity endpoint version.
const apiVersion = "2019-08-01"

var clientIDPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// ValidClientID reports whether id is a GUID.
func ValidClientID(id string) bool { return clientIDPattern.MatchString(id) }

// Token is a bearer access token. It never prints its value.
type Token struct {
	value  string
	Expiry time.Time
}

// Value returns the token, for an Authorization header or a password only.
func (t Token) Value() string { return t.value }

// String implements fmt.Stringer without the value.
func (t Token) String() string { return "[redacted token]" }

// GoString implements fmt.GoStringer without the value.
func (t Token) GoString() string { return "azureid.Token{[redacted]}" }

// Source issues tokens of one user-assigned identity.
type Source struct {
	// ClientID is the client ID of the user-assigned identity.
	ClientID string
	// Lookup reads IDENTITY_ENDPOINT and IDENTITY_HEADER, normally os.LookupEnv.
	Lookup func(string) (string, bool)
	HTTP   *http.Client
	// Skew renews a token this long before it expires; default 5 minutes.
	Skew time.Duration
	Now  func() time.Time

	mu    sync.Mutex
	cache map[string]Token
}

func (s *Source) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// Token returns a token for resource, from the cache when it is still valid.
func (s *Source) Token(ctx context.Context, resource string) (Token, error) {
	if !ValidClientID(s.ClientID) {
		return Token{}, errors.New("azureid: the managed identity client ID is not a GUID")
	}
	skew := s.Skew
	if skew <= 0 {
		skew = 5 * time.Minute
	}
	s.mu.Lock()
	if t, ok := s.cache[resource]; ok && s.now().Add(skew).Before(t.Expiry) {
		s.mu.Unlock()
		return t, nil
	}
	s.mu.Unlock()
	t, err := s.fetch(ctx, resource)
	if err != nil {
		return Token{}, err
	}
	s.mu.Lock()
	if s.cache == nil {
		s.cache = map[string]Token{}
	}
	s.cache[resource] = t
	s.mu.Unlock()
	return t, nil
}

// Bearer returns a function that yields the token value for resource, the
// form the REST clients of the cell take.
func (s *Source) Bearer(resource string) func(context.Context) (string, error) {
	return func(ctx context.Context) (string, error) {
		t, err := s.Token(ctx, resource)
		if err != nil {
			return "", err
		}
		return t.Value(), nil
	}
}

type tokenResponse struct {
	AccessToken string          `json:"access_token"`
	ExpiresOn   json.RawMessage `json:"expires_on"`
	ExpiresIn   json.RawMessage `json:"expires_in"`
}

func (s *Source) fetch(ctx context.Context, resource string) (Token, error) {
	lookup := s.Lookup
	if lookup == nil {
		return Token{}, errors.New("azureid: no environment lookup")
	}
	endpoint, _ := lookup("IDENTITY_ENDPOINT")
	header, _ := lookup("IDENTITY_HEADER")
	if endpoint == "" || header == "" {
		return Token{}, errors.New("azureid: IDENTITY_ENDPOINT and IDENTITY_HEADER are not set; the process does not run with a managed identity")
	}
	u, err := localEndpoint(endpoint)
	if err != nil {
		return Token{}, err
	}
	q := u.Query()
	q.Set("resource", resource)
	q.Set("api-version", apiVersion)
	q.Set("client_id", s.ClientID)
	u.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return Token{}, err
	}
	req.Header.Set("X-IDENTITY-HEADER", header)
	client := s.HTTP
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return Token{}, fmt.Errorf("azureid: token request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return Token{}, fmt.Errorf("azureid: read token response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return Token{}, fmt.Errorf("azureid: token endpoint returned %d for %s: %s", resp.StatusCode, resource, redact(string(body)))
	}
	var tr tokenResponse
	if err := json.Unmarshal(body, &tr); err != nil || tr.AccessToken == "" {
		return Token{}, fmt.Errorf("azureid: token endpoint returned no token for %s", resource)
	}
	expiry, err := s.expiry(tr)
	if err != nil {
		return Token{}, err
	}
	return Token{value: tr.AccessToken, Expiry: expiry}, nil
}

// expiry reads expires_on (Unix seconds, as a string or a number) or, when
// it is missing, expires_in.
func (s *Source) expiry(tr tokenResponse) (time.Time, error) {
	if v, ok := number(tr.ExpiresOn); ok {
		return time.Unix(v, 0), nil
	}
	if v, ok := number(tr.ExpiresIn); ok {
		return s.now().Add(time.Duration(v) * time.Second), nil
	}
	return time.Time{}, errors.New("azureid: token response has no expiry")
}

func number(raw json.RawMessage) (int64, bool) {
	text := strings.Trim(strings.TrimSpace(string(raw)), `"`)
	if text == "" {
		return 0, false
	}
	v, err := strconv.ParseInt(text, 10, 64)
	return v, err == nil && v > 0
}

// localEndpoint accepts only an http(s) URL on a loopback or link-local
// address, so a wrong setting cannot send the identity header elsewhere.
func localEndpoint(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return nil, errors.New("azureid: IDENTITY_ENDPOINT is not an http URL")
	}
	host := u.Hostname()
	if host == "localhost" {
		return u, nil
	}
	ip := net.ParseIP(host)
	if ip == nil || (!ip.IsLoopback() && !ip.IsLinkLocalUnicast()) {
		return nil, fmt.Errorf("azureid: IDENTITY_ENDPOINT host %q is not a local address", host)
	}
	return u, nil
}

var tokenLike = regexp.MustCompile(`(?i)("?access_token"?\s*:\s*")[^"]+`)

func redact(s string) string {
	s = tokenLike.ReplaceAllString(s, `${1}[redacted]`)
	if len(s) > 300 {
		s = s[:300]
	}
	return strings.TrimSpace(s)
}
