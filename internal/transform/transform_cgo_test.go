//go:build cgo

package transform

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/parquet-go/parquet-go"

	"github.com/hungxqt/cost-telemetry/internal/cost"
	"github.com/hungxqt/cost-telemetry/internal/devdata"
	"github.com/hungxqt/cost-telemetry/internal/platform/money"
)

// dec applies the ADR-0011 rule: shortest round-trip text, then 10 decimals.
func dec(t *testing.T, f float64) money.Decimal {
	t.Helper()
	d, err := money.Parse(strconv.FormatFloat(f, 'g', -1, 64))
	if err != nil {
		t.Fatal(err)
	}
	return d.Round(10, money.HalfAwayFromZero)
}

func decp(t *testing.T, f *float64) money.Decimal {
	if f == nil {
		return money.Decimal{}
	}
	return dec(t, *f)
}

type totals struct{ billed, effective, list money.Decimal }

func expected(t *testing.T, files []string) (totals, int64) {
	t.Helper()
	var sum totals
	var n int64
	for _, path := range files {
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		r := parquet.NewGenericReader[devdata.CURRow](f)
		buf := make([]devdata.CURRow, 512)
		for {
			k, err := r.Read(buf)
			for _, row := range buf[:k] {
				n++
				billed := dec(t, row.LineItemUnblendedCost)
				eff := billed
				switch row.LineItemLineItemType {
				case "SavingsPlanCoveredUsage":
					eff = decp(t, row.SavingsPlanSavingsPlanEffectiveCost)
				case "SavingsPlanRecurringFee":
					eff = decp(t, row.SavingsPlanTotalCommitmentToDate).Sub(decp(t, row.SavingsPlanUsedCommitment))
				case "SavingsPlanNegation", "SavingsPlanUpfrontFee":
					eff = money.Decimal{}
				case "DiscountedUsage":
					eff = decp(t, row.ReservationEffectiveCost)
				case "RIFee":
					eff = decp(t, row.ReservationUnusedAmortizedUpfrontFeeForBillingPer).Add(decp(t, row.ReservationUnusedRecurringFee))
				}
				sum.billed = sum.billed.Add(billed)
				sum.effective = sum.effective.Add(eff)
				sum.list = sum.list.Add(dec(t, row.PricingPublicOnDemandCost))
			}
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
		}
		_ = r.Close()
		_ = f.Close()
	}
	return sum, n
}

func TestBuildCURPeriodIsExact(t *testing.T) {
	work := t.TempDir()
	exportDir := filepath.Join(work, "exports", "sample-cur")
	if _, err := devdata.WriteExport(devdata.ExportOptions{
		Dir: exportDir, URI: "file:///exports/sample-cur", Months: 2,
		Until:    time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
		Accounts: 4, ResourcesPerAccount: 25, Seed: 42, RowsPerFile: 2000,
	}); err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob(filepath.Join(exportDir, "data", "BILLING_PERIOD=2026-11", "*.parquet"))
	if err != nil || len(files) < 2 {
		t.Fatalf("expected several source files, got %v (%v)", files, err)
	}

	e, err := Open(Options{WorkDir: work, MemoryLimit: "512MB", Threads: 2})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = e.Close() }()
	v, err := e.Version(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("DuckDB %s", v)

	res, err := e.BuildCURPeriod(context.Background(), CURInput{
		Files: files, BillingPeriod: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC),
		TagKeys: []string{"user_project", "user_environment"}, OutDir: filepath.Join(work, "out"),
	})
	if err != nil {
		t.Fatal(err)
	}

	want, sourceRows := expected(t, files)
	if res.FocusRows != sourceRows {
		t.Errorf("focus rows = %d, source rows = %d", res.FocusRows, sourceRows)
	}
	var got totals
	var lineItems, martRows int64
	tagged := 0
	err = cost.ReadMartFile(res.MartPath, func(r cost.MartRow) error {
		martRows++
		for i, s := range []*string{r.BilledCost, r.EffectiveCost, r.ListCost} {
			d, err := money.Parse(*s)
			if err != nil {
				return err
			}
			switch i {
			case 0:
				got.billed = got.billed.Add(d)
			case 1:
				got.effective = got.effective.Add(d)
			default:
				got.list = got.list.Add(d)
			}
		}
		lineItems += *r.LineItems
		tags, err := cost.NormalizeTags(*r.AllocationTags)
		if err != nil {
			return err
		}
		if string(tags) != "{}" {
			tagged++
		}
		if *r.UsageDate < "2026-11-01" || *r.UsageDate > "2026-11-30" {
			t.Errorf("usage date %s outside the billing period", *r.UsageDate)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if martRows != res.MartRows || lineItems != sourceRows {
		t.Errorf("mart rows %d (reported %d), line items %d, source rows %d", martRows, res.MartRows, lineItems, sourceRows)
	}
	if !got.billed.Equal(want.billed) || !got.effective.Equal(want.effective) || !got.list.Equal(want.list) {
		t.Errorf("totals differ:\n got billed %s effective %s list %s\nwant billed %s effective %s list %s",
			got.billed, got.effective, got.list, want.billed, want.effective, want.list)
	}
	if got.effective.Equal(got.billed) {
		t.Error("effective cost equals billed cost; amortization did not apply")
	}
	if tagged == 0 {
		t.Error("no mart row carries allocation tags")
	}
	t.Logf("source rows %d, mart rows %d, billed %s, effective %s, list %s", sourceRows, martRows, got.billed, got.effective, got.list)

	// The previous month's files are not in November.
	octFiles, _ := filepath.Glob(filepath.Join(exportDir, "data", "BILLING_PERIOD=2026-10", "*.parquet"))
	if _, err := e.BuildCURPeriod(context.Background(), CURInput{
		Files: octFiles, BillingPeriod: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), OutDir: filepath.Join(work, "bad"),
	}); err == nil {
		t.Error("files of another billing period must be rejected")
	}
	// Inputs outside the work directory are rejected before DuckDB sees them.
	if _, err := e.BuildCURPeriod(context.Background(), CURInput{
		Files: []string{filepath.Join(os.TempDir(), "x.parquet")}, BillingPeriod: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC),
		OutDir: filepath.Join(work, "bad"),
	}); err == nil {
		t.Error("a file outside the work directory must be rejected")
	}
}
