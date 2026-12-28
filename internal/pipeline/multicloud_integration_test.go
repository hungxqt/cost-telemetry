//go:build integration

package pipeline_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hungxqt/cost-telemetry/internal/blob"
	"github.com/hungxqt/cost-telemetry/internal/cost"
	"github.com/hungxqt/cost-telemetry/internal/db"
	"github.com/hungxqt/cost-telemetry/internal/db/dbgen"
	"github.com/hungxqt/cost-telemetry/internal/db/dbtest"
	"github.com/hungxqt/cost-telemetry/internal/devdata"
	"github.com/hungxqt/cost-telemetry/internal/governance"
	"github.com/hungxqt/cost-telemetry/internal/pipeline"
	"github.com/hungxqt/cost-telemetry/internal/platform/money"
	"github.com/hungxqt/cost-telemetry/internal/provider"
	awsprov "github.com/hungxqt/cost-telemetry/internal/provider/aws"
	"github.com/hungxqt/cost-telemetry/internal/provider/azure"
	"github.com/hungxqt/cost-telemetry/internal/provider/gcp"
	"github.com/hungxqt/cost-telemetry/internal/semantic"
	"github.com/hungxqt/cost-telemetry/internal/sources"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
	"github.com/hungxqt/cost-telemetry/internal/transform"
)

type mcEnv struct {
	t      *testing.T
	e      dbtest.Env
	tenant tenancy.ID
	p      *pipeline.Pipeline
	svc    *sources.Service
	cost   *cost.Service
	dir    string
	now    time.Time
}

