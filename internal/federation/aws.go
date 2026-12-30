package federation

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	awssdk "github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	ststypes "github.com/aws/aws-sdk-go-v2/service/sts/types"
	"github.com/aws/smithy-go"

	"github.com/hungxqt/cost-telemetry/internal/provider"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

// STSAPI is the subset of the STS client that is used. GetWebIdentityToken
// is not served by the global endpoint: the client must use a Region.
type STSAPI interface {
	GetWebIdentityToken(ctx context.Context, in *sts.GetWebIdentityTokenInput, opts ...func(*sts.Options)) (*sts.GetWebIdentityTokenOutput, error)
	GetCallerIdentity(ctx context.Context, in *sts.GetCallerIdentityInput, opts ...func(*sts.Options)) (*sts.GetCallerIdentityOutput, error)
}

// Isolation is how a cell keeps tenants apart when it signs tokens.
type Isolation string

// Isolation modes.
const (
	// IsolationTenantRole requires the process to run with the tenant's own
	// IAM role, so the token's subject names the tenant. Required for cells
	// shared by several tenants.
	IsolationTenantRole Isolation = "tenant_role"
	// IsolationShared signs with the process role. Allowed for local
	// development and for cells that serve one tenant (dedicated cell or an
	// installation in the customer's account).
	IsolationShared Isolation = "shared"
)

// Guard checks the identity of the process before a token is issued.
type Guard struct {
	Isolation Isolation
	// RoleNameTemplate is the IAM role name of a tenant, with {tenant}, for
	// example "ct-prod-a-tenant-{tenant}".
	RoleNameTemplate string
	// RemediationRoleTemplate, when set, is the name of the tenant's
	// remediation role with {tenant} (ADR-0017). A process that runs as it
	// may also get tokens for its tenant; their subject is that role, not
	// the role that reads.
	RemediationRoleTemplate string
	Client                  STSAPI

	once   sync.Once
	caller string
	err    error
}

// TenantRoleName returns the role name of a tenant.
func (g *Guard) TenantRoleName(tenant tenancy.ID) string {
	return strings.ReplaceAll(g.RoleNameTemplate, "{tenant}", tenant.String())
}

// Validate checks the configuration.
func (g *Guard) Validate() error {
	switch g.Isolation {
	case IsolationShared:
		return nil
	case IsolationTenantRole:
		if !strings.Contains(g.RoleNameTemplate, "{tenant}") {
			return errors.New("federation: the tenant role name template must contain {tenant}")
		}
		return nil
	}
	return fmt.Errorf("federation: unknown isolation %q", g.Isolation)
}

func (g *Guard) callerARN(ctx context.Context) (string, error) {
	g.once.Do(func() {
		out, err := g.Client.GetCallerIdentity(ctx, &sts.GetCallerIdentityInput{})
		if err != nil {
			g.err = classify(err, "get caller identity")
			return
		}
		g.caller = awssdk.ToString(out.Arn)
	})
	return g.caller, g.err
}

// Check verifies that the process role belongs to the tenant when tenant
// isolation is on, and returns that role's ARN. The ARN has no IAM path,
// since an assumed-role session ARN does not carry it, so it differs from the
// token's subject for a role with a path: STS puts the full role ARN, path
// included, in sub (checked against AWS STS on 2026-12-29).
func (g *Guard) Check(ctx context.Context, tenant tenancy.ID) (string, error) {
	arn, err := g.callerARN(ctx)
	if err != nil {
		return "", err
	}
	role, err := RoleARN(arn)
	if err != nil {
		return "", err
	}
	if g.Isolation == IsolationTenantRole {
		want := g.TenantRoleName(tenant)
		name := role[strings.LastIndex(role, "/")+1:]
		remediation := g.RemediationRoleTemplate != "" && name == strings.ReplaceAll(g.RemediationRoleTemplate, "{tenant}", tenant.String())
		if name != want && !remediation {
			return "", provider.Errorf(provider.StatusPolicyBlocked, "tenant_isolation",
				"federation: the process runs as role %q, not as the tenant role %q; tokens are only issued under the tenant's role", name, want)
		}
	}
	return role, nil
}

