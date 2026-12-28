package fx

import (
	"errors"
	"testing"
	"time"

	"github.com/hungxqt/cost-telemetry/internal/platform/money"
)

func dec(t *testing.T, s string) money.Decimal {
	t.Helper()
	d, err := money.Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestConvertKeepsOriginalsAndListsMissingCurrencies(t *testing.T) {
	set := RateSet{ID: "s1", Name: "treasury", EffectiveDate: "2027-03-31", Version: 2, Source: "treasury month-end",
		Rates: []Rate{{From: "EUR", To: "USD", Rate: dec(t, "1.0825")}, {From: "USD", To: "EUR", Rate: dec(t, "0.9238")}}}
	totals := map[string]money.Decimal{
		"USD": dec(t, "1000.0000000001"),
		"EUR": dec(t, "200.10"),
		"JPY": dec(t, "15000"),
	}
	c := convert(time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC), "billed_cost", "", "USD", set, totals)
	if c.Complete || len(c.Missing) != 1 || c.Missing[0] != "JPY" {
		t.Fatalf("JPY has no rate: %+v", c)
	}
	// 1000.0000000001 + 200.10 × 1.0825 = 1216.6082500001, exactly.
	if c.Total.String() != "1216.6082500001" {
		t.Fatalf("total %s", c.Total)
	}
	for _, l := range c.Lines {
		if !l.Amount.Equal(totals[l.Currency]) {
			t.Errorf("%s: original changed to %s", l.Currency, l.Amount)
		}
		switch l.Currency {
		case "USD":
			if l.Rate == nil || l.Rate.String() != "1" {
				t.Errorf("USD rate %v", l.Rate)
			}
		case "JPY":
			if l.Rate != nil || l.Converted != nil {
				t.Errorf("JPY must not be converted: %+v", l)
			}
		}
	}
	// The answer names the set but does not repeat its rates; the inverse
	// rate USD->EUR is never used to convert EUR to USD.
	if c.RateSet.Rates != nil || c.RateSet.Version != 2 {
		t.Fatalf("rate set %+v", c.RateSet)
	}
}

func TestValidate(t *testing.T) {
	ok := CreateInput{Name: "treasury", EffectiveDate: "2027-03-31", Source: "treasury publication",
		Rates: []Rate{{From: "eur", To: "usd", Rate: dec(t, "1.0825")}}}
	in := ok
	in.Rates = append([]Rate(nil), ok.Rates...)
	if _, err := in.Validate(); err != nil {
		t.Fatal(err)
	}
	if in.Rates[0].From != "EUR" || in.Rates[0].To != "USD" {
		t.Fatalf("currencies not normalised: %+v", in.Rates[0])
	}
	bad := map[string]func(*CreateInput){
		"name":     func(i *CreateInput) { i.Name = "Treasury Rates" },
		"date":     func(i *CreateInput) { i.EffectiveDate = "2027-02-30" },
		"source":   func(i *CreateInput) { i.Source = "" },
		"no rates": func(i *CreateInput) { i.Rates = nil },
		"same":     func(i *CreateInput) { i.Rates = []Rate{{From: "USD", To: "USD", Rate: dec(t, "1")}} },
		"zero":     func(i *CreateInput) { i.Rates = []Rate{{From: "EUR", To: "USD", Rate: dec(t, "0")}} },
		"negative": func(i *CreateInput) { i.Rates = []Rate{{From: "EUR", To: "USD", Rate: dec(t, "-1.1")}} },
		"precision": func(i *CreateInput) {
			i.Rates = []Rate{{From: "EUR", To: "USD", Rate: dec(t, "1.0000000000000000001")}}
		},
		"duplicate": func(i *CreateInput) {
			i.Rates = []Rate{{From: "EUR", To: "USD", Rate: dec(t, "1")}, {From: "EUR", To: "USD", Rate: dec(t, "2")}}
		},
		"bad code":  func(i *CreateInput) { i.Rates = []Rate{{From: "EURO", To: "USD", Rate: dec(t, "1")}} },
		"huge":      func(i *CreateInput) { i.Rates = []Rate{{From: "EUR", To: "USD", Rate: dec(t, "1000000000")}} },
		"long note": func(i *CreateInput) { i.Note = string(make([]byte, 1001)) },
	}
	for name, mutate := range bad {
		in := ok
		in.Rates = append([]Rate(nil), ok.Rates...)
		mutate(&in)
		if _, err := in.Validate(); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: got %v", name, err)
		}
	}
}
