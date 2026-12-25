package transform

import (
	"strings"
	"testing"
	"time"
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
