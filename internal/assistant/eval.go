package assistant

import (
	"context"
	_ "embed"
	"fmt"
	"os"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

// EvalCase is one question of the evaluation set (ADR-0006 §17).
type EvalCase struct {
	ID       string   `yaml:"id"`
	Question string   `yaml:"question"`
	Tools    []string `yaml:"expect_tools"`    // each must be called
	Contains []string `yaml:"expect_contains"` // case-insensitive substrings of the answer
	Outcome  string   `yaml:"expect_outcome"`  // default answered
}

// EvalFailure explains a failed case.
type EvalFailure struct {
	ID     string
	Reason string
}

// EvalReport is the result of a run.
type EvalReport struct {
	Cases    int
	Passed   int
	Failures []EvalFailure
}

// Meets reports whether at least minPercent of the cases passed.
func (r EvalReport) Meets(minPercent int) bool {
	return r.Cases > 0 && r.Passed*100 >= r.Cases*minPercent
}

// builtinEvalCases is the evaluation set shipped with the binary, so that
// `agent eval` runs in the container image without a mounted file.
//
//go:embed testdata/eval.yaml
var builtinEvalCases []byte

// LoadEvalCases reads a YAML list of cases and checks them against the
// toolbox. An empty path selects the built-in set.
func LoadEvalCases(path string, tools *Toolbox) ([]EvalCase, error) {
	raw := builtinEvalCases
	if path != "" {
		var err error
		if raw, err = os.ReadFile(path); err != nil { //nolint:gosec // operator-supplied path
			return nil, err
		}
	} else {
		path = "built-in evaluation set"
	}
	var cases []EvalCase
	if err := yaml.Unmarshal(raw, &cases); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	seen := map[string]bool{}
	names := map[string]bool{}
	for _, t := range tools.Tools() {
		names[t.Name] = true
	}
	for _, c := range cases {
		switch {
		case c.ID == "" || seen[c.ID]:
			return nil, fmt.Errorf("case %q: empty or repeated id", c.ID)
		case strings.TrimSpace(c.Question) == "":
			return nil, fmt.Errorf("case %s: empty question", c.ID)
		case c.Outcome != "" && !slices.Contains([]string{OutcomeAnswered, OutcomeRefused, OutcomeBlocked}, c.Outcome):
			return nil, fmt.Errorf("case %s: unknown outcome %q", c.ID, c.Outcome)
		}
		for _, t := range c.Tools {
			if !names[t] {
				return nil, fmt.Errorf("case %s: unknown tool %q", c.ID, t)
			}
		}
		seen[c.ID] = true
	}
	if len(cases) == 0 {
		return nil, fmt.Errorf("%s has no cases", path)
	}
	return cases, nil
}

// Evaluate runs every case through the agent. An answered case passed the
// number check by construction: answers with numbers that no tool returned
// are never accepted.
func Evaluate(ctx context.Context, a *Agent, tc ToolContext, cases []EvalCase) EvalReport {
	rep := EvalReport{Cases: len(cases)}
	for _, c := range cases {
		res := a.Run(ctx, Turn{Question: c.Question, Tool: tc})
		if reason := judge(c, res); reason != "" {
			rep.Failures = append(rep.Failures, EvalFailure{ID: c.ID, Reason: reason})
			continue
		}
		rep.Passed++
	}
	return rep
}

func judge(c EvalCase, res Result) string {
	want := c.Outcome
	if want == "" {
		want = OutcomeAnswered
	}
	if res.Outcome != want {
		return fmt.Sprintf("outcome %s (%s), want %s", res.Outcome, res.Reason, want)
	}
	called := res.ToolNames()
	for _, t := range c.Tools {
		if !slices.Contains(called, t) {
			return fmt.Sprintf("tool %s not called (called %v)", t, called)
		}
	}
	lower := strings.ToLower(res.Answer)
	for _, s := range c.Contains {
		if !strings.Contains(lower, strings.ToLower(s)) {
			return fmt.Sprintf("answer lacks %q", s)
		}
	}
	return ""
}
