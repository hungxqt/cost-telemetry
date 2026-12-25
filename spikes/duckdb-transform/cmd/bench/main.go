// Command bench runs one transformation option of the spike end to end and
// prints a JSON result line.
//
//	bench -mode duckdb   -workload cur  -input /data/cur-daily -lake /data/lake -pg $DSN
//	bench -mode postgres -workload flow -input /data/flow -pg $DSN
//
// Option (a) "duckdb": DuckDB reads the source Parquet, writes gold Parquet and
// a manifest, and Go copies the aggregated mart into PostgreSQL.
// Option (b) "postgres": Go copies the source Parquet into PostgreSQL staging
// tables and SQL in PostgreSQL builds the same mart.
package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/duckdb/duckdb-go/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/parquet-go/parquet-go"

	spike "github.com/hungxqt/cost-telemetry/spikes/duckdb-transform"
	"github.com/hungxqt/cost-telemetry/spikes/duckdb-transform/dataset"
)

const privateRegex = `^(10\.|192\.168\.|172\.(1[6-9]|2[0-9]|3[01])\.)`

type phase struct {
	Name    string  `json:"name"`
	Seconds float64 `json:"seconds"`
	Rows    int64   `json:"rows"`
}

type usage struct {
	MaxRSSBytes int64 `json:"max_rss_bytes"`
	CPUMillis   int64 `json:"cpu_millis"`
	// CgroupPeakBytes is the container's memory.peak; it includes page cache.
	CgroupPeakBytes int64 `json:"cgroup_memory_peak_bytes,omitempty"`
}

type martCheck struct {
	Rows     int64             `json:"rows"`
	Sums     map[string]string `json:"sums"`
	Checksum string            `json:"md5"`
}

type result struct {
	Mode          string    `json:"mode"`
	Workload      string    `json:"workload"`
	RunID         string    `json:"run_id"`
	InputFiles    int       `json:"input_files"`
	InputBytes    int64     `json:"input_bytes"`
	EngineVersion string    `json:"engine_version"`
	Extensions    []string  `json:"duckdb_loaded_extensions,omitempty"`
	Phases        []phase   `json:"phases"`
	TotalSeconds  float64   `json:"total_seconds"`
	Process       usage     `json:"process"`
	GoldBytes     int64     `json:"gold_bytes,omitempty"`
	PGStageBytes  int64     `json:"pg_staging_bytes,omitempty"`
	Mart          martCheck `json:"mart"`
}

type options struct {
	mode, workload, input, lake, dsn, runID, memLimit string
	threads, loaders                                  int
}

