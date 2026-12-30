package sources

import (
	"errors"
	"strings"
	"testing"
)

func TestValidateGeneratesIdentifiers(t *testing.T) {
	s := &Service{}
	r, err := s.validate(CreateInput{ID: "payer", Kind: "aws_cur2", AWS: &AWSInput{
		ExportURI: "s3://bucket-1/cur/export-a", RoleARN: "arn:aws:iam::123456789012:role/ct-cost-read", ScopeType: "payer"}})
	if err != nil {
		t.Fatal(err)
	}
	if r.params.ExternalID == nil || !strings.HasPrefix(*r.params.ExternalID, "ct-") || r.params.FederationAudience != nil {
		t.Errorf("aws params = %+v", r.params)
	}
	a, err := s.validate(CreateInput{ID: "azure-bp", Kind: "azure_focus", Azure: &AzureInput{
		EntraTenantID: "11111111-1111-4111-8111-111111111111", ClientID: "22222222-2222-4222-8222-222222222222",
		StorageAccount: "costexports01", Container: "focus", RootPath: "/exports/", ExportName: "monthly",
		BillingScope: "/providers/Microsoft.Billing/billingAccounts/1234:5678_2019-05-31/billingProfiles/ABCD", ScopeType: "billing_profile"}})
	if err != nil {
		t.Fatal(err)
	}
	if a.params.FederationAudience == nil || len(*a.params.FederationAudience) != len("ct-src-")+32 || a.params.ExternalID != nil {
		t.Errorf("azure params = %+v", a.params)
	}
	if a.params.ExportUri != "https://costexports01.blob.core.windows.net/focus/exports/monthly" || a.azure.RootPath != "exports" {
		t.Errorf("azure location = %s, root %q", a.params.ExportUri, a.azure.RootPath)
	}
	b, _ := s.validate(CreateInput{ID: "azure-2", Kind: "azure_focus", Azure: &AzureInput{
		EntraTenantID: "11111111-1111-4111-8111-111111111111", ClientID: "22222222-2222-4222-8222-222222222222",
		StorageAccount: "costexports01", Container: "focus", ExportName: "other", BillingScope: "/subscriptions/x", ScopeType: "subscription"}})
	if *b.params.FederationAudience == *a.params.FederationAudience {
		t.Error("two sources got the same audience")
	}
}

func TestValidateRejectsUnsafeInput(t *testing.T) {
	s := &Service{}
	az := func(f func(*AzureInput)) CreateInput {
		in := &AzureInput{EntraTenantID: "11111111-1111-4111-8111-111111111111", ClientID: "22222222-2222-4222-8222-222222222222",
			StorageAccount: "costexports01", Container: "focus", ExportName: "monthly", BillingScope: "/subscriptions/x", ScopeType: "subscription"}
		f(in)
		return CreateInput{ID: "azure-x", Kind: "azure_focus", Azure: in}
	}
	bad := map[string]CreateInput{
		"unknown kind":            {ID: "x", Kind: "oracle_focus"},
		"two configurations":      {ID: "x", Kind: "aws_cur2", AWS: &AWSInput{}, Azure: &AzureInput{}},
		"storage account as URL":  az(func(a *AzureInput) { a.StorageAccount = "evil.example.com/x" }),
		"path traversal":          az(func(a *AzureInput) { a.RootPath = "a/../../b" }),
		"management group":        az(func(a *AzureInput) { a.BillingScope = "/providers/Microsoft.Management/managementGroups/root" }),
		"scope with ..":           az(func(a *AzureInput) { a.BillingScope = "/subscriptions/../x" }),
		"local dir outside local": az(func(a *AzureInput) { a.LocalDir = "/etc" }),
		"aws file source":         {ID: "x", Kind: "aws_cur2", AWS: &AWSInput{ExportURI: "file:///etc/passwd"}},
		"aws http export":         {ID: "x", Kind: "aws_cur2", AWS: &AWSInput{ExportURI: "https://169.254.169.254/latest", RoleARN: "arn:aws:iam::123456789012:role/r"}},
		"gcp bad provider": {ID: "g", Kind: "gcp_focus", GCP: &GCPInput{BillingAccountID: "0D3E00-000000-00A001", ProjectID: "proj-123",
			DatasetID: "d", TableID: "t", JobProjectID: "proj-123", Location: "US", WIFProvider: "https://evil.example.com"}},
		"gcp huge byte limit": {ID: "g", Kind: "gcp_focus", GCP: &GCPInput{BillingAccountID: "0D3E00-000000-00A001", ProjectID: "proj-123",
			DatasetID: "d", TableID: "t", JobProjectID: "proj-123", Location: "US", MaxBytesBilled: 1 << 50,
			WIFProvider: "//iam.googleapis.com/projects/1/locations/global/workloadIdentityPools/pool1/providers/aws1"}},
		"bad id": {ID: "Bad_ID", Kind: "aws_cur2", AWS: &AWSInput{}},
	}
	for name, in := range bad {
		if _, err := s.validate(in); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

// A cell on GCP reads Google Cloud sources with its own service account, so
// the source has no workload identity provider (ADR-0016).
func TestValidateAcceptsGCPSourceWithoutWorkloadIdentityProvider(t *testing.T) {
	s := &Service{}
	r, err := s.validate(CreateInput{ID: "gcp-1", Kind: "gcp_focus", GCP: &GCPInput{BillingAccountID: "0D3E00-000000-00A001",
		ProjectID: "proj-123", DatasetID: "d", TableID: "t", JobProjectID: "proj-123", Location: "US",
		ServiceAccount: "ct-cost-read@proj-123.iam.gserviceaccount.com"}})
	if err != nil {
		t.Fatalf("validate: %v", err)
	}
	if r.gcp == nil || r.gcp.WifProvider != "" {
		t.Fatalf("gcp params = %+v, want an empty wif_provider", r.gcp)
	}
}