func newMC(t *testing.T) *mcEnv {
	t.Helper()
	if !transform.Available {
		t.Skip("DuckDB is not available without CGO")
	}
	e := dbtest.New(t)
	work := t.TempDir()
	engine, err := transform.Open(transform.Options{WorkDir: filepath.Join(work, "work"), MemoryLimit: "512MB"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = engine.Close() })
	lakeRoot, err := blob.NewFS(filepath.Join(work, "lake"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 10, 6, 0, 0, 0, time.UTC)
	m := &mcEnv{t: t, e: e, tenant: e.Tenant(t, "tenant-mc"), dir: filepath.Join(work, "exports"), now: now}
	m.p = &pipeline.Pipeline{
		Pool: e.App, Lake: lakeRoot, Transformer: engine, WorkDir: filepath.Join(work, "work"),
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: func() time.Time { return now }, LookbackMonths: 3,
		Adapters: map[provider.Kind]pipeline.Adapter{
			provider.KindAWSCUR2:    awsprov.Adapter{AllowFileSources: true},
			provider.KindAzureFOCUS: azure.Adapter{AllowFileSources: true},
			provider.KindGCPFOCUS:   gcp.Adapter{AllowFileSources: true},
		},
	}
	m.svc = &sources.Service{Pool: e.App, AllowFileSources: true}
	m.cost = &cost.Service{Pool: e.App}
	return m
}

var subs = []devdata.FOCUSSubAccount{
	{ID: "00000000-0000-4000-8000-00000000a001", Name: "demo-sub-web"},
	{ID: "00000000-0000-4000-8000-00000000a002", Name: "demo-sub-data"},
}

func (m *mcEnv) azure(id, export string, subAccounts []devdata.FOCUSSubAccount, opt func(*devdata.FOCUSOptions)) []devdata.FOCUSSummary {
	m.t.Helper()
	o := devdata.FOCUSOptions{Dir: filepath.Join(m.dir, "azure"), RootPath: "focus", ExportName: export, Months: 3,
		Until: m.now.Truncate(24 * time.Hour), BillingAccountID: "demo-ba:demo-bp", Currency: "EUR", SubAccounts: subAccounts,
		Seed: 7, Corrections: true}
	if opt != nil {
		opt(&o)
	}
	sum, err := devdata.WriteAzureFOCUS(o)
	if err != nil {
		m.t.Fatal(err)
	}
	if id != "" {
		scope, typ := "/providers/Microsoft.Billing/billingAccounts/demo-ba/billingProfiles/demo-bp", "billing_profile"
		if len(o.OnlySubAccounts) == 1 {
			scope, typ = "/subscriptions/"+subAccounts[0].ID, "subscription"
		}
		if _, err := m.svc.Create(context.Background(), m.tenant, sources.Actor{Type: "operator", ID: "test"}, sources.CreateInput{
			ID: id, Kind: "azure_focus", Azure: &sources.AzureInput{EntraTenantID: "00000000-0000-4000-8000-000000000001",
				ClientID: "00000000-0000-4000-8000-000000000002", StorageAccount: "demoacct" + export[len(export)-1:], Container: "costs",
				RootPath: "focus", ExportName: export, BillingScope: scope, ScopeType: typ, LocalDir: filepath.ToSlash(o.Dir)}}); err != nil {
			m.t.Fatal(err)
		}
	}
	return sum
}

func (m *mcEnv) gcp(id string) []devdata.FOCUSSummary {
	m.t.Helper()
	dir := filepath.Join(m.dir, "gcp")
	sum, err := devdata.WriteGCPFOCUS(devdata.FOCUSOptions{Dir: dir, Months: 3, Until: m.now.Truncate(24 * time.Hour),
		BillingAccountID: "0D3E00-000000-00A001", Currency: "USD", Seed: 11, Corrections: true,
		SubAccounts: []devdata.FOCUSSubAccount{{ID: "demo-shop-prod", Name: "demo-shop-prod"}}})
	if err != nil {
		m.t.Fatal(err)
	}
	if _, err := m.svc.Create(context.Background(), m.tenant, sources.Actor{Type: "operator", ID: "test"}, sources.CreateInput{
		ID: id, Kind: "gcp_focus", GCP: &sources.GCPInput{BillingAccountID: "0D3E00-000000-00A001", ProjectID: "demo-billing-project",
			DatasetID: "focus", TableID: "focus_table", JobProjectID: "demo-billing-project", Location: "US",
			WIFProvider: "//iam.googleapis.com/projects/000000000000/locations/global/workloadIdentityPools/demo-pool/providers/demo-aws",
			LocalDir:    filepath.ToSlash(dir)}}); err != nil {
		m.t.Fatal(err)
	}
	return sum
}

func (m *mcEnv) run(id string) (dbgen.CtIngestRun, pipeline.State) {
	m.t.Helper()
	if err := m.p.Run(context.Background(), m.tenant, id, "cli"); err != nil {
		m.t.Fatalf("run %s: %v", id, err)
	}
	var r dbgen.CtIngestRun
	var st pipeline.State
	if err := db.InTenant(context.Background(), m.e.App, m.tenant, func(q *dbgen.Queries) error {
		var err error
		if r, err = q.GetIngestRun(context.Background(), id); err != nil {
			return err
		}
		return json.Unmarshal(r.State, &st)
	}); err != nil {
		m.t.Fatal(err)
	}
	return r, st
}

// martTotals returns billed cost by provider and currency from the mart.
func (m *mcEnv) martTotals() map[string]money.Decimal {
	m.t.Helper()
	r, err := m.cost.Query(context.Background(), m.tenant, semantic.Query{Start: time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC),
		End: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC), Granularity: semantic.Total, GroupBy: []string{"provider"}})
	if err != nil {
		m.t.Fatal(err)
	}
	out := map[string]money.Decimal{}
	for _, s := range r.Series {
		out[s.Key[0]+"|"+s.Currency] = out[s.Key[0]+"|"+s.Currency].Add(s.Total)
	}
	return out
}

func sumBilled(s []devdata.FOCUSSummary) money.Decimal {
	var total money.Decimal
	for _, p := range s {
		total = total.Add(p.BilledCost)
	}
	return total
}