func main() {
	var o options
	flag.StringVar(&o.mode, "mode", "duckdb", "duckdb or postgres")
	flag.StringVar(&o.workload, "workload", "cur", "cur or flow")
	flag.StringVar(&o.input, "input", "", "directory with the source Parquet files")
	flag.StringVar(&o.lake, "lake", "/data/lake", "lake root for gold output (duckdb mode)")
	flag.StringVar(&o.dsn, "pg", os.Getenv("CT_SPIKE_PG"), "PostgreSQL connection string")
	flag.StringVar(&o.runID, "run-id", time.Now().UTC().Format("20060102T150405Z"), "run identifier")
	flag.StringVar(&o.memLimit, "memory-limit", "3GB", "DuckDB memory_limit")
	flag.IntVar(&o.threads, "threads", 2, "DuckDB threads")
	flag.IntVar(&o.loaders, "loaders", 2, "parallel COPY streams (postgres mode)")
	flag.Parse()
	if err := run(context.Background(), o); err != nil {
		fmt.Fprintln(os.Stderr, "bench:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, o options) error {
	if o.input == "" || o.dsn == "" {
		return errors.New("-input and -pg are required")
	}
	files, size, err := listParquet(o.input)
	if err != nil {
		return err
	}
	pool, err := pgxpool.New(ctx, o.dsn)
	if err != nil {
		return err
	}
	defer pool.Close()
	if err := setupPostgres(ctx, pool); err != nil {
		return fmt.Errorf("setup: %w", err)
	}

	res := result{Mode: o.mode, Workload: o.workload, RunID: o.runID, InputFiles: len(files), InputBytes: size}
	start := time.Now()
	switch o.mode + "/" + o.workload {
	case "duckdb/cur":
		err = duckCUR(ctx, o, pool, &res)
	case "duckdb/flow":
		err = duckFlow(ctx, o, pool, &res)
	case "postgres/cur":
		err = pgCUR(ctx, o, pool, files, &res)
	case "postgres/flow":
		err = pgFlow(ctx, o, pool, files, &res)
	default:
		err = fmt.Errorf("unknown mode/workload %s/%s", o.mode, o.workload)
	}
	if err != nil {
		return err
	}
	res.TotalSeconds = time.Since(start).Seconds()
	res.Process = readUsage()
	if res.Mart, err = checkMart(ctx, pool, o.workload, o.runID); err != nil {
		return fmt.Errorf("check mart: %w", err)
	}
	if res.EngineVersion == "" {
		_ = pool.QueryRow(ctx, "SHOW server_version").Scan(&res.EngineVersion)
		res.EngineVersion = "PostgreSQL " + res.EngineVersion
	}
	return json.NewEncoder(os.Stdout).Encode(res)
}

// timed runs fn and records it as a phase.
func timed(res *result, name string, fn func() (int64, error)) error {
	t := time.Now()
	n, err := fn()
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	res.Phases = append(res.Phases, phase{Name: name, Seconds: time.Since(t).Seconds(), Rows: n})
	return nil
}

func listParquet(dir string) ([]string, int64, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*.parquet"))
	if err != nil {
		return nil, 0, err
	}
	if len(files) == 0 {
		return nil, 0, fmt.Errorf("no Parquet files in %s", dir)
	}
	sort.Strings(files)
	var size int64
	for _, f := range files {
		info, err := os.Stat(f)
		if err != nil {
			return nil, 0, err
		}
		size += info.Size()
	}
	return files, size, nil
}

func readSQL(name string, vars map[string]string) (string, error) {
	b, err := spike.SQL.ReadFile("sql/" + name)
	if err != nil {
		return "", err
	}
	s := strings.ReplaceAll(string(b), "\r\n", "\n")
	for k, v := range vars {
		if strings.ContainsAny(v, "'\\") && k != "private" {
			return "", fmt.Errorf("unsafe value for %s", k)
		}
		s = strings.ReplaceAll(s, "{{"+k+"}}", v)
	}
	return s, nil
}

const setupSQL = `
CREATE TABLE IF NOT EXISTS spike_mart_cost_daily (
    run_id             text           NOT NULL,
    usage_date         date           NOT NULL,
    billing_account_id text           NOT NULL,
    sub_account_id     text           NOT NULL,
    service_name       text           NOT NULL,
    region_id          text           NOT NULL,
    charge_category    text           NOT NULL,
    tag_project        text           NOT NULL,
    billed_cost        numeric(38,10) NOT NULL,
    effective_cost     numeric(38,10) NOT NULL,
    list_cost          numeric(38,10) NOT NULL,
    line_items         bigint         NOT NULL
);
CREATE TABLE IF NOT EXISTS spike_mart_flow_hourly (
    run_id         text        NOT NULL,
    account_id     text        NOT NULL,
    vpc_id         text        NOT NULL,
    interface_id   text        NOT NULL,
    flow_direction text        NOT NULL,
    traffic_class  text        NOT NULL,
    hour_start     timestamptz NOT NULL,
    bytes          bigint      NOT NULL,
    packets        bigint      NOT NULL,
    flows          bigint      NOT NULL
);
CREATE OR REPLACE FUNCTION ct_dec(double precision) RETURNS numeric
    LANGUAGE sql IMMUTABLE PARALLEL SAFE
    AS $$ SELECT coalesce($1::text::numeric(38,10), 0::numeric(38,10)) $$;
`

func setupPostgres(ctx context.Context, pool *pgxpool.Pool) error {
	_, err := pool.Exec(ctx, setupSQL)
	return err
}

// ---- option (a): DuckDB ---------------------------------------------------

func openDuckDB(o options) (*sql.DB, *duckdb.Connector, error) {
	tmp := filepath.Join(o.lake, "tmp", o.runID)
	if err := os.MkdirAll(tmp, 0o755); err != nil {
		return nil, nil, err
	}
	init := []string{
		"SET autoinstall_known_extensions = false",
		"SET autoload_known_extensions = false",
		fmt.Sprintf("SET threads = %d", o.threads),
		fmt.Sprintf("SET memory_limit = '%s'", o.memLimit),
		fmt.Sprintf("SET temp_directory = '%s'", tmp),
		"SET preserve_insertion_order = false",
		"CREATE OR REPLACE MACRO ct_dec(x) AS coalesce(CAST(CAST(x AS VARCHAR) AS DECIMAL(38,10)), CAST(0 AS DECIMAL(38,10)))",
	}
	connector, err := duckdb.NewConnector("", func(ex driver.ExecerContext) error {
		for _, q := range init {
			if _, err := ex.ExecContext(context.Background(), q, nil); err != nil {
				return fmt.Errorf("%s: %w", q, err)
			}
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	db := sql.OpenDB(connector)
	db.SetMaxOpenConns(1)
	return db, connector, nil
}

func duckInfo(ctx context.Context, db *sql.DB, res *result) error {
	var v string
	if err := db.QueryRowContext(ctx, "SELECT version()").Scan(&v); err != nil {
		return err
	}
	res.EngineVersion = "DuckDB " + v
	rows, err := db.QueryContext(ctx, "SELECT extension_name FROM duckdb_extensions() WHERE loaded ORDER BY 1")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return err
		}
		res.Extensions = append(res.Extensions, n)
	}
	return rows.Err()
}

func duckCUR(ctx context.Context, o options, pool *pgxpool.Pool, res *result) error {
	db, connector, err := openDuckDB(o)
	if err != nil {
		return err
	}
	defer connector.Close()
	defer db.Close()
	if err := duckInfo(ctx, db, res); err != nil {
		return err
	}
	runDir := filepath.Join(o.lake, "gold", "runs", o.runID)
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		return err
	}
	focusPath := filepath.Join(runDir, "focus_cost.parquet")

	err = timed(res, "focus (read CUR, write gold Parquet)", func() (int64, error) {
		q, err := readSQL("duckdb/cur_focus.sql", map[string]string{"input": filepath.Join(o.input, "*.parquet")})
		if err != nil {
			return 0, err
		}
		r, err := db.ExecContext(ctx, fmt.Sprintf(
			"COPY (%s) TO '%s' (FORMAT parquet, COMPRESSION zstd, ROW_GROUP_SIZE 122880)", q, focusPath))
		if err != nil {
			return 0, err
		}
		return r.RowsAffected()
	})
	if err != nil {
		return err
	}
	var manifestRows int64
	if err := db.QueryRowContext(ctx, fmt.Sprintf("SELECT count(*) FROM read_parquet('%s')", focusPath)).Scan(&manifestRows); err != nil {
		return err
	}
	err = timed(res, "manifest + CURRENT", func() (int64, error) {
		return 1, publishRun(o.lake, o.runID, runDir, map[string]int64{"focus_cost.parquet": manifestRows})
	})
	if err != nil {
		return err
	}
	res.GoldBytes = dirSize(runDir)

	return timed(res, "mart (aggregate gold, COPY into PostgreSQL)", func() (int64, error) {
		q, err := readSQL("duckdb/cur_mart.sql", map[string]string{"gold": focusPath})
		if err != nil {
			return 0, err
		}
		rows, err := db.QueryContext(ctx, q)
		if err != nil {
			return 0, err
		}
		defer rows.Close()
		src := &sqlSource{rows: rows, scan: scanCostRow(o.runID)}
		return pool.CopyFrom(ctx, pgx.Identifier{"spike_mart_cost_daily"}, costMartColumns, src)
	})
}

func duckFlow(ctx context.Context, o options, pool *pgxpool.Pool, res *result) error {
	db, connector, err := openDuckDB(o)
	if err != nil {
		return err
	}
	defer connector.Close()
	defer db.Close()
	if err := duckInfo(ctx, db, res); err != nil {
		return err
	}
	runDir := filepath.Join(o.lake, "gold", "runs", o.runID)
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		return err
	}
	goldPath := filepath.Join(runDir, "flow_hourly.parquet")
	err = timed(res, "aggregate (read Flow Logs, write gold Parquet)", func() (int64, error) {
		q, err := readSQL("duckdb/flow_hourly.sql", map[string]string{
			"input": filepath.Join(o.input, "*.parquet"), "private": privateRegex,
		})
		if err != nil {
			return 0, err
		}
		r, err := db.ExecContext(ctx, fmt.Sprintf("COPY (%s) TO '%s' (FORMAT parquet, COMPRESSION zstd)", q, goldPath))
		if err != nil {
			return 0, err
		}
		return r.RowsAffected()
	})
	if err != nil {
		return err
	}
	res.GoldBytes = dirSize(runDir)
	return timed(res, "mart (COPY gold into PostgreSQL)", func() (int64, error) {
		rows, err := db.QueryContext(ctx, fmt.Sprintf(
			"SELECT account_id, vpc_id, interface_id, flow_direction, traffic_class, hour_start, bytes, packets, flows FROM read_parquet('%s')",
			goldPath))
		if err != nil {
			return 0, err
		}
		defer rows.Close()
		src := &sqlSource{rows: rows, scan: scanFlowRow(o.runID)}
		return pool.CopyFrom(ctx, pgx.Identifier{"spike_mart_flow_hourly"}, flowMartColumns, src)
	})
}

// publishRun writes manifest.json for the run, then moves gold/CURRENT to it.
// Readers only follow CURRENT, so they never see a partial run (ADR-0004).
func publishRun(lake, runID, runDir string, tables map[string]int64) error {
	type entry struct {
		Name   string `json:"name"`
		Rows   int64  `json:"rows"`
		Bytes  int64  `json:"bytes"`
		SHA256 string `json:"sha256"`
	}
	m := struct {
		RunID         string    `json:"run_id"`
		SchemaVersion int       `json:"schema_version"`
		CreatedAt     time.Time `json:"created_at"`
		Tables        []entry   `json:"tables"`
	}{RunID: runID, SchemaVersion: 1, CreatedAt: time.Now().UTC()}
	for name, rows := range tables {
		p := filepath.Join(runDir, name)
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		h := sha256.New()
		n, err := io.Copy(h, f)
		_ = f.Close()
		if err != nil {
			return err
		}
		m.Tables = append(m.Tables, entry{Name: name, Rows: rows, Bytes: n, SHA256: hex.EncodeToString(h.Sum(nil))})
	}
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(runDir, "manifest.json"), b, 0o644); err != nil {
		return err
	}
	current := filepath.Join(lake, "gold", "CURRENT")
	tmp := current + ".tmp"
	if err := os.WriteFile(tmp, []byte(runID+"\n"), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, current)
}

