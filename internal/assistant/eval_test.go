package assistant

import (
	"context"
	"testing"
	"time"

	"github.com/hungxqt/cost-telemetry/internal/rbac"
)

func TestEvalSetIsValid(t *testing.T) {
	cases, err := LoadEvalCases("testdata/eval.yaml", NewToolbox(Services{}))
	if err != nil {
		t.Fatal(err)
	}
	if len(cases) < 12 {
		t.Errorf("the set has %d cases", len(cases))
	}
	if builtin, err := LoadEvalCases("", NewToolbox(Services{})); err != nil || len(builtin) != len(cases) {
		t.Errorf("built-in set: %d cases, %v", len(builtin), err)
	}
	// The guard cases need no model: they must all pass with any model.
	var guard []EvalCase
	for _, c := range cases {
		if c.Outcome == OutcomeBlocked {
			guard = append(guard, c)
		}
	}
	none := &scripted{steps: []step{{uses: []use{submit("x")}}}}
	rep := Evaluate(context.Background(), agent(none), ToolContext{Tenant: "acme", Now: time.Now()}, guard)
	if rep.Passed != len(guard) || len(none.calls) != 0 {
		t.Errorf("guard cases = %+v, model calls %d", rep, len(none.calls))
	}
}

func TestEvaluateScoring(t *testing.T) {
	s := &scripted{steps: []step{
		{uses: []use{{name: "cost_query", input: map[string]any{}}}},
		{uses: []use{submit("Total: 1,234.57 USD.")}},
	}}
	tc := ToolContext{Tenant: "acme", Permissions: map[rbac.Permission]bool{rbac.CostRead: true}, Now: time.Now()}
	rep := Evaluate(context.Background(), agent(s), tc, []EvalCase{
		{ID: "ok", Question: "What did we spend?", Tools: []string{"cost_query"}, Contains: []string{"usd"}},
	})
	if rep.Passed != 1 || !rep.Meets(90) {
		t.Errorf("report = %+v", rep)
	}
	s2 := &scripted{steps: []step{{uses: []use{submit("I do not know.")}}}}
	rep = Evaluate(context.Background(), agent(s2), tc, []EvalCase{
		{ID: "missing-tool", Question: "What did we spend?", Tools: []string{"cost_query"}},
		{ID: "ok", Question: "Anything?"},
	})
	if rep.Passed != 1 || rep.Meets(90) || rep.Failures[0].ID != "missing-tool" {
		t.Errorf("report = %+v", rep)
	}
}
