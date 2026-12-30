// Package oidcauth signs users in with their tenant's OpenID Connect provider
// (D8: direct OIDC, authorization code flow with PKCE and a nonce).
//
// The tenant is chosen when the login starts and travels in the OIDC state as
// "<tenant>.<random>". The callback accepts only a state it issued (stored
// hashed, usable once, ten minutes), verifies the ID token with the tenant's
// issuer and client ID, and maps the identity to a user of that tenant.
package oidcauth

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"github.com/hungxqt/cost-telemetry/internal/identity"
	"github.com/hungxqt/cost-telemetry/internal/secretref"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

// Errors of the login flow. Details stay in logs and audit, not in redirects.
var (
	ErrNoSSO        = errors.New("oidcauth: the tenant has no single sign-on configuration")
	ErrInvalidState = errors.New("oidcauth: unknown, used or expired login state")
	ErrToken        = errors.New("oidcauth: the identity provider's token is not valid")
)

// SecretsAPI is the subset of Secrets Manager used for client secrets.
type SecretsAPI interface {
	GetSecretValue(ctx context.Context, in *secretsmanager.GetSecretValueInput, opts ...func(*secretsmanager.Options)) (*secretsmanager.GetSecretValueOutput, error)
}

// Flow runs the login flow.
type Flow struct {
	Identity    *identity.Service
	RedirectURL string // absolute URL of GET /api/v1/auth/callback
	HTTPClient  *http.Client
	Secrets     SecretsAPI // nil: only env: secret references work
	// CloudSecrets resolves azure-kv: and gcp-sm: references in a cell on
	// Azure or GCP (ADR-0015, ADR-0016).
	CloudSecrets *secretref.Resolver
	Lookup       func(string) (string, bool)

	mu        sync.Mutex
	providers map[string]*oidc.Provider
}

func (f *Flow) client() *http.Client {
	if f.HTTPClient != nil {
		return f.HTTPClient
	}
	return &http.Client{Timeout: 10 * time.Second}
}

func (f *Flow) provider(ctx context.Context, issuer string) (*oidc.Provider, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if p, ok := f.providers[issuer]; ok {
		return p, nil
	}
	p, err := oidc.NewProvider(oidc.ClientContext(ctx, f.client()), issuer)
	if err != nil {
		return nil, fmt.Errorf("oidcauth: discover %s: %w", issuer, err)
	}
	if f.providers == nil {
		f.providers = map[string]*oidc.Provider{}
	}
	f.providers[issuer] = p
	return p, nil
}

func (f *Flow) secret(ctx context.Context, ref string) (string, error) {
	switch {
	case ref == "":
		return "", nil
	case strings.HasPrefix(ref, "env:"):
		lookup := f.Lookup
		if lookup == nil {
			lookup = os.LookupEnv
		}
		v, ok := lookup(strings.TrimPrefix(ref, "env:"))
		if !ok || v == "" {
			return "", fmt.Errorf("oidcauth: client secret %s is not set", ref)
		}
		return v, nil
	case strings.HasPrefix(ref, "aws-sm:"):
		if f.Secrets == nil {
			return "", errors.New("oidcauth: Secrets Manager is not configured")
		}
		out, err := f.Secrets.GetSecretValue(ctx, &secretsmanager.GetSecretValueInput{SecretId: aws.String(strings.TrimPrefix(ref, "aws-sm:"))})
		if err != nil {
			return "", fmt.Errorf("oidcauth: read client secret: %w", err)
		}
		return aws.ToString(out.SecretString), nil
	case strings.HasPrefix(ref, "azure-kv:"), strings.HasPrefix(ref, "gcp-sm:"):
		if f.CloudSecrets == nil {
			return "", errors.New("oidcauth: no cloud secret store is configured")
		}
		v, err := f.CloudSecrets.Resolve(ctx, ref)
		if err != nil {
			return "", fmt.Errorf("oidcauth: read client secret: %w", err)
		}
		return v, nil
	default:
		return "", fmt.Errorf("oidcauth: unsupported secret reference %q", ref)
	}
}

func (f *Flow) config(ctx context.Context, sso identity.SSO) (*oauth2.Config, *oidc.Provider, error) {
	p, err := f.provider(ctx, sso.Issuer)
	if err != nil {
		return nil, nil, err
	}
	secret, err := f.secret(ctx, sso.ClientSecretRef)
	if err != nil {
		return nil, nil, err
	}
	return &oauth2.Config{
		ClientID: sso.ClientID, ClientSecret: secret, Endpoint: p.Endpoint(), RedirectURL: f.RedirectURL,
		Scopes: []string{oidc.ScopeOpenID, "email", "profile"},
	}, p, nil
}

