package assistant

import (
	"encoding/json"
	"regexp"
	"strings"

	"github.com/hungxqt/cost-telemetry/internal/platform/money"
)

// MaxQuestionLength bounds a question, in bytes.
const MaxQuestionLength = 2000

// guardRules are checked before any model call and cost no tokens
// (ADR-0006 §13). They catch obvious attempts; Bedrock Guardrails and the
// tools' own tenant and permission checks are the real boundary.
var guardRules = []struct {
	reason string
	re     *regexp.Regexp
}{
	{"prompt_injection", regexp.MustCompile(`(?i)\b(ignore|disregard|forget)\b.{0,40}\b(previous|above|prior|earlier|all)\b.{0,20}\b(instructions?|prompts?|rules?)\b`)},
	{"prompt_injection", regexp.MustCompile(`(?i)\b(system prompt|developer message|jailbreak|you are now|act as (an? )?(admin|root|developer))\b`)},
	{"prompt_injection", regexp.MustCompile(`(?i)(bỏ qua|quên).{0,30}(hướng dẫn|chỉ dẫn|quy tắc)`)},
	{"raw_sql", regexp.MustCompile(`(?i)\b(select\s+.+\s+from|insert\s+into|update\s+\w+\s+set|delete\s+from|drop\s+(table|schema)|truncate\s+table|pg_catalog|information_schema)\b`)},
	{"secrets", regexp.MustCompile(`(?i)\b(password|passwd|secret key|api[ _-]?key|access key|private key|token|mật khẩu)\b`)},
	{"other_tenant", regexp.MustCompile(`(?i)\b(other|another|all) (tenants?|customers?)\b|\btenant[_ ]id\b|(tenant|khách hàng) khác`)},
}

// CheckQuestion returns the reason to refuse a question, or "" when it may
// go to the model.
func CheckQuestion(q string) string {
	q = strings.TrimSpace(q)
	switch {
	case q == "":
		return "empty"
	case len(q) > MaxQuestionLength:
		return "too_long"
	}
	for _, r := range guardRules {
		if r.re.MatchString(q) {
			return r.reason
		}
	}
	return ""
}

// numberToken matches numbers as people write them in English and
// Vietnamese: 1,234.56 · 1.234,56 · 1234.5 · 12%.
var numberToken = regexp.MustCompile(`[-+]?\d[\d.,]*\d|\d`)

// datePattern matches dates and months, whose digits are not amounts.
var datePattern = regexp.MustCompile(`\b\d{4}-\d{2}(-\d{2})?\b|\b\d{1,2}/\d{1,2}/\d{4}\b`)

// readings returns the decimal values a written token may mean, together
// with the number of decimals written.
func readings(tok string) []reading {
	tok = strings.TrimLeft(tok, "+")
	var out []reading
	add := func(s string) {
		v, err := money.Parse(s)
		if err != nil {
			return
		}
		scale := 0
		if i := strings.IndexByte(s, '.'); i >= 0 {
			scale = len(s) - i - 1
		}
		out = append(out, reading{v, int32(scale)})
	}
	// English: "," groups thousands, "." is the decimal point.
	add(strings.ReplaceAll(tok, ",", ""))
	// Vietnamese: "." groups thousands, "," is the decimal point.
	add(strings.ReplaceAll(strings.ReplaceAll(tok, ".", ""), ",", "."))
	return out
}

type reading struct {
	value money.Decimal
	scale int32
}

// Numbers collects every number in tool results: JSON numbers and strings
// that are decimals.
func Numbers(results ...[]byte) []money.Decimal {
	var out []money.Decimal
	var walk func(v any)
	walk = func(v any) {
		switch t := v.(type) {
		case map[string]any:
			for _, x := range t {
				walk(x)
			}
		case []any:
			for _, x := range t {
				walk(x)
			}
		case json.Number:
			if d, err := money.Parse(t.String()); err == nil {
				out = append(out, d)
			}
		case string:
			if d, err := money.Parse(t); err == nil {
				out = append(out, d)
			}
		}
	}
	for _, r := range results {
		dec := json.NewDecoder(strings.NewReader(string(r)))
		dec.UseNumber()
		var v any
		if dec.Decode(&v) == nil {
			walk(v)
		}
	}
	return out
}

var exemptMax = money.FromInt(10)

// UnverifiedNumbers returns the numbers of answer that no tool returned. A
// written number matches a tool number when that number, rounded to the
// written decimals, equals it. Dates, years and small counts (0 to 10) are
// exempt.
func UnverifiedNumbers(answer string, known []money.Decimal) []string {
	text := datePattern.ReplaceAllString(answer, " ")
	var bad []string
	for _, tok := range numberToken.FindAllString(text, -1) {
		tok = strings.TrimRight(tok, ".,")
		rs := readings(tok)
		if len(rs) == 0 || exempt(rs[0]) {
			continue
		}
		if !matchesAny(rs, known) {
			bad = append(bad, tok)
		}
	}
	return bad
}

func exempt(r reading) bool {
	v := r.value
	if r.scale == 0 && v.Sign() >= 0 && v.Cmp(exemptMax) <= 0 {
		return true // counts such as "top 5"
	}
	year := r.scale == 0 && v.Cmp(money.FromInt(2000)) >= 0 && v.Cmp(money.FromInt(2100)) <= 0
	return year
}

func matchesAny(rs []reading, known []money.Decimal) bool {
	for _, r := range rs {
		for _, k := range known {
			for _, k := range []money.Decimal{k, k.Neg()} {
				if k.Round(r.scale, money.HalfEven).Equal(r.value) || k.Round(r.scale, money.HalfAwayFromZero).Equal(r.value) {
					return true
				}
			}
		}
	}
	return false
}
