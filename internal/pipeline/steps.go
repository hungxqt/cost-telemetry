package pipeline

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/hungxqt/cost-telemetry/internal/cost"
	"github.com/hungxqt/cost-telemetry/internal/cur"
	"github.com/hungxqt/cost-telemetry/internal/db"
	"github.com/hungxqt/cost-telemetry/internal/db/dbgen"
	"github.com/hungxqt/cost-telemetry/internal/events"
	"github.com/hungxqt/cost-telemetry/internal/lake"
	"github.com/hungxqt/cost-telemetry/internal/provider"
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

func (p *Pipeline) maxDeliveryBytes() int64 {
	if p.MaxDeliveryBytes <= 0 {
		return 50 << 30
	}
	return p.MaxDeliveryBytes
}

// bronzeFormat is the bronze directory of a source kind; CUR keeps "cur2".
func bronzeFormat(k provider.Kind) string {
	switch k {
	case provider.KindAzureFOCUS:
		return "azure-focus"
	case provider.KindGCPFOCUS:
		return "gcp-focus"
	}
	return "cur2"
}

// reloads are the pending reload requests: source to billing periods, where
// an empty period means every period.
type reloads struct {
	ids     []string
	periods map[string]map[string]bool
	all     map[string]bool
}

func (r reloads) wants(sourceID, period string) bool {
	return r.all[sourceID] || r.periods[sourceID][period]
}

