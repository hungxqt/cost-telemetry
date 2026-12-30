// Package secretref resolves secret references of configuration and tenant
// settings. Secret values never live in the database.
//
//	env:<VARIABLE>                                           an environment variable (set by ECS, Container Apps or Docker Compose)
//	aws-sm:<secret ARN>                                      AWS Secrets Manager, with the task role
//	azure-kv:https://<vault>.vault.azure.net/secrets/<name>  Azure Key Vault, with the managed identity (ADR-0015)
//	gcp-sm:projects/<project>/secrets/<name>/versions/<n|latest>  Secret Manager, with the service account (ADR-0016)
package secretref

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
)

// SecretsAPI is the subset of Secrets Manager that is used.
type SecretsAPI interface {
	GetSecretValue(ctx context.Context, in *secretsmanager.GetSecretValueInput, opts ...func(*secretsmanager.Options)) (*secretsmanager.GetSecretValueOutput, error)
}

// KeyVaultAPIVersion is the Key Vault data plane version.
const KeyVaultAPIVersion = "2025-07-01"

// Pattern matches a well-formed reference. Other packages that validate
// references in configuration use the same expression.
const Pattern = `^(env:[A-Z][A-Z0-9_]*` +
	`|aws-sm:arn:aws[a-z-]*:secretsmanager:[a-z0-9-]+:[0-9]{12}:secret:[A-Za-z0-9/_+=.@-]+` +
	`|azure-kv:https://[a-z0-9-]{3,24}\.vault\.azure\.net/secrets/[A-Za-z0-9-]{1,127}(/[0-9a-f]{32})?` +
	`|gcp-sm:projects/[a-z][a-z0-9-]{4,28}[a-z0-9]/secrets/[A-Za-z0-9_-]{1,255}/versions/(latest|[1-9][0-9]{0,9}))$`

var pattern = regexp.MustCompile(Pattern)

// Valid reports whether ref is a well-formed reference.
func Valid(ref string) bool { return pattern.MatchString(ref) }

// Resolver resolves references and caches Secrets Manager and Key Vault
// values for TTL, so a rotated secret is picked up without a restart.
type Resolver struct {
	Lookup  func(string) (string, bool)
	Secrets SecretsAPI // nil: aws-sm references fail
	// KeyVault returns a Key Vault access token; nil: azure-kv references fail.
	KeyVault func(context.Context) (string, error)
	// SecretManager returns a Google access token; nil: gcp-sm references fail.
	SecretManager func(context.Context) (string, error)
	HTTP          *http.Client
	TTL           time.Duration

	mu    sync.Mutex
	cache map[string]cached
}

type cached struct {
	value string
	until time.Time
}

// Resolve returns the value of ref.
func (r *Resolver) Resolve(ctx context.Context, ref string) (string, error) {
	if !Valid(ref) {
		return "", fmt.Errorf("secretref: %q is not env:<VAR>, aws-sm:<ARN>, azure-kv:<secret URL> or gcp-sm:<version name>", ref)
	}
	if name, ok := strings.CutPrefix(ref, "env:"); ok {
		v, found := r.Lookup(name)
		if !found || v == "" {
			return "", fmt.Errorf("secretref: environment variable %s is not set", name)
		}
		return v, nil
	}
	r.mu.Lock()
	if c, ok := r.cache[ref]; ok && time.Now().Before(c.until) {
		r.mu.Unlock()
		return c.value, nil
	}
	r.mu.Unlock()
	var v string
	var err error
	if u, ok := strings.CutPrefix(ref, "azure-kv:"); ok {
		v, err = r.keyVault(ctx, http.MethodGet, u, nil)
	} else if name, ok := strings.CutPrefix(ref, "gcp-sm:"); ok {
		v, err = r.secretManagerGCP(ctx, name+":access", nil)
	} else {
		v, err = r.secretsManager(ctx, strings.TrimPrefix(ref, "aws-sm:"))
	}
	if err != nil {
		return "", err
	}
	ttl := r.TTL
	if ttl <= 0 {
		ttl = 15 * time.Minute
	}
	r.mu.Lock()
	if r.cache == nil {
		r.cache = map[string]cached{}
	}
	r.cache[ref] = cached{value: v, until: time.Now().Add(ttl)}
	r.mu.Unlock()
	return v, nil
}

