package config

import "regexp"

// Cloud is the hosting cloud of the cell (ADR-0015).
type Cloud string

// Hosting clouds.
const (
	CloudAWS   Cloud = "aws"
	CloudAzure Cloud = "azure"
)

// Hosting holds the settings that depend on the hosting cloud.
type Hosting struct {
	Cloud Cloud
	// AzureClientID is the client ID of the process's user-assigned managed
	// identity; AzureTenantID is the cell's Microsoft Entra tenant. Both are
	// required when Cloud is azure.
	AzureClientID string
	AzureTenantID string
}

var guidPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// ValidGUID reports whether s is a GUID.
func ValidGUID(s string) bool { return guidPattern.MatchString(s) }

// LoadHosting reads CT_CLOUD, CT_AZURE_CLIENT_ID and CT_AZURE_TENANT_ID. An
// Azure cell serves one tenant: per-tenant identities for pipeline steps
// exist on AWS only, so CT_CELL_DEDICATED=true is required outside local.
func LoadHosting(lookup LookupFunc, env Environment) (Hosting, error) {
	r := reader{lookup: lookup}
	h := Hosting{
		Cloud:         Cloud(r.oneOf("CT_CLOUD", string(CloudAWS), string(CloudAWS), string(CloudAzure))),
		AzureClientID: r.str("CT_AZURE_CLIENT_ID", ""),
		AzureTenantID: r.str("CT_AZURE_TENANT_ID", ""),
	}
	if h.Cloud != CloudAzure {
		return h, r.err()
	}
	if !ValidGUID(h.AzureClientID) {
		r.fail("CT_AZURE_CLIENT_ID", "must be the client ID (GUID) of the process's user-assigned managed identity when CT_CLOUD=azure")
	}
	if !ValidGUID(h.AzureTenantID) {
		r.fail("CT_AZURE_TENANT_ID", "must be the Microsoft Entra tenant ID (GUID) of the cell when CT_CLOUD=azure")
	}
	if env != EnvLocal && !r.boolean("CT_CELL_DEDICATED", false) {
		r.fail("CT_CELL_DEDICATED", "must be true when CT_CLOUD=azure: an Azure cell serves one tenant (ADR-0015)")
	}
	if r.boolean("CT_FEDERATION_ENABLED", false) {
		r.fail("CT_FEDERATION_ENABLED", "must be false when CT_CLOUD=azure: outbound federation from an Azure cell is not available (ADR-0015)")
	}
	if r.boolean("CT_AI_ENABLED", false) {
		r.fail("CT_AI_ENABLED", "must be false when CT_CLOUD=azure: the assistant uses Amazon Bedrock (ADR-0015)")
	}
	if r.str("CT_EVENT_BUS_ARN", "") != "" {
		r.fail("CT_EVENT_BUS_ARN", "must be empty when CT_CLOUD=azure")
	}
	if t := r.str("CT_NOTIFY_EMAIL_TRANSPORT", "none"); t == "ses" {
		r.fail("CT_NOTIFY_EMAIL_TRANSPORT", "ses is not available when CT_CLOUD=azure; use smtp")
	}
	return h, r.err()
}
