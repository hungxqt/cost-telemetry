// Package audit writes and verifies the tenant audit log (F19, ADR-0008).
//
// ct.audit_events is append-only: the application role may only insert and
// read, and triggers refuse UPDATE, DELETE and TRUNCATE for everyone. A
// trigger assigns each event the next sequence number of its tenant and
// hash = sha256(prev_hash || canonical), where canonical is a JSON array of
// the event's fields. Changing or removing an event breaks every later hash.
// Export copies the chain to an S3 Object Lock bucket, where it cannot be
// changed during the retention period.
package audit

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hungxqt/cost-telemetry/internal/blob"
	"github.com/hungxqt/cost-telemetry/internal/db"
	"github.com/hungxqt/cost-telemetry/internal/db/dbgen"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

// Actor types.
const (
	ActorUser     = "user"
	ActorSystem   = "system"
	ActorOperator = "operator"
)

// Outcomes.
const (
	Success = "success"
	Failure = "failure"
	Denied  = "denied"
)

// Event is one audited action.
type Event struct {
	ActorType  string
	ActorID    string
	Action     string // dotted, for example "users.role_granted"
	TargetType string
	TargetID   string
	Outcome    string
	RequestID  string
	Details    map[string]any // never secrets or tokens
}

// Record appends e in the transaction of q, so the audit event commits or
// rolls back with the change it describes.
func Record(ctx context.Context, q *dbgen.Queries, e Event) error {
	if e.Outcome == "" {
		e.Outcome = Success
	}
	details := []byte("{}")
	if len(e.Details) > 0 {
		var err error
		if details, err = json.Marshal(e.Details); err != nil {
			return fmt.Errorf("audit: encode details: %w", err)
		}
	}
	if _, err := q.InsertAuditEvent(ctx, dbgen.InsertAuditEventParams{
		ActorType: e.ActorType, ActorID: e.ActorID, Action: e.Action, TargetType: e.TargetType,
		TargetID: e.TargetID, Outcome: e.Outcome, RequestID: e.RequestID, Details: details,
	}); err != nil {
		return fmt.Errorf("audit: record %s: %w", e.Action, err)
	}
	return nil
}

// RecordAlone appends e in its own tenant transaction, for events that are not
// part of a change, such as failed logins.
func RecordAlone(ctx context.Context, pool *pgxpool.Pool, tenant tenancy.ID, e Event) error {
	return db.InTenant(ctx, pool, tenant, func(q *dbgen.Queries) error { return Record(ctx, q, e) })
}

// ErrBroken is returned by Verify when the chain does not match its hashes.
var ErrBroken = errors.New("audit: hash chain is broken")

// Verification is the result of checking a tenant's chain.
type Verification struct {
	Events   int64  `json:"events"`
	LastSeq  int64  `json:"last_seq"`
	LastHash string `json:"last_hash"`
	Valid    bool   `json:"valid"`
	BrokenAt int64  `json:"broken_at,omitempty"`
}

var zeroHash = make([]byte, 32)

// Verify recomputes every hash of the tenant's chain in Go, independently of
// the database function that wrote them.
func Verify(ctx context.Context, pool *pgxpool.Pool, tenant tenancy.ID) (Verification, error) {
	v := Verification{Valid: true}
	prev := zeroHash
	var after int64
	for {
		var rows []dbgen.AuditChainRow
		if err := db.InTenant(ctx, pool, tenant, func(q *dbgen.Queries) error {
			var err error
			rows, err = q.AuditChain(ctx, dbgen.AuditChainParams{AfterSeq: after, MaxRows: 5000})
			return err
		}); err != nil {
			return v, err
		}
		for _, r := range rows {
			if r.Seq != after+1 || !bytes.Equal(r.PrevHash, prev) || !bytes.Equal(r.Hash, chainHash(prev, r.Canonical)) {
				v.Valid, v.BrokenAt = false, r.Seq
				return v, fmt.Errorf("%w at sequence %d", ErrBroken, r.Seq)
			}
			prev, after = r.Hash, r.Seq
			v.Events++
		}
		if len(rows) < 5000 {
			break
		}
	}
	v.LastSeq, v.LastHash = after, hex.EncodeToString(prev)
	return v, nil
}

func chainHash(prev []byte, canonical string) []byte {
	h := sha256.New()
	h.Write(prev)
	h.Write([]byte(canonical))
	return h.Sum(nil)
}

// ExportLine is one line of an export file (JSON Lines). An auditor checks
// sha256(hex_decode(prev_hash) || canonical) == hash for each line and that
// each prev_hash equals the hash of the line before it.
type ExportLine struct {
	Seq       int64  `json:"seq"`
	PrevHash  string `json:"prev_hash"`
	Hash      string `json:"hash"`
	Canonical string `json:"canonical"`
}

// ExportResult describes a written export.
type ExportResult struct {
	FromSeq, ThroughSeq int64
	Key                 string
}