func random(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// Start returns the authorization URL that begins a login to tenant.
func (f *Flow) Start(ctx context.Context, tenant tenancy.ID, returnTo string) (string, error) {
	if !identity.ValidReturnTo(returnTo) {
		returnTo = "/"
	}
	sso, err := f.Identity.LoadSSO(ctx, tenant)
	if errors.Is(err, identity.ErrNotFound) {
		return "", ErrNoSSO
	}
	if err != nil {
		return "", err
	}
	cfg, _, err := f.config(ctx, sso)
	if err != nil {
		return "", err
	}
	state, nonce, verifier := random(32), random(32), oauth2.GenerateVerifier()
	if err := f.Identity.SaveLoginRequest(ctx, tenant, state, identity.LoginRequest{Nonce: nonce, CodeVerifier: verifier, ReturnTo: returnTo}); err != nil {
		return "", err
	}
	return cfg.AuthCodeURL(tenant.String()+"."+state, oidc.Nonce(nonce), oauth2.S256ChallengeOption(verifier)), nil
}

// Result is a completed login.
type Result struct {
	Tenant   tenancy.ID
	UserID   string
	ReturnTo string
}

// Callback completes a login from the provider's redirect.
func (f *Flow) Callback(ctx context.Context, state, code, requestID string) (Result, error) {
	t, raw, ok := strings.Cut(state, ".")
	tenant, err := tenancy.ParseID(t)
	if !ok || err != nil || len(raw) != 43 || code == "" {
		return Result{}, ErrInvalidState
	}
	req, err := f.Identity.TakeLoginRequest(ctx, tenant, raw)
	if errors.Is(err, identity.ErrNotFound) {
		return Result{Tenant: tenant}, ErrInvalidState
	}
	if err != nil {
		return Result{Tenant: tenant}, err
	}
	sso, err := f.Identity.LoadSSO(ctx, tenant)
	if err != nil {
		return Result{Tenant: tenant}, err
	}
	cfg, p, err := f.config(ctx, sso)
	if err != nil {
		return Result{Tenant: tenant}, err
	}
	octx := oidc.ClientContext(ctx, f.client())
	tok, err := cfg.Exchange(octx, code, oauth2.VerifierOption(req.CodeVerifier))
	if err != nil {
		return Result{Tenant: tenant}, fmt.Errorf("%w: code exchange: %w", ErrToken, err)
	}
	rawID, _ := tok.Extra("id_token").(string)
	if rawID == "" {
		return Result{Tenant: tenant}, fmt.Errorf("%w: no id_token", ErrToken)
	}
	idt, err := p.Verifier(&oidc.Config{ClientID: sso.ClientID}).Verify(octx, rawID)
	if err != nil {
		return Result{Tenant: tenant}, fmt.Errorf("%w: %w", ErrToken, err)
	}
	if idt.Nonce != req.Nonce {
		return Result{Tenant: tenant}, fmt.Errorf("%w: nonce mismatch", ErrToken)
	}
	var claims map[string]any
	if err := idt.Claims(&claims); err != nil {
		return Result{Tenant: tenant}, fmt.Errorf("%w: claims: %w", ErrToken, err)
	}
	id := identity.Identity{Issuer: idt.Issuer, Subject: idt.Subject, Email: str(claims["email"]), Name: str(claims["name"]),
		EmailVerified: boolClaim(claims["email_verified"])}
	if sso.RolesClaim != "" {
		id.ClaimValues = claimStrings(claims[sso.RolesClaim])
	}
	userID, err := f.Identity.Login(ctx, tenant, sso, id, requestID)
	if err != nil {
		return Result{Tenant: tenant}, err
	}
	return Result{Tenant: tenant, UserID: userID, ReturnTo: req.ReturnTo}, nil
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

func boolClaim(v any) *bool {
	switch x := v.(type) {
	case bool:
		return &x
	case string: // some providers send "true"/"false"
		b := x == "true"
		return &b
	default:
		return nil
	}
}

// claimStrings reads a claim that is a string or an array of strings.
func claimStrings(v any) []string {
	switch x := v.(type) {
	case string:
		return []string{x}
	case []any:
		out := make([]string, 0, len(x))
		for _, e := range x {
			if s, ok := e.(string); ok {
				out = append(out, s)
			}
		}
		return out
	default:
		return nil
	}
}
