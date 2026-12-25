// Package secretref resolves secret references of configuration and tenant
// settings: "env:<VARIABLE>" reads an environment variable (set by ECS from
// Secrets Manager, or by Docker Compose), "aws-sm:<secret ARN>" reads Secrets
// Manager with the task role. Secret values never live in the database.
package secretref

import (
	"context"
	"errors"
	"fmt"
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

var pattern = regexp.MustCompile(`^(env:[A-Z][A-Z0-9_]*|aws-sm:arn:aws[a-z-]*:secretsmanager:[a-z0-9-]+:[0-9]{12}:secret:[A-Za-z0-9/_+=.@-]+)$`)

// Valid reports whether ref is a well-formed reference.
func Valid(ref string) bool { return pattern.MatchString(ref) }

// Resolver resolves references and caches Secrets Manager values for TTL, so
// a rotated secret is picked up without a restart.
type Resolver struct {
	Lookup  func(string) (string, bool)
	Secrets SecretsAPI // nil: aws-sm references fail
	TTL     time.Duration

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
		return "", fmt.Errorf("secretref: %q is not env:<VAR> or aws-sm:<ARN>", ref)
	}
	if name, ok := strings.CutPrefix(ref, "env:"); ok {
		v, found := r.Lookup(name)
		if !found || v == "" {
			return "", fmt.Errorf("secretref: environment variable %s is not set", name)
		}
		return v, nil
	}
	if r.Secrets == nil {
		return "", errors.New("secretref: Secrets Manager is not configured")
	}
	r.mu.Lock()
	if c, ok := r.cache[ref]; ok && time.Now().Before(c.until) {
		r.mu.Unlock()
		return c.value, nil
	}
	r.mu.Unlock()
	out, err := r.Secrets.GetSecretValue(ctx, &secretsmanager.GetSecretValueInput{SecretId: aws.String(strings.TrimPrefix(ref, "aws-sm:"))})
	if err != nil {
		return "", fmt.Errorf("secretref: read secret: %w", err)
	}
	v := aws.ToString(out.SecretString)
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
