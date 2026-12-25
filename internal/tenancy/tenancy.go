// Package tenancy defines tenant identifiers and how they travel in a context.
//
// A tenant ID is never taken from untrusted input such as request bodies or
// model output. It comes from the authenticated session, a job record or the
// deployment configuration, and is then carried in the context.
package tenancy

import (
	"context"
	"errors"
	"fmt"
	"regexp"
)

// ID identifies a tenant. It matches the CHECK constraint on ct.tenants.tenant_id.
type ID string

var idPattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// ErrNoTenant is returned when a context carries no tenant.
var ErrNoTenant = errors.New("tenancy: no tenant in context")

// ParseID validates s and returns it as an ID.
func ParseID(s string) (ID, error) {
	if !idPattern.MatchString(s) {
		return "", fmt.Errorf("tenancy: invalid tenant id %q: use 1-63 lowercase letters, digits or hyphens, not starting or ending with a hyphen", s)
	}
	return ID(s), nil
}

func (id ID) String() string { return string(id) }

type ctxKey struct{}

// WithID returns a context carrying id.
func WithID(ctx context.Context, id ID) context.Context {
	return context.WithValue(ctx, ctxKey{}, id)
}

// FromContext returns the tenant carried by ctx.
func FromContext(ctx context.Context) (ID, error) {
	id, ok := ctx.Value(ctxKey{}).(ID)
	if !ok || id == "" {
		return "", ErrNoTenant
	}
	return id, nil
}
