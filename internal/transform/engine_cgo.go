//go:build cgo

package transform

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/duckdb/duckdb-go/v2"
)

// Available reports whether this binary includes DuckDB.
const Available = true

// Engine is an embedded DuckDB database with one connection.
type Engine struct {
	opts      Options
	workDir   string
	connector *duckdb.Connector
	db        *sql.DB
}

// Open starts an in-memory DuckDB limited to opts.WorkDir.
func Open(opts Options) (*Engine, error) {
	if err := opts.validate(); err != nil {
		return nil, err
	}
	work, err := filepath.Abs(opts.WorkDir)
	if err != nil {
		return nil, err
	}
	tmp := filepath.Join(work, "duckdb-tmp")
	if err := os.MkdirAll(tmp, 0o750); err != nil {
		return nil, err
	}
	dir := filepath.ToSlash(work) + "/"
	init := []string{
		"SET TimeZone = 'UTC'",
		fmt.Sprintf("SET threads = %d", opts.Threads),
		"SET memory_limit = " + quoteLiteral(opts.MemoryLimit),
		"SET temp_directory = " + quoteLiteral(filepath.ToSlash(tmp)),
		"SET preserve_insertion_order = false",
		"SET autoinstall_known_extensions = false",
		"SET autoload_known_extensions = false",
		"SET allowed_directories = [" + quoteLiteral(dir) + "]",
		"SET enable_external_access = false",
		"CREATE OR REPLACE MACRO ct_dec(x) AS coalesce(CAST(CAST(x AS VARCHAR) AS DECIMAL(38,10)), CAST(0 AS DECIMAL(38,10)))",
		// ISO 8601 text with or without seconds (Azure FOCUS 1.0 and 1.0r2), or a typed timestamp, as UTC.
		"CREATE OR REPLACE MACRO ct_ts(x) AS CAST(CAST(regexp_replace(CAST(x AS VARCHAR), " +
			"'^([0-9]{4}-[0-9]{2}-[0-9]{2}[T ][0-9]{2}:[0-9]{2})(Z|[+-][0-9]{2}:?[0-9]{2})?$', '\\1:00\\2') AS TIMESTAMPTZ) AS TIMESTAMP)",
		"CREATE OR REPLACE MACRO ct_try_ts(x) AS TRY_CAST(TRY_CAST(regexp_replace(CAST(x AS VARCHAR), " +
			"'^([0-9]{4}-[0-9]{2}-[0-9]{2}[T ][0-9]{2}:[0-9]{2})(Z|[+-][0-9]{2}:?[0-9]{2})?$', '\\1:00\\2') AS TIMESTAMPTZ) AS TIMESTAMP)",
		// A JSON object of tags (with or without braces) as a map; NULL, '' and {} are no tags.
		"CREATE OR REPLACE MACRO ct_tags(x) AS CASE WHEN x IS NULL OR trim(CAST(x AS VARCHAR)) IN ('', '{}', 'null') " +
			"THEN CAST(MAP {} AS MAP(VARCHAR, VARCHAR)) " +
			"WHEN left(trim(CAST(x AS VARCHAR)), 1) = '{' THEN CAST(CAST(CAST(x AS VARCHAR) AS JSON) AS MAP(VARCHAR, VARCHAR)) " +
			"ELSE CAST(CAST('{' || CAST(x AS VARCHAR) || '}' AS JSON) AS MAP(VARCHAR, VARCHAR)) END",
		"SET lock_configuration = true",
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
		return nil, fmt.Errorf("transform: open DuckDB: %w", err)
	}
	db := sql.OpenDB(connector)
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	if err := db.PingContext(context.Background()); err != nil {
		_ = db.Close()
		_ = connector.Close()
		return nil, fmt.Errorf("transform: initialise DuckDB: %w", err)
	}
	return &Engine{opts: opts, workDir: work, connector: connector, db: db}, nil
}

// Close releases the database.
func (e *Engine) Close() error {
	err := e.db.Close()
	if cerr := e.connector.Close(); err == nil {
		err = cerr
	}
	return err
}

// Version returns the DuckDB version string.
func (e *Engine) Version(ctx context.Context) (string, error) {
	var v string
	err := e.db.QueryRowContext(ctx, "SELECT version()").Scan(&v)
	return v, err
}

func (e *Engine) inWorkDir(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(e.workDir, abs)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("transform: %s is outside the work directory", p)
	}
	return filepath.ToSlash(abs), nil
}