// RoleARN returns the IAM role ARN of an assumed-role session ARN
// (arn:aws:sts::123456789012:assumed-role/name/session), or the ARN itself
// for an IAM role or user.
func RoleARN(arn string) (string, error) {
	parts := strings.SplitN(arn, ":", 6)
	if len(parts) != 6 || parts[0] != "arn" {
		return "", fmt.Errorf("federation: invalid caller ARN %q", arn)
	}
	if parts[2] == "sts" && strings.HasPrefix(parts[5], "assumed-role/") {
		segs := strings.Split(parts[5], "/")
		if len(segs) < 3 {
			return "", fmt.Errorf("federation: invalid assumed-role ARN %q", arn)
		}
		return "arn:" + parts[1] + ":iam::" + parts[4] + ":role/" + segs[1], nil
	}
	return arn, nil
}

// AWSIssuer issues tokens with sts:GetWebIdentityToken.
type AWSIssuer struct {
	Client   STSAPI
	Guard    *Guard
	Duration time.Duration // default 5 minutes; at most 1 hour
	Cache    *Cache
}

// IdentityToken implements Issuer. The token is signed with RS256, the only
// algorithm both Microsoft Entra and Google Cloud accept from this issuer,
// and carries the tenant and source as custom claims.
func (i *AWSIssuer) IdentityToken(ctx context.Context, req Request) (Token, error) {
	if err := req.validate(); err != nil {
		return Token{}, err
	}
	if _, err := i.Guard.Check(ctx, req.Tenant); err != nil {
		return Token{}, err
	}
	d := i.Duration
	if d <= 0 {
		d = 5 * time.Minute
	}
	if d < time.Minute || d > time.Hour {
		return Token{}, fmt.Errorf("federation: token duration %s outside [1m, 1h]", d)
	}
	return i.Cache.Get(ctx, req, "aws-sts", func(ctx context.Context) (Token, error) {
		out, err := i.Client.GetWebIdentityToken(ctx, &sts.GetWebIdentityTokenInput{
			Audience:         []string{req.Audience},
			SigningAlgorithm: awssdk.String("RS256"),
			DurationSeconds:  awssdk.Int32(int32(d / time.Second)), //nolint:gosec // at most 3600
			Tags: []ststypes.Tag{
				{Key: awssdk.String("ct_tenant"), Value: awssdk.String(req.Tenant.String())},
				{Key: awssdk.String("ct_source"), Value: awssdk.String(req.SourceID)},
			},
		})
		if err != nil {
			return Token{}, classify(err, "get web identity token")
		}
		if out.WebIdentityToken == nil || *out.WebIdentityToken == "" {
			return Token{}, errors.New("federation: STS returned no token")
		}
		exp := time.Now().Add(d)
		if out.Expiration != nil {
			exp = *out.Expiration
		}
		return NewToken(*out.WebIdentityToken, exp), nil
	})
}

func classify(err error, op string) error {
	var api smithy.APIError
	if errors.As(err, &api) {
		code := api.ErrorCode()
		switch {
		case strings.Contains(code, "AccessDenied"):
			return provider.Wrap(provider.StatusPermissionDenied, "sts_access_denied", err, "federation: "+op)
		case strings.Contains(code, "Disabled") || strings.Contains(code, "NotEnabled") || strings.Contains(code, "FeatureNotEnabled"):
			return provider.Wrap(provider.StatusNotConfigured, "outbound_federation_disabled", err,
				"federation: "+op+" (enable IAM outbound identity federation in the cell account)")
		case strings.Contains(code, "Throttl") || code == "ServiceUnavailable" || code == "InternalError":
			return provider.Wrap(provider.StatusUnavailable, "sts_unavailable", err, "federation: "+op)
		}
	}
	return provider.Wrap(provider.StatusFailed, "sts_error", err, "federation: "+op)
}