func dirSize(dir string) int64 {
	var total int64
	_ = filepath.WalkDir(dir, func(_ string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if info, err := d.Info(); err == nil {
				total += info.Size()
			}
		}
		return nil
	})
	return total
}

// sqlSource adapts database/sql rows (DuckDB) to pgx.CopyFromSource.
type sqlSource struct {
	rows *sql.Rows
	scan func(*sql.Rows) ([]any, error)
}

func (s *sqlSource) Next() bool             { return s.rows.Next() }
func (s *sqlSource) Values() ([]any, error) { return s.scan(s.rows) }
func (s *sqlSource) Err() error             { return s.rows.Err() }

var costMartColumns = []string{
	"run_id", "usage_date", "billing_account_id", "sub_account_id", "service_name", "region_id",
	"charge_category", "tag_project", "billed_cost", "effective_cost", "list_cost", "line_items",
}

var flowMartColumns = []string{
	"run_id", "account_id", "vpc_id", "interface_id", "flow_direction", "traffic_class",
	"hour_start", "bytes", "packets", "flows",
}

func scanCostRow(runID string) func(*sql.Rows) ([]any, error) {
	return func(rows *sql.Rows) ([]any, error) {
		var (
			day                                         time.Time
			billing, sub, service, region, cat, project string
			billed, effective, list                     string
			items                                       int64
		)
		if err := rows.Scan(&day, &billing, &sub, &service, &region, &cat, &project, &billed, &effective, &list, &items); err != nil {
			return nil, err
		}
		var nb, ne, nl pgtype.Numeric
		for _, p := range []struct {
			dst *pgtype.Numeric
			src string
		}{{&nb, billed}, {&ne, effective}, {&nl, list}} {
			if err := p.dst.Scan(p.src); err != nil {
				return nil, fmt.Errorf("decimal %q: %w", p.src, err)
			}
		}
		return []any{runID, day, billing, sub, service, region, cat, project, nb, ne, nl, items}, nil
	}
}

