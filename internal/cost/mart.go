// Package cost owns the cost mart: loading gold mart files into PostgreSQL,
// reconciling the mart with Cost Explorer, and the read queries used by the
// API through the semantic layer.
package cost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/parquet-go/parquet-go"

	"github.com/hungxqt/cost-telemetry/internal/db"
	"github.com/hungxqt/cost-telemetry/internal/db/dbgen"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

// MartRow is one row of a gold mart_cost_daily file. DuckDB writes every
// column as optional, so the fields are pointers; amounts and dates are text.
type MartRow struct {
	UsageDate        *string `parquet:"usage_date,optional"`
	BillingAccountID *string `parquet:"billing_account_id,optional"`
	SubAccountID     *string `parquet:"sub_account_id,optional"`
	SubAccountName   *string `parquet:"sub_account_name,optional"`
	ServiceCode      *string `parquet:"service_code,optional"`
	ServiceName      *string `parquet:"service_name,optional"`
	RegionID         *string `parquet:"region_id,optional"`
	ChargeCategory   *string `parquet:"charge_category,optional"`
	UsageType        *string `parquet:"usage_type,optional"`
	AllocationTags   *string `parquet:"allocation_tags,optional"`
	Currency         *string `parquet:"currency,optional"`
	BilledCost       *string `parquet:"billed_cost,optional"`
	EffectiveCost    *string `parquet:"effective_cost,optional"`
	ListCost         *string `parquet:"list_cost,optional"`
	LineItems        *int64  `parquet:"line_items,optional"`
}