func TestMultiCloudPipelineIsExactAndIdempotent(t *testing.T) {
	m := newMC(t)
	az := m.azure("azure-bp", "focus-a", subs, nil)
	gc := m.gcp("gcp-ba")

	run, st := m.run("mc-1")
	if run.Status != "succeeded" {
		t.Fatalf("run status %s, warnings %v", run.Status, st.Warnings)
	}
	got := m.martTotals()
	if !got["azure|EUR"].Equal(sumBilled(az)) {
		t.Errorf("Azure billed cost: mart %s, export %s", got["azure|EUR"], sumBilled(az))
	}
	if !got["gcp|USD"].Equal(sumBilled(gc)) {
		t.Errorf("GCP billed cost: mart %s, export %s", got["gcp|USD"], sumBilled(gc))
	}
	if _, mixed := got["azure|USD"]; mixed {
		t.Error("Azure rows carry another currency")
	}

	// The collector picks the latest complete run of each period, not the older one.
	snaps, err := m.svc.Snapshots(context.Background(), m.tenant, "azure-bp", 10)
	if err != nil || len(snaps) != 3 {
		t.Fatalf("snapshots = %d, %v", len(snaps), err)
	}
	for _, s := range snaps {
		if s.Status != "published" || s.SchemaVersion != provider.SchemaAzureFOCUS10r2 || s.NormalizationVersion == "" {
			t.Errorf("snapshot %+v", s)
		}
		want := ""
		for _, p := range az {
			if p.Period == s.BillingPeriod {
				want = p.Delivery
			}
		}
		if s.DeliveryID != want {
			t.Errorf("period %s: delivery %s, want the latest run %s", s.BillingPeriod, s.DeliveryID, want)
		}
		for _, c := range s.Checks {
			if c.Status == "fail" {
				t.Errorf("period %s: check %s failed: %s", s.BillingPeriod, c.Name, c.Detail)
			}
		}
	}

	// Nothing changed: no period is reprocessed and the mart is identical.
	_, st = m.run("mc-2")
	for _, s := range st.Sources {
		if len(s.Periods) != 0 {
			t.Errorf("source %s reprocessed %d periods", s.SourceID, len(s.Periods))
		}
	}
	// A forced reload of the same delivery yields the same result.
	if _, err := m.svc.RequestReload(context.Background(), m.tenant, sources.Actor{Type: "operator", ID: "test"}, "azure-bp", nil, "test reload"); err != nil {
		t.Fatal(err)
	}
	_, st = m.run("mc-3")
	if n := len(st.Sources[0].Periods); n != 3 {
		t.Errorf("reload reprocessed %d periods, want 3", n)
	}
	again := m.martTotals()
	for k, v := range got {
		if !again[k].Equal(v) {
			t.Errorf("%s changed after reloading the same snapshot: %s -> %s", k, v, again[k])
		}
	}

	// The provider of a mart row always matches its source.
	// The superuser bypasses row level security, so this sees every tenant.
	admin := dbtest.Open(t, m.e.AdminURL)
	var mismatched int
	if err := admin.QueryRow(context.Background(), `SELECT count(*) FROM ct.mart_cost_daily m
JOIN ct.data_sources s ON s.tenant_id = m.tenant_id AND s.source_id = m.source_id WHERE s.provider <> m.provider`).Scan(&mismatched); err != nil {
		t.Fatal(err)
	}
	if mismatched != 0 {
		t.Errorf("%d mart rows have another provider than their source", mismatched)
	}

	// Lineage: every mart row of the range traces to a published snapshot.
	lin, err := m.svc.Lineage(context.Background(), m.tenant, time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC), time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC))
	if err != nil || len(lin) == 0 {
		t.Fatalf("lineage = %v, %v", lin, err)
	}
	for _, l := range lin {
		if l.SnapshotID == "" || l.DeliveryID == "" || l.NormalizationVersion == "" {
			t.Errorf("lineage without snapshot: %+v", l)
		}
	}

	// Another tenant sees nothing.
	other := m.e.Tenant(t, "tenant-other")
	r, err := m.cost.Query(context.Background(), other, semantic.Query{Start: time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC), End: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)})
	if err != nil || len(r.Series) != 0 {
		t.Errorf("another tenant sees %d series, %v", len(r.Series), err)
	}
	list, err := m.svc.List(context.Background(), other)
	if err != nil || len(list) != 0 {
		t.Errorf("another tenant sees %d sources, %v", len(list), err)
	}
}