// BuildCURPeriod writes focus_cost.parquet and mart_cost_daily.parquet for
// one billing period into in.OutDir.
func (e *Engine) BuildCURPeriod(ctx context.Context, in CURInput) (CURResult, error) {
	if err := in.validate(); err != nil {
		return CURResult{}, err
	}
	files := make([]string, 0, len(in.Files))
	for _, f := range in.Files {
		p, err := e.inWorkDir(f)
		if err != nil {
			return CURResult{}, err
		}
		files = append(files, quoteLiteral(p))
	}
	outDir, err := e.inWorkDir(in.OutDir)
	if err != nil {
		return CURResult{}, err
	}
	if err := os.MkdirAll(outDir, 0o750); err != nil {
		return CURResult{}, err
	}
	source := "read_parquet([" + strings.Join(files, ", ") + "], union_by_name = true)"

	present, err := e.columns(ctx, source)
	if err != nil {
		return CURResult{}, err
	}
	projection, err := sourceProjection(present)
	if err != nil {
		return CURResult{}, err
	}
	// projection holds identifiers from the fixed column table; source holds
	// file paths quoted with quoteLiteral after the work directory check.
	if _, err := e.db.ExecContext(ctx, "CREATE OR REPLACE TEMP VIEW cur_src AS SELECT\n    "+projection+"\nFROM "+source); err != nil { //nolint:gosec // see above
		return CURResult{}, fmt.Errorf("transform: create source view: %w", err)
	}
	defer func() { _, _ = e.db.ExecContext(context.WithoutCancel(ctx), "DROP VIEW IF EXISTS cur_src") }()

	period := in.BillingPeriod.UTC().Format("2006-01-02")
	var outside int64
	err = e.db.QueryRowContext(ctx, `SELECT count(*) FROM cur_src
WHERE bill_billing_period_start_date IS NULL
   OR CAST(date_trunc('month', CAST(bill_billing_period_start_date AS TIMESTAMP)) AS DATE) <> DATE `+quoteLiteral(period)).Scan(&outside)
	if err != nil {
		return CURResult{}, fmt.Errorf("transform: check billing period: %w", err)
	}
	if outside > 0 {
		return CURResult{}, fmt.Errorf("transform: %d line items are not in billing period %s", outside, period[:7])
	}

	res := CURResult{
		FocusPath: filepath.Join(in.OutDir, "focus_cost.parquet"),
		MartPath:  filepath.Join(in.OutDir, "mart_cost_daily.parquet"),
	}
	focusSQL, err := render("cur_focus.sql", map[string]string{
		"aws_service_category": categoryCase("coalesce(product_servicecode, line_item_product_code)", awsServiceCategory),
	})
	if err != nil {
		return CURResult{}, err
	}
	if res.FocusRows, err = e.copyTo(ctx, focusSQL, outDir+"/focus_cost.parquet", "ROW_GROUP_SIZE 122880"); err != nil {
		return CURResult{}, fmt.Errorf("transform: write focus_cost: %w", err)
	}
	martSQL, err := render("cur_mart.sql", map[string]string{
		"focus":     quoteLiteral(outDir + "/focus_cost.parquet"),
		"tags_json": tagsJSON(in.TagKeys),
	})
	if err != nil {
		return CURResult{}, err
	}
	if res.MartRows, err = e.copyTo(ctx, martSQL, outDir+"/mart_cost_daily.parquet", ""); err != nil {
		return CURResult{}, fmt.Errorf("transform: write mart_cost_daily: %w", err)
	}
	return res, nil
}

func (e *Engine) columns(ctx context.Context, source string) (map[string]bool, error) {
	rows, err := e.db.QueryContext(ctx, "SELECT column_name FROM (DESCRIBE SELECT * FROM "+source+")") //nolint:gosec // source is built from quoted, checked paths
	if err != nil {
		return nil, fmt.Errorf("transform: read source schema: %w", err)
	}
	defer func() { _ = rows.Close() }()
	present := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		present[strings.ToLower(name)] = true
	}
	return present, rows.Err()
}

func (e *Engine) copyTo(ctx context.Context, query, path, extra string) (int64, error) {
	opts := "FORMAT parquet, COMPRESSION zstd"
	if extra != "" {
		opts += ", " + extra
	}
	r, err := e.db.ExecContext(ctx, "COPY ("+query+") TO "+quoteLiteral(path)+" ("+opts+")")
	if err != nil {
		return 0, err
	}
	return r.RowsAffected()
}
