//go:build integration

package pipeline_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/hungxqt/cost-telemetry/internal/blob"
	"github.com/hungxqt/cost-telemetry/internal/cost"
	"github.com/hungxqt/cost-telemetry/internal/db"
	"github.com/hungxqt/cost-telemetry/internal/db/dbgen"
	"github.com/hungxqt/cost-telemetry/internal/db/dbtest"
	"github.com/hungxqt/cost-telemetry/internal/devdata"
	"github.com/hungxqt/cost-telemetry/internal/lake"
	"github.com/hungxqt/cost-telemetry/internal/pipeline"
	"github.com/hungxqt/cost-telemetry/internal/platform/money"
	"github.com/hungxqt/cost-telemetry/internal/provider"
	awsprov "github.com/hungxqt/cost-telemetry/internal/provider/aws"
	"github.com/hungxqt/cost-telemetry/internal/semantic"
	"github.com/hungxqt/cost-telemetry/internal/sources"
	"github.com/hungxqt/cost-telemetry/internal/transform"
)

// TestPipelineEndToEnd runs collect, transform, mart and reconcile against a
// real PostgreSQL and DuckDB. It needs CGO, so it is skipped elsewhere.
func TestPipelineEndToEnd(t *testing.T) {
	if !transform.Available {
		t.Skip("DuckDB is not available without CGO")
	}
	ctx := context.Background()
	e := dbtest.New(t)
	tenant := e.Tenant(t, "tenant-a")
	work := t.TempDir()
	exportDir := filepath.Join(work, "exports", "sample-cur")
	now := time.Date(2026, 12, 10, 6, 0, 0, 0, time.UTC)
	gen := func(seed uint64) []devdata.PeriodSummary {
		s, err := devdata.WriteExport(devdata.ExportOptions{
			Dir: exportDir, URI: "file://" + filepath.ToSlash(exportDir), Months: 3, Until: now.Truncate(24 * time.Hour),
			Accounts: 3, ResourcesPerAccount: 10, Seed: seed, RowsPerFile: 1500,
		})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	gen(1)

	err := db.InTenant(ctx, e.App, tenant, func(q *dbgen.Queries) error {
		ext := sources.NewExternalID()
		if _, err := q.CreateDataSource(ctx, dbgen.CreateDataSourceParams{
			SourceID: "sample", Kind: "aws_cur2", Provider: "aws", DisplayName: "Sample", ExportUri: "file://" + filepath.ToSlash(exportDir),
			ExternalID: &ext,
		}); err != nil {
			return err
		}
		_, err := q.UpsertTenantSetting(ctx, dbgen.UpsertTenantSettingParams{Key: pipeline.TagKeysSetting, Value: json.RawMessage(`["user_project"]`)})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	engine, err := transform.Open(transform.Options{WorkDir: filepath.Join(work, "work"), MemoryLimit: "512MB"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = engine.Close() }()
	lakeRoot, err := blob.NewFS(filepath.Join(work, "lake"))
	if err != nil {
		t.Fatal(err)
	}
	p := &pipeline.Pipeline{
		Pool: e.App, Lake: lakeRoot, Adapters: map[provider.Kind]pipeline.Adapter{provider.KindAWSCUR2: awsprov.Adapter{AllowFileSources: true}}, Transformer: engine,
		WorkDir: filepath.Join(work, "work"), Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Now: func() time.Time { return now },
	}

	run := func(id string) pipeline.State {
		t.Helper()
		if err := p.Run(ctx, tenant, id, "cli"); err != nil {
			t.Fatalf("run %s: %v", id, err)
		}
		var st pipeline.State
		if err := db.InTenant(ctx, e.App, tenant, func(q *dbgen.Queries) error {
			r, err := q.GetIngestRun(ctx, id)
			if err != nil {
				return err
			}
			if r.Status != "succeeded" || r.Step != "done" {
				t.Errorf("run %s: status %s step %s", id, r.Status, r.Step)
			}
			return json.Unmarshal(r.State, &st)
		}); err != nil {
			t.Fatal(err)
		}
		return st
	}

	st := run("run-1")
	if got := len(st.Sources[0].Periods); got != 3 {
		t.Fatalf("first run changed %d periods, want 3", got)
	}
	svc := &cost.Service{Pool: e.App}
	total := func() string {
		r, err := svc.Query(ctx, tenant, semantic.Query{Start: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC),
			End: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC), Granularity: semantic.Month})
		if err != nil {
			t.Fatal(err)
		}
		return r.Totals["USD"].String()
	}
	first := total()
	if first == "0" {
		t.Fatal("mart is empty after the first run")
	}

	// Nothing changed: the second run loads nothing and the mart is unchanged.
	st = run("run-2")
	if got := len(st.Sources[0].Periods); got != 0 {
		t.Errorf("unchanged export: %d periods reprocessed", got)
	}
	if total() != first {
		t.Error("mart changed although the export did not")
	}

	// A new delivery changes every period's execution ID; the lake keeps one
	// file per partition and the manifest points at the latest run.
	gen(2)
	st = run("run-3")
	if got := len(st.Sources[0].Periods); got != 3 {
		t.Errorf("new delivery: %d periods reprocessed, want 3", got)
	}
	lk, _ := lake.ForTenant(lakeRoot, tenant)
	m, err := lk.Current(ctx)
	if err != nil || m.RunID != "run-3" || len(m.Files) != 6 {
		t.Fatalf("manifest after run-3: %+v, %v", m, err)
	}
	ov, err := svc.Overview(ctx, tenant, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), "billed_cost", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if ov.Currency != "USD" || ov.MonthToDate.IsZero() || len(ov.Daily) != 9 || len(ov.TopServices) == 0 {
		t.Errorf("overview: currency %s, MTD %s, %d days, %d services", ov.Currency, ov.MonthToDate, len(ov.Daily), len(ov.TopServices))
	}
	if ov.Freshness.LastRunStatus != "succeeded" || ov.Freshness.DataThroughDate != "2026-12-09" {
		t.Errorf("freshness = %+v", ov.Freshness)
	}
	vals, err := svc.DimensionValues(ctx, tenant, "tag:user_project", time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC), time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC), 100)
	if err != nil || len(vals) < 2 {
		t.Errorf("tag values = %v, %v", vals, err)
	}

	// Coverage of the sample: compute usage is always eligible; whatever is
	// covered stays within what was eligible, and some usage is covered.
	cov, err := svc.CommitmentCoverage(ctx, tenant, time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	var covered money.Decimal
	seen := map[string]bool{}
	for _, s := range cov.Scopes {
		seen[s.Scope] = true
		if s.Coverage == nil || s.Coverage.Sign() < 0 || s.Coverage.Cmp(money.FromInt(1)) > 0 || s.EligibleListCost.Sign() <= 0 {
			t.Errorf("%s coverage = %+v", s.Scope, s)
		}
		if s.CoveredListCost.Cmp(s.EligibleListCost) > 0 {
			t.Errorf("%s: covered %s exceeds eligible %s", s.Scope, s.CoveredListCost, s.EligibleListCost)
		}
		covered = covered.Add(s.CoveredListCost)
	}
	if !seen[cost.ScopeCompute] || covered.Sign() <= 0 {
		t.Errorf("coverage of the sample = %+v", cov)
	}

	// Another tenant sees none of it.
	other := e.Tenant(t, "tenant-b")
	r, err := svc.Query(ctx, other, semantic.Query{Start: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC), End: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)})
	if err != nil || len(r.Series) != 0 {
		t.Errorf("tenant B sees tenant A's costs: %d series, %v", len(r.Series), err)
	}
}
