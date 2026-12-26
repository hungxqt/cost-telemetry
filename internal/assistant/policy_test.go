package assistant

import (
	"strings"
	"testing"

	"github.com/hungxqt/cost-telemetry/internal/platform/config"
)

const region = "ap-southeast-1"

func TestClassifyModel(t *testing.T) {
	cases := []struct {
		id   string
		want Routing
	}{
		{"anthropic.claude-sonnet-4-5-20250929-v1:0", RoutingInRegion},
		{"amazon.titan-embed-text-v2:0", RoutingInRegion},
		{"cohere.embed-multilingual-v3", RoutingInRegion},
		{"apac.anthropic.claude-sonnet-4-5-20250929-v1:0", RoutingCrossRegion},
		{"global.anthropic.claude-sonnet-4-5-20250929-v1:0", RoutingCrossRegion},
		// A profile prefix is cross-Region even when the rest has no second dot.
		{"global.example-model", RoutingCrossRegion},
		{"eu.example-model:0", RoutingCrossRegion},
		{"arn:aws:bedrock:ap-southeast-1::foundation-model/anthropic.claude-3-haiku-20240307-v1:0", RoutingInRegion},
		{"arn:aws:bedrock:ap-southeast-1:111122223333:provisioned-model/abc123", RoutingInRegion},
		{"arn:aws:bedrock:ap-southeast-1:111122223333:inference-profile/apac.anthropic.claude-3-haiku-20240307-v1:0", RoutingCrossRegion},
		{"arn:aws:bedrock:ap-southeast-1:111122223333:application-inference-profile/abc123", RoutingUnknown},
	}
	for _, c := range cases {
		got, err := ClassifyModel(c.id, region)
		if err != nil {
			t.Errorf("ClassifyModel(%q): %v", c.id, err)
			continue
		}
		if got != c.want {
			t.Errorf("ClassifyModel(%q) = %s, want %s", c.id, got, c.want)
		}
	}

	for _, bad := range []string{"", "claude", ".anthropic.x", "anthropic.", "arn:aws:s3:::bucket",
		"arn:aws:bedrock:us-east-1::foundation-model/anthropic.claude-3-haiku-20240307-v1:0"} {
		if _, err := ClassifyModel(bad, region); err == nil {
			t.Errorf("ClassifyModel(%q) expected error", bad)
		}
	}
}

func TestNewPolicyDisabled(t *testing.T) {
	p, err := NewPolicy(config.EnvProd, config.AI{Enabled: false, ModelID: "global.anything.at-all"})
	if err != nil || p.Enabled {
		t.Fatalf("disabled AI must be valid and inert, got %+v %v", p, err)
	}
}

func TestNewPolicyInRegion(t *testing.T) {
	p, err := NewPolicy(config.EnvDev, config.AI{Enabled: true, Region: region, ModelID: "anthropic.claude-3-haiku-20240307-v1:0"})
	if err != nil {
		t.Fatal(err)
	}
	if p.ModelRouting != RoutingInRegion || p.CrossRegionApprovalRef != "" {
		t.Errorf("unexpected policy %+v", p)
	}
}

func TestNewPolicyCrossRegionNeedsApproval(t *testing.T) {
	cfg := config.AI{Enabled: true, Region: region, ModelID: "global.anthropic.claude-3-haiku-20240307-v1:0"}
	if _, err := NewPolicy(config.EnvDev, cfg); err == nil || !strings.Contains(err.Error(), "CT_AI_ALLOW_CROSS_REGION") {
		t.Fatalf("expected approval error, got %v", err)
	}

	cfg.AllowCrossRegion = true
	if _, err := NewPolicy(config.EnvDev, cfg); err == nil {
		t.Fatal("allow flag without approval reference must be rejected")
	}

	cfg.CrossRegionApprovalRef = "approval record placeholder"
	p, err := NewPolicy(config.EnvDev, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if p.ModelRouting != RoutingCrossRegion || p.CrossRegionApprovalRef == "" {
		t.Errorf("unexpected policy %+v", p)
	}
}

func TestNewPolicyEmbeddingModelIsChecked(t *testing.T) {
	_, err := NewPolicy(config.EnvDev, config.AI{
		Enabled: true, Region: region,
		ModelID:          "anthropic.claude-3-haiku-20240307-v1:0",
		EmbeddingModelID: "global.cohere.embed-v4:0",
	})
	if err == nil {
		t.Fatal("cross-Region embedding model must require approval")
	}
}

func TestNewPolicyStrictEnvironmentNeedsGuardrail(t *testing.T) {
	cfg := config.AI{Enabled: true, Region: region, ModelID: "anthropic.claude-3-haiku-20240307-v1:0"}
	if _, err := NewPolicy(config.EnvStg, cfg); err == nil || !strings.Contains(err.Error(), "CT_AI_GUARDRAIL_ID") {
		t.Fatalf("expected guardrail error, got %v", err)
	}
	cfg.GuardrailID, cfg.GuardrailVersion = "guardrail-id-placeholder", "1"
	if _, err := NewPolicy(config.EnvProd, cfg); err != nil {
		t.Fatal(err)
	}
}

func TestNewPolicyRequiresRegionAndModel(t *testing.T) {
	_, err := NewPolicy(config.EnvDev, config.AI{Enabled: true})
	if err == nil || !strings.Contains(err.Error(), "CT_AI_REGION") || !strings.Contains(err.Error(), "CT_AI_MODEL_ID") {
		t.Fatalf("expected region and model errors, got %v", err)
	}
}