// Collect copies the deliveries that changed since the last processed one
// into the bronze lake and records them as snapshots.
func (p *Pipeline) Collect(ctx context.Context, tenant tenancy.ID, runID string) error {
	return p.step(ctx, tenant, runID, StepCollect, func(ctx context.Context, st *State) error {
		lk, err := lake.ForTenant(p.Lake, tenant)
		if err != nil {
			return err
		}
		var sources []provider.Source
		watermarks := map[string]map[string]string{}
		rl := reloads{periods: map[string]map[string]bool{}, all: map[string]bool{}}
		err = db.InTenant(ctx, p.Pool, tenant, func(q *dbgen.Queries) error {
			var err error
			if sources, err = provider.LoadSources(ctx, q, tenant); err != nil {
				return err
			}
			for _, s := range sources {
				parts, err := q.ListSourcePartitions(ctx, s.Row.SourceID)
				if err != nil {
					return err
				}
				watermarks[s.Row.SourceID] = map[string]string{}
				for _, pt := range parts {
					watermarks[s.Row.SourceID][cur.FormatPeriod(pt.BillingPeriod)] = pt.ExecutionID
				}
			}
			pending, err := q.ListPendingReloads(ctx)
			if err != nil {
				return err
			}
			for _, r := range pending {
				rl.ids = append(rl.ids, r.RequestID)
				if r.BillingPeriod == nil {
					rl.all[r.SourceID] = true
					continue
				}
				if rl.periods[r.SourceID] == nil {
					rl.periods[r.SourceID] = map[string]bool{}
				}
				rl.periods[r.SourceID][cur.FormatPeriod(*r.BillingPeriod)] = true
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
		retryable := 0
		for _, src := range sources {
			if _, err := cost.AdoptLegacyPeriods(ctx, p.Pool, tenant, src.Row.SourceID, src.Row.Provider, src.Row.Kind,
				defaultSchema(src.Kind())); err != nil {
				return fmt.Errorf("source %s: adopt earlier periods: %w", src.Row.SourceID, err)
			}
			ss := SourceState{SourceID: src.Row.SourceID, Provider: src.Row.Provider, Kind: src.Row.Kind, Periods: []PeriodState{}}
			err := p.collectSource(ctx, runID, lk, src, watermarks[src.Row.SourceID], rl, from, &ss)
			if err != nil {
				ss.Failure = newFailure(StepCollect, err, p.now())
				if provider.Retryable(err) {
					retryable++
				}
				p.log(tenant, runID).WarnContext(ctx, "source collection failed", slog.String("source_id", src.Row.SourceID),
					slog.String("provider", src.Row.Provider), slog.String("status", ss.Failure.Status), slog.Any("error", err),
					slog.String("alarm", "source_collection_failed"))
				st.Warnings = append(st.Warnings, fmt.Sprintf("source %s: %s", src.Row.SourceID, ss.Failure.Message))
			}
			st.Sources = append(st.Sources, ss)
		}
		if len(rl.ids) > 0 {
			if err := db.InTenant(ctx, p.Pool, tenant, func(q *dbgen.Queries) error {
				return q.ConsumeReloads(ctx, dbgen.ConsumeReloadsParams{RunID: &runID, RequestIds: rl.ids})
			}); err != nil {
				return err
			}
		}
		// When every source failed for a reason that may pass, fail the run
		// so that the job is retried; otherwise the run goes on as partial.
		if len(sources) > 0 && retryable == len(sources) {
			return fmt.Errorf("every source failed: %s", st.Sources[0].Failure.Message)
		}
		return nil
	})
}

func defaultSchema(k provider.Kind) string {
	switch k {
	case provider.KindAzureFOCUS:
		return provider.SchemaAzureFOCUS10r2
	case provider.KindGCPFOCUS:
		return provider.SchemaGCPFOCUS
	}
	return provider.SchemaCUR2
}

func (p *Pipeline) collectSource(ctx context.Context, runID string, lk *lake.Lake, src provider.Source,
	marks map[string]string, rl reloads, from time.Time, ss *SourceState) error {
	if p.Policy != nil {
		if err := p.Policy.Allow(ctx, src); err != nil {
			return err
		}
	}
	a, err := p.adapter(src)
	if err != nil {
		return err
	}
	coll, err := a.Collector(ctx, src)
	if err != nil {
		return err
	}
	deliveries, err := coll.Deliveries(ctx, from)
	if err != nil {
		return err
	}
	ss.Deliveries = len(deliveries)
	tmp := filepath.Join(p.runDir(src.Tenant, runID), "collect", src.Row.SourceID)
	defer func() { _ = os.RemoveAll(tmp) }()
	for _, d := range deliveries {
		label := cur.FormatPeriod(d.Period)
		if marks[label] == d.ID && !rl.wants(src.Row.SourceID, label) {
			continue
		}
		ps, err := p.collectDelivery(ctx, runID, lk, src, coll, d, filepath.Join(tmp, label))
		if err != nil {
			if errors.Is(err, context.Canceled) {
				return err
			}
			ps.Failure = newFailure(StepCollect, err, p.now())
			if ps.SnapshotID != "" {
				p.reject(ctx, src.Tenant, ps.SnapshotID, ps.Failure.Message)
			}
		}
		if ps.Failure == nil && len(ps.Bronze) == 0 {
			continue // an empty billing period has nothing to load
		}
		ss.Periods = append(ss.Periods, ps)
	}
	return nil
}

type snapshotFile struct {
	Key    string `json:"key"`
	SHA256 string `json:"sha256"`
	Bytes  int64  `json:"bytes"`
}

// collectDelivery copies one delivery into bronze and records its snapshot.
func (p *Pipeline) collectDelivery(ctx context.Context, runID string, lk *lake.Lake, src provider.Source,
	coll provider.Collector, d provider.Delivery, dir string) (PeriodState, error) {
	label := cur.FormatPeriod(d.Period)
	ps := PeriodState{Period: label, ExecutionID: d.ID, SchemaVersion: d.SchemaVersion, Format: d.Format, Reported: d.SourceRows}
	if d.SourceRows != nil {
		ps.SourceRows = *d.SourceRows
	}
	var total int64
	for _, f := range d.Files {
		total += f.Bytes
	}
	record := func(files []snapshotFile, bytes int64) error {
		raw, err := json.Marshal(files)
		if err != nil {
			return err
		}
		return db.InTenant(ctx, p.Pool, src.Tenant, func(q *dbgen.Queries) error {
			id, err := q.UpsertSnapshot(ctx, dbgen.UpsertSnapshotParams{
				SourceID: src.Row.SourceID, BillingPeriod: d.Period, Provider: src.Row.Provider, SourceKind: src.Row.Kind,
				DeliveryID: clip(d.ID, 256), DeliveredAt: d.DeliveredAt, SchemaVersion: clip(d.SchemaVersion, 64),
				FileFormat: d.Format, SourceRows: d.SourceRows, FileCount: int32(len(files)), //nolint:gosec // bounded by the delivery
				ByteCount: bytes, Files: raw, RunID: runID,
			})
			ps.SnapshotID = id
			return err
		})
	}
	if !transform.Supported(src.Kind(), d.SchemaVersion) {
		if err := record([]snapshotFile{}, total); err != nil {
			return ps, err
		}
		return ps, provider.Errorf(provider.StatusSchema, "schema_unsupported",
			"%s schema %q is not supported (supported: %s); the delivery was not loaded",
			src.Kind(), d.SchemaVersion, strings.Join(supportedSchemas(src.Provider()), ", "))
	}
	if total > p.maxDeliveryBytes() {
		if err := record([]snapshotFile{}, total); err != nil {
			return ps, err
		}
		return ps, provider.Errorf(provider.StatusFailed, "too_large",
			"the delivery of %s is %d bytes, above the limit of %d bytes", label, total, p.maxDeliveryBytes())
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return ps, err
	}
	local, err := coll.Fetch(ctx, d, dir)
	if err != nil {
		return ps, err
	}
	var files []snapshotFile
	var bytes int64
	for _, f := range local {
		bytes += f.Bytes
		if bytes > p.maxDeliveryBytes() {
			return ps, provider.Errorf(provider.StatusFailed, "too_large", "the delivery of %s exceeds %d bytes", label, p.maxDeliveryBytes())
		}
		dst := lake.BronzeKeyOf(src.Row.SourceID, bronzeFormat(src.Kind()), label, d.ID, f.Name)
		n, sum, err := lk.Upload(ctx, dst, f.Path)
		if err != nil {
			return ps, fmt.Errorf("store %s: %w", dst, err)
		}
		_ = os.Remove(f.Path)
		ps.Bronze = append(ps.Bronze, dst)
		files = append(files, snapshotFile{Key: dst, SHA256: sum, Bytes: n})
	}
	if len(files) == 0 {
		return ps, nil
	}
	return ps, record(files, bytes)
}

func supportedSchemas(n provider.Name) []string {
	d, _ := provider.Describe(n)
	return d.Schemas
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	sum := sha256.Sum256([]byte(s))
	return s[:n-17] + "~" + hex.EncodeToString(sum[:8])
}

func (p *Pipeline) reject(ctx context.Context, tenant tenancy.ID, snapshotID, reason string) {
	if len(reason) > 2000 {
		reason = reason[:2000]
	}
	err := db.InTenant(context.WithoutCancel(ctx), p.Pool, tenant, func(q *dbgen.Queries) error {
		return q.RejectSnapshot(ctx, dbgen.RejectSnapshotParams{SnapshotID: snapshotID, Reason: &reason})
	})
	if err != nil {
		p.Logger.WarnContext(ctx, "record snapshot rejection failed", slog.String("snapshot_id", snapshotID), slog.Any("error", err))
	}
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
// publishes a manifest that carries the unchanged periods over. A period
// that fails its data quality checks is rejected; the others go on.
func (p *Pipeline) Transform(ctx context.Context, tenant tenancy.ID, runID string) error {
	return p.step(ctx, tenant, runID, StepTransform, func(ctx context.Context, st *State) error {
		if st.loadablePeriods() == 0 {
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
				if ps.Failure != nil {
					continue
				}
				files, err := p.transformPeriod(ctx, tenant, runID, lk, src, ps, keys)
				if err != nil {
					if errors.Is(err, context.Canceled) || errors.Is(err, transform.ErrUnavailable) {
						return err
					}
					ps.Failure = newFailure(StepTransform, err, p.now())
					if ps.SnapshotID != "" {
						p.reject(ctx, tenant, ps.SnapshotID, ps.Failure.Message)
					}
					p.log(tenant, runID).WarnContext(ctx, "billing period rejected", slog.String("source_id", src.SourceID),
						slog.String("billing_period", ps.Period), slog.String("status", ps.Failure.Status), slog.Any("error", err),
						slog.String("alarm", "delivery_rejected"))
					st.Warnings = append(st.Warnings, fmt.Sprintf("source %s period %s: %s", src.SourceID, ps.Period, ps.Failure.Message))
					continue
				}
				written = append(written, files...)
			}
		}
		if len(written) == 0 {
			return nil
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

func (s *State) loadablePeriods() int {
	n := 0
	for _, src := range s.Sources {
		for _, p := range src.Periods {
			if p.Failure == nil {
				n++
			}
		}
	}
	return n
}

func (p *Pipeline) transformPeriod(ctx context.Context, tenant tenancy.ID, runID string, lk *lake.Lake,
	src *SourceState, ps *PeriodState, tagKeys []string) ([]lake.File, error) {
	dir := filepath.Join(p.runDir(tenant, runID), "transform", src.SourceID, ps.Period)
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
	kind := provider.Kind(src.Kind)
	if kind == "" {
		kind = provider.KindAWSCUR2 // state written before multi-cloud support
	}
	schema, format := ps.SchemaVersion, ps.Format
	if schema == "" {
		schema, format = provider.SchemaCUR2, provider.FormatParquet
	}
	res, err := p.Transformer.BuildPeriod(ctx, transform.Input{
		Kind: kind, SchemaVersion: schema, Format: format,
		Files: inputs, BillingPeriod: period, TagKeys: tagKeys, OutDir: filepath.Join(dir, "out"),
	})
	if ps.Reported != nil && *ps.Reported > 0 && err == nil {
		c := transform.Check{Name: "reported_rows", Status: transform.CheckPass,
			Detail: fmt.Sprintf("%d rows read, as reported by the provider", res.RowsRead)}
		if res.RowsRead != *ps.Reported {
			c.Status = transform.CheckFail
			c.Detail = fmt.Sprintf("%d rows read, but the provider reported %d: the delivery is incomplete", res.RowsRead, *ps.Reported)
			err = provider.Errorf(provider.StatusPartial, "incomplete_delivery", "%s", c.Detail)
		}
		res.Checks = append(res.Checks, c)
	}
	if ps.SnapshotID != "" {
		if rerr := p.recordChecks(ctx, tenant, ps.SnapshotID, res); rerr != nil && err == nil {
			err = rerr
		}
	}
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
		key := lake.GoldKey(runID, out.table, src.SourceID, ps.Period, "part-00000.parquet")
		n, sum, err := lk.Upload(ctx, key, out.path)
		if err != nil {
			return nil, err
		}
		files = append(files, lake.File{
			Table: out.table, SourceID: src.SourceID, BillingPeriod: ps.Period, Key: key, Rows: out.rows,
			Bytes: n, SHA256: sum, SourceExecutionID: ps.ExecutionID, RunID: runID,
			SnapshotID: ps.SnapshotID, NormalizationVersion: res.NormalizationVersion,
		})
		if out.table == lake.TableFocusCost {
			ps.FocusKey, ps.FocusSHA, ps.FocusRows = key, sum, out.rows
		} else {
			ps.MartKey, ps.MartSHA, ps.MartRows = key, sum, out.rows
		}
	}
	return files, nil
}

func (p *Pipeline) recordChecks(ctx context.Context, tenant tenancy.ID, snapshotID string, res transform.Result) error {
	return db.InTenant(ctx, p.Pool, tenant, func(q *dbgen.Queries) error {
		for _, c := range res.Checks {
			detail := c.Detail
			if len(detail) > 2000 {
				detail = detail[:2000]
			}
			if err := q.UpsertDataQualityResult(ctx, dbgen.UpsertDataQualityResultParams{
				SnapshotID: snapshotID, CheckName: c.Name, Status: c.Status, Detail: detail,
			}); err != nil {
				return err
			}
		}
		var rows *int64
		if res.RowsRead > 0 {
			r := res.RowsRead
			rows = &r
		}
		return q.SetSnapshotNormalized(ctx, dbgen.SetSnapshotNormalizedParams{
			SnapshotID: snapshotID, NormalizationVersion: res.NormalizationVersion, RowsRead: rows,
		})
	})
}

// Mart replaces the changed billing periods in the PostgreSQL mart. Each
// period is one transaction that also advances the source watermark and
// publishes the snapshot. The health of every source is recorded at the end.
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
				if ps.Failure != nil || ps.Loaded {
					continue
				}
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
				prov := src.Provider
				if prov == "" {
					prov = string(provider.AWS)
				}
				res, err := cost.LoadPeriod(ctx, p.Pool, tenant, cost.LoadInput{
					SourceID: src.SourceID, Provider: prov, BillingPeriod: period, RunID: runID, MartPath: local,
					ExecutionID: ps.ExecutionID, SourceRows: ps.SourceRows, SnapshotID: ps.SnapshotID,
				})
				_ = os.Remove(local)
				if err != nil {
					return fmt.Errorf("load %s period %s: %w", src.SourceID, ps.Period, err)
				}
				ps.Loaded, ps.Conflicts, ps.Shadowed = true, res.Conflicts, res.Shadowed
				if res.Conflicts > 0 {
					st.Warnings = append(st.Warnings, fmt.Sprintf("source %s period %s: %d billing scope cells overlap another source and were not loaded",
						src.SourceID, ps.Period, res.Conflicts))
				}
				p.log(tenant, runID).InfoContext(ctx, "mart period loaded",
					slog.String("source_id", src.SourceID), slog.String("provider", prov), slog.String("billing_period", ps.Period),
					slog.Int64("rows", res.Loaded), slog.Int("shadowed_cells", res.Shadowed), slog.Int("conflict_cells", res.Conflicts))
			}
			if err := p.recordHealth(ctx, tenant, runID, src); err != nil {
				return err
			}
		}
		return nil
	})
}

// recordHealth stores the outcome of the run for one source and emits an
// event when the source needs attention.
func (p *Pipeline) recordHealth(ctx context.Context, tenant tenancy.ID, runID string, src *SourceState) error {
	status, code, msg, success := string(provider.StatusOK), "", "", true
	loaded, failed, conflicts := 0, 0, 0
	var first *failure
	for _, ps := range src.Periods {
		switch {
		case ps.Failure != nil:
			failed++
			if first == nil {
				first = ps.Failure
			}
		case ps.Loaded:
			loaded++
			conflicts += ps.Conflicts
		}
	}
	switch {
	case src.Failure != nil:
		status, code, msg, success = src.Failure.Status, src.Failure.Code, src.Failure.Message, false
	case failed > 0 && loaded > 0:
		status, code, success = string(provider.StatusPartial), first.Code, false
		msg = fmt.Sprintf("%d billing periods loaded, %d rejected: %s", loaded, failed, first.Message)
	case failed > 0:
		status, code, msg, success = first.Status, first.Code, first.Message, false
	case conflicts > 0:
		status, code = string(provider.StatusOverlap), "overlap"
		msg = fmt.Sprintf("%d billing scope cells are also in another source; choose the authoritative source", conflicts)
	case src.Deliveries == 0:
		status, msg = string(provider.StatusNoData), "the export has no complete delivery in the lookback window yet"
	}
	if len(msg) > 2000 {
		msg = msg[:2000]
	}
	return db.InTenant(ctx, p.Pool, tenant, func(q *dbgen.Queries) error {
		if err := q.UpsertSourceHealth(ctx, dbgen.UpsertSourceHealthParams{
			SourceID: src.SourceID, Status: status, ReasonCode: code, Message: msg, RunID: &runID, Success: success,
		}); err != nil {
			return err
		}
		if status == string(provider.StatusOK) || status == string(provider.StatusNoData) {
			return nil
		}
		_, err := events.Emit(ctx, q, events.Event{Type: events.SourceUnhealthy, Severity: events.Warning,
			SubjectType: "data_source", SubjectID: src.SourceID,
			Payload: map[string]any{"source_id": src.SourceID, "provider": src.Provider, "status": status, "message": shorten(msg, 300), "run_id": runID}})
		return err
	})
}

func shorten(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// Reconcile compares each source with its provider's reference and records
// the outcome with its assurance. A reference that cannot be reached is an
// outcome of the source, not a failed run: the mart is already correct.
func (p *Pipeline) Reconcile(ctx context.Context, tenant tenancy.ID, runID string) error {
	return p.step(ctx, tenant, runID, StepReconcile, func(ctx context.Context, st *State) error {
		var sources []provider.Source
		if err := db.InTenant(ctx, p.Pool, tenant, func(q *dbgen.Queries) error {
			var err error
			sources, err = provider.LoadSources(ctx, q, tenant)
			return err
		}); err != nil {
			return err
		}
		from := p.lookbackStart()
		now := p.now()
		to := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC).AddDate(0, 1, 0)
		for _, src := range sources {
			p.reconcileSource(ctx, tenant, runID, st, src, from, to)
		}
		return nil
	})
}

func (p *Pipeline) reconcileSource(ctx context.Context, tenant tenancy.ID, runID string, st *State, src provider.Source, from, to time.Time) {
	log := p.log(tenant, runID).With(slog.String("source_id", src.Row.SourceID), slog.String("provider", src.Row.Provider))
	name := references[src.Kind()]
	desc, _ := provider.Describe(src.Provider())
	assurance := desc.Capabilities[provider.CapReconciliation].Assurance
	record := func(status, msg string) {
		if err := cost.RecordOutcome(ctx, p.Pool, tenant, src.Row.SourceID, name, assurance, status, msg, runID); err != nil {
			log.WarnContext(ctx, "record reconciliation outcome failed", slog.Any("error", err))
		}
	}
	a, err := p.adapter(src)
	if err != nil {
		record(cost.ReconUnsupported, err.Error())
		return
	}
	ref, err := a.Reference(ctx, src)
	if err != nil {
		record(outcomeOf(err), err.Error())
		st.Warnings = append(st.Warnings, fmt.Sprintf("source %s: reconciliation reference: %v", src.Row.SourceID, err))
		return
	}
	if ref == nil {
		record(cost.ReconNotReconciled, "no reconciliation reference is configured for this source")
		return
	}
	name, assurance = ref.Name(), ref.Basis().Assurance
	results, err := cost.Reconcile(ctx, p.Pool, tenant, src.Row.SourceID, runID, ref, from, to)
	if err != nil {
		record(outcomeOf(err), err.Error())
		st.Warnings = append(st.Warnings, fmt.Sprintf("source %s: reconciliation: %v", src.Row.SourceID, err))
		log.WarnContext(ctx, "reconciliation failed", slog.Any("error", err))
		return
	}
	outcome := cost.Outcome(results)
	msg := fmt.Sprintf("%d periods compared", len(results))
	for _, r := range results {
		if !r.WithinTolerance {
			log.WarnContext(ctx, "source differs from its reference beyond tolerance",
				slog.String("reference", name), slog.String("assurance", assurance),
				slog.String("billing_period", r.Period), slog.String("currency", r.Currency),
				slog.String("difference", r.Difference.String()), slog.String("alarm", "reconciliation_out_of_tolerance"))
		}
	}
	record(outcome, msg)
}

func outcomeOf(err error) string {
	switch s, _ := provider.StatusOf(err); s {
	case provider.StatusPermissionDenied:
		return cost.ReconPermissionDenied
	case provider.StatusUnsupported, provider.StatusNotConfigured:
		return cost.ReconUnsupported
	}
	return cost.ReconFailed
}

// Analyze runs the analyzers (anomalies, budget thresholds), which emit their
// events in the transactions that record them, and finishes the run.
func (p *Pipeline) Analyze(ctx context.Context, tenant tenancy.ID, runID string) error {
	var partial bool
	err := p.step(ctx, tenant, runID, StepAnalyze, func(ctx context.Context, st *State) error {
		partial = st.failed()
		if p.Retention != nil {
			if err := p.Retention.Retain(ctx, tenant, runID); err != nil {
				if errors.Is(err, context.Canceled) {
					return err
				}
				w := "retention: " + err.Error()
				st.Warnings = append(st.Warnings, w)
				p.log(tenant, runID).WarnContext(ctx, "retention failed", slog.String("error", err.Error()))
			}
		}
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
	return p.finish(ctx, tenant, runID, nil, partial)
}
