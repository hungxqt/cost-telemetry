package cur

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/hungxqt/cost-telemetry/internal/blob"
)

func TestSplitExportURI(t *testing.T) {
	loc, name, err := SplitExportURI("s3://bucket/cur/prefix/my-export/")
	if err != nil || name != "my-export" || loc.Bucket != "bucket" || loc.Prefix != "cur/prefix/my-export" {
		t.Errorf("got %+v %q %v", loc, name, err)
	}
	if _, _, err := SplitExportURI("s3://bucket"); err == nil {
		t.Error("an export URI without the export name must be rejected")
	}
}

func TestExportReading(t *testing.T) {
	ctx := context.Background()
	fs, err := blob.NewFS(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	put := func(key, body string) {
		if err := fs.Put(ctx, key, bytes.NewReader([]byte(body)), int64(len(body))); err != nil {
			t.Fatal(err)
		}
	}
	put("metadata/BILLING_PERIOD=2026-10/exp-Manifest.json", `{"executionId":"e1","dataFiles":["s3://b/p/exp/data/BILLING_PERIOD=2026-10/exp-00001.snappy.parquet"],"additionalInfo":{"rowCount":5}}`)
	put("metadata/BILLING_PERIOD=2026-11/Manifest.json", `{"executionId":"e2","dataFiles":[]}`)
	put("metadata/BILLING_PERIOD=2026-11/20261201T000000Z-e2/Manifest.json", `{"executionId":"e2"}`)
	put("metadata/README.txt", "ignored")

	e, err := NewExport(fs, "exp")
	if err != nil {
		t.Fatal(err)
	}
	periods, err := e.Periods(ctx)
	if err != nil || len(periods) != 2 || FormatPeriod(periods[0]) != "2026-10" || FormatPeriod(periods[1]) != "2026-11" {
		t.Fatalf("Periods = %v, %v", periods, err)
	}
	m, err := e.Manifest(ctx, periods[0])
	if err != nil || m.ExecutionID != "e1" || m.AdditionalInfo.RowCount != 5 {
		t.Fatalf("Manifest = %+v, %v", m, err)
	}
	if m2, err := e.Manifest(ctx, periods[1]); err != nil || m2.ExecutionID != "e2" {
		t.Errorf("fallback Manifest.json: %+v, %v", m2, err)
	}
	if _, err := e.Manifest(ctx, time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)); err == nil {
		t.Error("a period without metadata must fail")
	}

	key, err := e.DataFileKey(m.DataFiles[0], periods[0])
	if err != nil || key != "data/BILLING_PERIOD=2026-10/exp-00001.snappy.parquet" {
		t.Errorf("DataFileKey = %q, %v", key, err)
	}
	for _, bad := range []string{
		"s3://b/p/other/data/BILLING_PERIOD=2026-10/x.parquet",                    // another export
		"s3://b/p/exp/data/BILLING_PERIOD=2026-11/exp-00001.snappy.parquet",       // another period
		"s3://b/p/exp/data/BILLING_PERIOD=2026-10/exp-00001.csv.gz",               // CSV
		"s3://b/p/exp/data/BILLING_PERIOD=2026-10/../../../secret.parquet",        // traversal
		"s3://b/p/exp/data/BILLING_PERIOD=2026-10/a/b/c/exp-00001.snappy.parquet", // too deep
	} {
		if _, err := e.DataFileKey(bad, periods[0]); err == nil {
			t.Errorf("DataFileKey accepted %q", bad)
		}
	}
	// A create-new delivery path has one execution directory.
	if _, err := e.DataFileKey("s3://b/p/exp/data/BILLING_PERIOD=2026-10/20261101T000000Z-abc/exp-00001.snappy.parquet", periods[0]); err != nil {
		t.Errorf("create-new delivery path rejected: %v", err)
	}
}
