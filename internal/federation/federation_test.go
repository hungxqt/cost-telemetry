package federation

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	awssdk "github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/aws/smithy-go"

	"github.com/hungxqt/cost-telemetry/internal/provider"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

type fakeSTS struct {
	caller string
	calls  atomic.Int32
	last   *sts.GetWebIdentityTokenInput
	err    error
}

func (f *fakeSTS) GetWebIdentityToken(_ context.Context, in *sts.GetWebIdentityTokenInput, _ ...func(*sts.Options)) (*sts.GetWebIdentityTokenOutput, error) {
	f.calls.Add(1)
	f.last = in
	if f.err != nil {
		return nil, f.err
	}
	exp := time.Now().Add(5 * time.Minute)
	return &sts.GetWebIdentityTokenOutput{WebIdentityToken: awssdk.String("eyJhbGciOiJSUzI1NiJ9.eyJzdWIiOiJ4In0.sig-" + in.Audience[0]), Expiration: &exp}, nil
}

func (f *fakeSTS) GetCallerIdentity(context.Context, *sts.GetCallerIdentityInput, ...func(*sts.Options)) (*sts.GetCallerIdentityOutput, error) {
	return &sts.GetCallerIdentityOutput{Arn: awssdk.String(f.caller)}, nil
}

const audience = "ct-src-0123456789abcdef0123456789abcdef"

func req(tenant string) Request {
	return Request{Tenant: tenancy.ID(tenant), SourceID: "azure-main", Audience: audience}
}

