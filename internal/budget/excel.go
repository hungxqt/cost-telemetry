// Package budget imports budget plans from an Excel template, versions them,
// sends each version through maker-checker approval and tracks the active
// version against the cost mart (F06). Amounts are exact decimals (ADR-0011).
package budget

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/xuri/excelize/v2"

	"github.com/hungxqt/cost-telemetry/internal/platform/money"
	"github.com/hungxqt/cost-telemetry/internal/semantic"
)

// Limits of an import. The file stays below the API's default request limit
// of 1 MiB (CT_HTTP_MAX_BODY_BYTES) together with the multipart envelope.
const (
	MaxFileBytes = 960 << 10
	MaxLines     = 5000
	maxErrors    = 50
	sheetName    = "Budget"
)

// Columns of the Budget sheet, in template order.
var columns = []string{"dimension", "value", "month", "amount", "thresholds"}

// DefaultThresholds are the alert thresholds of a line without any, in percent.
var DefaultThresholds = []int{80, 100}

// Line is one validated row: the budget of one scope for one month.
type Line struct {
	No         int           `json:"line_no"`
	Dimension  string        `json:"dimension"` // "" for the whole tenant
	Value      string        `json:"value"`
	Month      time.Time     `json:"-"`
	Amount     money.Decimal `json:"amount"`
	Thresholds []int         `json:"thresholds"`
}

// RowError locates a problem in the file. Row is the spreadsheet row number.
type RowError struct {
	Row     int    `json:"row"`
	Column  string `json:"column,omitempty"`
	Message string `json:"message"`
}

// InvalidFileError lists the problems found in an import file.
type InvalidFileError struct {
	Errors []RowError
}

func (e *InvalidFileError) Error() string {
	if len(e.Errors) == 0 {
		return "budget: invalid file"
	}
	first := e.Errors[0]
	return fmt.Sprintf("budget: invalid file: row %d %s: %s (%d problems)", first.Row, first.Column, first.Message, len(e.Errors))
}

