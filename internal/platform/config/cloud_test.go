package config

import (
	"strings"
	"testing"
)

const (
	testClientID = "11111111-2222-3333-4444-555555555555"
	testTenantID = "66666666-7777-8888-9999-000000000000"
	testJobID    = "/subscriptions/12345678-1234-1234-1234-123456789012/resourceGroups/rg-ct-a-prod/providers/Microsoft.App/jobs/ct-a-prod-ingest"
)

func TestLoadHosting(t *testing.T) {
	h, err := LoadHosting(env(map[string]string{}), EnvProd)
	if err != nil || h.Cloud != CloudAWS {
		t.Fatalf("default = %+v, %v", h, err)
	}
	ok := map[string]string{"CT_CLOUD": "azure", "CT_AZURE_CLIENT_ID": testClientID, "CT_AZURE_TENANT_ID": testTenantID, "CT_CELL_DEDICATED": "true"}
	if h, err := LoadHosting(env(ok), EnvProd); err != nil || h.Cloud != CloudAzure || h.AzureClientID != testClientID {
		t.Fatalf("azure = %+v, %v", h, err)
	}
	for name, c := range map[string]struct {
		set  map[string]string
		want string
	}{
		"pooled":     {map[string]string{"CT_CELL_DEDICATED": "false"}, "CT_CELL_DEDICATED"},
		"client id":  {map[string]string{"CT_AZURE_CLIENT_ID": "x"}, "CT_AZURE_CLIENT_ID"},
		"tenant id":  {map[string]string{"CT_AZURE_TENANT_ID": ""}, "CT_AZURE_TENANT_ID"},
		"federation": {map[string]string{"CT_FEDERATION_ENABLED": "true"}, "CT_FEDERATION_ENABLED"},
		"ai":         {map[string]string{"CT_AI_ENABLED": "true"}, "CT_AI_ENABLED"},
		"ses":        {map[string]string{"CT_NOTIFY_EMAIL_TRANSPORT": "ses"}, "CT_NOTIFY_EMAIL_TRANSPORT"},
		"event bus":  {map[string]string{"CT_EVENT_BUS_ARN": "arn:aws:events:x"}, "CT_EVENT_BUS_ARN"},
		"cloud":      {map[string]string{"CT_CLOUD": "oracle"}, "CT_CLOUD"},
	} {
		vars := map[string]string{}
		for k, v := range ok {
			vars[k] = v
		}
		for k, v := range c.set {
			vars[k] = v
		}
		if _, err := LoadHosting(env(vars), EnvProd); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want %s", name, err, c.want)
		}
	}
	local := map[string]string{"CT_CLOUD": "azure", "CT_AZURE_CLIENT_ID": testClientID, "CT_AZURE_TENANT_ID": testTenantID}
	if _, err := LoadHosting(env(local), EnvLocal); err != nil {
		t.Errorf("local without CT_CELL_DEDICATED: %v", err)
	}
}