func scanFlowRow(runID string) func(*sql.Rows) ([]any, error) {
	return func(rows *sql.Rows) ([]any, error) {
		var (
			account, vpc, eni, dir, class string
			hour                          time.Time
			bytes, packets, flows         int64
		)
		if err := rows.Scan(&account, &vpc, &eni, &dir, &class, &hour, &bytes, &packets, &flows); err != nil {
			return nil, err
		}
		return []any{runID, account, vpc, eni, dir, class, hour, bytes, packets, flows}, nil
	}
}

// ---- option (b): PostgreSQL -----------------------------------------------

func execScript(ctx context.Context, pool *pgxpool.Pool, script, runID string) (int64, error) {
	var total int64
	for _, stmt := range splitStatements(script) {
		var args []any
		if strings.Contains(stmt, "$1") {
			args = []any{runID}
		}
		tag, err := pool.Exec(ctx, stmt, args...)
		if err != nil {
			return 0, fmt.Errorf("%.60s...: %w", stmt, err)
		}
		total = tag.RowsAffected()
	}
	return total, nil
}

func splitStatements(script string) []string {
	var out []string
	for _, part := range strings.Split(script, ";\n") {
		lines := strings.Split(part, "\n")
		var kept []string
		for _, l := range lines {
			if t := strings.TrimSpace(l); t != "" && !strings.HasPrefix(t, "--") {
				kept = append(kept, l)
			}
		}
		if len(kept) > 0 {
			out = append(out, strings.Join(kept, "\n"))
		}
	}
	return out
}

