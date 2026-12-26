// Package chargeback allocates the cost of a billing period to cost centers,
// reconciles it with invoices and Cost Explorer, and closes the period as an
// immutable version (F13). A restatement is a new version; both need
// maker-checker approval. Every version keeps its own lines, cost center
// names and content hash, so its numbers and its journal never change.
package chargeback

import (
	"bytes"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/hungxqt/cost-telemetry/internal/platform/money"
)

// Unallocated is the cost center of usage that no mapping covers.
const Unallocated = ""

// Line is one line of a version: usage of a cost center, account and
// service, or an adjustment. Amount is the effective (amortized) cost.
type Line struct {
	No           int           `json:"line_no"`
	Kind         string        `json:"kind"` // usage, adjustment
	CostCenterID string        `json:"cost_center_id"`
	SubAccountID string        `json:"sub_account_id,omitempty"`
	ServiceCode  string        `json:"service_code,omitempty"`
	AdjustmentID string        `json:"adjustment_id,omitempty"`
	Description  string        `json:"description,omitempty"`
	Currency     string        `json:"currency"`
	BilledCost   money.Decimal `json:"billed_cost"`
	Amount       money.Decimal `json:"amount"`
}

// Usage is the mart's cost of one dimension value, account, service and currency.
type Usage struct {
	DimValue     string
	SubAccountID string
	ServiceCode  string
	Currency     string
	Billed       money.Decimal
	Effective    money.Decimal
}

// AdjustmentInput is an adjustment included in a version.
type AdjustmentInput struct {
	ID           string
	CostCenterID string
	Currency     string
	Reason       string
	Amount       money.Decimal
}

// CenterInfo is the name and GL account of a cost center.
type CenterInfo struct {
	Name      string `json:"name"`
	GLAccount string `json:"gl_account"`
}

// BuildLines allocates usage to cost centers: the mapping of the value first,
// then a cost center whose code equals the value, otherwise unallocated.
// Lines are ordered by cost center, account, service and currency, followed
// by the adjustments in the given order.
func BuildLines(usage []Usage, mapping map[string]string, centers map[string]CenterInfo, adjustments []AdjustmentInput) []Line {
	type key struct{ cc, sub, svc, cur string }
	agg := map[key]*Line{}
	var keys []key
	for _, u := range usage {
		cc := mapping[u.DimValue]
		if _, ok := centers[u.DimValue]; cc == "" && ok {
			cc = u.DimValue
		}
		k := key{cc, u.SubAccountID, u.ServiceCode, u.Currency}
		l, ok := agg[k]
		if !ok {
			l = &Line{Kind: "usage", CostCenterID: cc, SubAccountID: u.SubAccountID, ServiceCode: u.ServiceCode, Currency: u.Currency}
			agg[k] = l
			keys = append(keys, k)
		}
		l.BilledCost = l.BilledCost.Add(u.Billed)
		l.Amount = l.Amount.Add(u.Effective)
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := keys[i], keys[j]
		if a.cc != b.cc {
			return a.cc < b.cc
		}
		if a.sub != b.sub {
			return a.sub < b.sub
		}
		if a.svc != b.svc {
			return a.svc < b.svc
		}
		return a.cur < b.cur
	})
	lines := make([]Line, 0, len(keys)+len(adjustments))
	for _, k := range keys {
		lines = append(lines, *agg[k])
	}
	for _, a := range adjustments {
		lines = append(lines, Line{Kind: "adjustment", CostCenterID: a.CostCenterID, AdjustmentID: a.ID, Description: a.Reason,
			Currency: a.Currency, Amount: a.Amount})
	}
	for i := range lines {
		lines[i].No = i + 1
	}
	return lines
}

func canon(d money.Decimal) string { return d.StringFixed(10, money.HalfEven) }

