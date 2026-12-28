package report

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hungxqt/cost-telemetry/internal/audit"
	"github.com/hungxqt/cost-telemetry/internal/db"
	"github.com/hungxqt/cost-telemetry/internal/db/dbgen"
	"github.com/hungxqt/cost-telemetry/internal/events"
	"github.com/hungxqt/cost-telemetry/internal/identity"
	"github.com/hungxqt/cost-telemetry/internal/jobs"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

// Job kinds.
const (
	GenerateKind = "report.generate"
	ScheduleKind = "report.schedule"
	// ScheduleSetting holds the monthly schedule of a tenant.
	ScheduleSetting = "reports.monthly"
)

// Errors returned to the API.
var (
	ErrInvalid  = errors.New("report: invalid request")
	ErrNotFound = errors.New("report: not found")
)

// Report is a requested report and its files.
type Report struct {
	ID          string     `json:"report_id"`
	Kind        string     `json:"kind"`
	Period      string     `json:"billing_period"`
	Version     *int32     `json:"version,omitempty"`
	Locale      string     `json:"locale"`
	Status      string     `json:"status"`
	Error       string     `json:"error,omitempty"`
	RequestedBy *string    `json:"requested_by,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	ReadyAt     *time.Time `json:"ready_at,omitempty"`
	Files       []File     `json:"files,omitempty"`
}

func toReport(r dbgen.CtReport) Report {
	return Report{ID: r.ReportID, Kind: r.Kind, Period: r.BillingPeriod.Format("2006-01"), Version: r.Version, Locale: r.Locale,
		Status: r.Status, Error: r.Error, RequestedBy: r.RequestedBy, CreatedAt: r.CreatedAt, ReadyAt: r.ReadyAt}
}

// Schedule is the monthly report of a tenant: on Day of each month (UTC) the
// report of the previous month is generated and announced (report.ready).
type Schedule struct {
	Enabled bool   `json:"enabled"`
	Day     int    `json:"day"`
	Locale  string `json:"locale"`
}

// Service is the API side of reports.
type Service struct {
	Pool *pgxpool.Pool
}

type generatePayload struct {
	ReportID string `json:"report_id"`
}

func enqueue(ctx context.Context, q *dbgen.Queries, id string) error {
	_, _, err := jobs.Enqueue(ctx, q, GenerateKind, generatePayload{ReportID: id}, jobs.Options{MaxAttempts: 3, DedupeKey: "report:" + id})
	return err
}

// Request queues a report: kind monthly, or chargeback of a version.
func (s *Service) Request(ctx context.Context, tenant tenancy.ID, actor identity.Actor, kind string, period time.Time, version *int32, locale string) (Report, error) {
	if locale != "en" {
		locale = "vi"
	}
	switch {
	case kind != "monthly" && kind != "chargeback":
		return Report{}, fmt.Errorf("%w: kind must be monthly or chargeback", ErrInvalid)
	case (kind == "chargeback") != (version != nil):
		return Report{}, fmt.Errorf("%w: a chargeback report needs a version, a monthly report none", ErrInvalid)
	}
	var out Report
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		if version != nil {
			v, err := q.GetPeriodVersion(ctx, dbgen.GetPeriodVersionParams{BillingPeriod: period, Version: *version})
			if db.IsNotFound(err) {
				return ErrNotFound
			}
			if err != nil {
				return err
			}
			if v.Status != "approved" {
				return fmt.Errorf("%w: the version is not approved", ErrInvalid)
			}
		}
		r, err := q.InsertReport(ctx, dbgen.InsertReportParams{Kind: kind, BillingPeriod: period, Version: version, Locale: locale,
			RequestedBy: &actor.UserID})
		if err != nil {
			return err
		}
		out = toReport(r)
		if err := enqueue(ctx, q, r.ReportID); err != nil {
			return err
		}
		return audit.Record(ctx, q, audit.Event{ActorType: audit.ActorUser, ActorID: actor.UserID, Action: "reports.requested",
			TargetType: "report", TargetID: r.ReportID, RequestID: actor.RequestID,
			Details: map[string]any{"kind": kind, "billing_period": out.Period, "version": version}})
	})
	return out, err
}

// List returns recent reports.
func (s *Service) List(ctx context.Context, tenant tenancy.ID) ([]Report, error) {
	out := []Report{}
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		rows, err := q.ListReports(ctx, 100)
		for _, r := range rows {
			out = append(out, toReport(r))
		}
		return err
	})
	return out, err
}

// Get returns a report with the list of its files.
func (s *Service) Get(ctx context.Context, tenant tenancy.ID, id string) (Report, error) {
	var out Report
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		r, err := q.GetReport(ctx, id)
		if db.IsNotFound(err) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		out = toReport(r)
		files, err := q.ListReportFiles(ctx, id)
		for _, f := range files {
			out.Files = append(out.Files, File{Name: f.Name, ContentType: f.ContentType, SHA256: f.Sha256, Size: int(f.SizeBytes)})
		}
		return err
	})
	return out, err
}

// File returns one file of a report.
func (s *Service) File(ctx context.Context, tenant tenancy.ID, id, name string) (File, error) {
	var out File
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		f, err := q.GetReportFile(ctx, dbgen.GetReportFileParams{ReportID: id, Name: name})
		if db.IsNotFound(err) {
			return ErrNotFound
		}
		out = File{Name: f.Name, ContentType: f.ContentType, SHA256: f.Sha256, Size: int(f.SizeBytes), Content: f.Content}
		return err
	})
	return out, err
}

// GetSchedule returns the monthly schedule (disabled by default).
func (s *Service) GetSchedule(ctx context.Context, tenant tenancy.ID) (Schedule, error) {
	sc := Schedule{Day: 5, Locale: "vi"}
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		var err error
		sc, err = schedule(ctx, q)
		return err
	})
	return sc, err
}

func schedule(ctx context.Context, q *dbgen.Queries) (Schedule, error) {
	sc := Schedule{Day: 5, Locale: "vi"}
	row, err := q.GetTenantSetting(ctx, ScheduleSetting)
	if db.IsNotFound(err) {
		return sc, nil
	}
	if err != nil {
		return sc, err
	}
	if err := json.Unmarshal(row.Value, &sc); err != nil {
		return Schedule{Day: 5, Locale: "vi"}, nil //nolint:nilerr // an unreadable setting means no schedule
	}
	return sc, nil
}

// SetSchedule stores the monthly schedule.
func (s *Service) SetSchedule(ctx context.Context, tenant tenancy.ID, actor identity.Actor, sc Schedule) error {
	if sc.Day < 1 || sc.Day > 28 || (sc.Locale != "vi" && sc.Locale != "en") {
		return fmt.Errorf("%w: day must be 1-28 and locale vi or en", ErrInvalid)
	}
	raw, _ := json.Marshal(sc)
	return db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		if _, err := q.UpsertTenantSetting(ctx, dbgen.UpsertTenantSettingParams{Key: ScheduleSetting, Value: raw}); err != nil {
			return err
		}
		return audit.Record(ctx, q, audit.Event{ActorType: audit.ActorUser, ActorID: actor.UserID, Action: "reports.schedule_saved",
			TargetType: "tenant_setting", TargetID: ScheduleSetting, RequestID: actor.RequestID,
			Details: map[string]any{"enabled": sc.Enabled, "day": sc.Day, "locale": sc.Locale}})
	})
}

// ---------------------------------------------------------------- worker

// Generator builds reports in the worker.
type Generator struct {
	Pool    *pgxpool.Pool
	Sources Sources
	Logger  *slog.Logger
	Now     func() time.Time
}

func (g *Generator) now() time.Time {
	if g.Now != nil {
		return g.Now().UTC()
	}
	return time.Now().UTC()
}

// Handle runs a report.generate job.
func (g *Generator) Handle(ctx context.Context, job jobs.Job) error {
	tenant, err := tenancy.FromContext(ctx)
	if err != nil {
		return jobs.Permanent(err)
	}
	var p generatePayload
	if err := json.Unmarshal(job.Payload, &p); err != nil {
		return jobs.Permanent(err)
	}
	var r dbgen.CtReport
	var d Data
	var version *int32
	var head AuditHead
	err = db.InTenant(ctx, g.Pool, tenant, func(q *dbgen.Queries) error {
		var err error
		if r, err = q.GetReport(ctx, p.ReportID); err != nil {
			return err
		}
		if r.Status == "ready" {
			return nil
		}
		if d, version, err = load(ctx, q, tenant, r.Kind, r.BillingPeriod, r.Version, g.now()); err != nil {
			return err
		}
		h, err := q.AuditHead(ctx)
		head = AuditHead{Seq: h.Seq, Hash: h.Hash}
		return err
	})
	if db.IsNotFound(err) {
		return jobs.Permanent(err)
	}
	if err != nil || r.Status == "ready" {
		return err
	}
	d.Locale = r.Locale
	files, err := g.render(ctx, tenant, &d, version, r.ReportID, head)
	if err != nil {
		if job.Attempt < job.MaxAttempts {
			return err
		}
		g.Logger.WarnContext(ctx, "report generation failed", slog.String("report_id", r.ReportID), slog.Any("error", err))
		return db.InTenant(ctx, g.Pool, tenant, func(q *dbgen.Queries) error {
			return q.SetReportFailed(ctx, dbgen.SetReportFailedParams{ReportID: r.ReportID, Error: clip(err.Error(), 2000)})
		})
	}
	return db.InTenant(ctx, g.Pool, tenant, func(q *dbgen.Queries) error {
		if err := q.DeleteReportFiles(ctx, r.ReportID); err != nil {
			return err
		}
		hashes := map[string]string{}
		for _, f := range files {
			if err := q.InsertReportFile(ctx, dbgen.InsertReportFileParams{ReportID: r.ReportID, Name: f.Name, ContentType: f.ContentType,
				Sha256: f.SHA256, SizeBytes: int32(f.Size), Content: f.Content}); err != nil { //nolint:gosec // at most 50 MiB (table check)
				return err
			}
			hashes[f.Name] = f.SHA256
		}
		if err := q.SetReportReady(ctx, r.ReportID); err != nil {
			return err
		}
		if err := audit.Record(ctx, q, audit.Event{ActorType: audit.ActorSystem, ActorID: "report", Action: "reports.generated",
			TargetType: "report", TargetID: r.ReportID, Details: map[string]any{"kind": r.Kind, "billing_period": d.Period.Format("2006-01"),
				"version": version, "files": hashes}}); err != nil {
			return err
		}
		_, err := events.Emit(ctx, q, events.Event{Type: events.ReportReady, SubjectType: "report", SubjectID: r.ReportID,
			Payload: map[string]any{"report_id": r.ReportID, "kind": r.Kind, "billing_period": d.Period.Format("2006-01"), "version": version}})
		return err
	})
}

func (g *Generator) render(ctx context.Context, tenant tenancy.ID, d *Data, version *int32, id string, head AuditHead) ([]File, error) {
	if err := complete(ctx, g.Sources, tenant, d, version); err != nil {
		return nil, err
	}
	xlsx, err := XLSX(*d)
	if err != nil {
		return nil, fmt.Errorf("excel: %w", err)
	}
	pdf, err := PDF(*d)
	if err != nil {
		return nil, fmt.Errorf("pdf: %w", err)
	}
	files := []File{
		newFile("report.xlsx", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", xlsx),
		newFile("report.pdf", "application/pdf", pdf),
	}
	pack, err := Pack(*d, id, head, files)
	if err != nil {
		return nil, fmt.Errorf("evidence pack: %w", err)
	}
	return append(files, pack), nil
}

func clip(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// HandleSchedule runs a report.schedule job: on or after the configured day
// it creates the monthly report of the previous month, once.
func (g *Generator) HandleSchedule(ctx context.Context, _ jobs.Job) error {
	tenant, err := tenancy.FromContext(ctx)
	if err != nil {
		return jobs.Permanent(err)
	}
	now := g.now()
	return db.InTenant(ctx, g.Pool, tenant, func(q *dbgen.Queries) error {
		sc, err := schedule(ctx, q)
		if err != nil || !sc.Enabled || now.Day() < sc.Day {
			return err
		}
		period := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC).AddDate(0, -1, 0)
		r, err := q.InsertScheduledReport(ctx, dbgen.InsertScheduledReportParams{BillingPeriod: period, Locale: sc.Locale})
		if db.IsNotFound(err) {
			return nil // already created for this period
		}
		if err != nil {
			return err
		}
		return enqueue(ctx, q, r.ReportID)
	})
}

// Check is the result of re-verifying stored report files.
type Check struct {
	Checked int      `json:"checked"`
	Failed  []string `json:"failed"`
}

// VerifyFiles recomputes the SHA-256 of every stored report file of a tenant.
func VerifyFiles(ctx context.Context, pool *pgxpool.Pool, tenant tenancy.ID) (Check, error) {
	c := Check{Failed: []string{}}
	err := db.InTenant(ctx, pool, tenant, func(q *dbgen.Queries) error {
		ids, err := q.ListReadyReportIDs(ctx)
		if err != nil {
			return err
		}
		for _, id := range ids {
			files, err := q.ListReportFiles(ctx, id)
			if err != nil {
				return err
			}
			for _, f := range files {
				full, err := q.GetReportFile(ctx, dbgen.GetReportFileParams{ReportID: id, Name: f.Name})
				if err != nil {
					return err
				}
				c.Checked++
				sum := sha256.Sum256(full.Content)
				if hex.EncodeToString(sum[:]) != full.Sha256 || int(full.SizeBytes) != len(full.Content) {
					c.Failed = append(c.Failed, id+"/"+f.Name)
				}
			}
		}
		return nil
	})
	return c, err
}
