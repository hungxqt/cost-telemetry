package report

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"time"

	"github.com/johnfercher/maroto/v2"
	"github.com/johnfercher/maroto/v2/pkg/components/text"
	"github.com/johnfercher/maroto/v2/pkg/config"
	"github.com/johnfercher/maroto/v2/pkg/consts/align"
	"github.com/johnfercher/maroto/v2/pkg/consts/fontstyle"
	"github.com/johnfercher/maroto/v2/pkg/core"
	"github.com/johnfercher/maroto/v2/pkg/fontrepository"
	"github.com/johnfercher/maroto/v2/pkg/props"
	"github.com/xuri/excelize/v2"

	"github.com/hungxqt/cost-telemetry/internal/chargeback"
	"github.com/hungxqt/cost-telemetry/internal/platform/money"
)

// Noto Sans (SIL Open Font License 1.1, fonts/OFL.txt) covers Vietnamese.
var (
	//go:embed fonts/NotoSans-Regular.ttf
	fontRegular []byte
	//go:embed fonts/NotoSans-Bold.ttf
	fontBold []byte
)

// File is a generated file.
type File struct {
	Name        string `json:"name"`
	ContentType string `json:"content_type"`
	SHA256      string `json:"sha256"`
	Size        int    `json:"size_bytes"`
	Content     []byte `json:"-"`
}

func newFile(name, contentType string, content []byte) File {
	sum := sha256.Sum256(content)
	return File{Name: name, ContentType: contentType, SHA256: hex.EncodeToString(sum[:]), Size: len(content), Content: content}
}

func (d Data) title() string {
	if d.Kind == "chargeback" {
		return label("title_chargeback", d.Locale)
	}
	return label("title_monthly", d.Locale)
}

func (d Data) centerName(id string) string {
	if id == chargeback.Unallocated {
		return label("unallocated", d.Locale)
	}
	if d.Chargeback != nil {
		if n := d.Chargeback.Names[id].Name; n != "" {
			return id + " " + n
		}
	}
	return id
}

func percentChange(cur money.Decimal, prev *money.Decimal) string {
	if prev == nil || prev.IsZero() {
		return ""
	}
	p, err := cur.Sub(*prev).Mul(money.FromInt(100)).Div(*prev, 1, money.HalfEven)
	if err != nil {
		return ""
	}
	s := p.String()
	if p.Sign() > 0 {
		s = "+" + s
	}
	return s + "%"
}

// ---------------------------------------------------------------- Excel