// ContentHash is the SHA-256 of a version's lines in a canonical form. It
// does not depend on the version number, so equal content has equal hashes.
func ContentHash(period time.Time, dimension string, lines []Line) string {
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "ct-chargeback-v1\n%s\n%s\n", period.Format("2006-01"), dimension)
	for _, l := range lines {
		_, _ = fmt.Fprintf(h, "%d\t%s\t%s\t%s\t%s\t%s\t%q\t%s\t%s\t%s\n", l.No, l.Kind, l.CostCenterID, l.SubAccountID, l.ServiceCode,
			l.AdjustmentID, l.Description, l.Currency, canon(l.BilledCost), canon(l.Amount))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// Total sums a version by currency.
type Total struct {
	Currency    string        `json:"currency"`
	Usage       money.Decimal `json:"usage"`
	Adjustments money.Decimal `json:"adjustments"`
	Total       money.Decimal `json:"total"`
	Billed      money.Decimal `json:"billed_cost"`
	Unallocated money.Decimal `json:"unallocated"`
}

// Totals sums lines by currency, ordered by currency.
func Totals(lines []Line) []Total {
	by := map[string]*Total{}
	for _, l := range lines {
		t, ok := by[l.Currency]
		if !ok {
			t = &Total{Currency: l.Currency}
			by[l.Currency] = t
		}
		if l.Kind == "adjustment" {
			t.Adjustments = t.Adjustments.Add(l.Amount)
		} else {
			t.Usage = t.Usage.Add(l.Amount)
			t.Billed = t.Billed.Add(l.BilledCost)
			if l.CostCenterID == Unallocated {
				t.Unallocated = t.Unallocated.Add(l.Amount)
			}
		}
		t.Total = t.Total.Add(l.Amount)
	}
	out := make([]Total, 0, len(by))
	for _, t := range by {
		out = append(out, *t)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Currency < out[j].Currency })
	return out
}

// CenterTotal is the charge of one cost center in one currency.
type CenterTotal struct {
	CostCenterID string        `json:"cost_center_id"`
	Name         string        `json:"name"`
	Currency     string        `json:"currency"`
	Usage        money.Decimal `json:"usage"`
	Adjustments  money.Decimal `json:"adjustments"`
	Total        money.Decimal `json:"total"`
}

// CenterTotals sums lines by cost center and currency.
func CenterTotals(lines []Line, centers map[string]CenterInfo) []CenterTotal {
	type key struct{ cc, cur string }
	by := map[key]*CenterTotal{}
	var keys []key
	for _, l := range lines {
		k := key{l.CostCenterID, l.Currency}
		t, ok := by[k]
		if !ok {
			t = &CenterTotal{CostCenterID: l.CostCenterID, Name: centers[l.CostCenterID].Name, Currency: l.Currency}
			by[k] = t
			keys = append(keys, k)
		}
		if l.Kind == "adjustment" {
			t.Adjustments = t.Adjustments.Add(l.Amount)
		} else {
			t.Usage = t.Usage.Add(l.Amount)
		}
		t.Total = t.Total.Add(l.Amount)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].cur != keys[j].cur {
			return keys[i].cur < keys[j].cur
		}
		return keys[i].cc < keys[j].cc
	})
	out := make([]CenterTotal, 0, len(keys))
	for _, k := range keys {
		out = append(out, *by[k])
	}
	return out
}

// Entry is one journal line, rounded to cents.
type Entry struct {
	CostCenterID string
	Currency     string
	Amount       money.Decimal
}

var cent = mustParse("0.01")

func mustParse(s string) money.Decimal {
	d, err := money.Parse(s)
	if err != nil {
		panic(err)
	}
	return d
}