func TestOverlappingSourcesAreNeverCountedTwice(t *testing.T) {
	m := newMC(t)
	bp := m.azure("azure-bp", "focus-a", subs, nil)
	m.run("ov-1")
	before := m.martTotals()
	if !before["azure|EUR"].Equal(sumBilled(bp)) {
		t.Fatalf("billing profile export: %s, want %s", before["azure|EUR"], sumBilled(bp))
	}

	// A subscription export of the same billing profile holds the same costs
	// for one subscription: its cells conflict and are not loaded.
	m.azure("azure-sub", "focus-b", subs[:1], func(o *devdata.FOCUSOptions) {
		o.SubAccounts, o.OnlySubAccounts = subs, []string{subs[0].ID}
	})
	run, st := m.run("ov-2")
	if run.Status != "succeeded" {
		t.Fatalf("status %s: %v", run.Status, st.Warnings)
	}
	after := m.martTotals()
	if !after["azure|EUR"].Equal(before["azure|EUR"]) {
		t.Errorf("overlapping export changed the total: %s -> %s", before["azure|EUR"], after["azure|EUR"])
	}
	conflicts, err := m.svc.Conflicts(context.Background(), m.tenant)
	if err != nil || len(conflicts) == 0 {
		t.Fatalf("conflicts = %v, %v", conflicts, err)
	}
	for _, c := range conflicts {
		if c.SourceID != "azure-sub" || c.OwnerSourceID != "azure-bp" || c.SubAccountID != subs[0].ID {
			t.Errorf("conflict %+v", c)
		}
	}
	src, err := m.svc.Get(context.Background(), m.tenant, "azure-sub")
	if err != nil || src.Health.Status != string(provider.StatusOverlap) {
		t.Errorf("health of the overlapping source = %+v, %v", src.Health, err)
	}

	// Making the subscription export authoritative for its subscription moves
	// the cell; the total still counts each cost once.
	billing := conflicts[0].BillingAccountID
	admin := dbtest.Open(t, m.e.AdminURL)
	if err := m.svc.SetAuthority(context.Background(), m.tenant, sources.Actor{Type: "operator", ID: "test"}, sources.AuthorityRule{
		Provider: "azure", BillingAccountID: billing, SubAccountID: subs[0].ID, SourceID: "azure-sub", Reason: "subscription export is reviewed by finance",
	}); err != nil {
		t.Fatal(err)
	}
	m.run("ov-3")
	ruled := m.martTotals()
	if !ruled["azure|EUR"].Equal(before["azure|EUR"]) {
		t.Errorf("after the authority rule: %s, want %s", ruled["azure|EUR"], before["azure|EUR"])
	}
	var owners int
	if err := admin.QueryRow(context.Background(), `SELECT count(DISTINCT source_id) FROM ct.mart_cost_daily
WHERE sub_account_id = $1`, subs[0].ID).Scan(&owners); err != nil {
		t.Fatal(err)
	}
	if owners != 1 {
		t.Errorf("subscription %s is in the mart from %d sources", subs[0].ID, owners)
	}
}

func TestFailedSourceKeepsPublishedDataAndOthersContinue(t *testing.T) {
	m := newMC(t)
	az := m.azure("azure-bp", "focus-a", subs, nil)
	gc := m.gcp("gcp-ba")
	m.run("f-1")
	before := m.martTotals()

	// The Azure export switches to a dataset version without a normalizer,
	// and a new GCP delivery arrives: Azure is rejected, GCP goes on.
	m.azure("", "focus-a", subs, func(o *devdata.FOCUSOptions) { o.Schema = "9.9"; o.Seed = 8; o.Revision = 1 })
	run, st := m.run("f-2")
	if run.Status != "partial" {
		t.Fatalf("status %s, want partial: %v", run.Status, st.Warnings)
	}
	after := m.martTotals()
	if !after["azure|EUR"].Equal(before["azure|EUR"]) || !after["azure|EUR"].Equal(sumBilled(az)) {
		t.Errorf("Azure data changed after a rejected delivery: %s -> %s", before["azure|EUR"], after["azure|EUR"])
	}
	if !after["gcp|USD"].Equal(sumBilled(gc)) {
		t.Errorf("GCP total %s, want %s", after["gcp|USD"], sumBilled(gc))
	}
	src, err := m.svc.Get(context.Background(), m.tenant, "azure-bp")
	if err != nil || src.Health.Status != string(provider.StatusSchema) {
		t.Errorf("health = %+v, %v", src.Health, err)
	}

	// An incomplete run (a manifest whose file is missing) is not collected.
	m.azure("", "focus-a", subs, func(o *devdata.FOCUSOptions) { o.IncompleteLast = true; o.Seed = 9; o.Revision = 2 })
	_, st = m.run("f-3")
	for _, s := range st.Sources {
		for _, p := range s.Periods {
			if s.SourceID == "azure-bp" && p.Period == "2026-12" && p.Failure == nil {
				t.Errorf("incomplete December run was loaded: %+v", p)
			}
		}
	}
	if err := os.RemoveAll(m.dir); err != nil {
		t.Fatal(err)
	}
	// The export disappears: the source fails, the data stays.
	run, _ = m.run("f-4")
	if run.Status != "partial" && run.Status != "failed" {
		t.Errorf("status %s after the exports disappeared", run.Status)
	}
	if last := m.martTotals(); !last["gcp|USD"].Equal(after["gcp|USD"]) {
		t.Errorf("published GCP data changed after a failed read")
	}
}