// Export writes the events after the last export to archive, a store rooted
// at the cell's audit bucket, and records the export. It returns a zero
// result when there is nothing new. The object key includes the sequence
// range, so a retried export never overwrites a locked object.
func Export(ctx context.Context, pool *pgxpool.Pool, tenant tenancy.ID, archive blob.Store, now time.Time) (ExportResult, error) {
	var (
		after    int64
		prevHash = zeroHash
	)
	err := db.InTenant(ctx, pool, tenant, func(q *dbgen.Queries) error {
		last, err := q.LatestAuditExport(ctx)
		switch {
		case err == nil:
			after, prevHash = last.ThroughSeq, last.LastHash
		case !db.IsNotFound(err):
			return err
		}
		return nil
	})
	if err != nil {
		return ExportResult{}, err
	}

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	res := ExportResult{FromSeq: after + 1}
	prev := prevHash
	for {
		var rows []dbgen.AuditChainRow
		if err := db.InTenant(ctx, pool, tenant, func(q *dbgen.Queries) error {
			var err error
			rows, err = q.AuditChain(ctx, dbgen.AuditChainParams{AfterSeq: after, MaxRows: 5000})
			return err
		}); err != nil {
			return ExportResult{}, err
		}
		for _, r := range rows {
			if !bytes.Equal(r.PrevHash, prev) || !bytes.Equal(r.Hash, chainHash(prev, r.Canonical)) {
				return ExportResult{}, fmt.Errorf("%w at sequence %d; export stopped", ErrBroken, r.Seq)
			}
			if err := enc.Encode(ExportLine{Seq: r.Seq, PrevHash: hex.EncodeToString(r.PrevHash),
				Hash: hex.EncodeToString(r.Hash), Canonical: r.Canonical}); err != nil {
				return ExportResult{}, err
			}
			prev, after = r.Hash, r.Seq
		}
		if len(rows) < 5000 || buf.Len() > 64<<20 {
			break
		}
	}
	if after < res.FromSeq {
		return ExportResult{}, nil
	}
	res.ThroughSeq = after
	res.Key = fmt.Sprintf("tenants/%s/audit/%s/audit-%012d-%012d.jsonl", tenant, now.UTC().Format("2006/01/02"), res.FromSeq, res.ThroughSeq)
	sum := sha256.Sum256(buf.Bytes())
	if err := archive.Put(ctx, res.Key, bytes.NewReader(buf.Bytes()), int64(buf.Len())); err != nil {
		return ExportResult{}, err
	}
	// ct.audit_exports is the record of the export. It is not an audit event:
	// one would make every export leave a new event behind for the next one.
	err = db.InTenant(ctx, pool, tenant, func(q *dbgen.Queries) error {
		return q.InsertAuditExport(ctx, dbgen.InsertAuditExportParams{
			FromSeq: res.FromSeq, ThroughSeq: res.ThroughSeq, ObjectKey: res.Key,
			Sha256: hex.EncodeToString(sum[:]), LastHash: prev,
		})
	})
	return res, err
}

// Entry is an audit event as listed to auditors.
type Entry struct {
	Seq        int64           `json:"seq"`
	EventID    string          `json:"event_id"`
	OccurredAt time.Time       `json:"occurred_at"`
	ActorType  string          `json:"actor_type"`
	ActorID    string          `json:"actor_id"`
	Action     string          `json:"action"`
	TargetType string          `json:"target_type"`
	TargetID   string          `json:"target_id"`
	Outcome    string          `json:"outcome"`
	RequestID  string          `json:"request_id"`
	Details    json.RawMessage `json:"details"`
}

// Reader lists and verifies the audit log of a tenant.
type Reader struct {
	Pool *pgxpool.Pool
}

// List returns events after afterSeq whose action starts with actionPrefix.
func (r Reader) List(ctx context.Context, tenant tenancy.ID, afterSeq int64, actionPrefix string, limit int) ([]Entry, error) {
	out := []Entry{}
	err := db.InTenant(ctx, r.Pool, tenant, func(q *dbgen.Queries) error {
		rows, err := q.ListAuditEvents(ctx, dbgen.ListAuditEventsParams{
			AfterSeq: afterSeq, ActionPrefix: actionPrefix, MaxRows: int32(min(max(limit, 1), 1000)),
		})
		if err != nil {
			return err
		}
		for _, e := range rows {
			out = append(out, Entry{Seq: e.Seq, EventID: e.EventID, OccurredAt: e.OccurredAt, ActorType: e.ActorType,
				ActorID: e.ActorID, Action: e.Action, TargetType: e.TargetType, TargetID: e.TargetID,
				Outcome: e.Outcome, RequestID: e.RequestID, Details: e.Details})
		}
		return nil
	})
	return out, err
}

// Verify implements the API's chain check.
func (r Reader) Verify(ctx context.Context, tenant tenancy.ID) (Verification, error) {
	return Verify(ctx, r.Pool, tenant)
}
