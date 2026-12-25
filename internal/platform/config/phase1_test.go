package config

import (
	"strings"
	"testing"
	"time"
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

func TestLoadWorker(t *testing.T) {
	w, err := LoadWorker(env(map[string]string{}))
	if err != nil || w.PipelineStarter != "none" || w.Concurrency != 4 {
		t.Fatalf("defaults: %+v, %v", w, err)
	}
	if _, err := LoadWorker(env(map[string]string{"CT_PIPELINE_STARTER": "stepfunctions"})); err == nil {
		t.Error("stepfunctions without an ARN must fail")
	}
	_, err = LoadWorker(env(map[string]string{
		"CT_PIPELINE_STARTER":           "stepfunctions",
		"CT_PIPELINE_STATE_MACHINE_ARN": "arn:aws:states:ap-southeast-1:111122223333:stateMachine:ct-dev-pipeline",
		"CT_AWS_REGION":                 "ap-southeast-1",
	}))
	if err != nil {
		t.Errorf("valid stepfunctions config: %v", err)
	}
}

func TestLoadAuth(t *testing.T) {
	a, err := LoadAuth(env(map[string]string{}), EnvProd)
	if err != nil || a.Mode != "none" {
		t.Fatalf("default: %+v, %v", a, err)
	}
	local := map[string]string{"CT_AUTH_MODE": "local", "CT_AUTH_LOCAL_TENANT": "demo"}
	if _, err := LoadAuth(env(local), EnvLocal); err != nil {
		t.Errorf("local mode in local: %v", err)
	}
	for _, e := range []Environment{EnvDev, EnvStg, EnvProd} {
		if _, err := LoadAuth(env(local), e); err == nil {
			t.Errorf("local auth must be refused in %s", e)
		}
	}
	oidc := map[string]string{"CT_AUTH_MODE": "oidc", "CT_AUTH_REDIRECT_URL": "https://cost.example.com/api/v1/auth/callback"}
	if a, err := LoadAuth(env(oidc), EnvProd); err != nil || !a.CookieSecure || a.SessionIdle != 30*time.Minute {
		t.Errorf("oidc in prod: %+v, %v", a, err)
	}
	oidc["CT_AUTH_REDIRECT_URL"] = "http://cost.example.com/api/v1/auth/callback"
	if _, err := LoadAuth(env(oidc), EnvProd); err == nil {
		t.Error("an http redirect URL must be refused outside local")
	}
	oidc["CT_AUTH_REDIRECT_URL"] = "https://cost.example.com/api/v1/auth/callback"
	oidc["CT_AUTH_COOKIE_SECURE"] = "false"
	if _, err := LoadAuth(env(oidc), EnvStg); err == nil {
		t.Error("insecure cookies must be refused outside local")
	}
}
