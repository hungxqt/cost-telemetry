// Package provider describes the clouds that supply cost data (data
// providers) and the adapters that read them (ADR-0014).
//
// A data provider is independent of the hosting provider (where Cost
// Telemetry runs, AWS today) and of the deployment model (shared SaaS,
// dedicated cell or in the customer's account). Business logic works on the
// normalised FOCUS-based mart and never imports a provider package; each
// adapter implements only the small interfaces of the capabilities it
// supports and declares the rest as unsupported, with a reason.
package provider

import (
	"errors"
	"fmt"
	"sort"
)

// Name is a data provider.
type Name string

// Data providers.
const (
	AWS   Name = "aws"
	Azure Name = "azure"
	GCP   Name = "gcp"
)

// ParseName validates a provider name.
func ParseName(s string) (Name, error) {
	switch n := Name(s); n {
	case AWS, Azure, GCP:
		return n, nil
	}
	return "", fmt.Errorf("provider: unknown provider %q", s)
}

// Kind is the kind of a data source: one export format of one provider.
type Kind string

// Source kinds.
const (
	KindAWSCUR2    Kind = "aws_cur2"
	KindAzureFOCUS Kind = "azure_focus"
	KindGCPFOCUS   Kind = "gcp_focus"
)

// ProviderOf returns the provider of a source kind.
func ProviderOf(k Kind) (Name, error) {
	switch k {
	case KindAWSCUR2:
		return AWS, nil
	case KindAzureFOCUS:
		return Azure, nil
	case KindGCPFOCUS:
		return GCP, nil
	}
	return "", fmt.Errorf("provider: unknown source kind %q", k)
}

// Capability is something a provider adapter may support.
type Capability string

// Capabilities.
const (
	CapCostExport            Capability = "cost_export"
	CapReconciliation        Capability = "reconciliation"
	CapRecommendations       Capability = "recommendations"
	CapResourceMetrics       Capability = "resource_metrics"
	CapNativeAnomalies       Capability = "native_anomalies"
	CapCommitmentCoverage    Capability = "commitment_coverage"
	CapCommitmentUtilization Capability = "commitment_utilization"
	CapTags                  Capability = "tags"
	CapResourceGroups        Capability = "resource_groups"
	CapServiceCategory       Capability = "service_category"
)

// AllCapabilities lists the capabilities in display order.
var AllCapabilities = []Capability{
	CapCostExport, CapReconciliation, CapRecommendations, CapResourceMetrics, CapNativeAnomalies,
	CapCommitmentCoverage, CapCommitmentUtilization, CapTags, CapResourceGroups, CapServiceCategory,
}

// Support says whether and how a capability is supported.
type Support struct {
	Supported bool   `json:"supported"`
	Detail    string `json:"detail"` // what is used, or why it is unsupported
	// Assurance of the reconciliation reference: invoice, provider_api,
	// same_origin or internal (reconciliation only).
	Assurance string `json:"assurance,omitempty"`
}

// Descriptor describes a provider and its capabilities.
type Descriptor struct {
	Name         Name                   `json:"name"`
	DisplayName  string                 `json:"display_name"`
	Kinds        []Kind                 `json:"kinds"`
	Schemas      []string               `json:"schemas"` // schema versions the normalizers accept
	Capabilities map[Capability]Support `json:"capabilities"`
}

// Supports reports whether c is supported.
func (d Descriptor) Supports(c Capability) bool { return d.Capabilities[c].Supported }

