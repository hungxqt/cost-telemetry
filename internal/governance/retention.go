package governance

import (
	"context"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hungxqt/cost-telemetry/internal/blob"
	"github.com/hungxqt/cost-telemetry/internal/db"
	"github.com/hungxqt/cost-telemetry/internal/db/dbgen"
	"github.com/hungxqt/cost-telemetry/internal/lake"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

// Retainer removes a tenant's data that its policy no longer keeps:
//
//   - raw files (bronze copies of provider exports) of billing periods that
//     ended more than RawRetentionDays ago;
//   - aggregates (gold files and the PostgreSQL mart rows and coverage) of
//     billing periods older than AggregateRetentionMonths.
//
// Gold files leave the published manifest first, so readers never see a
// file that is about to be deleted; then the mart rows are deleted and the
// gold objects of every run for those periods are removed. Closed chargeback
// periods and the audit log keep their own retention.
//
// The pipeline runs it in the analyze step, under the tenant's lease.
type Retainer struct {
	Pool   *pgxpool.Pool
	Lake   blob.Store // cell lake root
	Logger *slog.Logger
	Now    func() time.Time
}

// RetentionResult is what one pass removed.
type RetentionResult struct {
	RawCutoff         time.Time // raw files of periods that ended before this date go
	AggregateCutoff   time.Time // aggregates of periods before this month go
	RawObjectsDeleted int
	GoldFilesRemoved  int
	MartRowsDeleted   int64
}

var periodPattern = regexp.MustCompile(`/billing_period=([0-9]{4}-[0-9]{2})/`)

func periodOf(key string) (time.Time, bool) {
	m := periodPattern.FindStringSubmatch("/" + key)
	if m == nil {
		return time.Time{}, false
	}
	t, err := time.Parse("2006-01", m[1])
	return t, err == nil
}

// Cutoffs returns the retention cutoffs of p at now.
func Cutoffs(p Policy, now time.Time) (raw, aggregate time.Time) {
	now = now.UTC()
	day := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	raw = day.AddDate(0, 0, -p.RawRetentionDays)
	aggregate = time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC).AddDate(0, -p.AggregateRetentionMonths, 0)
	return raw, aggregate
}

// Retain applies the tenant's retention; it implements the pipeline's Retainer.
func (r *Retainer) Retain(ctx context.Context, tenant tenancy.ID, runID string) error {
	_, err := r.Pass(ctx, tenant, runID)
	return err
}

// Pass applies the tenant's retention and records the pass under runID.
func (r *Retainer) Pass(ctx context.Context, tenant tenancy.ID, runID string) (RetentionResult, error) {
	var p Policy
	if err := db.InTenant(ctx, r.Pool, tenant, func(q *dbgen.Queries) error {
		var err error
		p, err = Load(ctx, q)
		return err
	}); err != nil {
		return RetentionResult{}, err
	}
	now := time.Now()
	if r.Now != nil {
		now = r.Now()
	}
	var res RetentionResult
	res.RawCutoff, res.AggregateCutoff = Cutoffs(p, now)
	err := r.retain(ctx, tenant, runID, &res)
	status, msg := "succeeded", ""
	if err != nil {
		status, msg = "failed", err.Error()
		if len(msg) > 2000 {
			msg = msg[:2000]
		}
	}
	recErr := db.InTenant(ctx, r.Pool, tenant, func(q *dbgen.Queries) error {
		return q.RecordRetentionRun(ctx, dbgen.RecordRetentionRunParams{RunID: runID, RawCutoff: res.RawCutoff,
			AggregateCutoff: res.AggregateCutoff, RawObjectsDeleted: int32(res.RawObjectsDeleted), //nolint:gosec // counts of one pass
			GoldFilesRemoved: int32(res.GoldFilesRemoved), MartRowsDeleted: res.MartRowsDeleted, //nolint:gosec // counts of one pass
			Status: status, Message: msg})
	})
	if err != nil {
		return res, err
	}
	if r.Logger != nil {
		r.Logger.InfoContext(ctx, "retention applied", slog.String("tenant_id", tenant.String()), slog.String("run_id", runID),
			slog.Int("raw_objects_deleted", res.RawObjectsDeleted), slog.Int("gold_files_removed", res.GoldFilesRemoved),
			slog.Int64("mart_rows_deleted", res.MartRowsDeleted))
	}
	return res, recErr
}

func (r *Retainer) retain(ctx context.Context, tenant tenancy.ID, runID string, res *RetentionResult) error {
	lk, err := lake.ForTenant(r.Lake, tenant)
	if err != nil {
		return err
	}
	store := lk.Store()

	// Raw files: a billing period's files go once the period ended before
	// the cutoff.
	raw, err := store.List(ctx, "bronze/")
	if err != nil {
		return fmt.Errorf("list raw files: %w", err)
	}
	for _, o := range raw {
		period, ok := periodOf(o.Key)
		if !ok || !period.AddDate(0, 1, 0).Before(res.RawCutoff) {
			continue
		}
		if err := store.Delete(ctx, o.Key); err != nil {
			return fmt.Errorf("delete raw file: %w", err)
		}
		res.RawObjectsDeleted++
	}

	// Aggregates: unpublish old periods, then delete mart rows and files.
	cur, err := lk.Current(ctx)
	if err != nil {
		return err
	}
	if cur != nil {
		m := &lake.Manifest{RunID: runID + "-retention", SchemaVersion: lake.SchemaVersion, CreatedAt: time.Now().UTC(),
			PreviousRunID: cur.RunID, Files: []lake.File{}}
		for _, f := range cur.Files {
			if t, err := time.Parse("2006-01", f.BillingPeriod); err == nil && t.Before(res.AggregateCutoff) {
				res.GoldFilesRemoved++
				continue
			}
			m.Files = append(m.Files, f)
		}
		if res.GoldFilesRemoved > 0 {
			if err := lk.Publish(ctx, m); err != nil {
				return fmt.Errorf("publish the manifest without expired periods: %w", err)
			}
		}
	}
	if err := db.InTenant(ctx, r.Pool, tenant, func(q *dbgen.Queries) error {
		n, err := q.DeleteMartBefore(ctx, res.AggregateCutoff)
		if err != nil {
			return err
		}
		res.MartRowsDeleted = n
		_, err = q.DeleteCoverageBefore(ctx, res.AggregateCutoff)
		return err
	}); err != nil {
		return fmt.Errorf("delete expired mart rows: %w", err)
	}
	gold, err := store.List(ctx, "gold/runs/")
	if err != nil {
		return fmt.Errorf("list gold files: %w", err)
	}
	for _, o := range gold {
		if strings.HasSuffix(o.Key, "/manifest.json") {
			continue
		}
		period, ok := periodOf(o.Key)
		if !ok || !period.Before(res.AggregateCutoff) {
			continue
		}
		if err := store.Delete(ctx, o.Key); err != nil {
			return fmt.Errorf("delete gold file: %w", err)
		}
	}
	return nil
}
