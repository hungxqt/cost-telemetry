package gcp

import "testing"

func TestMoneyAndMonthly(t *testing.T) {
	cases := []struct {
		units string
		nanos int64
		want  string
	}{{"-12", -500000000, "-12.5"}, {"0", 1, "0.000000001"}, {"", 0, "0"}, {"123456789012345", 990000000, "123456789012345.99"}}
	for _, c := range cases {
		got, err := Money(c.units, c.nanos)
		if err != nil || got.String() != c.want {
			t.Errorf("Money(%q, %d) = %s, %v; want %s", c.units, c.nanos, got, err, c.want)
		}
	}
	if _, err := Money("x", 0); err == nil {
		t.Error("invalid units accepted")
	}
	weekly, _ := Money("7", 0)
	if got := monthly(weekly, "604800s"); got.String() != "30" {
		t.Errorf("weekly 7 -> monthly %s, want 30", got)
	}
}