// RoundEntries rounds exact amounts by cost center and currency to cents so
// that, in each currency, the entries add up to the rounded total (largest
// remainder). Entries with an exact amount of zero are dropped.
func RoundEntries(exact map[[2]string]money.Decimal) []Entry {
	byCur := map[string][][2]string{}
	for k, v := range exact {
		if !v.IsZero() {
			byCur[k[1]] = append(byCur[k[1]], k)
		}
	}
	curs := make([]string, 0, len(byCur))
	for c := range byCur {
		curs = append(curs, c)
	}
	sort.Strings(curs)
	var out []Entry
	for _, cur := range curs {
		keys := byCur[cur]
		sort.Slice(keys, func(i, j int) bool { return keys[i][0] < keys[j][0] })
		var total, sum money.Decimal
		rounded := make([]money.Decimal, len(keys))
		for i, k := range keys {
			total = total.Add(exact[k])
			rounded[i] = exact[k].Round(2, money.HalfEven)
			sum = sum.Add(rounded[i])
		}
		diff, _ := total.Round(2, money.HalfEven).Sub(sum).Div(cent, 0, money.HalfEven)
		steps, _ := strconv.Atoi(diff.String())
		// Remainders decide who absorbs the difference; ties go to the first key.
		order := make([]int, len(keys))
		for i := range order {
			order[i] = i
		}
		rem := func(i int) money.Decimal { return exact[keys[i]].Sub(rounded[i]) }
		sort.SliceStable(order, func(a, b int) bool {
			if steps >= 0 {
				return rem(order[a]).Cmp(rem(order[b])) > 0
			}
			return rem(order[a]).Cmp(rem(order[b])) < 0
		})
		for n := 0; n < abs(steps) && len(order) > 0; n++ {
			i := order[n%len(order)]
			if steps > 0 {
				rounded[i] = rounded[i].Add(cent)
			} else {
				rounded[i] = rounded[i].Sub(cent)
			}
		}
		for i, k := range keys {
			out = append(out, Entry{CostCenterID: k[0], Currency: cur, Amount: rounded[i]})
		}
	}
	return out
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

// exactByCenter sums lines by cost center and currency.
func exactByCenter(lines []Line) map[[2]string]money.Decimal {
	out := map[[2]string]money.Decimal{}
	for _, l := range lines {
		k := [2]string{l.CostCenterID, l.Currency}
		out[k] = out[k].Add(l.Amount)
	}
	return out
}

// JournalCSV writes the journal of a version, or with base > 0 the change
// from version base (a restatement journal). It depends only on the two
// versions, so it is the same file every time.
func JournalCSV(period time.Time, version int32, lines []Line, centers map[string]CenterInfo,
	base int32, baseLines []Line) []byte {
	exact := exactByCenter(lines)
	desc := fmt.Sprintf("Chargeback %s v%d", period.Format("2006-01"), version)
	if base > 0 {
		for k, v := range exactByCenter(baseLines) {
			exact[k] = exact[k].Sub(v)
		}
		desc = fmt.Sprintf("Restatement %s v%d vs v%d", period.Format("2006-01"), version, base)
	}
	var buf bytes.Buffer
	w := csv.NewWriter(&buf)
	_ = w.Write([]string{"billing_period", "version", "base_version", "cost_center_id", "cost_center_name", "gl_account",
		"currency", "amount", "description"})
	for _, e := range RoundEntries(exact) {
		c := centers[e.CostCenterID]
		id := e.CostCenterID
		if id == Unallocated {
			id = "UNALLOCATED"
		}
		baseText := ""
		if base > 0 {
			baseText = strconv.Itoa(int(base))
		}
		_ = w.Write([]string{period.Format("2006-01"), strconv.Itoa(int(version)), baseText, csvSafe(id), csvSafe(c.Name),
			csvSafe(c.GLAccount), e.Currency, e.Amount.StringFixed(2, money.HalfEven), desc})
	}
	w.Flush()
	return buf.Bytes()
}

// csvSafe keeps spreadsheet programs from reading text as a formula.
func csvSafe(s string) string {
	if s != "" && strings.ContainsRune("=+-@\t\r", rune(s[0])) {
		return "'" + s
	}
	return s
}
