package transform

import (
	"strings"
	"testing"

	"time"

	"github.com/hungxqt/cost-telemetry/internal/provider"
)

func mustPeriod(t *testing.T, s string) time.Time {
	t.Helper()
	p, err := time.Parse("2006-01", s)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestSourceProjection(t *testing.T) {
	present := map[string]bool{}
	for _, c := range curColumns {
		present[c.name] = true
	}
	delete(present, "resource_tags")
	delete(present, "line_item_resource_id")
	got, err := sourceProjection(present)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, `CAST(NULL AS MAP(VARCHAR, VARCHAR)) AS "resource_tags"`) ||
		!strings.Contains(got, `CAST(NULL AS VARCHAR) AS "line_item_resource_id"`) {
		t.Errorf("optional columns must become typed NULLs:\n%s", got)
	}

	delete(present, "reservation_effective_cost")
	if _, err := sourceProjection(present); err == nil || !strings.Contains(err.Error(), "reservation_effective_cost") {
		t.Errorf("missing required column must be reported, got %v", err)
	}
}

func TestTagsJSON(t *testing.T) {
	if tagsJSON(nil) != "'{}'" {
		t.Error("no tag keys must give an empty JSON object")
	}
	got := tagsJSON([]string{"user_project", "user_team"})
	want := "CAST(json_object('user_project', nullif(Tags['user_project'], ''), 'user_team', nullif(Tags['user_team'], '')) AS VARCHAR)"
	if got != want {
		t.Errorf("tagsJSON = %s", got)
	}
}

func TestInputValidation(t *testing.T) {
	ok := CURInput{Files: []string{"a"}, OutDir: "o"}
	ok.BillingPeriod = mustPeriod(t, "2026-11")
	if err := ok.validate(); err != nil {
		t.Fatal(err)
	}
	bad := ok
	bad.TagKeys = []string{"x'); DROP TABLE t; --"}
	if bad.validate() == nil {
		t.Error("a tag key with quotes must be rejected")
	}
	o := Options{WorkDir: "w", MemoryLimit: "1GB; SET x=1"}
	if o.validate() == nil {
		t.Error("an invalid memory limit must be rejected")
	}
}

func TestRenderFailsOnUnfilledPlaceholder(t *testing.T) {
	if _, err := render("cur_mart.sql", map[string]string{"focus": "'x'"}); err == nil {
		t.Error("render must fail when a placeholder is left")
	}
}

// A placeholder in a SQL comment would be replaced by multi-line SQL and
// break the statement; placeholders belong in code only.
func TestSQLCommentsHaveNoPlaceholders(t *testing.T) {
	entries, err := sqlFiles.ReadDir("sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		b, err := sqlFiles.ReadFile("sql/" + e.Name())
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(b), "\n") {
			if c := strings.Index(line, "--"); c >= 0 && strings.Contains(line[c:], "{{") {
				t.Errorf("%s:%d: placeholder in a comment", e.Name(), i+1)
			}
		}
	}
}

func TestSupportedSchemas(t *testing.T) {
	for _, d := range provider.All() {
		for _, k := range d.Kinds {
			for _, s := range d.Schemas {
				if !Supported(k, s) {
					t.Errorf("%s declares schema %s but has no normalizer", k, s)
				}
			}
		}
	}
	if Supported(provider.KindAzureFOCUS, "focus-9.9") || Supported(provider.KindAWSCUR2, "focus-1.0") {
		t.Error("an unknown schema must not be supported")
	}
}

func TestCategoryCaseQuotesValues(t *testing.T) {
	expr := categoryCase("ServiceName", map[string]string{"It's": "Compute"})
	if !strings.Contains(expr, "'It''s'") {
		t.Errorf("value not quoted: %s", expr)
	}
	if AWSServiceCategory("AmazonEC2") != "Compute" || AWSServiceCategory("SomethingNew") != "" {
		t.Error("AWS service category mapping is wrong")
	}
}

func TestProjectionSubstitutesOptionalColumns(t *testing.T) {
	cols := []column{{"BilledCost", "VARCHAR", true}, {"Tags", "VARCHAR", false}}
	proj, missing := projection(cols, map[string]bool{"billedcost": true})
	if len(missing) != 0 || !strings.Contains(proj, `CAST("BilledCost" AS VARCHAR)`) || !strings.Contains(proj, `CAST(NULL AS VARCHAR) AS "Tags"`) {
		t.Errorf("projection = %s, missing %v", proj, missing)
	}
	if _, missing := projection(cols, map[string]bool{"tags": true}); len(missing) != 1 || missing[0] != "BilledCost" {
		t.Errorf("missing = %v", missing)
	}
}

func TestFOCUSInputValidation(t *testing.T) {
	ok := Input{Files: []string{"a"}, BillingPeriod: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), OutDir: "o", Format: provider.FormatCSVGzip}
	if err := ok.validate(); err != nil {
		t.Fatal(err)
	}
	bad := ok
	bad.Format = "xlsx"
	if bad.validate() == nil {
		t.Error("unknown format accepted")
	}
	bad = ok
	bad.BillingPeriod = time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)
	if bad.validate() == nil {
		t.Error("billing period not on the first day accepted")
	}
	if s, _ := provider.StatusOf(errSchema(provider.KindAzureFOCUS, "focus-9.9")); s != provider.StatusSchema {
		t.Errorf("errSchema status = %s", s)
	}
}
