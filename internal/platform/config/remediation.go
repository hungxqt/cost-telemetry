package config

// Remediation modes of a deployment (ADR-0017).
const (
	RemediationOff      = "off"
	RemediationAssisted = "assisted"
	RemediationManaged  = "managed"
)

// Remediation holds the deployment's remediation mode. A tenant gets at
// most this, and only after its own execution policy allows it.
//
//	off       the feature does not exist: no routes, no jobs, no permissions
//	          in use. The product only reads the customer's infrastructure.
//	assisted  plans, hand-off documents and verification. Resource inspection
//	          is read-only; the customer's infrastructure is still only read.
//	managed   also starts automation that the customer owns, through a
//	          trigger role the customer grants. This changes the customer's
//	          infrastructure indirectly, and the deployment must say so.
type Remediation struct {
	Mode string
}

// LoadRemediation reads CT_REMEDIATION_MODE; the default is off.
//
// Managed needs a cell on AWS. There the task that starts a customer's
// automation runs as a role of its own, and the roles that read are denied
// the customer's trigger role. A cell on Azure or Google Cloud has one
// identity for its ingest job, so the process that reads customer data would
// also be the one that starts automation; such a cell stops at assisted.
func LoadRemediation(lookup LookupFunc, cloud Cloud) (Remediation, error) {
	r := reader{lookup: lookup}
	m := Remediation{Mode: r.oneOf("CT_REMEDIATION_MODE", RemediationOff, RemediationOff, RemediationAssisted, RemediationManaged)}
	if m.Mode == RemediationManaged && cloud != CloudAWS {
		r.fail("CT_REMEDIATION_MODE", "managed needs a cell on AWS (CT_CLOUD=aws); a cell on Azure or Google Cloud supports off and assisted")
	}
	return m, r.err()
}