func TestRoleARN(t *testing.T) {
	cases := map[string]string{
		"arn:aws:sts::123456789012:assumed-role/ct-prod-tenant-acme/run-1": "arn:aws:iam::123456789012:role/ct-prod-tenant-acme",
		"arn:aws:iam::123456789012:role/ct-ingest":                         "arn:aws:iam::123456789012:role/ct-ingest",
	}
	for in, want := range cases {
		got, err := RoleARN(in)
		if err != nil || got != want {
			t.Errorf("RoleARN(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	if _, err := RoleARN("not-an-arn"); err == nil {
		t.Error("an invalid ARN must be rejected")
	}
}

func TestGuardRefusesAnotherTenantsRole(t *testing.T) {
	f := &fakeSTS{caller: "arn:aws:sts::123456789012:assumed-role/ct-prod-tenant-acme/run-1"}
	g := &Guard{Isolation: IsolationTenantRole, RoleNameTemplate: "ct-prod-tenant-{tenant}", Client: f}
	if err := g.Validate(); err != nil {
		t.Fatal(err)
	}
	if role, err := g.Check(context.Background(), "acme"); err != nil || !strings.HasSuffix(role, "/ct-prod-tenant-acme") {
		t.Errorf("own role: %q, %v", role, err)
	}
	issuer := &AWSIssuer{Client: f, Guard: g, Cache: &Cache{}}
	_, err := issuer.IdentityToken(context.Background(), req("globex"))
	if s, _ := provider.StatusOf(err); s != provider.StatusPolicyBlocked {
		t.Fatalf("token for another tenant: status %s, %v", s, err)
	}
	if f.calls.Load() != 0 {
		t.Error("STS must not be called when the guard refuses")
	}
	if (&Guard{Isolation: IsolationTenantRole, RoleNameTemplate: "fixed"}).Validate() == nil {
		t.Error("a template without {tenant} must be rejected")
	}
}

func TestAWSIssuerRequestAndCache(t *testing.T) {
	f := &fakeSTS{caller: "arn:aws:iam::123456789012:role/ct-ingest"}
	cache := &Cache{}
	issuer := &AWSIssuer{Client: f, Guard: &Guard{Isolation: IsolationShared, Client: f}, Cache: cache}
	tok, err := issuer.IdentityToken(context.Background(), req("acme"))
	if err != nil {
		t.Fatal(err)
	}
	in := f.last
	if len(in.Audience) != 1 || in.Audience[0] != audience || awssdk.ToString(in.SigningAlgorithm) != "RS256" ||
		awssdk.ToInt32(in.DurationSeconds) != 300 {
		t.Errorf("request = %+v", in)
	}
	tags := map[string]string{}
	for _, tg := range in.Tags {
		tags[awssdk.ToString(tg.Key)] = awssdk.ToString(tg.Value)
	}
	if tags["ct_tenant"] != "acme" || tags["ct_source"] != "azure-main" {
		t.Errorf("tags = %v", tags)
	}
	if _, err := issuer.IdentityToken(context.Background(), req("acme")); err != nil || f.calls.Load() != 1 {
		t.Errorf("second call should hit the cache: %d calls, %v", f.calls.Load(), err)
	}
	other := req("acme")
	other.SourceID = "azure-second"
	if _, err := issuer.IdentityToken(context.Background(), other); err != nil || f.calls.Load() != 2 {
		t.Errorf("another source must get its own token: %d calls", f.calls.Load())
	}
	cache.Forget("acme", "azure-main")
	if cache.Len() != 1 {
		t.Errorf("forget left %d tokens", cache.Len())
	}
	// The value never prints.
	for _, s := range []string{fmt.Sprint(tok), fmt.Sprintf("%v %+v %#v", tok, tok, tok)} {
		if strings.Contains(s, "eyJ") {
			t.Errorf("token printed: %s", s)
		}
	}
	b, _ := json.Marshal(map[string]any{"t": tok})
	if strings.Contains(string(b), "eyJ") {
		t.Errorf("token marshalled: %s", b)
	}
	var buf strings.Builder
	slog.New(slog.NewJSONHandler(&buf, nil)).Info("x", "token", tok)
	if strings.Contains(buf.String(), "eyJ") {
		t.Errorf("token logged: %s", buf.String())
	}
}

func TestAWSIssuerValidatesRequestAndClassifiesErrors(t *testing.T) {
	f := &fakeSTS{caller: "arn:aws:iam::123456789012:role/ct-ingest"}
	issuer := &AWSIssuer{Client: f, Guard: &Guard{Isolation: IsolationShared, Client: f}}
	bad := req("acme")
	bad.Audience = "api://AzureADTokenExchange"
	if _, err := issuer.IdentityToken(context.Background(), bad); err == nil {
		t.Error("an audience that is not a source audience must be rejected")
	}
	f.err = &smithy.GenericAPIError{Code: "AccessDenied", Message: "no"}
	if _, err := issuer.IdentityToken(context.Background(), req("acme")); !isStatus(err, provider.StatusPermissionDenied) {
		t.Errorf("access denied: %v", err)
	}
	f.err = &smithy.GenericAPIError{Code: "OutboundWebIdentityFederationDisabledException", Message: "off"}
	if _, err := issuer.IdentityToken(context.Background(), req("acme")); !isStatus(err, provider.StatusNotConfigured) {
		t.Errorf("disabled: %v", err)
	}
}

func isStatus(err error, s provider.Status) bool {
	got, _ := provider.StatusOf(err)
	return got == s
}

type staticIssuer struct{ calls atomic.Int32 }

func (s *staticIssuer) IdentityToken(_ context.Context, r Request) (Token, error) {
	s.calls.Add(1)
	return NewToken("eyJhbGciOiJSUzI1NiJ9.eyJzdWIiOiJ4In0.signature-"+r.Audience, time.Now().Add(5*time.Minute)), nil
}

func TestEntraExchangeAndRetry(t *testing.T) {
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/11111111-1111-4111-8111-111111111111/oauth2/v2.0/token" {
			http.NotFound(w, r)
			return
		}
		_ = r.ParseForm()
		f := r.PostForm
		if f.Get("grant_type") != "client_credentials" || f.Get("client_assertion_type") != "urn:ietf:params:oauth:client-assertion-type:jwt-bearer" ||
			f.Get("scope") != ScopeStorage || f.Get("client_id") != "22222222-2222-4222-8222-222222222222" ||
			!strings.HasSuffix(f.Get("client_assertion"), audience) {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":"invalid_request","error_description":"bad form"}`)
			return
		}
		if attempts.Add(1) == 1 {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":"invalid_client","error_description":"AADSTS70021: No matching federated identity record found for presented assertion. Assertion eyJabc.def.ghi"}`)
			return
		}
		_, _ = io.WriteString(w, `{"access_token":"storage-token","expires_in":3599,"token_type":"Bearer"}`)
	}))
	defer srv.Close()
	iss := &staticIssuer{}
	e := &Entra{Issuer: iss, HTTP: srv.Client(), Cache: &Cache{}, Authority: srv.URL, Retries: 2}
	tok, err := e.AccessToken(context.Background(), req("acme"), "11111111-1111-4111-8111-111111111111", "22222222-2222-4222-8222-222222222222", ScopeStorage)
	if err != nil || tok.Value() != "storage-token" {
		t.Fatalf("token %q, %v", tok.Value(), err)
	}
	if attempts.Load() != 2 || iss.calls.Load() != 2 {
		t.Errorf("attempts %d, assertions %d", attempts.Load(), iss.calls.Load())
	}
	if _, err := e.AccessToken(context.Background(), req("acme"), "11111111-1111-4111-8111-111111111111", "22222222-2222-4222-8222-222222222222", ScopeStorage); err != nil || attempts.Load() != 2 {
		t.Error("cached token must be reused")
	}
	if _, err := e.AccessToken(context.Background(), req("acme"), "not-a-guid", "22222222-2222-4222-8222-222222222222", ScopeStorage); err == nil {
		t.Error("invalid tenant ID must be rejected before any request")
	}
}