func TestDataPolicyBlocksCrossCloudTransferUntilAllowed(t *testing.T) {
	m := newMC(t)
	ctx := context.Background()
	enforcer := &governance.Enforcer{Pool: m.e.App, Region: "ap-southeast-1"}
	m.p.Policy = enforcer
	m.p.Retention = &governance.Retainer{Pool: m.e.App, Lake: m.p.Lake, Now: m.p.Now}
	az := m.azure("azure-bp", "focus-a", subs, nil)
	gc := m.gcp("gcp-ba")

	// Without the tenant's consent nothing leaves Azure or Google Cloud.
	run, st := m.run("p-1")
	if run.Status != "partial" && run.Status != "failed" {
		t.Fatalf("status %s: %v", run.Status, st.Warnings)
	}
	if len(m.martTotals()) != 0 {
		t.Fatalf("blocked sources were loaded: %v", m.martTotals())
	}
	for _, id := range []string{"azure-bp", "gcp-ba"} {
		src, err := m.svc.Get(ctx, m.tenant, id)
		if err != nil || src.Health.Status != string(provider.StatusPolicyBlocked) {
			t.Errorf("%s health = %+v, %v", id, src.Health, err)
		}
	}
	var snapshots int
	if err := db.InTenant(ctx, m.e.App, m.tenant, func(q *dbgen.Queries) error {
		list, err := q.ListSnapshots(ctx, dbgen.ListSnapshotsParams{SourceID: "azure-bp", MaxRows: 100})
		snapshots = len(list)
		return err
	}); err != nil || snapshots != 0 {
		t.Fatalf("a blocked source was copied: %d snapshots, %v", snapshots, err)
	}

	gov := &governance.Service{Pool: m.e.App}
	if _, err := gov.Set(ctx, m.tenant, governance.Actor{Type: "operator", ID: "test"}, governance.Input{
		AllowedProviders: []string{"aws", "azure", "gcp"}, RawRetentionDays: 400, AggregateRetentionMonths: 37,
		AIProcessing: true, Reason: "finance approved the transfer"}); err != nil {
		t.Fatal(err)
	}
	run, st = m.run("p-2")
	if run.Status != "succeeded" {
		t.Fatalf("status %s after consent: %v", run.Status, st.Warnings)
	}
	totals := m.martTotals()
	if !totals["azure|EUR"].Equal(sumBilled(az)) || !totals["gcp|USD"].Equal(sumBilled(gc)) {
		t.Fatalf("totals after consent %v", totals)
	}
	// The analyze step ran the retention pass; nothing is old enough to go.
	st2, err := gov.Get(ctx, m.tenant)
	if err != nil || st2.Retention == nil || st2.Retention.RunID != "p-2" || st2.Retention.MartRowsDeleted != 0 {
		t.Fatalf("retention %+v, %v", st2.Retention, err)
	}
}

func TestAzureCSVExportsMatchParquet(t *testing.T) {
	for _, gz := range []bool{false, true} {
		m := newMC(t)
		sum := m.azure("azure-csv", "focus-c", subs, func(o *devdata.FOCUSOptions) { o.Format = "csv"; o.Gzip = gz })
		run, st := m.run("csv-1")
		if run.Status != "succeeded" {
			t.Fatalf("gzip=%v: status %s: %v", gz, run.Status, st.Warnings)
		}
		if got := m.martTotals()["azure|EUR"]; !got.Equal(sumBilled(sum)) {
			t.Errorf("gzip=%v: CSV total %s, want %s", gz, got, sumBilled(sum))
		}
	}
}
