// Package assistant contains the AI assistant. This file holds the data
// residency policy that decides which Amazon Bedrock models may be invoked.
//
// Rules (ADR-0006):
//   - Inference stays in the configured Region by default.
//   - Cross-Region and global inference profiles need an explicit approval
//     (CT_AI_ALLOW_CROSS_REGION=true plus an approval reference).
//   - There is no automatic fallback to another model, profile or Region.
//   - When AI is disabled, the core FinOps features keep working.
package assistant

import (
	"errors"
	"fmt"
	"strings"

	"github.com/hungxqt/cost-telemetry/internal/platform/config"
)

// Routing describes where Bedrock may process a request for a model identifier.
type Routing string

// Routing values.
const (
	// RoutingInRegion: a foundation or provisioned model invoked in the configured Region.
	RoutingInRegion Routing = "in-region"
	// RoutingCrossRegion: a system-defined geographic or global inference profile.
	RoutingCrossRegion Routing = "cross-region"
	// RoutingUnknown: routing cannot be derived from the identifier (for example an
	// application inference profile), so it is treated like cross-Region.
	RoutingUnknown Routing = "unknown"
)

// Policy is the validated AI configuration of a deployment.
type Policy struct {
	Enabled          bool
	Region           string
	ModelID          string
	ModelRouting     Routing
	EmbeddingModelID string
	EmbeddingRouting Routing
	GuardrailID      string
	GuardrailVersion string
	// CrossRegionApprovalRef is set only when a cross-Region model is approved.
	CrossRegionApprovalRef string
}

// NewPolicy validates cfg for environment env. It never substitutes a
// different model or Region: an invalid configuration is an error.
func NewPolicy(env config.Environment, cfg config.AI) (Policy, error) {
	if !cfg.Enabled {
		return Policy{Enabled: false}, nil
	}

	var errs []error
	if !config.ValidRegion(cfg.Region) {
		errs = append(errs, fmt.Errorf("CT_AI_REGION (or CT_AWS_REGION) must be an AWS Region code, got %q", cfg.Region))
	}
	if cfg.ModelID == "" {
		errs = append(errs, errors.New("CT_AI_MODEL_ID is required when AI is enabled"))
	}
	if len(errs) > 0 {
		return Policy{}, errors.Join(errs...)
	}

	p := Policy{
		Enabled:          true,
		Region:           cfg.Region,
		ModelID:          cfg.ModelID,
		EmbeddingModelID: cfg.EmbeddingModelID,
		GuardrailID:      cfg.GuardrailID,
		GuardrailVersion: cfg.GuardrailVersion,
	}

	var err error
	if p.ModelRouting, err = ClassifyModel(cfg.ModelID, cfg.Region); err != nil {
		errs = append(errs, fmt.Errorf("CT_AI_MODEL_ID: %w", err))
	}
	if cfg.EmbeddingModelID != "" {
		if p.EmbeddingRouting, err = ClassifyModel(cfg.EmbeddingModelID, cfg.Region); err != nil {
			errs = append(errs, fmt.Errorf("CT_AI_EMBEDDING_MODEL_ID: %w", err))
		}
	}

	needsApproval := p.ModelRouting != RoutingInRegion ||
		(cfg.EmbeddingModelID != "" && p.EmbeddingRouting != RoutingInRegion)
	if needsApproval {
		if !cfg.AllowCrossRegion || strings.TrimSpace(cfg.CrossRegionApprovalRef) == "" {
			errs = append(errs, errors.New("a model is not limited to the configured Region; set CT_AI_ALLOW_CROSS_REGION=true and CT_AI_CROSS_REGION_APPROVAL_REF to the approval record, or choose an in-Region model"))
		} else {
			p.CrossRegionApprovalRef = cfg.CrossRegionApprovalRef
		}
	}

	if env.Strict() && (cfg.GuardrailID == "" || cfg.GuardrailVersion == "") {
		errs = append(errs, fmt.Errorf("CT_AI_GUARDRAIL_ID and CT_AI_GUARDRAIL_VERSION are required in %s", env))
	}

	if len(errs) > 0 {
		return Policy{}, errors.Join(errs...)
	}
	return p, nil
}

// profilePrefixes are the prefixes of system-defined inference profiles.
var profilePrefixes = map[string]bool{"global": true, "us": true, "us-gov": true, "eu": true, "apac": true, "jp": true, "au": true, "ca": true}

// ClassifyModel derives the routing of a Bedrock model identifier.
//
// Plain identifiers: a foundation model ID has the form "<provider>.<model>"
// (one dot before the optional ":version"); a system-defined inference
// profile adds a geographic or "global" prefix ("<geo>.<provider>.<model>").
// ARNs: foundation-model and provisioned-model resources stay in their Region;
// inference-profile resources are cross-Region; anything else is unknown. An
// ARN in a Region other than region is rejected.
func ClassifyModel(id, region string) (Routing, error) {
	if strings.HasPrefix(id, "arn:") {
		parts := strings.SplitN(id, ":", 6)
		if len(parts) != 6 || parts[2] != "bedrock" {
			return "", fmt.Errorf("%q is not an Amazon Bedrock ARN", id)
		}
		if parts[3] != region {
			return "", fmt.Errorf("model ARN Region %q differs from the configured Region %q", parts[3], region)
		}
		resource := parts[5]
		switch {
		case strings.HasPrefix(resource, "foundation-model/"), strings.HasPrefix(resource, "provisioned-model/"):
			return RoutingInRegion, nil
		case strings.HasPrefix(resource, "inference-profile/"):
			return RoutingCrossRegion, nil
		default:
			return RoutingUnknown, nil
		}
	}

	base, _, _ := strings.Cut(id, ":")
	first, _, _ := strings.Cut(base, ".")
	switch dots := strings.Count(base, "."); {
	case base == "" || strings.HasPrefix(base, ".") || strings.HasSuffix(base, "."):
		return "", fmt.Errorf("%q is not a valid model identifier", id)
	case dots >= 1 && profilePrefixes[first]:
		// A geographic or global prefix is never a provider name, whatever follows.
		return RoutingCrossRegion, nil
	case dots == 1:
		return RoutingInRegion, nil
	case dots >= 2:
		return RoutingCrossRegion, nil
	default:
		return "", fmt.Errorf("%q is not a valid model identifier", id)
	}
}
