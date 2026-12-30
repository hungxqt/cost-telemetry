// Package archtest enforces architecture rules that the compiler cannot:
// no binary floating point outside approved packages, and restricted imports
// for dependencies that must stay inside one module.
package archtest

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// floatAllowed lists package directories that may use float32/float64, each
// with the reason. Financial values must use money.Decimal (ADR-0011).
var floatAllowed = map[string]string{
	"internal/devdata": "writes synthetic CUR 2.0 files, whose cost columns are IEEE doubles like the source",
}

// importRules restricts where an import path may be used. A key ending in
// "/..." also matches every sub-package; other keys match exactly.
var importRules = map[string][]string{
	// Exact decimals are wrapped by the money package so that rounding stays explicit.
	"github.com/shopspring/decimal/...": {"internal/platform/money"},
	// DuckDB needs CGO; it is limited to the transformation module used by cmd/ingest (ADR-0004).
	"github.com/duckdb/duckdb-go/...": {"internal/transform"},
	// Bedrock is called only by the assistant module, which enforces the residency policy (ADR-0006).
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime/...": {"internal/assistant"},
	// The pipeline links DuckDB; only the ingest and worker entrypoints use it.
	// The API reaches runs through internal/ingestctl.
	"github.com/hungxqt/cost-telemetry/internal/pipeline":  {"cmd/ingest", "cmd/worker"},
	"github.com/hungxqt/cost-telemetry/internal/transform": {"cmd/ingest", "internal/pipeline"},
	// Synthetic data is for development commands and tests, never for serving.
	"github.com/hungxqt/cost-telemetry/internal/devdata": {"cmd/ingest"},
	// Provider adapters are wired by the ingest entrypoint and the pipeline
	// tests only. Business logic (mart, budgets, chargeback, reports,
	// anomalies, assistant, API) works on the normalised mart and never
	// imports a provider (ADR-0014). devdata writes GCP rows in the
	// collector's own format.
	"github.com/hungxqt/cost-telemetry/internal/provider/aws":   {"cmd/ingest"},
	"github.com/hungxqt/cost-telemetry/internal/provider/azure": {"cmd/ingest"},
	"github.com/hungxqt/cost-telemetry/internal/provider/gcp":   {"cmd/ingest", "internal/devdata"},
	// Outbound identity federation issues credentials for customer clouds:
	// only the ingest entrypoint and the provider adapters use it.
	"github.com/hungxqt/cost-telemetry/internal/federation": {"cmd/ingest", "internal/provider/azure", "internal/provider/gcp"},
	// AWS customer APIs used for cost data stay in the AWS adapter; the
	// cell's own AWS services (S3 lake, EventBridge, SES, Secrets Manager,
	// Step Functions, RDS) are hosting infrastructure and are not limited.
	"github.com/aws/aws-sdk-go-v2/service/costexplorer/...":        {"internal/provider/aws", "internal/anomaly"},
	"github.com/aws/aws-sdk-go-v2/service/costoptimizationhub/...": {"internal/provider/aws", "internal/optimize"},
	"github.com/aws/aws-sdk-go-v2/credentials/stscreds":            {"internal/provider/aws"},
	"github.com/aws/aws-sdk-go-v2/service/sts":                     {"internal/provider/aws", "internal/federation", "cmd/ingest"},
	// Optimization Playbooks (ADR-0017). Everything that touches a customer
	// resource or a customer's automation lives in the AWS adapter, which
	// only cmd/ingest wires: the API and the worker cannot reach a customer
	// account even by mistake. The cell uses EC2, Auto Scaling, load
	// balancer and RDS clients for Describe calls only, and Systems Manager
	// only to start, read and stop an automation the customer owns.
	"github.com/aws/aws-sdk-go-v2/service/ec2/...":                    {"internal/provider/aws"},
	"github.com/aws/aws-sdk-go-v2/service/autoscaling/...":            {"internal/provider/aws"},
	"github.com/aws/aws-sdk-go-v2/service/elasticloadbalancing/...":   {"internal/provider/aws"},
	"github.com/aws/aws-sdk-go-v2/service/elasticloadbalancingv2/...": {"internal/provider/aws"},
	"github.com/aws/aws-sdk-go-v2/service/rds/...":                    {"internal/provider/aws"},
	"github.com/aws/aws-sdk-go-v2/service/ssm/...":                    {"internal/provider/aws"},
	// The remediation services are wired by the entrypoints and the API;
	// provider adapters implement its interfaces. No other business package
	// depends on it: actions and tickets reach it through small interfaces.
	"github.com/hungxqt/cost-telemetry/internal/remediation": {"cmd/api", "cmd/worker", "cmd/ingest", "internal/httpapi",
		"internal/provider/aws", "internal/provider/azure", "internal/provider/gcp"},
	// The standard log package bypasses structured logging; use log/slog.
	"log": {},
}