func (r *Resolver) secretsManager(ctx context.Context, arn string) (string, error) {
	if r.Secrets == nil {
		return "", errors.New("secretref: Secrets Manager is not configured")
	}
	out, err := r.Secrets.GetSecretValue(ctx, &secretsmanager.GetSecretValueInput{SecretId: aws.String(arn)})
	if err != nil {
		return "", fmt.Errorf("secretref: read secret: %w", err)
	}
	return aws.ToString(out.SecretString), nil
}

// Put stores value as a new version of an azure-kv secret (the secret URL
// without a version) or of a gcp-sm secret (with versions/latest). Secrets
// Manager references are written by their callers with the AWS SDK.
func (r *Resolver) Put(ctx context.Context, ref, value string) error {
	if name, ok := strings.CutPrefix(ref, "gcp-sm:"); ok {
		secret, latest := strings.CutSuffix(name, "/versions/latest")
		if !Valid(ref) || !latest {
			return errors.New("secretref: write to a gcp-sm reference that ends with /versions/latest")
		}
		body, err := json.Marshal(map[string]any{"payload": map[string]string{"data": base64.StdEncoding.EncodeToString([]byte(value))}})
		if err != nil {
			return err
		}
		if _, err := r.secretManagerGCP(ctx, secret+":addVersion", body); err != nil {
			return err
		}
		r.mu.Lock()
		delete(r.cache, ref)
		r.mu.Unlock()
		return nil
	}
	u, ok := strings.CutPrefix(ref, "azure-kv:")
	if !ok || !Valid(ref) {
		return fmt.Errorf("secretref: %q is not an azure-kv:<secret URL> reference", ref)
	}
	if strings.Count(strings.TrimPrefix(u, "https://"), "/") != 2 {
		return errors.New("secretref: write to the secret URL without a version")
	}
	body, err := json.Marshal(map[string]string{"value": value})
	if err != nil {
		return err
	}
	if _, err := r.keyVault(ctx, http.MethodPut, u, body); err != nil {
		return err
	}
	r.mu.Lock()
	delete(r.cache, ref)
	r.mu.Unlock()
	return nil
}

// keyVault calls a secret URL that Valid has checked, so the host is always
// a vault of the public Azure cloud.
func (r *Resolver) keyVault(ctx context.Context, method, secretURL string, body []byte) (string, error) {
	if r.KeyVault == nil {
		return "", errors.New("secretref: Key Vault is not configured")
	}
	tok, err := r.KeyVault(ctx)
	if err != nil {
		return "", fmt.Errorf("secretref: Key Vault token: %w", err)
	}
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, secretURL+"?api-version="+KeyVaultAPIVersion, rd)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	client := r.HTTP
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("secretref: Key Vault: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", fmt.Errorf("secretref: read Key Vault response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		_ = json.Unmarshal(raw, &e)
		return "", fmt.Errorf("secretref: Key Vault returned %d %s", resp.StatusCode, e.Error.Code)
	}
	if method != http.MethodGet {
		return "", nil
	}
	var out struct {
		Value *string `json:"value"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || out.Value == nil {
		return "", errors.New("secretref: Key Vault response has no value")
	}
	return *out.Value, nil
}

// secretManagerGCP calls a Secret Manager method on a resource name that
// Valid has checked: GET for :access, POST with body for :addVersion.
func (r *Resolver) secretManagerGCP(ctx context.Context, resource string, body []byte) (string, error) {
	if r.SecretManager == nil {
		return "", errors.New("secretref: Secret Manager is not configured")
	}
	tok, err := r.SecretManager(ctx)
	if err != nil {
		return "", fmt.Errorf("secretref: Secret Manager token: %w", err)
	}
	method, rd := http.MethodGet, io.Reader(nil)
	if body != nil {
		method, rd = http.MethodPost, bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, "https://secretmanager.googleapis.com/v1/"+resource, rd)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	client := r.HTTP
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("secretref: Secret Manager: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", fmt.Errorf("secretref: read Secret Manager response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Error struct {
				Status string `json:"status"`
			} `json:"error"`
		}
		_ = json.Unmarshal(raw, &e)
		return "", fmt.Errorf("secretref: Secret Manager returned %d %s", resp.StatusCode, e.Error.Status)
	}
	if body != nil {
		return "", nil
	}
	var out struct {
		Payload struct {
			Data string `json:"data"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", errors.New("secretref: Secret Manager response has no payload")
	}
	v, err := base64.StdEncoding.DecodeString(out.Payload.Data)
	if err != nil {
		return "", errors.New("secretref: Secret Manager payload is not base64")
	}
	return string(v), nil
}
