// Package gcpid gets access tokens of the service account a Cloud Run
// service, worker pool or job runs as, from the metadata server (ADR-0016).
// Tokens are cached per scope set until shortly before they expire and never
// printed.
package gcpid

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
)

// Scopes used by the cell.
const (
	// ScopeCloudPlatform covers Cloud Storage, Secret Manager and Cloud Run.
	ScopeCloudPlatform = "https://www.googleapis.com/auth/cloud-platform"
	// ScopeSQLLogin is the scope of a token used as a Cloud SQL IAM password.
	ScopeSQLLogin = "https://www.googleapis.com/auth/sqlservice.login"
)

// DefaultEndpoint is the metadata server of Google Cloud runtimes.
const DefaultEndpoint = "http://metadata.google.internal"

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
func (t Token) GoString() string { return "gcpid.Token{[redacted]}" }

// Source issues tokens of the runtime's service account.
type Source struct {
	// Endpoint is the metadata server; default DefaultEndpoint. Only the
	// metadata host, a link-local or a loopback address is accepted.
	Endpoint string
	HTTP     *http.Client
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

// Token returns a token with the given scopes (the service account's
// default scopes when none are given), from the cache when still valid.
func (s *Source) Token(ctx context.Context, scopes ...string) (Token, error) {
	sorted := append([]string(nil), scopes...)
	sort.Strings(sorted)
	key := strings.Join(sorted, ",")
	skew := s.Skew
	if skew <= 0 {
		skew = 5 * time.Minute
	}
	s.mu.Lock()
	if t, ok := s.cache[key]; ok && s.now().Add(skew).Before(t.Expiry) {
		s.mu.Unlock()
		return t, nil
	}
	s.mu.Unlock()
	t, err := s.fetch(ctx, key)
	if err != nil {
		return Token{}, err
	}
	s.mu.Lock()
	if s.cache == nil {
		s.cache = map[string]Token{}
	}
	s.cache[key] = t
	s.mu.Unlock()
	return t, nil
}

// Bearer returns a function that yields the token value, the form the REST
// clients of the cell take.
func (s *Source) Bearer(scopes ...string) func(context.Context) (string, error) {
	return func(ctx context.Context) (string, error) {
		t, err := s.Token(ctx, scopes...)
		if err != nil {
			return "", err
		}
		return t.Value(), nil
	}
}

func (s *Source) base() (*url.URL, error) {
	raw := s.Endpoint
	if raw == "" {
		raw = DefaultEndpoint
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || u.Host == "" || u.User != nil {
		return nil, errors.New("gcpid: the metadata endpoint is not an http URL")
	}
	host := u.Hostname()
	if host == "metadata.google.internal" || host == "localhost" {
		return u, nil
	}
	ip := net.ParseIP(host)
	if ip == nil || (!ip.IsLoopback() && !ip.IsLinkLocalUnicast()) {
		return nil, fmt.Errorf("gcpid: metadata host %q is not the metadata server", host)
	}
	return u, nil
}

func (s *Source) get(ctx context.Context, path string, query url.Values) ([]byte, error) {
	u, err := s.base()
	if err != nil {
		return nil, err
	}
	u.Path = "/computeMetadata/v1/instance/service-accounts/default/" + path
	u.RawQuery = query.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Metadata-Flavor", "Google")
	client := s.HTTP
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("gcpid: metadata request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return nil, fmt.Errorf("gcpid: read metadata response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("gcpid: metadata server returned %d for %s", resp.StatusCode, path)
	}
	return body, nil
}

func (s *Source) fetch(ctx context.Context, scopes string) (Token, error) {
	q := url.Values{}
	if scopes != "" {
		q.Set("scopes", scopes)
	}
	body, err := s.get(ctx, "token", q)
	if err != nil {
		return Token{}, err
	}
	var tr struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &tr); err != nil || tr.AccessToken == "" || tr.ExpiresIn <= 0 {
		return Token{}, errors.New("gcpid: the metadata server returned no token")
	}
	return Token{value: tr.AccessToken, Expiry: s.now().Add(time.Duration(tr.ExpiresIn) * time.Second)}, nil
}

// Email returns the e-mail address of the runtime's service account.
func (s *Source) Email(ctx context.Context) (string, error) {
	body, err := s.get(ctx, "email", nil)
	if err != nil {
		return "", err
	}
	email := strings.TrimSpace(string(body))
	if !strings.Contains(email, "@") {
		return "", errors.New("gcpid: the metadata server returned no service account e-mail")
	}
	return email, nil
}