// ReadMartFile calls fn for every row of a gold mart file.
func ReadMartFile(path string, fn func(MartRow) error) error {
	f, err := os.Open(path) //nolint:gosec // path comes from the pipeline work directory
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	r := parquet.NewGenericReader[MartRow](f)
	defer func() { _ = r.Close() }()
	buf := make([]MartRow, 1024)
	for {
		n, err := r.Read(buf)
		for i := range n {
			if ferr := fn(buf[i]); ferr != nil {
				return ferr
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("cost: read %s: %w", path, err)
		}
	}
}

// LoadInput identifies the mart file of one billing period of one source.
type LoadInput struct {
	SourceID      string
	BillingPeriod time.Time // first day of the month, UTC
	RunID         string
	MartPath      string
	ExecutionID   string // source delivery, recorded as the watermark
	SourceRows    int64
}

var martColumns = []string{
	"source_id", "billing_period", "usage_date", "billing_account_id", "sub_account_id", "sub_account_name",
	"service_code", "service_name", "region_id", "charge_category", "usage_type", "allocation_tags",
	"currency", "billed_cost", "effective_cost", "list_cost", "line_items", "run_id",
}

var currencyPattern = regexp.MustCompile(`^[A-Z]{3}$`)

// LoadPeriod replaces the mart rows of one billing period of one source with
// the rows of in.MartPath and records the source watermark, in a single
// transaction. Readers see either the old or the new period, never a mix.
func LoadPeriod(ctx context.Context, pool *pgxpool.Pool, tenant tenancy.ID, in LoadInput) (int64, error) {
	if in.BillingPeriod.Day() != 1 {
		return 0, fmt.Errorf("cost: billing period %v is not the first day of a month", in.BillingPeriod)
	}
	var loaded int64
	err := db.InTenantTx(ctx, pool, tenant, func(tx pgx.Tx) error {
		// COPY FROM is not allowed on tables with row level security, so the
		// rows go to a temporary table first and then through RLS with INSERT.
		// INCLUDING DEFAULTS fills tenant_id from the transaction's tenant.
		if _, err := tx.Exec(ctx, `CREATE TEMP TABLE mart_load (LIKE ct.mart_cost_daily INCLUDING DEFAULTS) ON COMMIT DROP`); err != nil {
			return fmt.Errorf("create load table: %w", err)
		}
		rows, err := martRows(in)
		if err != nil {
			return err
		}
		n, err := tx.CopyFrom(ctx, pgx.Identifier{"mart_load"}, martColumns, pgx.CopyFromRows(rows))
		if err != nil {
			return fmt.Errorf("copy mart rows: %w", err)
		}
		if _, err := tx.Exec(ctx, `DELETE FROM ct.mart_cost_daily WHERE source_id = $1 AND billing_period = $2`,
			in.SourceID, in.BillingPeriod); err != nil {
			return fmt.Errorf("delete previous rows: %w", err)
		}
		cols := "source_id, billing_period, usage_date, billing_account_id, sub_account_id, sub_account_name, " +
			"service_code, service_name, region_id, charge_category, usage_type, allocation_tags, currency, " +
			"billed_cost, effective_cost, list_cost, line_items, run_id"
		if _, err := tx.Exec(ctx, `INSERT INTO ct.mart_cost_daily (`+cols+`) SELECT `+cols+` FROM mart_load`); err != nil {
			return fmt.Errorf("insert mart rows: %w", err)
		}
		loaded = n
		return dbgen.New(tx).UpsertSourcePartition(ctx, dbgen.UpsertSourcePartitionParams{
			SourceID: in.SourceID, BillingPeriod: in.BillingPeriod, ExecutionID: in.ExecutionID,
			RowCount: in.SourceRows, RunID: in.RunID,
		})
	})
	return loaded, err
}

// martRows reads and validates the mart file. A period of a cell is at most
// a few hundred thousand rows, so it is held in memory for one COPY.
func martRows(in LoadInput) ([][]any, error) {
	var rows [][]any
	err := ReadMartFile(in.MartPath, func(r MartRow) error {
		row, err := toCopyRow(in, r)
		if err != nil {
			return fmt.Errorf("cost: mart row %d: %w", len(rows)+1, err)
		}
		rows = append(rows, row)
		return nil
	})
	return rows, err
}

func toCopyRow(in LoadInput, r MartRow) ([]any, error) {
	str := func(p *string) string {
		if p == nil {
			return ""
		}
		return *p
	}
	if r.UsageDate == nil {
		return nil, errors.New("usage_date is null")
	}
	day, err := time.Parse("2006-01-02", *r.UsageDate)
	if err != nil {
		return nil, fmt.Errorf("usage_date %q: %w", *r.UsageDate, err)
	}
	currency := str(r.Currency)
	if !currencyPattern.MatchString(currency) {
		return nil, fmt.Errorf("invalid currency %q", currency)
	}
	if r.LineItems == nil || *r.LineItems <= 0 {
		return nil, errors.New("line_items must be positive")
	}
	tags, err := NormalizeTags(str(r.AllocationTags))
	if err != nil {
		return nil, err
	}
	var amounts [3]pgtype.Numeric
	for i, s := range []*string{r.BilledCost, r.EffectiveCost, r.ListCost} {
		if s == nil {
			return nil, errors.New("an amount is null")
		}
		if err := amounts[i].Scan(*s); err != nil {
			return nil, fmt.Errorf("amount %q: %w", *s, err)
		}
	}
	return []any{
		in.SourceID, in.BillingPeriod, day, str(r.BillingAccountID), str(r.SubAccountID), str(r.SubAccountName),
		str(r.ServiceCode), str(r.ServiceName), str(r.RegionID), str(r.ChargeCategory), str(r.UsageType), tags,
		currency, amounts[0], amounts[1], amounts[2], *r.LineItems, in.RunID,
	}, nil
}

// NormalizeTags drops null and empty values from a JSON object of tags and
// re-encodes it with sorted keys, so equal tag sets have equal JSON.
func NormalizeTags(raw string) (json.RawMessage, error) {
	if raw == "" {
		return json.RawMessage(`{}`), nil
	}
	var m map[string]*string
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return nil, fmt.Errorf("allocation_tags %q: %w", raw, err)
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		if v != nil && *v != "" {
			out[k] = *v
		}
	}
	b, err := json.Marshal(out)
	return b, err
}
