package federation

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/hungxqt/cost-telemetry/internal/provider"
)

// Entra exchanges the cell's identity token for a Microsoft Entra access
// token of the customer's managed identity or app registration (client
// credentials grant with a federated client assertion).
type Entra struct {
	Issuer Issuer
	HTTP   *http.Client
	Cache  *Cache
	// Authority is https://login.microsoftonline.com unless overridden in tests.
	Authority string
	// Retries of AADSTS70021 (a federated credential that has not replicated
	// yet) and of throttling; default 3.
	Retries int
}

var guidPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// Azure resource scopes used by the adapters.
const (
	ScopeStorage    = "https://storage.azure.com/.default"
	ScopeManagement = "https://management.azure.com/.default"
)

// AccessToken returns an access token for scope, of the identity clientID
// in the Entra tenant entraTenant.
func (e *Entra) AccessToken(ctx context.Context, req Request, entraTenant, clientID, scope string) (Token, error) {
	if !guidPattern.MatchString(entraTenant) || !guidPattern.MatchString(clientID) {
		return Token{}, provider.Errorf(provider.StatusNotConfigured, "entra_ids", "federation: invalid Entra tenant or client ID")
	}
	if scope != ScopeStorage && scope != ScopeManagement {
		return Token{}, fmt.Errorf("federation: unexpected scope %q", scope)
	}
	return e.Cache.Get(ctx, req, "entra|"+entraTenant+"|"+clientID+"|"+scope, func(ctx context.Context) (Token, error) {
		authority := e.Authority
		if authority == "" {
			authority = "https://login.microsoftonline.com"
		}
		endpoint := strings.TrimRight(authority, "/") + "/" + entraTenant + "/oauth2/v2.0/token"
		retries := e.Retries
		if retries <= 0 {
			retries = 3
		}
		var lastErr error
		for attempt := 0; attempt <= retries; attempt++ {
			if attempt > 0 {
				if err := sleep(ctx, backoff(attempt)); err != nil {
					return Token{}, err
				}
			}
			assertion, err := e.Issuer.IdentityToken(ctx, req)
			if err != nil {
				return Token{}, err
			}
			form := url.Values{
				"client_id":             {clientID},
				"scope":                 {scope},
				"grant_type":            {"client_credentials"},
				"client_assertion_type": {"urn:ietf:params:oauth:client-assertion-type:jwt-bearer"},
				"client_assertion":      {assertion.Value()},
			}
			t, retry, err := e.exchange(ctx, endpoint, form)
			if err == nil {
				return t, nil
			}
			lastErr = err
			if !retry {
				return Token{}, err
			}
		}
		return Token{}, lastErr
	})
}

type tokenResponse struct {
	AccessToken      string `json:"access_token"`
	ExpiresIn        int64  `json:"expires_in"`
	Error            string `json:"error"`
	ErrorDescription string `json:"error_description"`
	ErrorCodes       []int  `json:"error_codes"`
}

func (e *Entra) exchange(ctx context.Context, endpoint string, form url.Values) (Token, bool, error) {
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return Token{}, false, err
	}
	httpReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	client := e.HTTP
	if client == nil {
		client = NewHTTPClient(30 * time.Second)
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		return Token{}, true, provider.Wrap(provider.StatusUnavailable, "entra_unreachable", err, "federation: Entra token endpoint")
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return Token{}, true, provider.Wrap(provider.StatusUnavailable, "entra_read", err, "federation: Entra token endpoint")
	}
	var tr tokenResponse
	_ = json.Unmarshal(body, &tr)
	if resp.StatusCode == http.StatusOK && tr.AccessToken != "" {
		exp := time.Now().Add(time.Duration(tr.ExpiresIn) * time.Second)
		if tr.ExpiresIn <= 0 {
			exp = time.Now().Add(5 * time.Minute)
		}
		return NewToken(tr.AccessToken, exp), false, nil
	}
	desc := Redact(tr.Error + ": " + tr.ErrorDescription)
	switch {
	case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500:
		return Token{}, true, provider.Errorf(provider.StatusUnavailable, "entra_unavailable", "federation: Entra returned %d: %s", resp.StatusCode, desc)
	case strings.Contains(tr.ErrorDescription, "AADSTS70021"):
		// No matching federated identity record: either not replicated yet
		// (retry) or not configured (reported after the retries).
		return Token{}, true, provider.Errorf(provider.StatusNotConfigured, "fic_missing",
			"federation: no federated credential of the identity matches the cell's issuer, subject and audience: %s", desc)
	case tr.Error == "invalid_client" || tr.Error == "unauthorized_client" || tr.Error == "invalid_request":
		return Token{}, false, provider.Errorf(provider.StatusPermissionDenied, "entra_rejected", "federation: Entra rejected the assertion: %s", desc)
	}
	return Token{}, false, provider.Errorf(provider.StatusFailed, "entra_error", "federation: Entra returned %d: %s", resp.StatusCode, desc)
}

// backoff is exponential with full jitter: up to 1s, 2s, 4s... capped at 20s.
func backoff(attempt int) time.Duration {
	limit := time.Second << min(attempt-1, 5)
	if limit > 20*time.Second {
		limit = 20 * time.Second
	}
	return time.Duration(rand.Int64N(int64(limit)) + int64(100*time.Millisecond)) //nolint:gosec // jitter, not security
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
