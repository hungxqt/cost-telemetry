package cost

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hungxqt/cost-telemetry/internal/db"
	"github.com/hungxqt/cost-telemetry/internal/db/dbgen"
	"github.com/hungxqt/cost-telemetry/internal/platform/money"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

// LoadInput identifies the mart file of one billing period of one source.
type LoadInput struct {
	SourceID      string
	Provider      string // provider of the source; every row must have it
	BillingPeriod time.Time
	RunID         string
	MartPath      string
	ExecutionID   string // source delivery, recorded as the watermark
	SourceRows    int64
	// SnapshotID is the snapshot being published. Empty only for callers
	// that load files without snapshots (tests of the loader).
	SnapshotID string
}

// Coverage statuses of a cell.
const (
	CellPublished = "published"
	CellShadowed  = "shadowed"
	CellConflict  = "conflict"
)

// Cell is what a snapshot holds for one billing scope cell and currency.
type Cell struct {
	Provider         string        `json:"provider"`
	BillingAccountID string        `json:"billing_account_id"`
	SubAccountID     string        `json:"sub_account_id"`
	Currency         string        `json:"currency"`
	Status           string        `json:"status"`
	Owner            string        `json:"owner_source_id,omitempty"`
	BilledCost       money.Decimal `json:"billed_cost"`
	EffectiveCost    money.Decimal `json:"effective_cost"`
	LineItems        int64         `json:"line_items"`
}

// LoadResult is the outcome of loading one billing period.
type LoadResult struct {
	Rows      int64 // rows in the file
	Loaded    int64 // rows in the mart: the rows of published cells
	Cells     []Cell
	Shadowed  int
	Conflicts int
}

var martColumns = []string{
	"source_id", "billing_period", "usage_date", "billing_account_id", "sub_account_id", "sub_account_name",
	"service_code", "service_name", "region_id", "charge_category", "usage_type", "pricing_category",
	"commitment_scope", "allocation_tags", "currency", "billed_cost", "effective_cost", "list_cost", "line_items", "run_id",
	"provider", "service_category", "resource_group", "charge_class", "snapshot_id",
}

var currencyPattern = regexp.MustCompile(`^[A-Z]{3}$`)

// loadRow is a validated mart row.
type loadRow struct {
	values    []any
	cell      cellKey
	currency  string
	day       time.Time
	billed    money.Decimal
	effective money.Decimal
	list      money.Decimal
	lineItems int64
}

type cellKey struct{ provider, billingAccount, subAccount string }

