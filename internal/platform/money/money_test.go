package money

import (
	"encoding/json"
	"errors"
	"testing"
)

func mustParse(t *testing.T, s string) Decimal {
	t.Helper()
	d, err := Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestExactArithmetic(t *testing.T) {
	// 0.1 + 0.2 is not 0.3 in binary floating point; it must be here.
	got := mustParse(t, "0.1").Add(mustParse(t, "0.2"))
	if !got.Equal(mustParse(t, "0.3")) {
		t.Fatalf("0.1 + 0.2 = %s", got)
	}
	sum := Sum(mustParse(t, "0.0000000001"), mustParse(t, "1234567890123456789.9999999999"))
	if sum.String() != "1234567890123456790" {
		t.Fatalf("sum = %s", sum)
	}
}

func TestRound(t *testing.T) {
	cases := []struct {
		in   string
		mode RoundingMode
		want string
	}{
		{"2.345", HalfEven, "2.34"},
		{"2.355", HalfEven, "2.36"},
		{"-2.345", HalfEven, "-2.34"},
		{"2.345", HalfAwayFromZero, "2.35"},
		{"-2.345", HalfAwayFromZero, "-2.35"},
		{"2.349", TowardZero, "2.34"},
		{"-2.349", TowardZero, "-2.34"},
	}
	for _, c := range cases {
		got := mustParse(t, c.in).Round(2, c.mode)
		if !got.Equal(mustParse(t, c.want)) {
			t.Errorf("Round(%s, %d) = %s, want %s", c.in, c.mode, got, c.want)
		}
	}
}

func TestDiv(t *testing.T) {
	cases := []struct {
		a, b  string
		scale int32
		mode  RoundingMode
		want  string
	}{
		{"10", "3", 2, HalfEven, "3.33"},
		{"20", "3", 2, HalfEven, "6.67"},
		{"1", "8", 2, HalfEven, "0.12"},         // 0.125: tie, keep even 2
		{"3", "8", 2, HalfEven, "0.38"},         // 0.375: tie, round to even 8
		{"1", "8", 2, HalfAwayFromZero, "0.13"}, // 0.125: tie, away from zero
		{"-1", "8", 2, HalfAwayFromZero, "-0.13"},
		{"-1", "8", 2, HalfEven, "-0.12"},
		{"1", "-8", 2, HalfAwayFromZero, "-0.13"},
		{"-0.0001", "1", 2, HalfAwayFromZero, "0"},
		{"-0.005", "1", 2, HalfAwayFromZero, "-0.01"},
		{"2", "3", 0, TowardZero, "0"},
		{"1000000000000000000000", "7", 10, HalfEven, "142857142857142857142.8571428571"},
	}
	for _, c := range cases {
		got, err := mustParse(t, c.a).Div(mustParse(t, c.b), c.scale, c.mode)
		if err != nil {
			t.Fatalf("%s / %s: %v", c.a, c.b, err)
		}
		if !got.Equal(mustParse(t, c.want)) {
			t.Errorf("%s / %s (scale %d, mode %d) = %s, want %s", c.a, c.b, c.scale, c.mode, got, c.want)
		}
	}
	if _, err := FromInt(1).Div(Decimal{}, 2, HalfEven); !errors.Is(err, ErrDivisionByZero) {
		t.Errorf("expected ErrDivisionByZero, got %v", err)
	}
}

func TestRoundPanicsOnInvalidScale(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("expected panic for negative scale")
		}
	}()
	FromInt(1).Round(-1, HalfEven)
}

func TestStringFixed(t *testing.T) {
	if got := mustParse(t, "12.5").StringFixed(2, HalfEven); got != "12.50" {
		t.Errorf("StringFixed = %q", got)
	}
	if got := mustParse(t, "0.125").StringFixed(2, HalfEven); got != "0.12" {
		t.Errorf("StringFixed = %q", got)
	}
}

func TestJSON(t *testing.T) {
	type payload struct {
		Amount Decimal `json:"amount"`
	}
	b, err := json.Marshal(payload{Amount: mustParse(t, "1234.5600")})
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != `{"amount":"1234.56"}` {
		t.Errorf("marshal = %s", b)
	}

	var p payload
	if err := json.Unmarshal([]byte(`{"amount":"0.1"}`), &p); err != nil || p.Amount.String() != "0.1" {
		t.Errorf("unmarshal string: %v %s", err, p.Amount)
	}
	// A number literal with more digits than float64 holds must stay exact.
	if err := json.Unmarshal([]byte(`{"amount":12345678901234567890.123456789}`), &p); err != nil ||
		p.Amount.String() != "12345678901234567890.123456789" {
		t.Errorf("unmarshal number: %v %s", err, p.Amount)
	}
	if err := json.Unmarshal([]byte(`{"amount":null}`), &p); err == nil {
		t.Error("expected error for null")
	}
}

func TestScanRejectsFloat(t *testing.T) {
	var d Decimal
	if err := d.Scan("42.000001"); err != nil || d.String() != "42.000001" {
		t.Fatalf("scan string: %v %s", err, d)
	}
	if err := d.Scan([]byte("-7.5")); err != nil || d.String() != "-7.5" {
		t.Fatalf("scan bytes: %v %s", err, d)
	}
	var f any = 0.5 // simulates a driver returning a binary float
	if err := d.Scan(f); err == nil {
		t.Fatal("expected float source to be rejected")
	}
	if err := d.Scan(nil); err == nil {
		t.Fatal("expected NULL to be rejected")
	}
	v, err := mustParse(t, "1.10").Value()
	if err != nil || v != "1.1" {
		t.Fatalf("Value = %v, %v", v, err)
	}
}
