package report

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/xuri/excelize/v2"

	"github.com/hungxqt/cost-telemetry/internal/chargeback"
	"github.com/hungxqt/cost-telemetry/internal/platform/money"
)

func dec(s string) money.Decimal {
	v, err := money.Parse(s)
	if err != nil {
		panic(err)
	}
	return v
}

func sample() Data {
	prev := dec("900")
	lines := []chargeback.Line{
		{No: 1, Kind: "usage", CostCenterID: "ENG", SubAccountID: "111111111111", ServiceCode: "AmazonEC2", Currency: "USD", Amount: dec("1000.004")},
		{No: 2, Kind: "adjustment", CostCenterID: "ENG", Description: "Hoàn tiền hỗ trợ", Currency: "USD", Amount: dec("-5")},
	}
	names := map[string]chargeback.CenterInfo{"ENG": {Name: "Kỹ thuật", GLAccount: "6100"}}
	return Data{Tenant: "acme", Kind: "monthly", Period: time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC), Locale: "vi",
		GeneratedAt: time.Date(2027, 4, 5, 1, 0, 0, 0, time.UTC), PeriodStatus: "locked",
		Totals:   []CurrencyTotal{{Currency: "USD", Billed: dec("1100"), Effective: dec("1000.004"), PreviousEffective: &prev}},
		Services: []Line{{Key: "AmazonEC2", Name: "Amazon Elastic Compute Cloud", Currency: "USD", Billed: dec("1100"), Effective: dec("1000.004")}},
		Accounts: []Line{{Key: "111111111111", Name: "ứng dụng", Currency: "USD", Billed: dec("1100"), Effective: dec("1000.004")}},
		Chargeback: &chargeback.VersionDetail{Version: chargeback.Version{Version: 2, Status: "approved", ContentHash: strings.Repeat("a", 64),
			SourceRuns: json.RawMessage(`{"payer":"run-1"}`)}, Lines: lines, Centers: chargeback.CenterTotals(lines, names), Names: names, Verified: true},
		Journal: []byte("billing_period,version\n2027-03,2\n"),
	}
}

func TestAmount(t *testing.T) {
	cases := map[string][2]string{"1234567.891": {"1.234.567,89", "1,234,567.89"}, "-0.005": {"0,00", "0.00"}, "-1000": {"-1.000,00", "-1,000.00"}, "12": {"12,00", "12.00"}}
	for in, want := range cases {
		if got := Amount(dec(in), "vi"); got != want[0] {
			t.Errorf("Amount(%s, vi) = %s, want %s", in, got, want[0])
		}
		if got := Amount(dec(in), "en"); got != want[1] {
			t.Errorf("Amount(%s, en) = %s, want %s", in, got, want[1])
		}
	}
}

func TestRenderExcelPDFAndPack(t *testing.T) {
	d := sample()
	x, err := XLSX(d)
	if err != nil {
		t.Fatal(err)
	}
	f, err := excelize.OpenReader(bytes.NewReader(x))
	if err != nil {
		t.Fatal(err)
	}
	sheets := f.GetSheetList()
	if len(sheets) != 6 || sheets[0] != "Tổng quan" {
		t.Errorf("sheets = %v", sheets)
	}
	if v, _ := f.GetCellValue("Chargeback theo cost center", "E2"); v != "995.00" && v != "995" {
		t.Errorf("chargeback total cell = %q", v)
	}
	_ = f.Close()

	p, err := PDF(d)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(p, []byte("%PDF-")) || len(p) < 2000 {
		t.Errorf("pdf = %d bytes", len(p))
	}

	files := []File{newFile("report.xlsx", "x", x), newFile("report.pdf", "application/pdf", p)}
	pack, err := Pack(d, "r1", AuditHead{Seq: 7, Hash: "ab"}, files)
	if err != nil {
		t.Fatal(err)
	}
	z, err := zip.NewReader(bytes.NewReader(pack.Content), int64(len(pack.Content)))
	if err != nil {
		t.Fatal(err)
	}
	contents := map[string][]byte{}
	for _, zf := range z.File {
		r, _ := zf.Open()
		contents[zf.Name], _ = io.ReadAll(r)
		_ = r.Close()
	}
	var man Manifest
	if err := json.Unmarshal(contents["manifest.json"], &man); err != nil {
		t.Fatal(err)
	}
	if len(man.Files) != 4 || man.Chargeback == nil || !man.Chargeback.Verified || man.AuditHead.Seq != 7 {
		t.Fatalf("manifest = %+v", man)
	}
	for _, mf := range man.Files {
		sum := sha256.Sum256(contents[mf.Name])
		if hex.EncodeToString(sum[:]) != mf.SHA256 {
			t.Errorf("%s: hash does not match the manifest", mf.Name)
		}
	}
	if _, ok := contents["journal-2027-03-v2.csv"]; !ok {
		t.Error("the pack holds the journal of the version")
	}
}
