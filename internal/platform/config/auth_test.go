package config

import (
	"testing"
	"time"
)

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
