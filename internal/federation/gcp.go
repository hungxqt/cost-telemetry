package federation

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/hungxqt/cost-telemetry/internal/provider"
)

// Google exchanges the cell's identity token at the Google Cloud Security
// Token Service (Workload Identity Federation, OIDC provider) and, when a
// service account is configured, impersonates it for a short-lived token.
type Google struct {
	Issuer Issuer
	HTTP   *http.Client
	Cache  *Cache
	// Endpoints, overridden in tests.
	STSURL         string // default https://sts.googleapis.com/v1/token
	CredentialsURL string // default https://iamcredentials.googleapis.com/v1
}

// ScopeCloudPlatform is the OAuth scope of the Google Cloud APIs used.
const ScopeCloudPlatform = "https://www.googleapis.com/auth/cloud-platform"

var (
	wifProviderPattern    = regexp.MustCompile(`^//iam\.googleapis\.com/projects/[0-9]{1,20}/locations/global/workloadIdentityPools/[a-z0-9-]{4,32}/providers/[a-z0-9-]{4,32}$`)
	serviceAccountPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{4,29}@[a-z][a-z0-9-]{4,28}[a-z0-9]\.iam\.gserviceaccount\.com$`)
)

// AccessToken returns a Google access token for the workload identity
// provider wifProvider, impersonating serviceAccount when it is not empty.
func (g *Google) AccessToken(ctx context.Context, req Request, wifProvider, serviceAccount string) (Token, error) {
	if !wifProviderPattern.MatchString(wifProvider) {
		return Token{}, provider.Errorf(provider.StatusNotConfigured, "wif_provider", "federation: invalid workload identity provider")
	}
	if serviceAccount != "" && !serviceAccountPattern.MatchString(serviceAccount) {
		return Token{}, provider.Errorf(provider.StatusNotConfigured, "service_account", "federation: invalid service account")
	}
	return g.Cache.Get(ctx, req, "google|"+wifProvider+"|"+serviceAccount, func(ctx context.Context) (Token, error) {
		subject, err := g.Issuer.IdentityToken(ctx, req)
		if err != nil {
			return Token{}, err
		}
		federated, err := g.exchange(ctx, wifProvider, subject)
		if err != nil || serviceAccount == "" {
			return federated, err
		}
		return g.impersonate(ctx, federated, serviceAccount)
	})
}

// Impersonate exchanges a Google access token of the caller (for example the
// service account of a cell on GCP, ADR-0016) for a token of
// serviceAccount. The caller needs roles/iam.serviceAccountTokenCreator on
// it. Tokens are cached per request and service account.
func (g *Google) Impersonate(ctx context.Context, req Request, caller func(context.Context) (Token, error), serviceAccount string) (Token, error) {
	if !serviceAccountPattern.MatchString(serviceAccount) {
		return Token{}, provider.Errorf(provider.StatusNotConfigured, "service_account", "federation: invalid service account")
	}
	return g.Cache.Get(ctx, req, "google-impersonate|"+serviceAccount, func(ctx context.Context) (Token, error) {
		tok, err := caller(ctx)
		if err != nil {
			return Token{}, err
		}
		return g.impersonate(ctx, tok, serviceAccount)
	})
}

func (g *Google) client() *http.Client {
	if g.HTTP != nil {
		return g.HTTP
	}
	return NewHTTPClient(30 * time.Second)
}

func (g *Google) exchange(ctx context.Context, wifProvider string, subject Token) (Token, error) {
	endpoint := g.STSURL
	if endpoint == "" {
		endpoint = "https://sts.googleapis.com/v1/token"
	}
	form := url.Values{
		"grant_type":           {"urn:ietf:params:oauth:grant-type:token-exchange"},
		"audience":             {wifProvider},
		"scope":                {ScopeCloudPlatform},
		"requested_token_type": {"urn:ietf:params:oauth:token-type:access_token"},
		"subject_token_type":   {"urn:ietf:params:oauth:token-type:jwt"},
		"subject_token":        {subject.Value()},
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return Token{}, err
	}
	httpReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	var out struct {
		AccessToken      string `json:"access_token"`
		ExpiresIn        int64  `json:"expires_in"`
		Error            string `json:"error"`
		ErrorDescription string `json:"error_description"`
	}
	status, err := doJSON(g.client(), httpReq, &out)
	if err != nil {
		return Token{}, err
	}
	if status != http.StatusOK || out.AccessToken == "" {
		return Token{}, googleError("sts", status, out.Error+": "+out.ErrorDescription)
	}
	return NewToken(out.AccessToken, time.Now().Add(time.Duration(max(out.ExpiresIn, 60))*time.Second)), nil
}

func (g *Google) impersonate(ctx context.Context, federated Token, serviceAccount string) (Token, error) {
	base := g.CredentialsURL
	if base == "" {
		base = "https://iamcredentials.googleapis.com/v1"
	}
	endpoint := strings.TrimRight(base, "/") + "/projects/-/serviceAccounts/" + url.PathEscape(serviceAccount) + ":generateAccessToken"
	body, _ := json.Marshal(map[string]any{"scope": []string{ScopeCloudPlatform}, "lifetime": "3600s"})
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return Token{}, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Authorization", "Bearer "+federated.Value())
	var out struct {
		AccessToken string    `json:"accessToken"`
		ExpireTime  time.Time `json:"expireTime"`
		Error       struct {
			Message string `json:"message"`
			Status  string `json:"status"`
		} `json:"error"`
	}
	status, err := doJSON(g.client(), httpReq, &out)
	if err != nil {
		return Token{}, err
	}
	if status != http.StatusOK || out.AccessToken == "" {
		return Token{}, googleError("impersonation", status, out.Error.Status+": "+out.Error.Message)
	}
	return NewToken(out.AccessToken, out.ExpireTime), nil
}

func doJSON(c *http.Client, req *http.Request, out any) (int, error) {
	resp, err := c.Do(req)
	if err != nil {
		return 0, provider.Wrap(provider.StatusUnavailable, "google_unreachable", err, "federation: "+req.URL.Host)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return resp.StatusCode, provider.Wrap(provider.StatusUnavailable, "google_read", err, "federation: "+req.URL.Host)
	}
	_ = json.Unmarshal(b, out)
	return resp.StatusCode, nil
}

func googleError(op string, status int, detail string) error {
	detail = Redact(detail)
	switch {
	case status == http.StatusTooManyRequests || status >= 500:
		return provider.Errorf(provider.StatusUnavailable, "google_unavailable", "federation: Google %s returned %d: %s", op, status, detail)
	case status == http.StatusUnauthorized || status == http.StatusForbidden || status == http.StatusBadRequest:
		return provider.Errorf(provider.StatusPermissionDenied, "google_rejected",
			"federation: Google %s rejected the token (check the pool provider's issuer, allowed audience and attribute condition): %s", op, detail)
	}
	return provider.Errorf(provider.StatusFailed, "google_error", "federation: Google %s returned %d: %s", op, status, fmt.Sprint(detail))
}
