//go:build integration

package identity

import (
	"context"
	"encoding/base32"
	"errors"
	"net/url"
	"testing"
	"time"

	"github.com/hungxqt/cost-telemetry/internal/audit"
	"github.com/hungxqt/cost-telemetry/internal/db/dbtest"
)

func TestBreakglassLifecycle(t *testing.T) {
	e := dbtest.New(t)
	ctx := context.Background()
	tenant := e.Tenant(t, "acme")
	svc := &Service{Pool: e.App}

	if _, err := IssueBreakglass(ctx, e.App, tenant, "operator:test", "ops@example.com", "Ops", []string{"tenant_admin"}, 48*time.Hour); err == nil {
		t.Fatal("validity above 24h accepted")
	}
	creds, err := IssueBreakglass(ctx, e.App, tenant, "operator:test", "Ops@Example.com", "Ops", []string{"tenant_admin"}, 2*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(creds.TOTPURI)
	if err != nil {
		t.Fatal(err)
	}
	secret, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(u.Query().Get("secret"))
	if err != nil {
		t.Fatal(err)
	}
	code := func(offset int64) string { return totpCode(secret, time.Now().Unix()/totpPeriod+offset) }

	if _, _, err := svc.BreakglassLogin(ctx, tenant, "nobody@example.com", creds.Password, code(0), "r"); !errors.Is(err, ErrBreakglassDenied) {
		t.Fatalf("unknown user: %v", err)
	}
	first := code(0)
	userID, maxAge, err := svc.BreakglassLogin(ctx, tenant, "ops@example.com", creds.Password, first, "r")
	if err != nil || userID == "" || maxAge <= 0 || maxAge > BreakglassSessionMaxAge {
		t.Fatalf("login = %q, %s, %v", userID, maxAge, err)
	}
	if _, _, err := svc.BreakglassLogin(ctx, tenant, "ops@example.com", creds.Password, first, "r"); !errors.Is(err, ErrBreakglassDenied) {
		t.Fatalf("replayed code: %v", err)
	}
	cookie, expires, err := svc.CreateSessionFor(ctx, tenant, userID, "test", maxAge)
	if err != nil || time.Until(expires) > BreakglassSessionMaxAge+time.Minute {
		t.Fatalf("session = %v, %v", expires, err)
	}
	sess, err := svc.Lookup(ctx, cookie)
	if err != nil || len(sess.Roles) != 1 || sess.Roles[0] != "tenant_admin" {
		t.Fatalf("session lookup = %+v, %v", sess, err)
	}

	// Five failures lock the credential, even for the right password. The
	// replayed code above was the first failure.
	for range breakglassMaxFailures - 1 {
		if _, _, err := svc.BreakglassLogin(ctx, tenant, "ops@example.com", "wrong", code(1), "r"); !errors.Is(err, ErrBreakglassDenied) {
			t.Fatalf("wrong password: %v", err)
		}
	}
	if _, _, err := svc.BreakglassLogin(ctx, tenant, "ops@example.com", creds.Password, code(1), "r"); !errors.Is(err, ErrBreakglassLocked) {
		t.Fatalf("locked credential: %v", err)
	}

	entries, err := audit.Reader{Pool: e.App}.List(ctx, tenant, 0, "auth.breakglass", 100)
	if err != nil {
		t.Fatal(err)
	}
	outcomes := map[string]int{}
	for _, en := range entries {
		outcomes[en.Action+":"+en.Outcome]++
	}
	if outcomes["auth.breakglass_issued:success"] != 1 || outcomes["auth.breakglass_login:success"] != 1 ||
		outcomes["auth.breakglass_login:denied"] != 7 {
		t.Errorf("audit = %v", outcomes)
	}

	if err := RevokeBreakglass(ctx, e.App, tenant, "operator:test", "ops@example.com"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Lookup(ctx, cookie); !errors.Is(err, ErrNoSession) {
		t.Errorf("session after revoke: %v", err)
	}
	if _, err := Cleanup(ctx, e.App, tenant); err != nil {
		t.Fatal(err)
	}
}
