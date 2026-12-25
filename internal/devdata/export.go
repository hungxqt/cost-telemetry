package devdata

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/parquet-go/parquet-go"
)

// ExportOptions describes a synthetic Data Export to write.
type ExportOptions struct {
	// Dir is the local export root, which ends with the export name.
	Dir string
	// URI is the export URI written into manifest dataFiles, for example
	// file:///data/exports/sample-cur. It must end with the export name.
	URI string
	// Months is the number of billing periods, ending with the month of Until.
	Months int
	// Until ends the data (exclusive); the last period is partial.
	Until               time.Time
	Accounts            int
	ResourcesPerAccount int
	Hourly              bool
	Seed                uint64
	// GrowthPercent adds usage growth per month, for example 3 for 3%.
	GrowthPercent int
	RowsPerFile   int
}

// PeriodSummary describes one written billing period.
type PeriodSummary struct {
	Period      string `json:"billing_period"`
	ExecutionID string `json:"execution_id"`
	Rows        int64  `json:"rows"`
	Files       int    `json:"files"`
}

type manifest struct {
	ExecutionID    string           `json:"executionId"`
	ExportARN      string           `json:"exportArn"`
	Columns        []map[string]any `json:"columns"`
	DataFiles      []string         `json:"dataFiles"`
	AdditionalOut  []any            `json:"additionalOutputFiles"`
	AdditionalInfo map[string]int64 `json:"additionalInfo"`
}

// WriteExport writes the data files and manifests of every billing period.
func WriteExport(opt ExportOptions) ([]PeriodSummary, error) {
	name := filepath.Base(opt.Dir)
	if opt.URI == "" || !strings.HasSuffix(strings.TrimRight(opt.URI, "/"), "/"+name) {
		return nil, fmt.Errorf("devdata: URI %q must end with the export name %q", opt.URI, name)
	}
	if opt.Months < 1 || opt.Months > 60 {
		return nil, errors.New("devdata: months must be in [1, 60]")
	}
	if opt.Until.IsZero() {
		return nil, errors.New("devdata: Until is required")
	}
	if opt.RowsPerFile <= 0 {
		opt.RowsPerFile = 500_000
	}
	last := time.Date(opt.Until.Year(), opt.Until.Month(), 1, 0, 0, 0, 0, time.UTC)
	columns := columnList()
	var out []PeriodSummary
	for i := opt.Months - 1; i >= 0; i-- {
		month := last.AddDate(0, -i, 0)
		period := month.Format("2006-01")
		dataDir := filepath.Join(opt.Dir, "data", "BILLING_PERIOD="+period)
		if err := os.RemoveAll(dataDir); err != nil {
			return nil, err
		}
		w := &chunkWriter{dir: dataDir, name: name, rowsPerFile: opt.RowsPerFile}
		cfg := CURConfig{
			Accounts: opt.Accounts, ResourcesPerAccount: opt.ResourcesPerAccount, Hourly: opt.Hourly,
			Month: month, Until: opt.Until, Seed: opt.Seed,
			Scale: 1 + float64(opt.GrowthPercent*(opt.Months-1-i))/100,
		}
		if err := GenerateCUR(cfg, w.add); err != nil {
			return nil, err
		}
		if err := w.close(); err != nil {
			return nil, err
		}
		sum := sha256.Sum256(fmt.Appendf(nil, "%d|%s|%s|%d", opt.Seed, period, opt.Until.UTC().Format(time.RFC3339), w.rows))
		exec := hex.EncodeToString(sum[:16])
		m := manifest{
			ExecutionID:    exec,
			ExportARN:      "arn:aws:bcm-data-exports:us-east-1:210000000000:export/" + name,
			Columns:        columns,
			AdditionalOut:  []any{},
			AdditionalInfo: map[string]int64{"rowCount": w.rows},
		}
		for _, f := range w.files {
			m.DataFiles = append(m.DataFiles, strings.TrimRight(opt.URI, "/")+"/data/BILLING_PERIOD="+period+"/"+f)
		}
		metaDir := filepath.Join(opt.Dir, "metadata", "BILLING_PERIOD="+period)
		if err := os.MkdirAll(metaDir, 0o750); err != nil {
			return nil, err
		}
		b, err := json.MarshalIndent(m, "", "  ")
		if err != nil {
			return nil, err
		}
		// Written last, as Data Exports does once every data file is delivered.
		if err := os.WriteFile(filepath.Join(metaDir, name+"-Manifest.json"), b, 0o600); err != nil {
			return nil, err
		}
		out = append(out, PeriodSummary{Period: period, ExecutionID: exec, Rows: w.rows, Files: len(w.files)})
	}
	return out, nil
}

func columnList() []map[string]any {
	var cols []map[string]any
	for _, f := range parquet.SchemaOf(CURRow{}).Fields() {
		cols = append(cols, map[string]any{"name": f.Name(), "type": strings.ToLower(f.Type().String())})
	}
	return cols
}

// chunkWriter writes <name>-00001.snappy.parquet, <name>-00002..., rotating
// every rowsPerFile rows.
type chunkWriter struct {
	dir, name   string
	rowsPerFile int
	batch       []CURRow
	f           *os.File
	w           *parquet.GenericWriter[CURRow]
	inFile      int
	rows        int64
	files       []string
}

func (c *chunkWriter) add(r *CURRow) error {
	c.batch = append(c.batch, *r)
	if len(c.batch) >= min(4096, c.rowsPerFile-c.inFile) {
		return c.flush()
	}
	return nil
}

func (c *chunkWriter) flush() error {
	if len(c.batch) == 0 {
		return nil
	}
	if c.w == nil {
		if err := os.MkdirAll(c.dir, 0o750); err != nil {
			return err
		}
		file := fmt.Sprintf("%s-%05d.snappy.parquet", c.name, len(c.files)+1)
		f, err := os.Create(filepath.Join(c.dir, file)) //nolint:gosec // generated path under the caller's directory
		if err != nil {
			return err
		}
		c.f, c.files = f, append(c.files, file)
		c.w = parquet.NewGenericWriter[CURRow](f, parquet.Compression(&parquet.Snappy), parquet.MaxRowsPerRowGroup(250_000))
	}
	if _, err := c.w.Write(c.batch); err != nil {
		return err
	}
	c.inFile += len(c.batch)
	c.rows += int64(len(c.batch))
	c.batch = c.batch[:0]
	if c.inFile >= c.rowsPerFile {
		return c.closeFile()
	}
	return nil
}

func (c *chunkWriter) closeFile() error {
	if c.w == nil {
		return nil
	}
	err := c.w.Close()
	if cerr := c.f.Close(); err == nil {
		err = cerr
	}
	c.w, c.f, c.inFile = nil, nil, 0
	return err
}

func (c *chunkWriter) close() error {
	if err := c.flush(); err != nil {
		return err
	}
	return c.closeFile()
}
