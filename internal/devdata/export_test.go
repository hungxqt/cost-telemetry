package devdata

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/hungxqt/cost-telemetry/internal/blob"
	"github.com/hungxqt/cost-telemetry/internal/cur"
)

func TestWriteExportIsReadableByTheCollector(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "sample-cur")
	until := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	sum, err := WriteExport(ExportOptions{
		Dir: dir, URI: "file:///data/exports/sample-cur", Months: 3, Until: until,
		Accounts: 2, ResourcesPerAccount: 5, Seed: 7, RowsPerFile: 300,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(sum) != 3 || sum[0].Period != "2026-10" || sum[2].Period != "2026-12" {
		t.Fatalf("summary = %+v", sum)
	}
	if sum[0].Files < 2 {
		t.Errorf("expected chunked files with RowsPerFile=300, got %d", sum[0].Files)
	}

	store, err := blob.NewFS(dir)
	if err != nil {
		t.Fatal(err)
	}
	e, err := cur.NewExport(store, "sample-cur")
	if err != nil {
		t.Fatal(err)
	}
	periods, err := e.Periods(context.Background())
	if err != nil || len(periods) != 3 {
		t.Fatalf("Periods = %v, %v", periods, err)
	}
	m, err := e.Manifest(context.Background(), periods[0])
	if err != nil {
		t.Fatal(err)
	}
	if m.ExecutionID != sum[0].ExecutionID || m.AdditionalInfo.RowCount != sum[0].Rows || len(m.DataFiles) != sum[0].Files {
		t.Errorf("manifest %+v does not match summary %+v", m, sum[0])
	}
	for _, f := range m.DataFiles {
		key, err := e.DataFileKey(f, periods[0])
		if err != nil {
			t.Fatal(err)
		}
		r, err := store.Get(context.Background(), key)
		if err != nil {
			t.Errorf("data file %s: %v", key, err)
			continue
		}
		_ = r.Close()
	}

	// The same seed gives the same delivery; the partial month ends at Until.
	again, err := WriteExport(ExportOptions{
		Dir: dir, URI: "file:///data/exports/sample-cur", Months: 3, Until: until,
		Accounts: 2, ResourcesPerAccount: 5, Seed: 7, RowsPerFile: 300,
	})
	if err != nil {
		t.Fatal(err)
	}
	if again[1] != sum[1] {
		t.Errorf("generation is not deterministic: %+v vs %+v", again[1], sum[1])
	}
	if sum[2].Rows >= sum[1].Rows {
		t.Errorf("partial month has %d rows, full month %d", sum[2].Rows, sum[1].Rows)
	}
}