// Template returns the import template as an .xlsx file.
func Template() ([]byte, error) {
	f := excelize.NewFile()
	defer func() { _ = f.Close() }()
	if err := f.SetSheetName("Sheet1", sheetName); err != nil {
		return nil, err
	}
	text, err := f.NewStyle(&excelize.Style{NumFmt: 49}) // "@": keep months and values as text
	if err != nil {
		return nil, err
	}
	header, err := f.NewStyle(&excelize.Style{Font: &excelize.Font{Bold: true}})
	if err != nil {
		return nil, err
	}
	for i, c := range columns {
		cell, _ := excelize.CoordinatesToCellName(i+1, 1)
		if err := f.SetCellStr(sheetName, cell, c); err != nil {
			return nil, err
		}
	}
	if err := f.SetCellStyle(sheetName, "A1", "E1", header); err != nil {
		return nil, err
	}
	if err := f.SetColStyle(sheetName, "A:C", text); err != nil {
		return nil, err
	}
	if err := f.SetColStyle(sheetName, "E", text); err != nil {
		return nil, err
	}
	if err := f.SetColWidth(sheetName, "A", "B", 32); err != nil {
		return nil, err
	}
	if err := f.SetPanes(sheetName, &excelize.Panes{Freeze: true, YSplit: 1, TopLeftCell: "A2", ActivePane: "bottomLeft"}); err != nil {
		return nil, err
	}

	const help = "Instructions"
	if _, err := f.NewSheet(help); err != nil {
		return nil, err
	}
	dims := append([]string{"total"}, semantic.SortedDimensionNames()...)
	rows := [][]string{
		{"column", "meaning (EN)", "ý nghĩa (VI)"},
		{"dimension", "total, or one of: " + strings.Join(dims[1:], ", ") + ", or tag:<key>",
			"total, hoặc một chiều: " + strings.Join(dims[1:], ", ") + ", hoặc tag:<khoá>"},
		{"value", "Value of the dimension, for example an account ID; empty for total",
			"Giá trị của chiều, ví dụ ID account; để trống khi dimension là total"},
		{"month", "Month as YYYY-MM", "Tháng, dạng YYYY-MM"},
		{"amount", "Budget of the month, in the currency chosen at import, for example 1500.00",
			"Ngân sách của tháng, theo tiền tệ chọn khi import, ví dụ 1500.00"},
		{"thresholds", "Optional alert thresholds in percent, for example 50,80,100 (default 80,100)",
			"Ngưỡng cảnh báo theo %, ví dụ 50,80,100 (mặc định 80,100), có thể để trống"},
		{},
		{"example", "total | (empty) | <YYYY-MM> | <amount> | 80,100", ""},
		{"example", "service | <service name> | <YYYY-MM> | <amount> |", ""},
		{"example", "tag:<key> | <tag value> | <YYYY-MM> | <amount> | 50,100", ""},
	}
	for r, row := range rows {
		for c, v := range row {
			cell, _ := excelize.CoordinatesToCellName(c+1, r+1)
			if err := f.SetCellStr(help, cell, v); err != nil {
				return nil, err
			}
		}
	}
	if err := f.SetColWidth(help, "A", "A", 14); err != nil {
		return nil, err
	}
	if err := f.SetColWidth(help, "B", "C", 80); err != nil {
		return nil, err
	}
	f.SetActiveSheet(0)
	var buf bytes.Buffer
	if err := f.Write(&buf); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// Parse reads and validates the Budget sheet of an .xlsx file. A file with
// problems returns *InvalidFileError listing up to 50 of them.
func Parse(r io.Reader) ([]Line, error) {
	f, err := excelize.OpenReader(io.LimitReader(r, MaxFileBytes+1), excelize.Options{
		UnzipSizeLimit: 32 << 20, UnzipXMLSizeLimit: 16 << 20,
	})
	if err != nil {
		return nil, &InvalidFileError{Errors: []RowError{{Message: "the file is not a readable .xlsx workbook"}}}
	}
	defer func() { _ = f.Close() }()
	sheet := sheetName
	if idx, _ := f.GetSheetIndex(sheetName); idx < 0 {
		return nil, &InvalidFileError{Errors: []RowError{{Message: "the workbook has no sheet named " + sheetName}}}
	}
	rows, err := f.Rows(sheet)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var (
		lines []Line
		errs  []RowError
		index = map[string]int{}
		seen  = map[string]int{}
		row   = 0
	)
	add := func(e RowError) { errs = append(errs, e) }
	for rows.Next() {
		row++
		cells, err := rows.Columns(excelize.Options{RawCellValue: true})
		if err != nil {
			return nil, err
		}
		if row == 1 {
			for i, c := range cells {
				index[strings.ToLower(strings.TrimSpace(c))] = i
			}
			for _, c := range []string{"dimension", "month", "amount"} {
				if _, ok := index[c]; !ok {
					add(RowError{Row: 1, Column: c, Message: "missing column"})
				}
			}
			if len(errs) > 0 {
				return nil, &InvalidFileError{Errors: errs}
			}
			continue
		}
		get := func(name string) string {
			i, ok := index[name]
			if !ok || i >= len(cells) {
				return ""
			}
			return strings.TrimSpace(cells[i])
		}
		if get("dimension") == "" && get("value") == "" && get("month") == "" && get("amount") == "" && get("thresholds") == "" {
			continue
		}
		if len(lines) == MaxLines {
			add(RowError{Row: row, Message: fmt.Sprintf("more than %d lines", MaxLines)})
			break
		}
		line, rowErrs := parseRow(row, get)
		if len(rowErrs) > 0 {
			errs = append(errs, rowErrs...)
		} else {
			key := line.Dimension + "\x00" + line.Value + "\x00" + line.Month.Format("2006-01")
			if prev, dup := seen[key]; dup {
				add(RowError{Row: row, Message: fmt.Sprintf("same dimension, value and month as row %d", prev)})
			} else {
				seen[key] = row
				line.No = len(lines) + 1
				lines = append(lines, line)
			}
		}
		if len(errs) >= maxErrors {
			break
		}
	}
	if err := rows.Error(); err != nil {
		return nil, err
	}
	if len(errs) > 0 {
		if len(errs) > maxErrors {
			errs = errs[:maxErrors]
		}
		return nil, &InvalidFileError{Errors: errs}
	}
	if len(lines) == 0 {
		return nil, &InvalidFileError{Errors: []RowError{{Message: "the Budget sheet has no lines"}}}
	}
	return lines, nil
}

var maxAmount = money.FromInt(1_000_000_000_000_000)

func parseRow(row int, get func(string) string) (Line, []RowError) {
	var (
		l    Line
		errs []RowError
	)
	bad := func(col, msg string) { errs = append(errs, RowError{Row: row, Column: col, Message: msg}) }

	dim := get("dimension")
	if strings.EqualFold(dim, "total") || dim == "" {
		dim = ""
	} else if !semantic.ValidDimension(dim) {
		bad("dimension", fmt.Sprintf("unknown dimension %q", dim))
	}
	l.Dimension = dim
	l.Value = get("value")
	switch {
	case dim == "" && l.Value != "":
		bad("value", "must be empty for total")
	case dim != "" && l.Value == "":
		bad("value", "is required for dimension "+dim)
	case len(l.Value) > 512:
		bad("value", "is longer than 512 characters")
	}

	month, err := parseMonth(get("month"))
	if err != nil {
		bad("month", err.Error())
	}
	l.Month = month

	amount, err := money.Parse(get("amount"))
	switch {
	case err != nil:
		bad("amount", "is not a number")
	case amount.Sign() < 0:
		bad("amount", "must not be negative")
	case amount.Cmp(maxAmount) >= 0:
		bad("amount", "is too large")
	case !amount.Equal(amount.Round(10, money.HalfEven)):
		bad("amount", "has more than 10 decimals")
	}
	l.Amount = amount

	l.Thresholds, err = parseThresholds(get("thresholds"))
	if err != nil {
		bad("thresholds", err.Error())
	}
	return l, errs
}

// parseMonth accepts YYYY-MM, YYYY-MM-DD and an Excel date serial number
// (days since 1899-12-30), and returns the first day of the month.
func parseMonth(s string) (time.Time, error) {
	if s == "" {
		return time.Time{}, errors.New("is required (YYYY-MM)")
	}
	for _, layout := range []string{"2006-01", "2006-01-02"} {
		if t, err := time.Parse(layout, s); err == nil {
			return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC), nil
		}
	}
	whole, _, _ := strings.Cut(s, ".")
	if n, err := strconv.Atoi(whole); err == nil && n > 0 && n < 2958466 {
		t := time.Date(1899, 12, 30, 0, 0, 0, 0, time.UTC).AddDate(0, 0, n)
		return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC), nil
	}
	return time.Time{}, fmt.Errorf("%q is not a month (YYYY-MM)", s)
}

func parseThresholds(s string) ([]int, error) {
	if s == "" {
		return slices.Clone(DefaultThresholds), nil
	}
	var out []int
	for _, part := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ';' || r == ' ' }) {
		n, err := strconv.Atoi(strings.TrimSuffix(part, "%"))
		if err != nil || n < 1 || n > 1000 {
			return nil, fmt.Errorf("%q is not a percentage in [1, 1000]", part)
		}
		if !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	if len(out) == 0 || len(out) > 5 {
		return nil, errors.New("give 1 to 5 thresholds, for example 80,100")
	}
	slices.Sort(out)
	return out, nil
}
