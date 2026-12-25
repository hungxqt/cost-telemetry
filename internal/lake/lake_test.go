package lake

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/hungxqt/cost-telemetry/internal/blob"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

func TestPublishOrderAndCarryOver(t *testing.T) {
	ctx := context.Background()
	root, err := blob.NewFS(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	l, err := ForTenant(root, tenancy.ID("tenant-a"))
	if err != nil {
		t.Fatal(err)
	}
	if cur, err := l.Current(ctx); err != nil || cur != nil {
		t.Fatalf("empty lake: Current = %v, %v", cur, err)
	}

	write := func(run, period, content string) File {
		local := filepath.Join(t.TempDir(), "f.parquet")
		if err := os.WriteFile(local, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		key := GoldKey(run, TableFocusCost, "src", period, "part-0.parquet")
		n, sum, err := l.Upload(ctx, key, local)
		if err != nil {
			t.Fatal(err)
		}
		return File{Table: TableFocusCost, SourceID: "src", BillingPeriod: period, Key: key, Bytes: n, SHA256: sum, RunID: run}
	}

	m1 := Next(nil, "run-1", []File{write("run-1", "2026-10", "a"), write("run-1", "2026-11", "b")})
	if err := l.Publish(ctx, m1); err != nil {
		t.Fatal(err)
	}
	m2 := Next(m1, "run-2", []File{write("run-2", "2026-11", "c")})
	if err := l.Publish(ctx, m2); err != nil {
		t.Fatal(err)
	}

	cur, err := l.Current(ctx)
	if err != nil || cur.RunID != "run-2" || cur.PreviousRunID != "run-1" {
		t.Fatalf("Current = %+v, %v", cur, err)
	}
	if len(cur.Files) != 2 {
		t.Fatalf("manifest has %d files, want 2", len(cur.Files))
	}
	if f, _ := cur.Lookup(TableFocusCost, "src", "2026-10"); f.RunID != "run-1" {
		t.Errorf("unchanged period must be carried over from run-1, got %+v", f)
	}
	f, _ := cur.Lookup(TableFocusCost, "src", "2026-11")
	if f.RunID != "run-2" {
		t.Errorf("changed period must come from run-2, got %+v", f)
	}
	dst := filepath.Join(t.TempDir(), "out")
	if err := l.Download(ctx, f.Key, dst, f.SHA256); err != nil {
		t.Fatal(err)
	}
	if err := l.Download(ctx, f.Key, dst, "0000"); err == nil {
		t.Error("a checksum mismatch must fail")
	}

	// A run that started from run-1 must not overwrite run-2.
	stale := Next(m1, "run-3", nil)
	if err := l.Publish(ctx, stale); !errors.Is(err, ErrConcurrentPublish) {
		t.Errorf("stale publish error = %v, want ErrConcurrentPublish", err)
	}
}

func TestSegment(t *testing.T) {
	if Segment("exec-123_A.b") != "exec-123_A.b" {
		t.Error("safe segment changed")
	}
	for _, bad := range []string{"", "..", "a/b", "a b", "x\\y"} {
		s := Segment(bad)
		if s == bad || blob.ValidKey(s) != nil {
			t.Errorf("Segment(%q) = %q, want a safe hash", bad, s)
		}
	}
}