func TestDatabaseAuthModes(t *testing.T) {
	base := map[string]string{"CT_DATABASE_URL": "postgres://ct_app@db.example.com/ct?sslmode=require"}
	with := func(extra map[string]string) map[string]string {
		m := map[string]string{}
		for k, v := range base {
			m[k] = v
		}
		for k, v := range extra {
			m[k] = v
		}
		return m
	}
	d, err := LoadDatabase(env(base), "CT_DATABASE")
	if err != nil || d.Auth != "password" || d.IAMAuth {
		t.Fatalf("default = %+v, %v", d, err)
	}
	d, err = LoadDatabase(env(with(map[string]string{"CT_DATABASE_IAM_AUTH": "true", "CT_AWS_REGION": "ap-southeast-1"})), "CT_DATABASE")
	if err != nil || d.Auth != "rds_iam" || !d.IAMAuth {
		t.Fatalf("legacy IAM flag = %+v, %v", d, err)
	}
	d, err = LoadDatabase(env(with(map[string]string{"CT_DATABASE_AUTH": "entra", "CT_AZURE_CLIENT_ID": testClientID})), "CT_DATABASE")
	if err != nil || d.Auth != "entra" || d.AzureClientID != testClientID || d.IAMAuth {
		t.Fatalf("entra = %+v, %v", d, err)
	}
	for name, extra := range map[string]map[string]string{
		"entra without identity": {"CT_DATABASE_AUTH": "entra"},
		"entra with password":    {"CT_DATABASE_AUTH": "entra", "CT_AZURE_CLIENT_ID": testClientID, "CT_DATABASE_PASSWORD": "x"},
		"conflicting flags":      {"CT_DATABASE_AUTH": "entra", "CT_AZURE_CLIENT_ID": testClientID, "CT_DATABASE_IAM_AUTH": "true"},
		"unknown mode":           {"CT_DATABASE_AUTH": "kerberos"},
	} {
		if _, err := LoadDatabase(env(with(extra)), "CT_DATABASE"); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestWorkerContainerAppsStarter(t *testing.T) {
	w, err := LoadWorker(env(map[string]string{"CT_PIPELINE_STARTER": "containerapps", "CT_PIPELINE_JOB_ID": testJobID,
		"CT_AUDIT_ARCHIVE_URI": "azblob://ctaprodaudit/audit"}))
	if err != nil || w.PipelineJobID != testJobID {
		t.Fatalf("containerapps = %+v, %v", w, err)
	}
	for _, bad := range []string{"", "/subscriptions/x/resourceGroups/rg/providers/Microsoft.App/jobs/j",
		testJobID + "/../other", "https://management.azure.com" + testJobID} {
		if _, err := LoadWorker(env(map[string]string{"CT_PIPELINE_STARTER": "containerapps", "CT_PIPELINE_JOB_ID": bad})); err == nil {
			t.Errorf("job ID %q accepted", bad)
		}
	}
}

func TestGCPHostingDatabaseAndStarter(t *testing.T) {
	if h, err := LoadHosting(env(map[string]string{"CT_CLOUD": "gcp", "CT_CELL_DEDICATED": "true"}), EnvProd); err != nil || h.Cloud != CloudGCP {
		t.Fatalf("gcp = %+v, %v", h, err)
	}
	for name, vars := range map[string]map[string]string{
		"pooled":     {"CT_CLOUD": "gcp"},
		"federation": {"CT_CLOUD": "gcp", "CT_CELL_DEDICATED": "true", "CT_FEDERATION_ENABLED": "true"},
		"ai":         {"CT_CLOUD": "gcp", "CT_CELL_DEDICATED": "true", "CT_AI_ENABLED": "true"},
	} {
		if _, err := LoadHosting(env(vars), EnvProd); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	d, err := LoadDatabase(env(map[string]string{
		"CT_MIGRATION_DATABASE_URL":  "postgres://ct-a-prod-migrate%40contoso-costs.iam@10.1.0.3:5432/ct?sslmode=require",
		"CT_MIGRATION_DATABASE_AUTH": "cloudsql_iam", "CT_MIGRATION_DATABASE_ROLE": "ct_owner",
	}), "CT_MIGRATION_DATABASE")
	if err != nil || d.Auth != "cloudsql_iam" || d.Role != "ct_owner" {
		t.Fatalf("cloudsql_iam = %+v, %v", d, err)
	}
	for name, extra := range map[string]map[string]string{
		"password": {"CT_DATABASE_AUTH": "cloudsql_iam", "CT_DATABASE_PASSWORD": "x"},
		"bad role": {"CT_DATABASE_ROLE": "postgres; drop"},
	} {
		vars := map[string]string{"CT_DATABASE_URL": "postgres://u@h/ct?sslmode=require"}
		for k, v := range extra {
			vars[k] = v
		}
		if _, err := LoadDatabase(env(vars), "CT_DATABASE"); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	const job = "projects/contoso-costs/locations/asia-southeast1/jobs/ct-a-prod-ingest"
	w, err := LoadWorker(env(map[string]string{"CT_PIPELINE_STARTER": "cloudrun", "CT_PIPELINE_JOB_ID": job, "CT_AUDIT_ARCHIVE_URI": "gs://ct-a-prod-audit"}))
	if err != nil || w.PipelineJobID != job {
		t.Fatalf("cloudrun = %+v, %v", w, err)
	}
	for _, bad := range []string{"", testJobID, job + "/../x", "projects/x/locations/asia-southeast1/jobs/j"} {
		if _, err := LoadWorker(env(map[string]string{"CT_PIPELINE_STARTER": "cloudrun", "CT_PIPELINE_JOB_ID": bad})); err == nil {
			t.Errorf("job %q accepted", bad)
		}
	}
	if _, err := LoadIngest(env(map[string]string{"CT_LAKE_URI": "gs://ct-a-prod-lake"}), EnvProd); err != nil {
		t.Errorf("gs:// lake: %v", err)
	}
}
func TestRemediationModeByHosting(t *testing.T) {
	if m, err := LoadRemediation(env(nil), CloudAzure); err != nil || m.Mode != RemediationOff {
		t.Fatalf("default = %+v, %v; want off", m, err)
	}
	for _, cloud := range []Cloud{CloudAWS, CloudAzure, CloudGCP} {
		if m, err := LoadRemediation(env(map[string]string{"CT_REMEDIATION_MODE": "assisted"}), cloud); err != nil || m.Mode != RemediationAssisted {
			t.Errorf("assisted on %s = %+v, %v", cloud, m, err)
		}
	}
	if m, err := LoadRemediation(env(map[string]string{"CT_REMEDIATION_MODE": "managed"}), CloudAWS); err != nil || m.Mode != RemediationManaged {
		t.Errorf("managed on aws = %+v, %v", m, err)
	}
	// A cell with one identity must not also start customer automation.
	for _, cloud := range []Cloud{CloudAzure, CloudGCP} {
		if _, err := LoadRemediation(env(map[string]string{"CT_REMEDIATION_MODE": "managed"}), cloud); err == nil || !strings.Contains(err.Error(), "CT_REMEDIATION_MODE") {
			t.Errorf("managed on %s: err = %v; want a refusal", cloud, err)
		}
	}
	if _, err := LoadRemediation(env(map[string]string{"CT_REMEDIATION_MODE": "auto"}), CloudAWS); err == nil {
		t.Error("an unknown mode must be refused")
	}
}