// XLSX writes the report as a workbook. Amounts are numbers rounded to two
// digits; exact values are in the evidence pack.
func XLSX(d Data) ([]byte, error) {
	f := excelize.NewFile()
	defer func() { _ = f.Close() }()
	l := func(k string) string { return label(k, d.Locale) }
	num := func(v money.Decimal) any {
		x, err := strconv.ParseFloat(v.StringFixed(2, money.HalfEven), 64)
		if err != nil {
			return v.StringFixed(2, money.HalfEven)
		}
		return x
	}
	style, err := f.NewStyle(&excelize.Style{Font: &excelize.Font{Bold: true}, Fill: excelize.Fill{Type: "pattern", Color: []string{"#E8EEF7"}, Pattern: 1}})
	if err != nil {
		return nil, err
	}
	amount, err := f.NewStyle(&excelize.Style{NumFmt: 4})
	if err != nil {
		return nil, err
	}
	sheet := func(name string, header []string, rows [][]any, amountCols ...int) error {
		if _, err := f.NewSheet(name); err != nil {
			return err
		}
		for i, h := range header {
			cell, _ := excelize.CoordinatesToCellName(i+1, 1)
			if err := f.SetCellValue(name, cell, h); err != nil {
				return err
			}
		}
		last, _ := excelize.CoordinatesToCellName(len(header), 1)
		if err := f.SetCellStyle(name, "A1", last, style); err != nil {
			return err
		}
		for r, row := range rows {
			cell, _ := excelize.CoordinatesToCellName(1, r+2)
			if err := f.SetSheetRow(name, cell, &row); err != nil {
				return err
			}
		}
		for _, c := range amountCols {
			from, _ := excelize.CoordinatesToCellName(c, 2)
			to, _ := excelize.CoordinatesToCellName(c, len(rows)+1)
			if len(rows) > 0 {
				if err := f.SetCellStyle(name, from, to, amount); err != nil {
					return err
				}
			}
		}
		_ = f.SetColWidth(name, "A", "A", 28)
		_ = f.SetColWidth(name, "B", "H", 18)
		return f.SetPanes(name, &excelize.Panes{Freeze: true, YSplit: 1, TopLeftCell: "A2", ActivePane: "bottomLeft"})
	}

	summary := [][]any{{l("tenant"), d.Tenant}, {l("period"), d.Period.Format("2006-01")}, {l("generated"), d.GeneratedAt.Format(time.RFC3339)}}
	if d.PeriodStatus == "locked" {
		summary = append(summary, []any{l("status"), l("period_locked")})
	} else {
		summary = append(summary, []any{l("status"), l("period_open")})
	}
	for _, t := range d.Totals {
		summary = append(summary, []any{l("effective") + " (" + t.Currency + ")", num(t.Effective)},
			[]any{l("billed") + " (" + t.Currency + ")", num(t.Billed)})
		if t.PreviousEffective != nil {
			summary = append(summary, []any{l("previous") + " (" + t.Currency + ")", num(*t.PreviousEffective)},
				[]any{l("change"), percentChange(t.Effective, t.PreviousEffective)})
		}
	}
	if err := sheet(l("summary"), []string{l("summary"), ""}, summary); err != nil {
		return nil, err
	}
	if err := f.DeleteSheet("Sheet1"); err != nil {
		return nil, err
	}
	lines := func(list []Line) [][]any {
		out := make([][]any, 0, len(list))
		for _, x := range list {
			out = append(out, []any{x.Key, x.Name, x.Currency, num(x.Effective), num(x.Billed)})
		}
		return out
	}
	if err := sheet(l("services"), []string{l("service"), l("name"), l("currency"), l("effective"), l("billed")}, lines(d.Services), 4, 5); err != nil {
		return nil, err
	}
	if err := sheet(l("accounts"), []string{l("account"), l("name"), l("currency"), l("effective"), l("billed")}, lines(d.Accounts), 4, 5); err != nil {
		return nil, err
	}
	if d.Chargeback != nil {
		var rows [][]any
		for _, c := range d.Chargeback.Centers {
			rows = append(rows, []any{d.centerName(c.CostCenterID), c.Currency, num(c.Usage), num(c.Adjustments), num(c.Total)})
		}
		if err := sheet(l("chargeback"), []string{l("cost_center"), l("currency"), l("usage"), l("adjustments"), l("total")}, rows, 3, 4, 5); err != nil {
			return nil, err
		}
		var detail [][]any
		for _, x := range d.Chargeback.Lines {
			detail = append(detail, []any{x.No, x.Kind, d.centerName(x.CostCenterID), x.SubAccountID, x.ServiceCode, x.Description,
				x.Currency, num(x.Amount)})
		}
		if err := sheet(l("lines"), []string{"#", l("kind"), l("cost_center"), l("account"), l("service"), l("description"),
			l("currency"), l("total")}, detail, 8); err != nil {
			return nil, err
		}
	}
	if d.Budget != nil {
		var rows [][]any
		for _, b := range d.Budget.Lines {
			pct := ""
			if b.Percent != nil {
				pct = b.Percent.StringFixed(1, money.HalfEven)
			}
			rows = append(rows, []any{b.Dimension + " = " + b.Value, num(b.Amount), num(b.Actual), pct})
		}
		if err := sheet(l("budget"), []string{l("dimension"), l("amount"), l("actual"), l("percent")}, rows, 2, 3); err != nil {
			return nil, err
		}
	}
	var an [][]any
	for _, a := range d.Anomalies {
		an = append(an, []any{a.UsageDate, a.Dimension + " = " + a.Value, a.Currency, num(a.Expected), num(a.Actual), num(a.Impact), a.Severity, a.Status})
	}
	if err := sheet(l("anomalies"), []string{l("date"), l("dimension"), l("currency"), "Expected", l("actual"), l("impact"), l("severity"),
		l("status")}, an, 4, 5, 6); err != nil {
		return nil, err
	}
	f.SetActiveSheet(0)
	var buf bytes.Buffer
	if err := f.Write(&buf); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// ---------------------------------------------------------------- PDF

const family = "noto"

// PDF writes the report as an A4 document.
func PDF(d Data) ([]byte, error) {
	fonts, err := fontrepository.New().
		AddUTF8FontFromBytes(family, fontstyle.Normal, fontRegular).
		AddUTF8FontFromBytes(family, fontstyle.Bold, fontBold).
		Load()
	if err != nil {
		return nil, err
	}
	cfg := config.NewBuilder().WithCustomFonts(fonts).WithDefaultFont(&props.Font{Family: family, Size: 8.5}).
		WithPageNumber(props.PageNumber{Pattern: "{current}/{total}", Place: props.RightBottom, Family: family, Size: 7}).
		WithTitle(d.title()+" "+d.Period.Format("2006-01"), true).WithCreator("Cost Telemetry", false).
		WithCreationDate(d.GeneratedAt).WithLeftMargin(12).WithRightMargin(12).WithTopMargin(12).Build()
	m := maroto.New(cfg)
	l := func(k string) string { return label(k, d.Locale) }
	a := func(v money.Decimal) string { return Amount(v, d.Locale) }
	bold := props.Text{Style: fontstyle.Bold, Family: family}
	rightBold := props.Text{Align: align.Right, Style: fontstyle.Bold, Family: family}
	heading := func(s string) {
		m.AddRow(4)
		m.AddRows(text.NewRow(7, s, props.Text{Size: 11, Style: fontstyle.Bold, Family: family}))
	}
	table := func(sizes []int, header []string, rows [][]string, numeric map[int]bool) {
		cols := make([]core.Col, len(header))
		for i, h := range header {
			p := bold
			if numeric[i] {
				p = rightBold
			}
			cols[i] = text.NewCol(sizes[i], h, p)
		}
		// Auto height: long labels wrap instead of running into the next row.
		m.AddAutoRow(cols...)
		for _, r := range rows {
			cs := make([]core.Col, len(r))
			for i, v := range r {
				p := props.Text{Family: family, Top: 1}
				if numeric[i] {
					p = props.Text{Align: align.Right, Family: family, Top: 1}
				}
				cs[i] = text.NewCol(sizes[i], v, p)
			}
			m.AddAutoRow(cs...)
		}
		if len(rows) == 0 {
			m.AddRows(text.NewRow(5, l("none")))
		}
	}

	m.AddRows(text.NewRow(10, d.title(), props.Text{Size: 16, Style: fontstyle.Bold, Family: family}))
	m.AddRows(text.NewRow(5, fmt.Sprintf("%s: %s    %s: %s    %s: %s UTC", l("tenant"), d.Tenant, l("period"), d.Period.Format("2006-01"),
		l("generated"), d.GeneratedAt.Format("2006-01-02 15:04"))))
	status := l("period_open")
	if d.PeriodStatus == "locked" {
		status = l("period_locked")
	}
	m.AddRows(text.NewRow(5, status))

	heading(l("summary"))
	var sum [][]string
	for _, t := range d.Totals {
		prev := ""
		if t.PreviousEffective != nil {
			prev = a(*t.PreviousEffective)
		}
		sum = append(sum, []string{t.Currency, a(t.Effective), a(t.Billed), prev, percentChange(t.Effective, t.PreviousEffective)})
	}
	table([]int{2, 3, 3, 2, 2}, []string{l("currency"), l("effective"), l("billed"), l("previous"), l("change")}, sum,
		map[int]bool{1: true, 2: true, 3: true, 4: true})

	if d.Chargeback != nil {
		heading(fmt.Sprintf("%s (%s %d)", l("chargeback"), l("version"), d.Chargeback.Version.Version))
		var rows [][]string
		for _, c := range d.Chargeback.Centers {
			rows = append(rows, []string{d.centerName(c.CostCenterID), c.Currency, a(c.Usage), a(c.Adjustments), a(c.Total)})
		}
		table([]int{4, 2, 2, 2, 2}, []string{l("cost_center"), l("currency"), l("usage"), l("adjustments"), l("total")}, rows,
			map[int]bool{2: true, 3: true, 4: true})
		m.AddRow(2)
		m.AddAutoRow(text.NewCol(12, l("hash")+": "+d.Chargeback.ContentHash, props.Text{Size: 6.5, Family: family}))
	}

	top := func(list []Line, n int) [][]string {
		var out [][]string
		for i, x := range list {
			if i == n {
				break
			}
			out = append(out, []string{x.Key, x.Name, x.Currency, a(x.Effective), a(x.Billed)})
		}
		return out
	}
	heading(l("services"))
	table([]int{3, 4, 1, 2, 2}, []string{l("service"), l("name"), l("currency"), l("effective"), l("billed")}, top(d.Services, 20),
		map[int]bool{3: true, 4: true})
	heading(l("accounts"))
	table([]int{3, 4, 1, 2, 2}, []string{l("account"), l("name"), l("currency"), l("effective"), l("billed")}, top(d.Accounts, 20),
		map[int]bool{3: true, 4: true})

	if d.Budget != nil {
		heading(l("budget"))
		var rows [][]string
		for _, b := range d.Budget.Lines {
			pct := ""
			if b.Percent != nil {
				pct = b.Percent.StringFixed(1, money.HalfEven) + "%"
			}
			rows = append(rows, []string{b.Dimension + " = " + b.Value, a(b.Amount), a(b.Actual), pct})
		}
		table([]int{6, 2, 2, 2}, []string{l("dimension"), l("amount"), l("actual"), l("percent")}, rows, map[int]bool{1: true, 2: true, 3: true})
	}

	heading(l("anomalies"))
	var an [][]string
	for i, x := range d.Anomalies {
		if i == 15 {
			break
		}
		an = append(an, []string{x.UsageDate, x.Dimension + " = " + x.Value, a(x.Actual) + " " + x.Currency, "+" + a(x.Impact), x.Severity})
	}
	table([]int{2, 4, 2, 2, 2}, []string{l("date"), l("dimension"), l("actual"), l("impact"), l("severity")}, an, map[int]bool{2: true, 3: true, 4: true})

	heading(l("savings"))
	var sv [][]string
	for _, x := range d.Savings {
		sv = append(sv, []string{x.Category, x.Status, strconv.FormatInt(x.Findings, 10), a(x.MonthlySavings) + " " + x.Currency})
	}
	table([]int{3, 3, 2, 4}, []string{l("category"), l("status"), l("findings"), l("savings")}, sv, map[int]bool{2: true, 3: true})

	doc, err := m.Generate()
	if err != nil {
		return nil, err
	}
	return doc.GetBytes(), nil
}

// ---------------------------------------------------------------- evidence pack

// Manifest describes an evidence pack. The ZIP holds the files it lists;
// each hash can be checked with sha256sum.
type Manifest struct {
	Format       string            `json:"format"`
	ReportID     string            `json:"report_id"`
	Tenant       string            `json:"tenant_id"`
	Kind         string            `json:"kind"`
	Period       string            `json:"billing_period"`
	GeneratedAt  time.Time         `json:"generated_at"`
	PeriodStatus string            `json:"period_status"`
	Chargeback   *PackVersion      `json:"chargeback,omitempty"`
	AuditHead    AuditHead         `json:"audit_head"`
	Files        []File            `json:"files"`
	Extra        map[string]string `json:"notes,omitempty"`
}

// PackVersion identifies the chargeback version in a pack.
type PackVersion struct {
	Version     int32           `json:"version"`
	Status      string          `json:"status"`
	ContentHash string          `json:"content_hash"`
	Verified    bool            `json:"verified"`
	SourceRuns  json.RawMessage `json:"source_runs"`
}

// AuditHead is the last audit event when the pack was made; the audit chain
// up to it can be verified with the exported audit archive.
type AuditHead struct {
	Seq  int64  `json:"seq"`
	Hash string `json:"hash"`
}

// Pack writes the evidence ZIP with the files, the version data, and a manifest.
func Pack(d Data, reportID string, head AuditHead, files []File) (File, error) {
	all := append([]File(nil), files...)
	if d.Chargeback != nil {
		lines, err := json.MarshalIndent(d.Chargeback.Lines, "", "  ")
		if err != nil {
			return File{}, err
		}
		all = append(all, newFile("chargeback-lines.json", "application/json", lines))
		if len(d.Journal) > 0 {
			all = append(all, newFile(fmt.Sprintf("journal-%s-v%d.csv", d.Period.Format("2006-01"), d.Chargeback.Version.Version), "text/csv", d.Journal))
		}
	}
	sort.Slice(all, func(i, j int) bool { return all[i].Name < all[j].Name })
	man := Manifest{Format: "ct-evidence-v1", ReportID: reportID, Tenant: d.Tenant, Kind: d.Kind, Period: d.Period.Format("2006-01"),
		GeneratedAt: d.GeneratedAt, PeriodStatus: d.PeriodStatus, AuditHead: head, Files: all}
	if d.Chargeback != nil {
		man.Chargeback = &PackVersion{Version: d.Chargeback.Version.Version, Status: d.Chargeback.Status,
			ContentHash: d.Chargeback.ContentHash, Verified: d.Chargeback.Verified, SourceRuns: d.Chargeback.SourceRuns}
	}
	manifest, err := json.MarshalIndent(man, "", "  ")
	if err != nil {
		return File{}, err
	}
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	for _, f := range append(all, newFile("manifest.json", "application/json", manifest)) {
		w, err := z.CreateHeader(&zip.FileHeader{Name: f.Name, Method: zip.Deflate, Modified: d.GeneratedAt})
		if err != nil {
			return File{}, err
		}
		if _, err := w.Write(f.Content); err != nil {
			return File{}, err
		}
	}
	if err := z.Close(); err != nil {
		return File{}, err
	}
	return newFile("evidence.zip", "application/zip", buf.Bytes()), nil
}