func pgCUR(ctx context.Context, o options, pool *pgxpool.Pool, files []string, res *result) error {
	stage, err := readSQL("postgres/cur_stage.sql", nil)
	if err != nil {
		return err
	}
	if _, err := execScript(ctx, pool, stage, o.runID); err != nil {
		return err
	}
	err = timed(res, "load (Go reads Parquet, COPY into staging)", func() (int64, error) {
		return copyFiles(ctx, pool, files, o.loaders, "stg_cur", curColumns, curValues)
	})
	if err != nil {
		return err
	}
	err = timed(res, "focus (CREATE TABLE AS in PostgreSQL)", func() (int64, error) {
		q, err := readSQL("postgres/cur_focus.sql", nil)
		if err != nil {
			return 0, err
		}
		return execScript(ctx, pool, q, o.runID)
	})
	if err != nil {
		return err
	}
	err = timed(res, "mart (aggregate in PostgreSQL)", func() (int64, error) {
		q, err := readSQL("postgres/cur_mart.sql", nil)
		if err != nil {
			return 0, err
		}
		return execScript(ctx, pool, q, o.runID)
	})
	if err != nil {
		return err
	}
	return pool.QueryRow(ctx,
		"SELECT pg_total_relation_size('stg_cur') + pg_total_relation_size('focus_cost')").Scan(&res.PGStageBytes)
}

func pgFlow(ctx context.Context, o options, pool *pgxpool.Pool, files []string, res *result) error {
	stage, err := readSQL("postgres/flow_stage.sql", nil)
	if err != nil {
		return err
	}
	if _, err := execScript(ctx, pool, stage, o.runID); err != nil {
		return err
	}
	err = timed(res, "load (Go reads Parquet, COPY into staging)", func() (int64, error) {
		return copyFiles(ctx, pool, files, o.loaders, "stg_flow", flowColumns, flowValues)
	})
	if err != nil {
		return err
	}
	err = timed(res, "mart (aggregate in PostgreSQL)", func() (int64, error) {
		q, err := readSQL("postgres/flow_aggregate.sql", map[string]string{"private": privateRegex})
		if err != nil {
			return 0, err
		}
		return execScript(ctx, pool, q, o.runID)
	})
	if err != nil {
		return err
	}
	return pool.QueryRow(ctx, "SELECT pg_total_relation_size('stg_flow')").Scan(&res.PGStageBytes)
}