// LoadPeriod replaces the mart rows of one billing period of one source and
// records its coverage, totals and watermark in a single transaction, so
// readers see either the old or the new period, never a mix.
//
// Each billing scope cell (provider, billing account, sub account) is in the
// mart from one source only, so overlapping exports are never counted
// twice:
//   - a scope authority rule names the source that publishes the cell; the
//     rows of other sources for the cell are removed (shadowed);
//   - without a rule, a cell that another source already published stays
//     with that source and this source's rows wait as a conflict until an
//     operator decides;
//   - otherwise the cell is published.
//
// Shadowed and conflict cells keep their totals in ct.source_coverage, and
// every row counts in the snapshot totals used by reconciliation.
func LoadPeriod(ctx context.Context, pool *pgxpool.Pool, tenant tenancy.ID, in LoadInput) (LoadResult, error) {
	var res LoadResult
	if in.BillingPeriod.Day() != 1 {
		return res, fmt.Errorf("cost: billing period %v is not the first day of a month", in.BillingPeriod)
	}
	if in.Provider == "" {
		return res, errors.New("cost: the provider of the source is required")
	}
	rows, err := readLoadRows(in)
	if err != nil {
		return res, err
	}
	res.Rows = int64(len(rows))
	err = db.InTenantTx(ctx, pool, tenant, func(tx pgx.Tx) error {
		q := dbgen.New(tx)
		// The pipeline lease already serialises runs of a tenant; the lock
		// also covers a run whose lease expired while it was loading.
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('ct.mart:' || ct.current_tenant_id(), 0))`); err != nil {
			return fmt.Errorf("lock mart: %w", err)
		}
		status, err := decideCells(ctx, tx, q, in, rows)
		if err != nil {
			return err
		}
		res.Cells = summarizeCells(rows, status)
		for _, c := range res.Cells {
			switch c.Status {
			case CellShadowed:
				res.Shadowed++
			case CellConflict:
				res.Conflicts++
			}
		}
		if in.SnapshotID != "" {
			if err := writeTotals(ctx, q, in.SnapshotID, rows); err != nil {
				return err
			}
		}
		// COPY FROM is not allowed on tables with row level security, so the
		// rows go to a temporary table first and then through RLS with INSERT.
		// INCLUDING DEFAULTS fills tenant_id from the transaction's tenant.
		if _, err := tx.Exec(ctx, `CREATE TEMP TABLE mart_load (LIKE ct.mart_cost_daily INCLUDING DEFAULTS) ON COMMIT DROP`); err != nil {
			return fmt.Errorf("create load table: %w", err)
		}
		var copyRows [][]any
		for _, r := range rows {
			if status[r.cell].status == CellPublished {
				copyRows = append(copyRows, r.values)
			}
		}
		n, err := tx.CopyFrom(ctx, pgx.Identifier{"mart_load"}, martColumns, pgx.CopyFromRows(copyRows))
		if err != nil {
			return fmt.Errorf("copy mart rows: %w", err)
		}
		if _, err := tx.Exec(ctx, `DELETE FROM ct.mart_cost_daily WHERE source_id = $1 AND billing_period = $2`,
			in.SourceID, in.BillingPeriod); err != nil {
			return fmt.Errorf("delete previous rows: %w", err)
		}
		cols := strings.Join(martColumns, ", ")
		if _, err := tx.Exec(ctx, `INSERT INTO ct.mart_cost_daily (`+cols+`) SELECT `+cols+` FROM mart_load`); err != nil {
			return fmt.Errorf("insert mart rows: %w", err)
		}
		res.Loaded = n
		if in.SnapshotID != "" {
			if err := q.DeleteSourceCoverage(ctx, dbgen.DeleteSourceCoverageParams{SourceID: in.SourceID, BillingPeriod: in.BillingPeriod}); err != nil {
				return err
			}
			for _, c := range res.Cells {
				var owner *string
				if c.Owner != "" {
					o := c.Owner
					owner = &o
				}
				if err := q.InsertSourceCoverage(ctx, dbgen.InsertSourceCoverageParams{
					SourceID: in.SourceID, BillingPeriod: in.BillingPeriod, Provider: c.Provider,
					BillingAccountID: c.BillingAccountID, SubAccountID: c.SubAccountID, Currency: c.Currency,
					SnapshotID: in.SnapshotID, Status: c.Status, OwnerSourceID: owner, BilledCost: c.BilledCost,
					EffectiveCost: c.EffectiveCost, LineItems: c.LineItems,
				}); err != nil {
					return fmt.Errorf("record coverage: %w", err)
				}
			}
			if err := checkConsistency(ctx, q, in, res.Cells); err != nil {
				return err
			}
		}
		var snapshot *string
		if in.SnapshotID != "" {
			s := in.SnapshotID
			snapshot = &s
		}
		if err := q.UpsertSourcePartition(ctx, dbgen.UpsertSourcePartitionParams{
			SourceID: in.SourceID, BillingPeriod: in.BillingPeriod, ExecutionID: in.ExecutionID,
			RowCount: in.SourceRows, RunID: in.RunID, SnapshotID: snapshot,
		}); err != nil {
			return err
		}
		if in.SnapshotID == "" {
			return nil
		}
		if err := q.SupersedeSnapshots(ctx, dbgen.SupersedeSnapshotsParams{
			SourceID: in.SourceID, BillingPeriod: in.BillingPeriod, SnapshotID: in.SnapshotID,
		}); err != nil {
			return err
		}
		return q.PublishSnapshot(ctx, in.SnapshotID)
	})
	return res, err
}

type cellStatus struct {
	status string
	owner  string
}

// decideCells resolves the coverage of every cell of the file, and removes
// the rows of other sources from cells that this source now owns by rule.
func decideCells(ctx context.Context, tx pgx.Tx, q *dbgen.Queries, in LoadInput, rows []loadRow) (map[cellKey]cellStatus, error) {
	rules, err := q.ListScopeAuthority(ctx)
	if err != nil {
		return nil, err
	}
	authority := map[cellKey]string{}
	for _, r := range rules {
		authority[cellKey{r.Provider, r.BillingAccountID, r.SubAccountID}] = r.SourceID
	}
	published, err := q.ListPublishedCells(ctx, dbgen.ListPublishedCellsParams{BillingPeriod: in.BillingPeriod, SourceID: in.SourceID})
	if err != nil {
		return nil, err
	}
	others := map[cellKey][]string{}
	for _, p := range published {
		k := cellKey{p.Provider, p.BillingAccountID, p.SubAccountID}
		others[k] = append(others[k], p.SourceID)
	}
	out := map[cellKey]cellStatus{}
	for _, r := range rows {
		k := r.cell
		if _, done := out[k]; done {
			continue
		}
		owner, ruled := authority[k]
		if !ruled {
			owner, ruled = authority[cellKey{k.provider, k.billingAccount, ""}]
		}
		switch {
		case ruled && owner == in.SourceID:
			out[k] = cellStatus{status: CellPublished}
			for _, other := range others[k] {
				if err := shadow(ctx, tx, other, in, k); err != nil {
					return nil, err
				}
			}
		case ruled:
			out[k] = cellStatus{status: CellShadowed, owner: owner}
		case len(others[k]) > 0:
			out[k] = cellStatus{status: CellConflict, owner: others[k][0]}
		default:
			out[k] = cellStatus{status: CellPublished}
		}
	}
	return out, nil
}

// shadow removes another source's mart rows of a cell that in's source owns.
func shadow(ctx context.Context, tx pgx.Tx, other string, in LoadInput, k cellKey) error {
	if _, err := tx.Exec(ctx, `DELETE FROM ct.mart_cost_daily
WHERE source_id = $1 AND billing_period = $2 AND provider = $3 AND billing_account_id = $4 AND sub_account_id = $5`,
		other, in.BillingPeriod, k.provider, k.billingAccount, k.subAccount); err != nil {
		return fmt.Errorf("shadow %s: %w", other, err)
	}
	_, err := tx.Exec(ctx, `UPDATE ct.source_coverage SET status = 'shadowed', owner_source_id = $6, updated_at = now()
WHERE source_id = $1 AND billing_period = $2 AND provider = $3 AND billing_account_id = $4 AND sub_account_id = $5`,
		other, in.BillingPeriod, k.provider, k.billingAccount, k.subAccount, in.SourceID)
	return err
}

func summarizeCells(rows []loadRow, status map[cellKey]cellStatus) []Cell {
	type ck struct {
		cellKey
		currency string
	}
	sums := map[ck]*Cell{}
	for _, r := range rows {
		k := ck{r.cell, r.currency}
		c := sums[k]
		if c == nil {
			st := status[r.cell]
			c = &Cell{Provider: r.cell.provider, BillingAccountID: r.cell.billingAccount, SubAccountID: r.cell.subAccount,
				Currency: r.currency, Status: st.status, Owner: st.owner}
			sums[k] = c
		}
		c.BilledCost = c.BilledCost.Add(r.billed)
		c.EffectiveCost = c.EffectiveCost.Add(r.effective)
		c.LineItems += r.lineItems
	}
	out := make([]Cell, 0, len(sums))
	for _, c := range sums {
		out = append(out, *c)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.BillingAccountID != b.BillingAccountID {
			return a.BillingAccountID < b.BillingAccountID
		}
		if a.SubAccountID != b.SubAccountID {
			return a.SubAccountID < b.SubAccountID
		}
		return a.Currency < b.Currency
	})
	return out
}

// writeTotals stores the snapshot totals by billing period and by calendar
// month of the charge date, from every row of the file.
func writeTotals(ctx context.Context, q *dbgen.Queries, snapshotID string, rows []loadRow) error {
	if err := q.DeleteSnapshotTotals(ctx, snapshotID); err != nil {
		return err
	}
	type tk struct {
		basis    string
		period   time.Time
		currency string
	}
	type tv struct {
		billed, effective, list money.Decimal
		items                   int64
	}
	sums := map[tk]*tv{}
	add := func(k tk, r loadRow) {
		v := sums[k]
		if v == nil {
			v = &tv{}
			sums[k] = v
		}
		v.billed = v.billed.Add(r.billed)
		v.effective = v.effective.Add(r.effective)
		v.list = v.list.Add(r.list)
		v.items += r.lineItems
	}
	for _, r := range rows {
		billing := r.values[1].(time.Time)
		add(tk{"billing_period", billing, r.currency}, r)
		add(tk{"charge_month", time.Date(r.day.Year(), r.day.Month(), 1, 0, 0, 0, 0, time.UTC), r.currency}, r)
	}
	for k, v := range sums {
		if err := q.InsertSnapshotTotal(ctx, dbgen.InsertSnapshotTotalParams{
			SnapshotID: snapshotID, Basis: k.basis, Period: k.period, Currency: k.currency,
			BilledCost: v.billed, EffectiveCost: v.effective, ListCost: v.list, LineItems: v.items,
		}); err != nil {
			return fmt.Errorf("record snapshot totals: %w", err)
		}
	}
	return nil
}

// checkConsistency verifies that the mart rows of the source and period add
// up to its published cells, currency by currency.
func checkConsistency(ctx context.Context, q *dbgen.Queries, in LoadInput, cells []Cell) error {
	want := map[string]money.Decimal{}
	for _, c := range cells {
		if c.Status == CellPublished {
			want[c.Currency] = want[c.Currency].Add(c.BilledCost)
		}
	}
	got, err := q.MartTotalsBySnapshot(ctx, dbgen.MartTotalsBySnapshotParams{SourceID: in.SourceID, BillingPeriod: in.BillingPeriod})
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, g := range got {
		seen[g.Currency] = true
		if !g.BilledCost.Equal(want[g.Currency]) {
			return fmt.Errorf("cost: mart total %s %s of source %s differs from its published coverage %s",
				g.BilledCost, g.Currency, in.SourceID, want[g.Currency])
		}
	}
	for c, w := range want {
		if !seen[c] && !w.IsZero() {
			return fmt.Errorf("cost: published coverage of %s %s has no mart rows", w, c)
		}
	}
	return nil
}

// readLoadRows reads and validates the mart file. A period of a cell is at
// most a few hundred thousand rows, so it is held in memory for one COPY.
func readLoadRows(in LoadInput) ([]loadRow, error) {
	var rows []loadRow
	err := ReadMartFile(in.MartPath, func(r MartRow) error {
		row, err := toLoadRow(in, r)
		if err != nil {
			return fmt.Errorf("cost: mart row %d: %w", len(rows)+1, err)
		}
		rows = append(rows, row)
		return nil
	})
	return rows, err
}

func toLoadRow(in LoadInput, r MartRow) (loadRow, error) {
	str := func(p *string) string {
		if p == nil {
			return ""
		}
		return *p
	}
	if r.UsageDate == nil {
		return loadRow{}, errors.New("usage_date is null")
	}
	day, err := time.Parse("2006-01-02", *r.UsageDate)
	if err != nil {
		return loadRow{}, fmt.Errorf("usage_date %q: %w", *r.UsageDate, err)
	}
	currency := str(r.Currency)
	if !currencyPattern.MatchString(currency) {
		return loadRow{}, fmt.Errorf("invalid currency %q", currency)
	}
	if r.LineItems == nil || *r.LineItems <= 0 {
		return loadRow{}, errors.New("line_items must be positive")
	}
	provider := str(r.Provider)
	if provider != in.Provider {
		return loadRow{}, fmt.Errorf("row of provider %q in a %s source", provider, in.Provider)
	}
	tags, err := NormalizeTags(str(r.AllocationTags))
	if err != nil {
		return loadRow{}, err
	}
	var amounts [3]pgtype.Numeric
	var decimals [3]money.Decimal
	for i, s := range []*string{r.BilledCost, r.EffectiveCost, r.ListCost} {
		if s == nil {
			return loadRow{}, errors.New("an amount is null")
		}
		if err := amounts[i].Scan(*s); err != nil {
			return loadRow{}, fmt.Errorf("amount %q: %w", *s, err)
		}
		if decimals[i], err = money.Parse(*s); err != nil {
			return loadRow{}, fmt.Errorf("amount %q: %w", *s, err)
		}
	}
	var snapshot any
	if in.SnapshotID != "" {
		snapshot = in.SnapshotID
	}
	row := loadRow{
		cell:     cellKey{provider, str(r.BillingAccountID), str(r.SubAccountID)},
		currency: currency, day: day, billed: decimals[0], effective: decimals[1], list: decimals[2], lineItems: *r.LineItems,
	}
	row.values = []any{
		in.SourceID, in.BillingPeriod, day, str(r.BillingAccountID), str(r.SubAccountID), str(r.SubAccountName),
		str(r.ServiceCode), str(r.ServiceName), str(r.RegionID), str(r.ChargeCategory), str(r.UsageType),
		str(r.PricingCategory), str(r.CommitmentScope), tags,
		currency, amounts[0], amounts[1], amounts[2], *r.LineItems, in.RunID,
		provider, str(r.ServiceCategory), str(r.ResourceGroup), str(r.ChargeClass), snapshot,
	}
	return row, nil
}

// AdoptLegacyPeriods records snapshots, totals and coverage for billing
// periods that were loaded before snapshots existed, from their mart rows,
// so that overlap detection and reconciliation see them. It changes no
// amount and is a no-op once every period has a snapshot.
func AdoptLegacyPeriods(ctx context.Context, pool *pgxpool.Pool, tenant tenancy.ID, sourceID, provider, kind, schema string) (int, error) {
	adopted := 0
	err := db.InTenantTx(ctx, pool, tenant, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT billing_period, execution_id, row_count, run_id, processed_at
FROM ct.source_partitions WHERE source_id = $1 AND snapshot_id IS NULL ORDER BY billing_period`, sourceID)
		if err != nil {
			return err
		}
		type legacy struct {
			period    time.Time
			execution string
			rows      int64
			run       string
			at        time.Time
		}
		var periods []legacy
		for rows.Next() {
			var l legacy
			if err := rows.Scan(&l.period, &l.execution, &l.rows, &l.run, &l.at); err != nil {
				rows.Close()
				return err
			}
			periods = append(periods, l)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, l := range periods {
			var snapshot string
			if err := tx.QueryRow(ctx, `INSERT INTO ct.source_snapshots
    (source_id, billing_period, provider, source_kind, delivery_id, schema_version, normalization_version, file_format,
     status, source_rows, first_run_id, run_id, published_at)
VALUES ($1, $2, $3, $4, $5, $6, 'legacy', 'parquet', 'published', $7, $8, $8, $9)
ON CONFLICT (tenant_id, source_id, billing_period, delivery_id) DO UPDATE SET updated_at = now()
RETURNING snapshot_id`, sourceID, l.period, provider, kind, l.execution, schema, l.rows, l.run, l.at).Scan(&snapshot); err != nil {
				return fmt.Errorf("adopt %s: %w", l.period.Format("2006-01"), err)
			}
			for _, stmt := range []string{
				`UPDATE ct.mart_cost_daily SET snapshot_id = $1 WHERE source_id = $2 AND billing_period = $3 AND snapshot_id IS NULL`,
				`INSERT INTO ct.snapshot_totals (snapshot_id, basis, period, currency, billed_cost, effective_cost, list_cost, line_items)
SELECT $1, 'billing_period', billing_period, currency, sum(billed_cost), sum(effective_cost), sum(list_cost), sum(line_items)
FROM ct.mart_cost_daily WHERE source_id = $2 AND billing_period = $3 GROUP BY billing_period, currency
UNION ALL
SELECT $1, 'charge_month', date_trunc('month', usage_date)::date, currency, sum(billed_cost), sum(effective_cost),
       sum(list_cost), sum(line_items)
FROM ct.mart_cost_daily WHERE source_id = $2 AND billing_period = $3 GROUP BY date_trunc('month', usage_date)::date, currency
ON CONFLICT DO NOTHING`,
				`INSERT INTO ct.source_coverage (source_id, billing_period, provider, billing_account_id, sub_account_id, currency,
                                snapshot_id, status, billed_cost, effective_cost, line_items)
SELECT $2, $3, provider, billing_account_id, sub_account_id, currency, $1, 'published', sum(billed_cost),
       sum(effective_cost), sum(line_items)
FROM ct.mart_cost_daily WHERE source_id = $2 AND billing_period = $3
GROUP BY provider, billing_account_id, sub_account_id, currency
ON CONFLICT DO NOTHING`,
				`UPDATE ct.source_partitions SET snapshot_id = $1 WHERE source_id = $2 AND billing_period = $3`,
			} {
				if _, err := tx.Exec(ctx, stmt, snapshot, sourceID, l.period); err != nil {
					return fmt.Errorf("adopt %s: %w", l.period.Format("2006-01"), err)
				}
			}
			adopted++
		}
		return nil
	})
	return adopted, err
}
