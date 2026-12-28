package governance

import (
	"errors"
	"testing"
	"time"

	"github.com/hungxqt/cost-telemetry/internal/db/dbgen"
	"github.com/hungxqt/cost-telemetry/internal/provider"
)

func source(p provider.Name) provider.Source {
	s := provider.Source{Row: dbgen.CtDataSource{SourceID: "s1", Provider: string(p)}}
	switch p {
	case provider.AWS:
		s.Row.Kind = string(provider.KindAWSCUR2)
	case provider.Azure:
		s.Row.Kind = string(provider.KindAzureFOCUS)
		s.Azure = &dbgen.CtDataSourceAzure{}
	case provider.GCP:
		s.Row.Kind = string(provider.KindGCPFOCUS)
		s.GCP = &dbgen.CtDataSourceGcp{Location: "US"}
	}
	return s
}

func blocked(t *testing.T, err error, code string) {
	t.Helper()
	var pe *provider.Error
	if !errors.As(err, &pe) || pe.Status != provider.StatusPolicyBlocked || pe.Code != code {
		t.Fatalf("got %v, want policy_blocked/%s", err, code)
	}
}

func TestDefaultPolicyAllowsOnlyAWS(t *testing.T) {
	p := Default()
	if err := Decide(p, "ap-southeast-1", source(provider.AWS)); err != nil {
		t.Fatalf("AWS: %v", err)
	}
	// Copying cost data out of Azure or Google Cloud needs the tenant's consent.
	blocked(t, Decide(p, "ap-southeast-1", source(provider.Azure)), "transfer_not_allowed")
	blocked(t, Decide(p, "ap-southeast-1", source(provider.GCP)), "transfer_not_allowed")

	p.AllowedProviders = []string{"aws", "azure", "gcp"}
	for _, n := range []provider.Name{provider.AWS, provider.Azure, provider.GCP} {
		if err := Decide(p, "ap-southeast-1", source(n)); err != nil {
			t.Fatalf("%s allowed: %v", n, err)
		}
	}
}

func TestResidency(t *testing.T) {
	p := Default()
	p.AllowedProviders = []string{"aws", "azure", "gcp"}
	p.ProcessingRegions = []string{"eu-west-1"}
	blocked(t, Decide(p, "ap-southeast-1", source(provider.AWS)), "processing_region_not_allowed")
	blocked(t, Decide(p, "", source(provider.AWS)), "processing_region_unknown")
	if err := Decide(p, "EU-WEST-1", source(provider.AWS)); err != nil {
		t.Fatalf("allowed region: %v", err)
	}

	p.ProcessingRegions = nil
	p.SourceLocations = []string{"eu", "westeurope"}
	// A source without a declared location is denied when locations are restricted.
	blocked(t, Decide(p, "", source(provider.Azure)), "source_location_unknown")
	az := source(provider.Azure)
	region := "westeurope"
	az.Azure.StorageRegion = &region
	if err := Decide(p, "", az); err != nil {
		t.Fatalf("declared Azure region: %v", err)
	}
	blocked(t, Decide(p, "", source(provider.GCP)), "source_location_not_allowed") // dataset in US
	gcp := source(provider.GCP)
	gcp.GCP.Location = "EU"
	if err := Decide(p, "", gcp); err != nil {
		t.Fatalf("EU dataset: %v", err)
	}
}

func TestInputValidation(t *testing.T) {
	ok := Input{AllowedProviders: []string{" Azure ", "aws", "aws"}, SourceLocations: []string{"EU"}, ProcessingRegions: []string{"eu-west-1"},
		RawRetentionDays: 400, AggregateRetentionMonths: 37, Reason: "finance approved the transfer"}
	got, err := ok.Validate()
	if err != nil {
		t.Fatal(err)
	}
	if len(got.AllowedProviders) != 2 || got.AllowedProviders[0] != "aws" || got.AllowedProviders[1] != "azure" || got.SourceLocations[0] != "eu" {
		t.Fatalf("not normalised: %+v", got)
	}
	bad := map[string]func(*Input){
		"unknown provider":  func(i *Input) { i.AllowedProviders = []string{"oracle"} },
		"bad region":        func(i *Input) { i.ProcessingRegions = []string{"europe"} },
		"bad location":      func(i *Input) { i.SourceLocations = []string{"eu west"} },
		"raw too short":     func(i *Input) { i.RawRetentionDays = 7 },
		"below look-back":   func(i *Input) { i.AggregateRetentionMonths = 12 },
		"no reason":         func(i *Input) { i.Reason = " " },
		"negative version":  func(i *Input) { i.ExpectedVersion = -1 },
		"too many location": func(i *Input) { i.SourceLocations = make51() },
	}
	for name, mutate := range bad {
		in := ok
		mutate(&in)
		if _, err := in.Validate(); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

func make51() []string {
	out := make([]string, 51)
	for i := range out {
		out[i] = "loc-" + string(rune('a'+i%26)) + string(rune('a'+i/26))
	}
	return out
}

func TestCutoffs(t *testing.T) {
	p := Default()
	raw, agg := Cutoffs(p, time.Date(2027, 3, 15, 10, 0, 0, 0, time.UTC))
	if raw.Format(time.DateOnly) != "2026-02-08" {
		t.Errorf("raw cutoff %s", raw.Format(time.DateOnly))
	}
	// 37 months before March 2027: February 2024 is the first period kept.
	if agg.Format(time.DateOnly) != "2024-02-01" {
		t.Errorf("aggregate cutoff %s", agg.Format(time.DateOnly))
	}
}

func TestPeriodOf(t *testing.T) {
	for key, want := range map[string]string{
		"bronze/aws/cur2/billing_period=2025-01/d1/part-0.parquet":                      "2025-01",
		"gold/runs/r1/focus_cost/source=aws/billing_period=2024-12/part-0.parquet":      "2024-12",
		"gold/runs/r1/manifest.json":                                                    "",
		"bronze/aws/cur2/billing_period=2025-13x/d1/part-0.parquet":                     "",
		"bronze/billing_period=2025-02/x/billing_period=2025-03/part-0.parquet":         "2025-02",
		"bronze/azure/azure-focus/billing_period=2026-07/run-1/part_0_0001.csv.gz":      "2026-07",
		"bronze/gcp/gcp-focus/billing_period=2026-07/export-1/rows-000001.jsonl.gz":     "2026-07",
		"gold/runs/run-x-retention/mart_cost_daily/source=s/billing_period=2027-01/m.p": "2027-01",
	} {
		p, ok := periodOf(key)
		got := ""
		if ok {
			got = p.Format("2006-01")
		}
		if got != want {
			t.Errorf("%s: got %q, want %q", key, got, want)
		}
	}
}