// copyFiles loads Parquet files into a staging table with up to `workers`
// concurrent COPY streams, one file per stream at a time.
func copyFiles[T any](ctx context.Context, pool *pgxpool.Pool, files []string, workers int,
	table string, cols []string, values func(*T) []any) (int64, error) {
	var (
		mu    sync.Mutex
		total int64
		first error
		wg    sync.WaitGroup
	)
	queue := make(chan string)
	for range max(workers, 1) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for path := range queue {
				n, err := copyFile(ctx, pool, path, table, cols, values)
				mu.Lock()
				total += n
				if err != nil && first == nil {
					first = fmt.Errorf("%s: %w", filepath.Base(path), err)
				}
				mu.Unlock()
			}
		}()
	}
	for _, f := range files {
		queue <- f
	}
	close(queue)
	wg.Wait()
	return total, first
}

func copyFile[T any](ctx context.Context, pool *pgxpool.Pool, path, table string, cols []string, values func(*T) []any) (int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	r := parquet.NewGenericReader[T](f)
	defer r.Close()
	buf := make([]T, 4096)
	var n, i int
	done := false
	src := pgx.CopyFromFunc(func() ([]any, error) {
		for i >= n {
			if done {
				return nil, nil
			}
			var err error
			n, err = r.Read(buf)
			i = 0
			if errors.Is(err, io.EOF) {
				done = true
			} else if err != nil {
				return nil, err
			}
		}
		row := values(&buf[i])
		i++
		return row, nil
	})
	return pool.CopyFrom(ctx, pgx.Identifier{table}, cols, src)
}

var curColumns = []string{
	"bill_bill_type", "bill_billing_entity", "bill_billing_period_start_date", "bill_billing_period_end_date",
	"bill_invoice_id", "bill_invoicing_entity", "bill_payer_account_id", "bill_payer_account_name",
	"identity_line_item_id", "identity_time_interval", "line_item_availability_zone", "line_item_blended_cost",
	"line_item_blended_rate", "line_item_currency_code", "line_item_legal_entity", "line_item_line_item_description",
	"line_item_line_item_type", "line_item_operation", "line_item_product_code", "line_item_resource_id",
	"line_item_tax_type", "line_item_unblended_cost", "line_item_unblended_rate", "line_item_usage_account_id",
	"line_item_usage_account_name", "line_item_usage_amount", "line_item_usage_end_date", "line_item_usage_start_date",
	"line_item_usage_type", "pricing_currency", "pricing_public_on_demand_cost", "pricing_public_on_demand_rate",
	"pricing_term", "pricing_unit", "product", "product_instance_type", "product_product_family",
	"product_region_code", "product_servicecode", "product_sku", "reservation_effective_cost",
	"reservation_reservation_a_r_n", "reservation_unused_amortized_upfront_fee_for_billing_period",
	"reservation_unused_recurring_fee", "resource_tags", "savings_plan_savings_plan_a_r_n",
	"savings_plan_savings_plan_effective_cost", "savings_plan_savings_plan_rate",
	"savings_plan_total_commitment_to_date", "savings_plan_used_commitment",
}