// pureImports are the only imports of internal/playbook besides the standard
// library. The package decides what may run; it must stay a function of its
// inputs, with no database, network or cloud SDK behind it.
var pureImports = []string{"github.com/hungxqt/cost-telemetry/internal/platform/money"}

func TestPlaybookPackageIsPure(t *testing.T) {
	seen := false
	for _, f := range loadFiles(t) {
		if f.dir != "internal/playbook" {
			continue
		}
		seen = true
		for _, imp := range f.file.Imports {
			path, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				t.Fatal(err)
			}
			std := !strings.Contains(strings.SplitN(path, "/", 2)[0], ".")
			switch {
			case std && path != "net/http" && path != "os" && path != "os/exec" && path != "database/sql" && !strings.HasPrefix(path, "net"):
			case slices.Contains(pureImports, path):
			default:
				t.Errorf("%s imports %q; internal/playbook must stay pure", f.rel, path)
			}
		}
	}
	if !seen {
		t.Fatal("internal/playbook not found")
	}
}

// TestRemediationReachesCustomersOnlyThroughInterfaces: the remediation
// package knows providers by its Inspector and Executor interfaces, never by
// an SDK or an adapter.
func TestRemediationReachesCustomersOnlyThroughInterfaces(t *testing.T) {
	for _, f := range loadFiles(t) {
		if f.dir != "internal/remediation" {
			continue
		}
		for _, imp := range f.file.Imports {
			path, _ := strconv.Unquote(imp.Path.Value)
			if strings.HasPrefix(path, "github.com/aws/") || strings.Contains(path, "/internal/provider/") || strings.HasSuffix(path, "/internal/federation") ||
				path == "net/http" {
				t.Errorf("%s imports %q", f.rel, path)
			}
		}
	}
}

type goFile struct {
	rel  string // slash-separated path relative to the repository root
	dir  string
	file *ast.File
	fset *token.FileSet
}

func loadFiles(t *testing.T) []goFile {
	t.Helper()
	root := filepath.Join("..", "..")
	var files []goFile
	for _, top := range []string{"cmd", "internal"} {
		err := filepath.WalkDir(filepath.Join(root, top), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			src, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			fset := token.NewFileSet()
			f, err := parser.ParseFile(fset, path, src, parser.SkipObjectResolution)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			files = append(files, goFile{rel: rel, dir: filepath.ToSlash(filepath.Dir(rel)), file: f, fset: fset})
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(files) == 0 {
		t.Fatal("no Go files found; check the repository layout")
	}
	return files
}

func TestNoBinaryFloatingPoint(t *testing.T) {
	for _, f := range loadFiles(t) {
		if _, ok := floatAllowed[f.dir]; ok {
			continue
		}
		ast.Inspect(f.file, func(n ast.Node) bool {
			id, ok := n.(*ast.Ident)
			if ok && (id.Name == "float32" || id.Name == "float64") {
				t.Errorf("%s: %s is not allowed (use money.Decimal, or add the package to floatAllowed with a reason)",
					f.fset.Position(id.Pos()), id.Name)
			}
			return true
		})
	}
}

func TestRestrictedImports(t *testing.T) {
	rules := make([]string, 0, len(importRules))
	for r := range importRules {
		rules = append(rules, r)
	}
	sort.Strings(rules)

	for _, f := range loadFiles(t) {
		for _, imp := range f.file.Imports {
			path, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				t.Fatal(err)
			}
			for _, rule := range rules {
				if !matchesRule(path, rule) {
					continue
				}
				if !allowedIn(f.dir, importRules[rule]) {
					t.Errorf("%s imports %q, which is only allowed in %v", f.rel, path, importRules[rule])
				}
			}
		}
	}
}

func matchesRule(path, rule string) bool {
	if base, ok := strings.CutSuffix(rule, "/..."); ok {
		return path == base || strings.HasPrefix(path, base+"/")
	}
	return path == rule
}

func TestMatchesRule(t *testing.T) {
	cases := []struct {
		path, rule string
		want       bool
	}{
		{"log", "log", true},
		{"log/slog", "log", false},
		{"github.com/duckdb/duckdb-go/v2", "github.com/duckdb/duckdb-go/...", true},
		{"github.com/duckdb/duckdb-go", "github.com/duckdb/duckdb-go/...", true},
		{"github.com/duckdb/duckdb-gox", "github.com/duckdb/duckdb-go/...", false},
	}
	for _, c := range cases {
		if got := matchesRule(c.path, c.rule); got != c.want {
			t.Errorf("matchesRule(%q, %q) = %v, want %v", c.path, c.rule, got, c.want)
		}
	}
}

func allowedIn(dir string, prefixes []string) bool {
	for _, p := range prefixes {
		if dir == p || strings.HasPrefix(dir, p+"/") {
			return true
		}
	}
	return false
}
