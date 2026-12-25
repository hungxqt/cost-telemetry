package httpapi

import (
	"bytes"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

type openAPIOperation struct {
	OperationID string `yaml:"operationId"`
	Permission  string `yaml:"x-ct-permission"`
}

type openAPIDoc struct {
	OpenAPI string                                 `yaml:"openapi"`
	Paths   map[string]map[string]openAPIOperation `yaml:"paths"`
}

// TestRoutesMatchOpenAPI keeps the Go route table and api/openapi/openapi.yaml
// identical: same operations, same permissions, every operation named.
func TestRoutesMatchOpenAPI(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "api", "openapi", "openapi.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var doc openAPIDoc
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("parse OpenAPI: %v", err)
	}
	if !strings.HasPrefix(doc.OpenAPI, "3.1") {
		t.Errorf("openapi version = %q, want 3.1.x", doc.OpenAPI)
	}

	spec := map[string]string{}
	for path, ops := range doc.Paths {
		for method, op := range ops {
			key := strings.ToUpper(method) + " " + path
			if op.OperationID == "" {
				t.Errorf("%s has no operationId", key)
			}
			if op.Permission == "" {
				t.Errorf("%s has no x-ct-permission", key)
			}
			spec[key] = op.Permission
		}
	}

	var logs bytes.Buffer
	code := map[string]string{}
	for _, rt := range Routes(testDeps(&logs)) {
		code[rt.Method+" "+rt.Path] = string(rt.Permission)
	}

	for _, key := range sortedKeys(code) {
		want, ok := spec[key]
		switch {
		case !ok:
			t.Errorf("route %s is not described in openapi.yaml", key)
		case want != code[key]:
			t.Errorf("route %s: permission %q in code, %q in openapi.yaml", key, code[key], want)
		}
	}
	for _, key := range sortedKeys(spec) {
		if _, ok := code[key]; !ok {
			t.Errorf("openapi.yaml describes %s but no route implements it", key)
		}
	}
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
