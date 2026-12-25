//go:build integration

package audit_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/hungxqt/cost-telemetry/internal/audit"
	"github.com/hungxqt/cost-telemetry/internal/blob"
	"github.com/hungxqt/cost-telemetry/internal/db/dbtest"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

func record(t *testing.T, e dbtest.Env, tenant tenancy.ID, action string) {
	t.Helper()
	if err := audit.RecordAlone(context.Background(), e.App, tenant, audit.Event{
		ActorType: audit.ActorUser, ActorID: "u1", Action: action, Details: map[string]any{"note": "ä 🙂 \"quoted\""},
	}); err != nil {
		t.Fatal(err)
	}
}

func TestChainVerifyExportAndTamperDetection(t *testing.T) {
	ctx := context.Background()
	e := dbtest.New(t)
	a := e.Tenant(t, "tenant-a")
	b := e.Tenant(t, "tenant-b")
	for range 3 {
		record(t, e, a, "users.created")
	}
	record(t, e, b, "users.created")

	v, err := audit.Verify(ctx, e.App, a)
	if err != nil || !v.Valid || v.Events != 3 || v.LastSeq != 3 {
		t.Fatalf("verify: %+v, %v", v, err)
	}
	if v, _ := audit.Verify(ctx, e.App, b); v.Events != 1 {
		t.Errorf("tenant B has its own chain, got %d events", v.Events)
	}

	// Nobody can change or remove events, not even the owner.
	for _, pool := range []string{"app", "owner"} {
		p := e.App
		if pool == "owner" {
			p = e.Owner
		}
		tx, _ := p.Begin(ctx)
		_, _ = tx.Exec(ctx, `SELECT set_config('ct.tenant_id', 'tenant-a', true)`)
		_, err := tx.Exec(ctx, `UPDATE ct.audit_events SET action = 'users.deleted' WHERE seq = 2`)
		_ = tx.Rollback(ctx)
		if err == nil {
			t.Errorf("%s role updated an audit event", pool)
		}
	}

	// Export writes a JSON Lines file that verifies without the database.
	dir := t.TempDir()
	store, _ := blob.NewFS(dir)
	res, err := audit.Export(ctx, e.App, a, store, time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC))
	if err != nil || res.FromSeq != 1 || res.ThroughSeq != 3 {
		t.Fatalf("export: %+v, %v", res, err)
	}
	r, err := store.Get(ctx, res.Key)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(r)
	_ = r.Close()
	prev := make([]byte, 32)
	lines := 0
	sc := bufio.NewScanner(bytes.NewReader(raw))
	for sc.Scan() {
		var l audit.ExportLine
		if err := json.Unmarshal(sc.Bytes(), &l); err != nil {
			t.Fatal(err)
		}
		if l.PrevHash != hex.EncodeToString(prev) {
			t.Errorf("line %d: prev_hash does not link", l.Seq)
		}
		sum := sha256.Sum256(append(append([]byte{}, prev...), l.Canonical...))
		if hex.EncodeToString(sum[:]) != l.Hash {
			t.Errorf("line %d: hash does not match the canonical text", l.Seq)
		}
		prev, _ = hex.DecodeString(l.Hash)
		lines++
	}
	if lines != 3 {
		t.Errorf("export has %d lines", lines)
	}
	if res2, err := audit.Export(ctx, e.App, a, store, time.Now()); err != nil || res2.Key != "" {
		t.Errorf("export without new events: %+v, %v", res2, err)
	}
	record(t, e, a, "users.locked")
	if res3, err := audit.Export(ctx, e.App, a, store, time.Now()); err != nil || res3.FromSeq != 4 || res3.ThroughSeq != 4 {
		t.Errorf("incremental export: %+v, %v", res3, err)
	}

	// A superuser who bypasses the triggers still cannot hide a change.
	admin := dbtest.Open(t, e.AdminURL)
	dbtest.Exec(t, admin,
		`ALTER TABLE ct.audit_events DISABLE TRIGGER audit_events_no_update`,
		`UPDATE ct.audit_events SET details = '{"note":"rewritten"}' WHERE tenant_id = 'tenant-a' AND seq = 2`,
		`ALTER TABLE ct.audit_events ENABLE TRIGGER audit_events_no_update`)
	v, err = audit.Verify(ctx, e.App, a)
	if !errors.Is(err, audit.ErrBroken) || v.Valid || v.BrokenAt != 2 {
		t.Errorf("tampering not detected: %+v, %v", v, err)
	}
}