var descriptors = map[Name]Descriptor{
	AWS: {
		Name: AWS, DisplayName: "AWS", Kinds: []Kind{KindAWSCUR2}, Schemas: []string{SchemaCUR2},
		Capabilities: map[Capability]Support{
			CapCostExport:            {Supported: true, Detail: "Data Exports CUR 2.0 (Parquet) in S3"},
			CapReconciliation:        {Supported: true, Detail: "Cost Explorer UnblendedCost per billing period", Assurance: AssuranceProviderAPI},
			CapRecommendations:       {Supported: true, Detail: "Cost Optimization Hub"},
			CapResourceMetrics:       {Supported: true, Detail: "CloudWatch through a read-only telemetry role"},
			CapNativeAnomalies:       {Supported: true, Detail: "AWS Cost Anomaly Detection"},
			CapCommitmentCoverage:    {Supported: true, Detail: "Savings Plans and Reserved Instances: compute and database usage"},
			CapCommitmentUtilization: {Supported: false, Detail: "not computed yet: needs the commitment fee lines per commitment"},
			CapTags:                  {Supported: true, Detail: "resource tags (case-sensitive keys)"},
			CapResourceGroups:        {Supported: false, Detail: "AWS has no resource groups in billing data"},
			CapServiceCategory:       {Supported: true, Detail: "mapped from the product code for common services; others are unclassified"},
		},
	},
	Azure: {
		Name: Azure, DisplayName: "Microsoft Azure", Kinds: []Kind{KindAzureFOCUS},
		Schemas: []string{SchemaAzureFOCUS10, SchemaAzureFOCUS10r2, SchemaAzureFOCUS12Preview},
		Capabilities: map[Capability]Support{
			CapCostExport:            {Supported: true, Detail: "Cost Management export, Cost and usage details (FOCUS), Parquet or CSV, in Blob Storage"},
			CapReconciliation:        {Supported: true, Detail: "Cost Management Query API, ActualCost by charge date", Assurance: AssuranceProviderAPI},
			CapRecommendations:       {Supported: true, Detail: "Azure Advisor, cost category"},
			CapResourceMetrics:       {Supported: true, Detail: "Azure Monitor platform metrics"},
			CapNativeAnomalies:       {Supported: false, Detail: "Cost Management anomaly alerts have no read API; internal detection is used"},
			CapCommitmentCoverage:    {Supported: true, Detail: "Reservations and savings plans: Virtual Machines usage only"},
			CapCommitmentUtilization: {Supported: false, Detail: "not computed yet: CommitmentDiscountStatus is empty in the export"},
			CapTags:                  {Supported: true, Detail: "resource tags (keys are case-insensitive in Azure)"},
			CapResourceGroups:        {Supported: true, Detail: "x_ResourceGroupName"},
			CapServiceCategory:       {Supported: true, Detail: "FOCUS ServiceCategory from the export"},
		},
	},
	GCP: {
		Name: GCP, DisplayName: "Google Cloud", Kinds: []Kind{KindGCPFOCUS}, Schemas: []string{SchemaGCPFOCUS},
		Capabilities: map[Capability]Support{
			CapCostExport:            {Supported: true, Detail: "Cloud Billing FOCUS export (Preview), BigQuery linked dataset"},
			CapReconciliation:        {Supported: true, Detail: "standard usage cost export when configured: a same-origin cross-check, not an independent reconciliation", Assurance: AssuranceSameOrigin},
			CapRecommendations:       {Supported: true, Detail: "Recommender API, cost insights of the projects in the export"},
			CapResourceMetrics:       {Supported: true, Detail: "Cloud Monitoring"},
			CapNativeAnomalies:       {Supported: false, Detail: "no read API is used; internal detection is used"},
			CapCommitmentCoverage:    {Supported: false, Detail: "the FOCUS export has no commitment columns (CUD details are only in x_Credits)"},
			CapCommitmentUtilization: {Supported: false, Detail: "the FOCUS export has no commitment columns"},
			CapTags:                  {Supported: true, Detail: "labels (x_Labels); keys are lower case"},
			CapResourceGroups:        {Supported: false, Detail: "GCP has no resource groups"},
			CapServiceCategory:       {Supported: true, Detail: "the export has no ServiceCategory: mapped from the service name for common services"},
		},
	},
}

// Describe returns the descriptor of a provider.
func Describe(n Name) (Descriptor, bool) {
	d, ok := descriptors[n]
	return d, ok
}

// All returns every provider descriptor, sorted by name.
func All() []Descriptor {
	out := make([]Descriptor, 0, len(descriptors))
	for _, d := range descriptors {
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Schema versions accepted by the normalizers.
const (
	SchemaCUR2                = "cur2"
	SchemaAzureFOCUS10        = "focus-1.0"
	SchemaAzureFOCUS10r2      = "focus-1.0r2"
	SchemaAzureFOCUS12Preview = "focus-1.2-preview"
	SchemaGCPFOCUS            = "gcp-focus-v1"
)

// Reconciliation assurance: how independent a reference is from the export.
const (
	AssuranceInvoice     = "invoice"
	AssuranceProviderAPI = "provider_api"
	AssuranceSameOrigin  = "same_origin"
	AssuranceInternal    = "internal"
)

// Status of a provider operation, as shown by the API and the UI. A failure
// is never reported as zero cost or an empty list.
type Status string

// Statuses.
const (
	StatusOK               Status = "ok"
	StatusUnsupported      Status = "unsupported"
	StatusNotConfigured    Status = "not_configured"
	StatusPermissionDenied Status = "permission_denied"
	StatusUnavailable      Status = "unavailable"
	StatusNoData           Status = "no_data"
	StatusPartial          Status = "partial"
	StatusStale            Status = "stale"
	StatusFailed           Status = "failed"
	StatusSchema           Status = "schema_unsupported"
	StatusOverlap          Status = "overlap_conflict"
	StatusPolicyBlocked    Status = "policy_blocked"
)

// Error carries a Status, so that callers can tell a permission problem
// from an outage or an unsupported schema.
type Error struct {
	Status Status
	Code   string // short machine-readable reason, for example "blob_forbidden"
	Msg    string
	Err    error
}

func (e *Error) Error() string {
	if e.Err != nil {
		return e.Msg + ": " + e.Err.Error()
	}
	return e.Msg
}

func (e *Error) Unwrap() error { return e.Err }

// Errorf returns an *Error.
func Errorf(status Status, code, format string, args ...any) *Error {
	return &Error{Status: status, Code: code, Msg: fmt.Sprintf(format, args...)}
}

// Wrap returns an *Error around err.
func Wrap(status Status, code string, err error, msg string) *Error {
	return &Error{Status: status, Code: code, Msg: msg, Err: err}
}

// StatusOf classifies err: the Status of the first *Error in the chain, or
// failed.
func StatusOf(err error) (Status, string) {
	if err == nil {
		return StatusOK, ""
	}
	var pe *Error
	if errors.As(err, &pe) {
		return pe.Status, pe.Code
	}
	return StatusFailed, "error"
}

// Retryable reports whether a later attempt may succeed without a change by
// a person: outages and throttling, not permissions or schemas.
func Retryable(err error) bool {
	s, _ := StatusOf(err)
	return s == StatusUnavailable || s == StatusFailed
}
