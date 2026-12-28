package config

import (
	"strings"
	"testing"
)

func TestLoadIngest(t *testing.T) {
	in, err := LoadIngest(env(map[string]string{"CT_LAKE_URI": "file:///data/lake"}), EnvLocal)
	if err != nil || !in.AllowFileSources || in.LookbackMonths != 13 || in.DuckDBMemoryLimit != "2GB" {
		t.Fatalf("local defaults: %+v, %v", in, err)
	}
	_, err = LoadIngest(env(map[string]string{"CT_LAKE_URI": "file:///data/lake"}), EnvDev)
	if err == nil || !strings.Contains(err.Error(), "only allowed") {
		t.Errorf("file lake outside local: %v", err)
	}
	_, err = LoadIngest(env(map[string]string{"CT_LAKE_URI": "s3://lake"}), EnvProd)
	if err == nil || !strings.Contains(err.Error(), "CT_AWS_REGION") {
		t.Errorf("s3 lake without region: %v", err)
	}
	in, err = LoadIngest(env(map[string]string{"CT_LAKE_URI": "s3://lake", "CT_AWS_REGION": "ap-southeast-1"}), EnvProd)
	if err != nil || in.AllowFileSources {
		t.Errorf("prod: %+v, %v", in, err)
	}
	if _, err := LoadIngest(env(map[string]string{"CT_LAKE_URI": "file:///x", "CT_DUCKDB_MEMORY_LIMIT": "1GB'; --"}), EnvLocal); err == nil {
		t.Error("an unsafe memory limit must be rejected")
	}
}
