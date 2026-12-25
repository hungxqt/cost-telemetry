package semantic

import (
	"strings"
	"testing"
	"time"
)

var (
	nov = time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	dec = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
)

func TestCompileParameterizesEverything(t *testing.T) {
	q := Query{
		Metric: "effective_cost", Start: nov, End: dec, Granularity: Month,
		GroupBy: []string{"service", "tag:user_project"},
		Filters: []Filter{{Dimension: "account", Values: []string{"111'; DROP TABLE x; --"}}},
	}
	c, err := q.Compile()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(c.SQL, "DROP TABLE") || strings.Contains(c.SQL, "user_project") {
		t.Errorf("values and tag keys must be parameters, not SQL:\n%s", c.SQL)
	}
	for _, want := range []string{"sum(effective_cost)", "date_trunc('month', usage_date)", "service_name", "allocation_tags ->> $3", "sub_account_id = ANY($4::text[])"} {
		if !strings.Contains(c.SQL, want) {
			t.Errorf("SQL lacks %q:\n%s", want, c.SQL)
		}
	}
	if len(c.Args) != 5 || c.Args[0] != "2026-11-01" || c.Args[2] != "user_project" || c.Args[4] != 10 {
		t.Errorf("args = %#v", c.Args)
	}
}

func TestNormalizeRejectsInvalidQueries(t *testing.T) {
	base := func() Query { return Query{Start: nov, End: dec} }
	cases := map[string]func(*Query){
		"unknown metric":     func(q *Query) { q.Metric = "billed_cost; --" },
		"unknown dimension":  func(q *Query) { q.GroupBy = []string{"sub_account_id"} },
		"bad tag key":        func(q *Query) { q.GroupBy = []string{"tag:a'b"} },
		"too many groups":    func(q *Query) { q.GroupBy = []string{"service", "region", "account"} },
		"duplicate group":    func(q *Query) { q.GroupBy = []string{"service", "service"} },
		"empty filter":       func(q *Query) { q.Filters = []Filter{{Dimension: "service"}} },
		"reversed range":     func(q *Query) { q.Start, q.End = dec, nov },
		"range too long":     func(q *Query) { q.Start = nov.AddDate(-3, 0, 0) },
		"bad granularity":    func(q *Query) { q.Granularity = "hour" },
		"limit out of range": func(q *Query) { q.Limit = 51 },
	}
	for name, mutate := range cases {
		q := base()
		mutate(&q)
		if _, err := q.Compile(); err == nil {
			t.Errorf("%s: query was accepted", name)
		}
	}
	q := base()
	if err := q.Normalize(); err != nil || q.Metric != "billed_cost" || q.Granularity != Day || q.Limit != 10 {
		t.Errorf("defaults not applied: %+v %v", q, err)
	}
}

func TestDimensionValuesSQL(t *testing.T) {
	c, err := DimensionValuesSQL("tag:user_team", nov, dec, 100)
	if err != nil || !strings.Contains(c.SQL, "allocation_tags ->> $3") || len(c.Args) != 4 {
		t.Errorf("got %+v, %v", c, err)
	}
	if _, err := DimensionValuesSQL("nope", nov, dec, 100); err == nil {
		t.Error("unknown dimension accepted")
	}
}

func TestSeriesSQL(t *testing.T) {
	start, end := time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC), time.Date(2027, 4, 1, 0, 0, 0, 0, time.UTC)
	c, err := SeriesSQL("effective_cost", "tag:app", Month, start, end, []Filter{{Dimension: "charge_category", Values: []string{"Usage"}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"date_trunc('month', usage_date)::date AS period", "allocation_tags ->> $3", "sum(effective_cost)", "charge_category = ANY($4::text[])"} {
		if !strings.Contains(c.SQL, want) {
			t.Errorf("SQL lacks %q:\n%s", want, c.SQL)
		}
	}
	if len(c.Args) != 4 || c.Args[2] != "app" {
		t.Errorf("args = %v", c.Args)
	}
	total, err := SeriesSQL("billed_cost", "", Day, start, end, nil)
	if err != nil || !strings.Contains(total.SQL, "'' AS value") || len(total.Args) != 2 {
		t.Errorf("total = %+v, %v", total, err)
	}
	for _, bad := range []func() error{
		func() error { _, err := SeriesSQL("nope", "", Day, start, end, nil); return err },
		func() error { _, err := SeriesSQL("billed_cost", "planet", Day, start, end, nil); return err },
		func() error { _, err := SeriesSQL("billed_cost", "", Total, start, end, nil); return err },
		func() error { _, err := SeriesSQL("billed_cost", "", Day, end, start, nil); return err },
		func() error {
			_, err := SeriesSQL("billed_cost", "", Day, start, end, []Filter{{Dimension: "service"}})
			return err
		},
	} {
		if bad() == nil {
			t.Error("invalid series query accepted")
		}
	}
}
