package config

import (
	"net/url"
	"strings"
)

// Federation holds the outbound identity settings used to read Azure and
// Google Cloud sources without stored secrets (ADR-0014).
type Federation struct {
	// Enabled turns on token issuing with sts:GetWebIdentityToken. Off, Azure
	// and GCP sources report "not configured" (file:// sources still work in
	// local).
	Enabled bool
	// Issuer is the cell account's outbound federation issuer URL, shown to
	// customers so that they can trust it.
	Issuer string
	// Isolation is tenant_role (shared cells: ingest tasks run as the
	// tenant's own role) or shared (local, dedicated and in-customer cells).
	Isolation string
	// TenantRoleTemplate is the tenant role name with {tenant}.
	TenantRoleTemplate string
	// RemediationRoleTemplate is the name, with {tenant}, of the tenant's
	// remediation role: the role of the task that starts the customer's
	// automation (ADR-0017). A token issued under it has that role as its
	// subject, so a customer can trust it for starting automation without
	// trusting the role that reads. Empty: no such role in this cell.
	RemediationRoleTemplate string
	// SubjectTemplate is the role ARN that signs a tenant's tokens, with
	// {tenant}, shown to customers as the subject to trust.
	SubjectTemplate string
	// STSRegion: GetWebIdentityToken is not served by the global endpoint.
	STSRegion string
}

// LoadFederation reads CT_FEDERATION_*. Strict environments must use tenant
// role isolation unless the cell is dedicated to one tenant.
func LoadFederation(lookup LookupFunc, env Environment) (Federation, error) {
	r := reader{lookup: lookup}
	f := Federation{
		Enabled:                 r.boolean("CT_FEDERATION_ENABLED", false),
		Issuer:                  r.str("CT_FEDERATION_ISSUER", ""),
		Isolation:               r.oneOf("CT_FEDERATION_ISOLATION", "tenant_role", "tenant_role", "shared"),
		TenantRoleTemplate:      r.str("CT_FEDERATION_TENANT_ROLE", ""),
		RemediationRoleTemplate: r.str("CT_FEDERATION_REMEDIATION_ROLE", ""),
		SubjectTemplate:         r.str("CT_FEDERATION_SUBJECT", ""),
		STSRegion:               r.str("CT_FEDERATION_STS_REGION", ""),
	}
	dedicated := r.boolean("CT_CELL_DEDICATED", false)
	if !f.Enabled {
		return f, r.err()
	}
	if u, err := url.Parse(f.Issuer); err != nil || u.Scheme != "https" || u.Host == "" || u.RawQuery != "" {
		r.fail("CT_FEDERATION_ISSUER", "must be the https issuer URL of the cell account's outbound identity federation")
	}
	if f.STSRegion == "" || !ValidRegion(f.STSRegion) {
		r.fail("CT_FEDERATION_STS_REGION", "is required: GetWebIdentityToken needs a regional STS endpoint")
	}
	if !strings.HasPrefix(f.SubjectTemplate, "arn:aws") || !strings.Contains(f.SubjectTemplate, ":role/") {
		r.fail("CT_FEDERATION_SUBJECT", "must be the role ARN that signs tokens, with {tenant} for tenant roles")
	}
	if f.Isolation == "tenant_role" {
		if !strings.Contains(f.TenantRoleTemplate, "{tenant}") || !strings.Contains(f.SubjectTemplate, "{tenant}") {
			r.fail("CT_FEDERATION_TENANT_ROLE", "and CT_FEDERATION_SUBJECT must contain {tenant} with tenant_role isolation")
		}
	}
	if f.RemediationRoleTemplate != "" && f.Isolation == "tenant_role" && !strings.Contains(f.RemediationRoleTemplate, "{tenant}") {
		r.fail("CT_FEDERATION_REMEDIATION_ROLE", "must contain {tenant} with tenant_role isolation")
	}
	if f.Isolation == "shared" && env.Strict() && !dedicated {
		r.fail("CT_FEDERATION_ISOLATION", "shared isolation is only allowed in local, dev or a dedicated cell (CT_CELL_DEDICATED=true)")
	}
	return f, r.err()
}