func TestEntraNeverLeaksTheAssertion(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = fmt.Fprintf(w, `{"error":"invalid_client","error_description":"assertion %s is not valid"}`, r.PostForm.Get("client_assertion"))
	}))
	defer srv.Close()
	e := &Entra{Issuer: &staticIssuer{}, HTTP: srv.Client(), Authority: srv.URL, Retries: 1}
	_, err := e.AccessToken(context.Background(), req("acme"), "11111111-1111-4111-8111-111111111111", "22222222-2222-4222-8222-222222222222", ScopeManagement)
	if err == nil || strings.Contains(err.Error(), "eyJ") || !isStatus(err, provider.StatusPermissionDenied) {
		t.Errorf("error = %v", err)
	}
}

func TestGoogleExchangeAndImpersonation(t *testing.T) {
	const wif = "//iam.googleapis.com/projects/123456789/locations/global/workloadIdentityPools/ct-pool/providers/ct-aws"
	var sawImpersonation atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v1/token":
			_ = r.ParseForm()
			f := r.PostForm
			if f.Get("audience") != wif || f.Get("subject_token_type") != "urn:ietf:params:oauth:token-type:jwt" ||
				f.Get("grant_type") != "urn:ietf:params:oauth:grant-type:token-exchange" || !strings.HasSuffix(f.Get("subject_token"), audience) {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, `{"error":"invalid_request"}`)
				return
			}
			_, _ = io.WriteString(w, `{"access_token":"federated","expires_in":3600}`)
		case strings.HasSuffix(r.URL.Path, "ct-reader@ct-project-1.iam.gserviceaccount.com:generateAccessToken"):
			if r.Header.Get("Authorization") != "Bearer federated" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			sawImpersonation.Store(true)
			_, _ = fmt.Fprintf(w, `{"accessToken":"sa-token","expireTime":%q}`, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	g := &Google{Issuer: &staticIssuer{}, HTTP: srv.Client(), Cache: &Cache{}, STSURL: srv.URL + "/v1/token", CredentialsURL: srv.URL + "/v1"}
	tok, err := g.AccessToken(context.Background(), req("acme"), wif, "ct-reader@ct-project-1.iam.gserviceaccount.com")
	if err != nil || tok.Value() != "sa-token" || !sawImpersonation.Load() {
		t.Fatalf("token %q, %v", tok.Value(), err)
	}
	direct, err := g.AccessToken(context.Background(), req("acme"), wif, "")
	if err != nil || direct.Value() != "federated" {
		t.Errorf("direct access token %q, %v", direct.Value(), err)
	}
	if _, err := g.AccessToken(context.Background(), req("acme"), "//iam.googleapis.com/bad", ""); err == nil {
		t.Error("invalid provider must be rejected")
	}
}

func TestGoogleRejectedTokenIsPermissionDenied(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":"invalid_grant","error_description":"The audience in the token does not match"}`)
	}))
	defer srv.Close()
	g := &Google{Issuer: &staticIssuer{}, HTTP: srv.Client(), STSURL: srv.URL}
	_, err := g.AccessToken(context.Background(), req("acme"),
		"//iam.googleapis.com/projects/1/locations/global/workloadIdentityPools/ct-pool/providers/ct-aws", "")
	if !isStatus(err, provider.StatusPermissionDenied) {
		t.Errorf("error = %v", err)
	}
}

func TestRedact(t *testing.T) {
	in := `access_token=abc123&x=1 "id_token": "zzz" eyJhbGciOiJSUzI1NiJ9.eyJzdWIiOiJ4In0.c2ln`
	out := Redact(in)
	for _, leaked := range []string{"abc123", "zzz", "eyJhbGci"} {
		if strings.Contains(out, leaked) {
			t.Errorf("Redact(%q) = %q leaks %q", in, out, leaked)
		}
	}
}

func TestHTTPClientDoesNotFollowRedirects(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("the redirect target must not be called")
	}))
	defer target.Close()
	src := httptest.NewServer(http.RedirectHandler(target.URL, http.StatusFound))
	defer src.Close()
	resp, err := NewHTTPClient(time.Second).Get(src.URL)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Errorf("status %d", resp.StatusCode)
	}
}
