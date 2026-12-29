package db

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	ownerOID = "0b1c2d3e-4f50-6172-8394-a5b6c7d8e9f0"
	apiOID   = "1b1c2d3e-4f50-6172-8394-a5b6c7d8e9f0"
)

func TestEntraStatements(t *testing.T) {
	stmts, err := EntraStatements(EntraPrincipal{"ct_owner", ownerOID}, []EntraPrincipal{{"ct_app_api", apiOID}}, "ct")
	if err != nil {
		t.Fatal(err)
	}
	if len(stmts) != 4 {
		t.Fatalf("statements = %d, want 4", len(stmts))
	}
	if !strings.Contains(stmts[0], `pgaadauth_create_principal_with_oid('ct_owner', '`+ownerOID+`', 'service', false, false)`) ||
		!strings.Contains(stmts[0], `SECURITY LABEL FOR "pgaadauth" ON ROLE "ct_owner" IS ''aadauth,oid=`+ownerOID+`,type=service''`) {
		t.Errorf("owner statement:\n%s", stmts[0])
	}
	if !strings.Contains(stmts[1], "'ct_app_api', '"+apiOID+"'") || !strings.Contains(stmts[2], "CREATE ROLE ct_app_rw NOLOGIN") || stmts[3] != `GRANT "ct_owner" TO CURRENT_USER` {
		t.Errorf("statements: %q", stmts[1:])
	}
	for name, c := range map[string]struct {
		owner  EntraPrincipal
		logins []EntraPrincipal
		db     string
	}{
		"injected role":   {EntraPrincipal{"ct_owner'; DROP ROLE x; --", ownerOID}, nil, "ct"},
		"group as login":  {EntraPrincipal{"ct_owner", ownerOID}, []EntraPrincipal{{"ct_app_rw", apiOID}}, "ct"},
		"bad object ID":   {EntraPrincipal{"ct_owner", "not-a-guid"}, nil, "ct"},
		"uppercase OID":   {EntraPrincipal{"ct_owner", strings.ToUpper(ownerOID)}, nil, "ct"},
		"shared identity": {EntraPrincipal{"ct_owner", ownerOID}, []EntraPrincipal{{"ct_app_api", ownerOID}}, "ct"},
		"duplicate role":  {EntraPrincipal{"ct_owner", ownerOID}, []EntraPrincipal{{"ct_owner", apiOID}}, "ct"},
		"bad database":    {EntraPrincipal{"ct_owner", ownerOID}, nil, "ct; drop"},
		"not ct_ prefix":  {EntraPrincipal{"postgres", ownerOID}, nil, "ct"},
	} {
		if _, err := EntraStatements(c.owner, c.logins, c.db); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestEntraAuthNeedsTLS(t *testing.T) {
	pcfg, err := pgxpool.ParseConfig("postgres://ct_app_api@db.example.com/ct?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	if err := useEntraAuth(pcfg, func(context.Context) (string, error) { return "tok", nil }); err == nil {
		t.Fatal("Entra authentication without TLS was accepted")
	}
	pcfg, err = pgxpool.ParseConfig("postgres://ct_app_api@db.example.com/ct?sslmode=require")
	if err != nil {
		t.Fatal(err)
	}
	if err := useEntraAuth(pcfg, func(context.Context) (string, error) { return "tok", nil }); err != nil {
		t.Fatal(err)
	}
	cc := pcfg.ConnConfig.Copy()
	if err := pcfg.BeforeConnect(context.Background(), cc); err != nil || cc.Password != "tok" {
		t.Fatalf("password = %q, %v", cc.Password, err)
	}
}
