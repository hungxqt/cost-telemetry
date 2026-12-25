package config

import (
	"log/slog"
	"strings"
	"testing"
	"time"
)

func env(m map[string]string) LookupFunc {
	return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
}

func TestLoadBaseRequiresEnvironment(t *testing.T) {
	_, err := LoadBase(env(nil))
	if err == nil || !strings.Contains(err.Error(), "CT_ENVIRONMENT") {
		t.Fatalf("expected CT_ENVIRONMENT error, got %v", err)
	}
}

func TestLoadBaseDefaultsAndValues(t *testing.T) {
	b, err := LoadBase(env(map[string]string{"CT_ENVIRONMENT": "prod", "CT_LOG_LEVEL": "debug"}))
	if err != nil {
		t.Fatal(err)
	}
	if b.Environment != EnvProd || !b.Environment.Strict() {
		t.Errorf("environment = %q, strict = %v", b.Environment, b.Environment.Strict())
	}
	if b.LogLevel != slog.LevelDebug || b.LogFormat != "json" || b.Traces != "none" {
		t.Errorf("unexpected base config %+v", b)
	}
}

func TestLoadBaseReportsAllErrors(t *testing.T) {
	_, err := LoadBase(env(map[string]string{
		"CT_ENVIRONMENT":     "qa",
		"CT_LOG_LEVEL":       "loud",
		"CT_TRACES_EXPORTER": "zipkin",
	}))
	if err == nil {
		t.Fatal("expected errors")
	}
	for _, key := range []string{"CT_ENVIRONMENT", "CT_LOG_LEVEL", "CT_TRACES_EXPORTER"} {
		if !strings.Contains(err.Error(), key) {
			t.Errorf("error does not mention %s: %v", key, err)
		}
	}
}

func TestLoadHTTP(t *testing.T) {
	h, err := LoadHTTP(env(map[string]string{"CT_HTTP_ADDR": ":9000", "CT_HTTP_READ_TIMEOUT": "10s", "CT_HTTP_HSTS": "false"}))
	if err != nil {
		t.Fatal(err)
	}
	if h.Addr != ":9000" || h.ReadTimeout != 10*time.Second || h.HSTS || h.MaxBodyBytes != 1<<20 {
		t.Errorf("unexpected HTTP config %+v", h)
	}

	if _, err := LoadHTTP(env(map[string]string{"CT_HTTP_READ_TIMEOUT": "-1s", "CT_HTTP_MAX_BODY_BYTES": "0"})); err == nil {
		t.Error("expected validation errors for negative timeout and zero body limit")
	}
}

func TestLoadDatabase(t *testing.T) {
	if _, err := LoadDatabase(env(nil), "CT_DATABASE"); err == nil || !strings.Contains(err.Error(), "CT_DATABASE_URL") {
		t.Fatalf("expected missing URL error, got %v", err)
	}
	d, err := LoadDatabase(env(map[string]string{
		"CT_MIGRATION_DATABASE_URL":       "postgres://owner@db:5432/ct",
		"CT_MIGRATION_DATABASE_MAX_CONNS": "3",
	}), "CT_MIGRATION_DATABASE")
	if err != nil {
		t.Fatal(err)
	}
	if d.MaxConns != 3 || d.URL == "" {
		t.Errorf("unexpected database config %+v", d)
	}
	if _, err := LoadDatabase(env(map[string]string{"CT_DATABASE_URL": "x", "CT_DATABASE_MAX_CONNS": "5000"}), "CT_DATABASE"); err == nil {
		t.Error("expected max conns range error")
	}
}

func TestLoadAIRegionFallsBackToAWSRegion(t *testing.T) {
	a, err := LoadAI(env(map[string]string{"CT_AWS_REGION": "ap-southeast-1"}))
	if err != nil {
		t.Fatal(err)
	}
	if a.Enabled || a.Region != "ap-southeast-1" {
		t.Errorf("unexpected AI config %+v", a)
	}
}

func TestValidRegion(t *testing.T) {
	for region, want := range map[string]bool{
		"ap-southeast-1": true, "us-gov-west-1": true, "eu-central-2": true,
		"": false, "apac": false, "AP-SOUTHEAST-1": false,
	} {
		if got := ValidRegion(region); got != want {
			t.Errorf("ValidRegion(%q) = %v, want %v", region, got, want)
		}
	}
}
