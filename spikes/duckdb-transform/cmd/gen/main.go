// Command gen writes synthetic CUR 2.0 or VPC Flow Logs Parquet files.
//
//	gen cur  -out /data/cur-daily -accounts 50 -resources 400 -granularity daily
//	gen flow -out /data/flow -accounts 50 -interfaces 100 -records 20000000
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/parquet-go/parquet-go"

	"github.com/hungxqt/cost-telemetry/spikes/duckdb-transform/dataset"
)

func main() {
	if len(os.Args) < 2 {
		fail(errors.New("usage: gen cur|flow [flags]"))
	}
	var err error
	switch os.Args[1] {
	case "cur":
		err = genCUR(os.Args[2:])
	case "flow":
		err = genFlow(os.Args[2:])
	case "clean":
		err = clean(os.Args[2:])
	default:
		err = fmt.Errorf("unknown dataset %q", os.Args[1])
	}
	if err != nil {
		fail(err)
	}
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "gen:", err)
	os.Exit(1)
}

// clean removes run output under /data/lake; the runtime image has no shell.
func clean(args []string) error {
	for _, p := range args {
		abs := filepath.Clean(p)
		if !strings.HasPrefix(abs, "/data/lake/") {
			return fmt.Errorf("refusing to remove %q: only paths under /data/lake/ are allowed", p)
		}
		if err := os.RemoveAll(abs); err != nil {
			return err
		}
	}
	return nil
}

func genCUR(args []string) error {
	fs := flag.NewFlagSet("cur", flag.ExitOnError)
	out := fs.String("out", "", "output directory")
	accounts := fs.Int("accounts", 50, "number of usage accounts")
	resources := fs.Int("resources", 400, "resources per account")
	granularity := fs.String("granularity", "daily", "daily or hourly")
	month := fs.String("month", "2026-11", "billing period, YYYY-MM")
	rowsPerFile := fs.Int("rows-per-file", 1_000_000, "rows per Parquet file")
	seed := fs.Uint64("seed", 1, "random seed")
	_ = fs.Parse(args)
	if *out == "" {
		return errors.New("-out is required")
	}
	m, err := time.Parse("2006-01", *month)
	if err != nil {
		return fmt.Errorf("parse -month: %w", err)
	}
	cfg := dataset.CURConfig{
		Accounts: *accounts, ResourcesPerAccount: *resources,
		Hourly: *granularity == "hourly", Month: m, Seed: *seed,
	}
	w := newFileWriter[dataset.CURRow](*out, "cur", *rowsPerFile)
	start := time.Now()
	if err := dataset.GenerateCUR(cfg, w.add); err != nil {
		return err
	}
	return w.finish(start)
}

func genFlow(args []string) error {
	fs := flag.NewFlagSet("flow", flag.ExitOnError)
	out := fs.String("out", "", "output directory")
	accounts := fs.Int("accounts", 50, "number of accounts")
	interfaces := fs.Int("interfaces", 100, "network interfaces per account")
	records := fs.Int("records", 20_000_000, "flow records")
	day := fs.String("day", "2026-11-15", "day, YYYY-MM-DD")
	rowsPerFile := fs.Int("rows-per-file", 2_000_000, "rows per Parquet file")
	seed := fs.Uint64("seed", 1, "random seed")
	_ = fs.Parse(args)
	if *out == "" {
		return errors.New("-out is required")
	}
	d, err := time.Parse("2006-01-02", *day)
	if err != nil {
		return fmt.Errorf("parse -day: %w", err)
	}
	cfg := dataset.FlowConfig{
		Accounts: *accounts, InterfacesPerAccount: *interfaces,
		Records: *records, Day: d, Seed: *seed,
	}
	w := newFileWriter[dataset.FlowRow](*out, "flow", *rowsPerFile)
	start := time.Now()
	if err := dataset.GenerateFlow(cfg, w.add); err != nil {
		return err
	}
	return w.finish(start)
}

// fileWriter batches rows and rotates Parquet files every rowsPerFile rows.
type fileWriter[T any] struct {
	dir, prefix string
	rowsPerFile int
	batch       []T
	f           *os.File
	w           *parquet.GenericWriter[T]
	inFile      int
	files       int
	rows        int
}

func newFileWriter[T any](dir, prefix string, rowsPerFile int) *fileWriter[T] {
	return &fileWriter[T]{dir: dir, prefix: prefix, rowsPerFile: rowsPerFile, batch: make([]T, 0, 8192)}
}

func (fw *fileWriter[T]) add(r *T) error {
	fw.batch = append(fw.batch, *r)
	if len(fw.batch) == cap(fw.batch) {
		return fw.flush()
	}
	return nil
}

func (fw *fileWriter[T]) flush() error {
	if len(fw.batch) == 0 {
		return nil
	}
	if fw.w == nil {
		if err := os.MkdirAll(fw.dir, 0o755); err != nil {
			return err
		}
		f, err := os.Create(filepath.Join(fw.dir, fmt.Sprintf("%s-%05d.snappy.parquet", fw.prefix, fw.files)))
		if err != nil {
			return err
		}
		fw.f = f
		fw.w = parquet.NewGenericWriter[T](f, parquet.Compression(&parquet.Snappy), parquet.MaxRowsPerRowGroup(500_000))
		fw.files++
	}
	if _, err := fw.w.Write(fw.batch); err != nil {
		return err
	}
	fw.inFile += len(fw.batch)
	fw.rows += len(fw.batch)
	fw.batch = fw.batch[:0]
	if fw.inFile >= fw.rowsPerFile {
		return fw.closeFile()
	}
	return nil
}

func (fw *fileWriter[T]) closeFile() error {
	if fw.w == nil {
		return nil
	}
	if err := fw.w.Close(); err != nil {
		return err
	}
	if err := fw.f.Close(); err != nil {
		return err
	}
	fw.w, fw.f, fw.inFile = nil, nil, 0
	return nil
}

func (fw *fileWriter[T]) finish(start time.Time) error {
	if err := fw.flush(); err != nil {
		return err
	}
	if err := fw.closeFile(); err != nil {
		return err
	}
	var size int64
	entries, err := os.ReadDir(fw.dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if info, err := e.Info(); err == nil {
			size += info.Size()
		}
	}
	return json.NewEncoder(os.Stdout).Encode(map[string]any{
		"dataset": fw.prefix, "dir": fw.dir, "rows": fw.rows, "files": fw.files,
		"bytes": size, "seconds": time.Since(start).Seconds(),
	})
}