func curValues(r *dataset.CURRow) []any {
	return []any{
		r.BillBillType, r.BillBillingEntity, r.BillBillingPeriodStartDate, r.BillBillingPeriodEndDate,
		r.BillInvoiceID, r.BillInvoicingEntity, r.BillPayerAccountID, r.BillPayerAccountName,
		r.IdentityLineItemID, r.IdentityTimeInterval, r.LineItemAvailabilityZone, r.LineItemBlendedCost,
		r.LineItemBlendedRate, r.LineItemCurrencyCode, r.LineItemLegalEntity, r.LineItemLineItemDescription,
		r.LineItemLineItemType, r.LineItemOperation, r.LineItemProductCode, r.LineItemResourceID,
		r.LineItemTaxType, r.LineItemUnblendedCost, r.LineItemUnblendedRate, r.LineItemUsageAccountID,
		r.LineItemUsageAccountName, r.LineItemUsageAmount, r.LineItemUsageEndDate, r.LineItemUsageStartDate,
		r.LineItemUsageType, r.PricingCurrency, r.PricingPublicOnDemandCost, r.PricingPublicOnDemandRate,
		r.PricingTerm, r.PricingUnit, r.Product, r.ProductInstanceType, r.ProductProductFamily,
		r.ProductRegionCode, r.ProductServicecode, r.ProductSku, r.ReservationEffectiveCost,
		r.ReservationReservationARN, r.ReservationUnusedAmortizedUpfrontFeeForBillingPer,
		r.ReservationUnusedRecurringFee, r.ResourceTags, r.SavingsPlanSavingsPlanARN,
		r.SavingsPlanSavingsPlanEffectiveCost, r.SavingsPlanSavingsPlanRate,
		r.SavingsPlanTotalCommitmentToDate, r.SavingsPlanUsedCommitment,
	}
}

var flowColumns = []string{
	"version", "account_id", "interface_id", "srcaddr", "dstaddr", "srcport", "dstport", "protocol",
	"packets", "bytes", "start", "end", "action", "log_status", "vpc_id", "subnet_id", "instance_id",
	"tcp_flags", "type", "pkt_srcaddr", "pkt_dstaddr", "region", "az_id", "flow_direction", "traffic_path",
}

func flowValues(r *dataset.FlowRow) []any {
	return []any{
		r.Version, r.AccountID, r.InterfaceID, r.SrcAddr, r.DstAddr, r.SrcPort, r.DstPort, r.Protocol,
		r.Packets, r.Bytes, r.Start, r.End, r.Action, r.LogStatus, r.VpcID, r.SubnetID, r.InstanceID,
		r.TCPFlags, r.Type, r.PktSrcAddr, r.PktDstAddr, r.Region, r.AzID, r.FlowDirection, r.TrafficPath,
	}
}

// ---- result check -----------------------------------------------------------

func checkMart(ctx context.Context, pool *pgxpool.Pool, workload, runID string) (martCheck, error) {
	var (
		q    string
		keys []string
	)
	switch workload {
	case "cur":
		keys = []string{"billed_cost", "effective_cost", "list_cost", "line_items"}
		q = `SELECT count(*),
		  coalesce(sum(billed_cost), 0)::text, coalesce(sum(effective_cost), 0)::text,
		  coalesce(sum(list_cost), 0)::text, coalesce(sum(line_items), 0)::text,
		  coalesce(md5(string_agg(concat_ws('|', usage_date, billing_account_id, sub_account_id, service_name,
		    region_id, charge_category, tag_project, billed_cost, effective_cost, list_cost, line_items), E'\n'
		    ORDER BY usage_date, billing_account_id, sub_account_id, service_name, region_id, charge_category, tag_project)), '')
		FROM spike_mart_cost_daily WHERE run_id = $1`
	default:
		keys = []string{"bytes", "packets", "flows", "unused"}
		q = `SELECT count(*), coalesce(sum(bytes), 0)::text, coalesce(sum(packets), 0)::text,
		  coalesce(sum(flows), 0)::text, '',
		  coalesce(md5(string_agg(concat_ws('|', account_id, vpc_id, interface_id, flow_direction, traffic_class,
		    hour_start, bytes, packets, flows), E'\n'
		    ORDER BY account_id, vpc_id, interface_id, flow_direction, traffic_class, hour_start)), '')
		FROM spike_mart_flow_hourly WHERE run_id = $1`
	}
	var (
		c          martCheck
		s1, s2, s3 string
		s4         string
	)
	if err := pool.QueryRow(ctx, q, runID).Scan(&c.Rows, &s1, &s2, &s3, &s4, &c.Checksum); err != nil {
		return c, err
	}
	c.Sums = map[string]string{keys[0]: s1, keys[1]: s2, keys[2]: s3}
	if keys[3] != "unused" {
		c.Sums[keys[3]] = s4
	}
	return c, nil
}
