package budget

import (
	"bytes"
	"errors"
	"testing"

	"github.com/xuri/excelize/v2"
)

// workbook builds an .xlsx file whose Budget sheet holds rows.
func workbook(t *testing.T, rows [][]any) []byte {
	t.Helper()
	f := excelize.NewFile()
	defer func() { _ = f.Close() }()
	if err := f.SetSheetName("Sheet1", "Budget"); err != nil {
		t.Fatal(err)
	}
	for r, row := range rows {
		cell, _ := excelize.CoordinatesToCellName(1, r+1)
		if err := f.SetSheetRow("Budget", cell, &row); err != nil {
			t.Fatal(err)
		}
	}
	var buf bytes.Buffer
	if err := f.Write(&buf); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestTemplateParsesAsEmpty(t *testing.T) {
	raw, err := Template()
	if err != nil {
		t.Fatal(err)
	}
	_, err = Parse(bytes.NewReader(raw))
	var invalid *InvalidFileError
	if !errors.As(err, &invalid) || invalid.Errors[0].Message != "the Budget sheet has no lines" {
		t.Fatalf("err = %v", err)
	}
}

func TestParseValidFile(t *testing.T) {
	raw := workbook(t, [][]any{
		{"Dimension", "Value", "Month", "Amount", "Thresholds"},
		{"total", "", "2027-01", "10000.50", ""},
		{"service", "Amazon Elastic Compute Cloud", "2027-01", 4000, "50, 100,80"},
		{},
		{"tag:app", "billing", 46418, "1500", "120%"}, // Excel serial 46418 = 2027-01-31
	})
	lines, err := Parse(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) != 3 {
		t.Fatalf("lines = %+v", lines)
	}
	if lines[0].Dimension != "" || lines[0].Amount.String() != "10000.5" || len(lines[0].Thresholds) != 2 {
		t.Errorf("total line = %+v", lines[0])
	}
	if got := lines[1].Thresholds; len(got) != 3 || got[0] != 50 || got[2] != 100 {
		t.Errorf("thresholds = %v", got)
	}
	if lines[2].Month.Format("2006-01-02") != "2027-01-01" || lines[2].No != 3 || lines[2].Thresholds[0] != 120 {
		t.Errorf("tag line = %+v", lines[2])
	}
}

func TestParseReportsEveryProblem(t *testing.T) {
	raw := workbook(t, [][]any{
		{"dimension", "value", "month", "amount"},
		{"planet", "x", "2027-01", "1"},
		{"total", "x", "2027-13", "-1"},
		{"service", "", "2027-01", "1.12345678901"},
		{"account", "111122223333", "2027-02", "abc"},
		{"total", "", "2027-03", "5"},
		{"total", "", "2027-03", "6"},
	})
	_, err := Parse(bytes.NewReader(raw))
	var invalid *InvalidFileError
	if !errors.As(err, &invalid) {
		t.Fatalf("err = %v", err)
	}
	want := map[[2]any]bool{
		{2, "dimension"}: true, {3, "value"}: true, {3, "month"}: true, {3, "amount"}: true,
		{4, "value"}: true, {4, "amount"}: true, {5, "amount"}: true, {7, ""}: true,
	}
	for _, e := range invalid.Errors {
		delete(want, [2]any{e.Row, e.Column})
	}
	if len(want) > 0 {
		t.Errorf("missing problems %v in %+v", want, invalid.Errors)
	}
}

func TestParseRejectsOtherFiles(t *testing.T) {
	_, err := Parse(bytes.NewReader([]byte("dimension,month,amount\ntotal,2027-01,1\n")))
	var invalid *InvalidFileError
	if !errors.As(err, &invalid) {
		t.Fatalf("csv: err = %v", err)
	}
	raw := workbook(t, [][]any{{"dimension", "value"}})
	if _, err := Parse(bytes.NewReader(raw)); !errors.As(err, &invalid) || invalid.Errors[0].Column != "month" {
		t.Fatalf("missing columns: err = %v", err)
	}
}
