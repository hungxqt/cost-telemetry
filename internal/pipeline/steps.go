package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/hungxqt/cost-telemetry/internal/blob"
	"github.com/hungxqt/cost-telemetry/internal/cost"
	"github.com/hungxqt/cost-telemetry/internal/cur"
	"github.com/hungxqt/cost-telemetry/internal/db"
	"github.com/hungxqt/cost-telemetry/internal/db/dbgen"
	"github.com/hungxqt/cost-telemetry/internal/lake"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
	"github.com/hungxqt/cost-telemetry/internal/transform"
)

func (p *Pipeline) lookbackStart() time.Time {
	n := p.LookbackMonths
	if n <= 0 {
		n = 13
	}
	now := p.now()
	return time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC).AddDate(0, -(n - 1), 0)
}

// Collect copies the deliveries that changed since the last processed one
// into the bronze lake.
func (p *Pipeline) Collect(ctx context.Context, tenant tenancy.ID, runID string) error {
	return p.step(ctx, tenant, runID, StepCollect, func(ctx context.Context, st *State) error {
		lk, err := lake.ForTenant(p.Lake, tenant)
		if err != nil {
			return err
		}
		var sources []dbgen.CtDataSource
		watermarks := map[string]map[string]string{}
		err = db.InTenant(ctx, p.Pool, tenant, func(q *dbgen.Queries) error {
			var err error
			if sources, err = q.ListEnabledDataSources(ctx); err != nil {
				return err
			}
			for _, s := range sources {
				parts, err := q.ListSourcePartitions(ctx, s.SourceID)
				if err != nil {
					return err
				}
				watermarks[s.SourceID] = map[string]string{}
				for _, pt := range parts {
					watermarks[s.SourceID][cur.FormatPeriod(pt.BillingPeriod)] = pt.ExecutionID
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
		if len(sources) == 0 {
			st.Warnings = append(st.Warnings, "tenant has no enabled data source")
		}
		st.Sources = nil
		from := p.lookbackStart()
		for _, src := range sources {
			ss, err := p.collectSource(ctx, tenant, runID, lk, src, watermarks[src.SourceID], from)
			if err != nil {
				return fmt.Errorf("source %s: %w", src.SourceID, err)
			}
			st.Sources = append(st.Sources, ss)
		}
		return nil
	})
}

func (p *Pipeline) collectSource(ctx context.Context, tenant tenancy.ID, runID string, lk *lake.Lake,
	src dbgen.CtDataSource, marks map[string]string, from time.Time) (SourceState, error) {
	ss := SourceState{SourceID: src.SourceID, Periods: []PeriodState{}}
	store, name, err := p.Sources.Export(ctx, tenant, src)
	if err != nil {
		return ss, err
	}
	export, err := cur.NewExport(store, name)
	if err != nil {
		return ss, err
	}
	periods, err := export.Periods(ctx)
	if err != nil {
		return ss, fmt.Errorf("list billing periods: %w", err)
	}
	tmp := filepath.Join(p.runDir(tenant, runID), "collect")
	defer func() { _ = os.RemoveAll(tmp) }()
	for _, period := range periods {
		if period.Before(from) {
			continue
		}
		m, err := export.Manifest(ctx, period)
		if errors.Is(err, cur.ErrNoManifest) {
			continue // delivery in progress: the manifest comes last
		}
		if err != nil {
			return ss, err
		}
		label := cur.FormatPeriod(period)
		if marks[label] == m.ExecutionID {
			continue
		}
		ps := PeriodState{Period: label, ExecutionID: m.ExecutionID, SourceRows: m.AdditionalInfo.RowCount}
		for _, uri := range m.DataFiles {
			key, err := export.DataFileKey(uri, period)
			if err != nil {
				return ss, err
			}
			local := filepath.Join(tmp, localName(key))
			if _, err := blob.GetFile(ctx, store, key, local); err != nil {
				return ss, fmt.Errorf("download %s: %w", key, err)
			}
			dst := lake.BronzeKey(src.SourceID, label, m.ExecutionID, filepath.Base(key))
			if _, _, err := lk.Upload(ctx, dst, local); err != nil {
				return ss, fmt.Errorf("store %s: %w", dst, err)
			}
			_ = os.Remove(local)
			ps.Bronze = append(ps.Bronze, dst)
		}
		if len(ps.Bronze) == 0 {
			continue // an empty billing period has nothing to load
		}
		ss.Periods = append(ss.Periods, ps)
	}
	return ss, nil
}

func (p *Pipeline) tagKeys(ctx context.Context, tenant tenancy.ID) ([]string, error) {
	var keys []string
	err := db.InTenant(ctx, p.Pool, tenant, func(q *dbgen.Queries) error {
		s, err := q.GetTenantSetting(ctx, TagKeysSetting)
		if db.IsNotFound(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := json.Unmarshal(s.Value, &keys); err != nil {
			return fmt.Errorf("setting %s must be a JSON array of strings: %w", TagKeysSetting, err)
		}
		return nil
	})
	return keys, err
}

// Transform builds the gold files of every changed period with DuckDB and
// publishes a manifest that carries the unchanged periods over.
func (p *Pipeline) Transform(ctx context.Context, tenant tenancy.ID, runID string) error {
	return p.step(ctx, tenant, runID, StepTransform, func(ctx context.Context, st *State) error {
		if st.changedPeriods() == 0 {
			return nil
		}
		if p.Transformer == nil {
			return transform.ErrUnavailable
		}
		lk, err := lake.ForTenant(p.Lake, tenant)
		if err != nil {
			return err
		}
		keys, err := p.tagKeys(ctx, tenant)
		if err != nil {
			return err
		}
		var written []lake.File
		for si := range st.Sources {
			src := &st.Sources[si]
			for pi := range src.Periods {
				ps := &src.Periods[pi]
				files, err := p.transformPeriod(ctx, tenant, runID, lk, src.SourceID, ps, keys)
				if err != nil {
					return fmt.Errorf("source %s period %s: %w", src.SourceID, ps.Period, err)
				}
				written = append(written, files...)
			}
		}
		current, err := lk.Current(ctx)
		if err != nil {
			return err
		}
		if err := lk.Publish(ctx, lake.Next(current, runID, written)); err != nil {
			return err
		}
		st.PublishedRun = runID
		return nil
	})
}

func (p *Pipeline) transformPeriod(ctx context.Context, tenant tenancy.ID, runID string, lk *lake.Lake,
	sourceID string, ps *PeriodState, tagKeys []string) ([]lake.File, error) {
	dir := filepath.Join(p.runDir(tenant, runID), "transform", sourceID, ps.Period)
	defer func() { _ = os.RemoveAll(dir) }()
	var inputs []string
	for _, key := range ps.Bronze {
		local := filepath.Join(dir, "in", localName(key))
		if err := lk.Download(ctx, key, local, ""); err != nil {
			return nil, err
		}
		inputs = append(inputs, local)
	}
	period, err := cur.ParsePeriod(ps.Period)
	if err != nil {
		return nil, err
	}
	res, err := p.Transformer.BuildCURPeriod(ctx, transform.CURInput{
		Files: inputs, BillingPeriod: period, TagKeys: tagKeys, OutDir: filepath.Join(dir, "out"),
	})
	if err != nil {
		return nil, err
	}
	var files []lake.File
	for _, out := range []struct {
		table, path string
		rows        int64
	}{
		{lake.TableFocusCost, res.FocusPath, res.FocusRows},
		{lake.TableMartCostDaily, res.MartPath, res.MartRows},
	} {
		key := lake.GoldKey(runID, out.table, sourceID, ps.Period, "part-00000.parquet")
		n, sum, err := lk.Upload(ctx, key, out.path)
		if err != nil {
			return nil, err
		}
		files = append(files, lake.File{
			Table: out.table, SourceID: sourceID, BillingPeriod: ps.Period, Key: key, Rows: out.rows,
			Bytes: n, SHA256: sum, SourceExecutionID: ps.ExecutionID, RunID: runID,
		})
		if out.table == lake.TableFocusCost {
			ps.FocusKey, ps.FocusSHA, ps.FocusRows = key, sum, out.rows
		} else {
			ps.MartKey, ps.MartSHA, ps.MartRows = key, sum, out.rows
		}
	}
	return files, nil
}

// Mart replaces the changed billing periods in the PostgreSQL mart. Each
// period is one transaction that also advances the source watermark.
func (p *Pipeline) Mart(ctx context.Context, tenant tenancy.ID, runID string) error {
	return p.step(ctx, tenant, runID, StepMart, func(ctx context.Context, st *State) error {
		lk, err := lake.ForTenant(p.Lake, tenant)
		if err != nil {
			return err
		}
		dir := filepath.Join(p.runDir(tenant, runID), "mart")
		defer func() { _ = os.RemoveAll(dir) }()
		for si := range st.Sources {
			src := &st.Sources[si]
			for pi := range src.Periods {
				ps := &src.Periods[pi]
				if ps.MartKey == "" {
					return fmt.Errorf("period %s of source %s has no mart file", ps.Period, src.SourceID)
				}
				local := filepath.Join(dir, localName(ps.MartKey))
				if err := lk.Download(ctx, ps.MartKey, local, ps.MartSHA); err != nil {
					return err
				}
				period, err := cur.ParsePeriod(ps.Period)
				if err != nil {
					return err
				}
				n, err := cost.LoadPeriod(ctx, p.Pool, tenant, cost.LoadInput{
					SourceID: src.SourceID, BillingPeriod: period, RunID: runID, MartPath: local,
					ExecutionID: ps.ExecutionID, SourceRows: ps.SourceRows,
				})
				if err != nil {
					return fmt.Errorf("load %s period %s: %w", src.SourceID, ps.Period, err)
				}
				_ = os.Remove(local)
				ps.Loaded = true
				p.log(tenant, runID).InfoContext(ctx, "mart period loaded",
					slog.String("source_id", src.SourceID), slog.String("billing_period", ps.Period), slog.Int64("rows", n))
			}
		}
		return nil
	})
}

// Reconcile compares the mart with each source's reference. A reference that
// cannot be reached is a warning, not a failed run: the mart is already
// correct and the next run checks again.
func (p *Pipeline) Reconcile(ctx context.Context, tenant tenancy.ID, runID string) error {
	return p.step(ctx, tenant, runID, StepReconcile, func(ctx context.Context, st *State) error {
		var sources []dbgen.CtDataSource
		if err := db.InTenant(ctx, p.Pool, tenant, func(q *dbgen.Queries) error {
			var err error
			sources, err = q.ListEnabledDataSources(ctx)
			return err
		}); err != nil {
			return err
		}
		from := p.lookbackStart()
		now := p.now()
		to := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC).AddDate(0, 1, 0)
		for _, src := range sources {
			ref, err := p.Sources.Reference(ctx, tenant, src)
			if err != nil {
				st.Warnings = append(st.Warnings, fmt.Sprintf("source %s: reconciliation reference: %v", src.SourceID, err))
				continue
			}
			if ref == nil {
				continue
			}
			results, err := cost.Reconcile(ctx, p.Pool, tenant, src.SourceID, runID, ref, from, to)
			if err != nil {
				st.Warnings = append(st.Warnings, fmt.Sprintf("source %s: reconciliation: %v", src.SourceID, err))
				p.log(tenant, runID).WarnContext(ctx, "reconciliation failed", slog.String("source_id", src.SourceID), slog.Any("error", err))
				continue
			}
			for _, r := range results {
				if !r.WithinTolerance {
					p.log(tenant, runID).WarnContext(ctx, "mart differs from the reference beyond tolerance",
						slog.String("source_id", src.SourceID), slog.String("billing_period", r.Period),
						slog.String("currency", r.Currency), slog.String("difference", r.Difference.String()),
						slog.String("alarm", "reconciliation_out_of_tolerance"))
				}
			}
		}
		return nil
	})
}

// Analyze runs the analyzers (anomalies, budget thresholds), which emit their
// events in the transactions that record them, and finishes the run.
func (p *Pipeline) Analyze(ctx context.Context, tenant tenancy.ID, runID string) error {
	err := p.step(ctx, tenant, runID, StepAnalyze, func(ctx context.Context, st *State) error {
		if len(p.Analyzers) == 0 {
			return nil
		}
		var sources []dbgen.CtDataSource
		if err := db.InTenant(ctx, p.Pool, tenant, func(q *dbgen.Queries) error {
			var err error
			sources, err = q.ListEnabledDataSources(ctx)
			return err
		}); err != nil {
			return err
		}
		for _, a := range p.Analyzers {
			warnings, err := a.Analyze(ctx, tenant, runID, sources)
			if err != nil {
				return fmt.Errorf("%s: %w", a.Name(), err)
			}
			for _, w := range warnings {
				st.Warnings = append(st.Warnings, w)
				p.log(tenant, runID).WarnContext(ctx, "analysis warning", slog.String("analyzer", a.Name()), slog.String("warning", w))
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	p.cleanup(tenant, runID)
	return p.Finish(ctx, tenant, runID, nil)
}
