package budget

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hungxqt/cost-telemetry/internal/audit"
	"github.com/hungxqt/cost-telemetry/internal/cost"
	"github.com/hungxqt/cost-telemetry/internal/db"
	"github.com/hungxqt/cost-telemetry/internal/db/dbgen"
	"github.com/hungxqt/cost-telemetry/internal/events"
	"github.com/hungxqt/cost-telemetry/internal/identity"
	"github.com/hungxqt/cost-telemetry/internal/platform/money"
	"github.com/hungxqt/cost-telemetry/internal/rbac"
	"github.com/hungxqt/cost-telemetry/internal/semantic"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

// Errors returned to the API.
var (
	ErrInvalid    = errors.New("budget: invalid request")
	ErrNotFound   = errors.New("budget: not found")
	ErrState      = errors.New("budget: the version is not in a state that allows this")
	ErrNotCreator = errors.New("budget: only the person who imported a version can submit it")
)

// Version is a budget version as shown to users.
type Version struct {
	ID                string        `json:"version_id"`
	No                int           `json:"version_no"`
	Name              string        `json:"name"`
	Metric            string        `json:"metric"`
	Currency          string        `json:"currency"`
	Status            string        `json:"status"`
	SourceFilename    string        `json:"source_filename"`
	SourceSHA256      string        `json:"source_sha256"`
	LineCount         int           `json:"line_count"`
	TotalAmount       money.Decimal `json:"total_amount"`
	CreatedBy         string        `json:"created_by"`
	CreatedByEmail    string        `json:"created_by_email,omitempty"`
	CreatedAt         time.Time     `json:"created_at"`
	ApprovalRequestID *string       `json:"approval_request_id,omitempty"`
	ApprovedAt        *time.Time    `json:"approved_at,omitempty"`
}

func toVersion(v dbgen.CtBudgetVersion, email string) Version {
	return Version{ID: v.VersionID, No: int(v.VersionNo), Name: v.Name, Metric: v.Metric, Currency: v.Currency, Status: v.Status,
		SourceFilename: v.SourceFilename, SourceSHA256: v.SourceSha256, LineCount: int(v.LineCount), TotalAmount: v.TotalAmount,
		CreatedBy: v.CreatedBy, CreatedByEmail: email, CreatedAt: v.CreatedAt, ApprovalRequestID: v.ApprovalRequestID,
		ApprovedAt: v.ApprovedAt}
}

// LineView is a budget line as shown to users.
type LineView struct {
	No         int           `json:"line_no"`
	Dimension  string        `json:"dimension"`
	Value      string        `json:"value"`
	Month      string        `json:"month"` // YYYY-MM
	Amount     money.Decimal `json:"amount"`
	Thresholds []int         `json:"thresholds"`
}

func toLineView(l dbgen.CtBudgetLine) LineView {
	th := make([]int, 0, len(l.Thresholds))
	for _, t := range l.Thresholds {
		th = append(th, int(t))
	}
	return LineView{No: int(l.LineNo), Dimension: l.ScopeDimension, Value: l.ScopeValue, Month: l.PeriodMonth.Format("2006-01"),
		Amount: l.Amount, Thresholds: th}
}

// Service manages budget versions.
type Service struct {
	Pool     *pgxpool.Pool
	Identity *identity.Service
	Logger   *slog.Logger
}

// ImportInput is an uploaded template.
type ImportInput struct {
	Name     string
	Metric   string // billed_cost (default) or effective_cost
	Currency string // default USD
	Filename string
	Data     []byte
}

var currencyPattern = regexp.MustCompile(`^[A-Z]{3}$`)

// Import validates a file and stores it as a new draft version.
func (s *Service) Import(ctx context.Context, tenant tenancy.ID, actor identity.Actor, in ImportInput) (Version, error) {
	if in.Metric == "" {
		in.Metric = "billed_cost"
	}
	if in.Currency == "" {
		in.Currency = "USD"
	}
	in.Name = strings.TrimSpace(in.Name)
	in.Filename = path.Base(strings.ReplaceAll(in.Filename, "\\", "/"))
	switch {
	case in.Metric != "billed_cost" && in.Metric != "effective_cost":
		return Version{}, fmt.Errorf("%w: metric must be billed_cost or effective_cost", ErrInvalid)
	case !currencyPattern.MatchString(in.Currency):
		return Version{}, fmt.Errorf("%w: currency must be a three-letter code", ErrInvalid)
	case in.Name == "" || len(in.Name) > 200:
		return Version{}, fmt.Errorf("%w: name must have 1 to 200 characters", ErrInvalid)
	case in.Filename == "" || in.Filename == "." || len(in.Filename) > 255:
		return Version{}, fmt.Errorf("%w: file name", ErrInvalid)
	case len(in.Data) > MaxFileBytes:
		return Version{}, fmt.Errorf("%w: the file is larger than %d bytes", ErrInvalid, MaxFileBytes)
	}
	lines, err := Parse(bytes.NewReader(in.Data))
	if err != nil {
		return Version{}, err
	}
	sum := sha256.Sum256(in.Data)
	total := money.Decimal{}
	for _, l := range lines {
		total = total.Add(l.Amount)
	}
	var out Version
	for attempt := 0; attempt < 3; attempt++ {
		err = db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
			v, err := q.CreateBudgetVersion(ctx, dbgen.CreateBudgetVersionParams{
				Name: in.Name, Metric: in.Metric, Currency: in.Currency, SourceFilename: in.Filename,
				SourceSha256: hex.EncodeToString(sum[:]), LineCount: int32(len(lines)), TotalAmount: total, //nolint:gosec // <= MaxLines
				CreatedBy: actor.UserID,
			})
			if err != nil {
				return err
			}
			for _, l := range lines {
				th := make([]int32, 0, len(l.Thresholds))
				for _, t := range l.Thresholds {
					th = append(th, int32(t)) //nolint:gosec // <= 1000
				}
				if err := q.InsertBudgetLine(ctx, dbgen.InsertBudgetLineParams{VersionID: v.VersionID, LineNo: int32(l.No), //nolint:gosec // <= MaxLines
					ScopeDimension: l.Dimension, ScopeValue: l.Value, PeriodMonth: l.Month, Amount: l.Amount, Thresholds: th}); err != nil {
					return err
				}
			}
			out = toVersion(v, "")
			return audit.Record(ctx, q, audit.Event{ActorType: audit.ActorUser, ActorID: actor.UserID, Action: "budgets.version_imported",
				TargetType: "budget_version", TargetID: v.VersionID, RequestID: actor.RequestID, Details: map[string]any{
					"version_no": v.VersionNo, "name": v.Name, "file": in.Filename, "sha256": v.SourceSha256,
					"lines": len(lines), "total": total, "currency": in.Currency, "metric": in.Metric}})
		})
		var pg *pgconn.PgError
		if errors.As(err, &pg) && pg.Code == "23505" {
			continue // two imports took the same version number
		}
		break
	}
	return out, err
}

// Versions lists the tenant's versions, newest first.
func (s *Service) Versions(ctx context.Context, tenant tenancy.ID) ([]Version, error) {
	out := []Version{}
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		rows, err := q.ListBudgetVersions(ctx, 200)
		if err != nil {
			return err
		}
		for _, r := range rows {
			out = append(out, toVersion(dbgen.CtBudgetVersion{TenantID: r.TenantID, VersionID: r.VersionID, VersionNo: r.VersionNo,
				Name: r.Name, Metric: r.Metric, Currency: r.Currency, Status: r.Status, SourceFilename: r.SourceFilename,
				SourceSha256: r.SourceSha256, LineCount: r.LineCount, TotalAmount: r.TotalAmount, CreatedBy: r.CreatedBy,
				CreatedAt: r.CreatedAt, ApprovalRequestID: r.ApprovalRequestID, ApprovedAt: r.ApprovedAt}, r.CreatedByEmail))
		}
		return nil
	})
	return out, err
}

// Version returns a version with its lines.
func (s *Service) Version(ctx context.Context, tenant tenancy.ID, id string) (Version, []LineView, error) {
	var (
		v     Version
		lines = []LineView{}
	)
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		r, err := q.GetBudgetVersion(ctx, id)
		if db.IsNotFound(err) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		v = toVersion(dbgen.CtBudgetVersion{TenantID: r.TenantID, VersionID: r.VersionID, VersionNo: r.VersionNo, Name: r.Name,
			Metric: r.Metric, Currency: r.Currency, Status: r.Status, SourceFilename: r.SourceFilename, SourceSha256: r.SourceSha256,
			LineCount: r.LineCount, TotalAmount: r.TotalAmount, CreatedBy: r.CreatedBy, CreatedAt: r.CreatedAt,
			ApprovalRequestID: r.ApprovalRequestID, ApprovedAt: r.ApprovedAt}, r.CreatedByEmail)
		rows, err := q.ListBudgetLines(ctx, id)
		if err != nil {
			return err
		}
		for _, l := range rows {
			lines = append(lines, toLineView(l))
		}
		return nil
	})
	return v, lines, err
}

// approvalPayload is the payload of a budget_version approval request.
type approvalPayload struct {
	VersionID string        `json:"version_id"`
	VersionNo int32         `json:"version_no"`
	Name      string        `json:"name"`
	Lines     int32         `json:"lines"`
	Total     money.Decimal `json:"total"`
	Currency  string        `json:"currency"`
}

// Submit asks for approval of a draft version. Only its creator may submit
// it, and the creator can never approve it (maker-checker).
func (s *Service) Submit(ctx context.Context, tenant tenancy.ID, actor identity.Actor, id string) (identity.Approval, error) {
	var out identity.Approval
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		v, err := q.GetBudgetVersionForUpdate(ctx, id)
		if db.IsNotFound(err) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if v.CreatedBy != actor.UserID {
			return ErrNotCreator
		}
		switch v.Status {
		case "draft":
		case "pending_approval":
			// Allowed again only when the earlier request expired.
			if v.ApprovalRequestID != nil {
				req, err := q.GetApprovalRequestForUpdate(ctx, *v.ApprovalRequestID)
				if err != nil {
					return err
				}
				if req.Status == "pending" && req.ExpiresAt.After(time.Now()) {
					return ErrState
				}
			}
		default:
			return ErrState
		}
		summary := fmt.Sprintf("activate budget version %d %q: %d lines, total %s %s", v.VersionNo, v.Name, v.LineCount,
			v.TotalAmount.StringFixed(2, money.HalfEven), v.Currency)
		out, err = s.Identity.RequestApproval(ctx, q, actor, identity.KindBudgetVersion, summary, approvalPayload{
			VersionID: v.VersionID, VersionNo: v.VersionNo, Name: v.Name, Lines: v.LineCount, Total: v.TotalAmount, Currency: v.Currency,
		})
		if err != nil {
			return err
		}
		return q.SetBudgetVersionSubmitted(ctx, dbgen.SetBudgetVersionSubmittedParams{VersionID: v.VersionID, ApprovalRequestID: &out.ID})
	})
	return out, err
}

// ApprovalKind is the maker-checker handler of budget versions: approvers
// other than the importer activate the version and supersede the active one.
func (s *Service) ApprovalKind() identity.ApprovalKind {
	return identity.ApprovalKind{Permission: rbac.BudgetsApprove, Apply: s.applyDecision}
}

func (s *Service) applyDecision(ctx context.Context, q *dbgen.Queries, actor identity.Actor, req identity.Approval, approved bool) error {
	var p approvalPayload
	if err := json.Unmarshal(req.Payload, &p); err != nil {
		return err
	}
	v, err := q.GetBudgetVersionForUpdate(ctx, p.VersionID)
	if err != nil {
		return err
	}
	if v.CreatedBy == actor.UserID {
		return identity.ErrSelfApproval
	}
	if v.Status != "pending_approval" || v.ApprovalRequestID == nil || *v.ApprovalRequestID != req.ID {
		return identity.ErrNotPending
	}
	status, action := "rejected", "budgets.version_rejected"
	if approved {
		status, action = "approved", "budgets.version_approved"
		if _, err := q.SupersedeActiveBudgetVersion(ctx); err != nil {
			return err
		}
	}
	if err := q.SetBudgetVersionDecided(ctx, dbgen.SetBudgetVersionDecidedParams{VersionID: v.VersionID, Status: status}); err != nil {
		return err
	}
	if err := audit.Record(ctx, q, audit.Event{ActorType: audit.ActorUser, ActorID: actor.UserID, Action: action,
		TargetType: "budget_version", TargetID: v.VersionID, RequestID: actor.RequestID,
		Details: map[string]any{"version_no": v.VersionNo, "approval_request_id": req.ID}}); err != nil {
		return err
	}
	if !approved {
		return nil
	}
	_, err = events.Emit(ctx, q, events.Event{Type: events.BudgetVersionApproved, SubjectType: "budget_version", SubjectID: v.VersionID,
		Payload: map[string]any{"version_id": v.VersionID, "version_no": v.VersionNo, "name": v.Name, "currency": v.Currency,
			"total": v.TotalAmount.Round(2, money.HalfEven)}})
	return err
}

// LineStatus compares one line with the mart.
type LineStatus struct {
	LineView
	Actual   money.Decimal  `json:"actual"`
	Percent  *money.Decimal `json:"percent,omitempty"`  // actual / amount × 100
	Forecast *money.Decimal `json:"forecast,omitempty"` // linear projection of the current month
	// OtherCurrencies is the cost of the line's scope in currencies other
	// than the budget's. It is not converted and not counted in Actual.
	OtherCurrencies map[string]money.Decimal `json:"other_currencies,omitempty"`
}

// Status is the active version against actual cost of one month.
type Status struct {
	Month           string       `json:"month"`
	Version         *Version     `json:"version,omitempty"`
	DataThroughDate string       `json:"data_through_date,omitempty"`
	Lines           []LineStatus `json:"lines"`
}

// Status compares the active version's lines of month with the mart.
func (s *Service) Status(ctx context.Context, tenant tenancy.ID, month time.Time, now time.Time) (Status, error) {
	month = time.Date(month.Year(), month.Month(), 1, 0, 0, 0, 0, time.UTC)
	st := Status{Month: month.Format("2006-01"), Lines: []LineStatus{}}
	err := db.InTenantTx(ctx, s.Pool, tenant, func(tx pgx.Tx) error {
		q := dbgen.New(tx)
		v, err := q.GetActiveBudgetVersion(ctx)
		if db.IsNotFound(err) {
			return nil
		}
		if err != nil {
			return err
		}
		vv := toVersion(v, "")
		st.Version = &vv
		lines, err := q.ListBudgetLinesForMonths(ctx, dbgen.ListBudgetLinesForMonthsParams{VersionID: v.VersionID, FromMonth: month, ToMonth: month})
		if err != nil {
			return err
		}
		actual, other, err := actualsByCurrency(ctx, tx, v, lines)
		if err != nil {
			return err
		}
		var through *time.Time
		if err := tx.QueryRow(ctx, `SELECT max(usage_date) FROM ct.mart_cost_daily WHERE usage_date >= $1 AND usage_date < $2`,
			month, month.AddDate(0, 1, 0)).Scan(&through); err != nil {
			return err
		}
		if through != nil {
			st.DataThroughDate = through.Format("2006-01-02")
		}
		current := now.Year() == month.Year() && now.Month() == month.Month()
		days := money.FromInt(int64(month.AddDate(0, 1, -1).Day()))
		for _, l := range lines {
			ls := LineStatus{LineView: toLineView(l), Actual: actual[l.LineNo].Round(2, money.HalfEven)}
			for cur, amt := range other[l.LineNo] {
				if ls.OtherCurrencies == nil {
					ls.OtherCurrencies = map[string]money.Decimal{}
				}
				ls.OtherCurrencies[cur] = amt.Round(2, money.HalfEven)
			}
			if l.Amount.Sign() > 0 {
				p, _ := actual[l.LineNo].Mul(hundred).Div(l.Amount, 2, money.HalfEven)
				ls.Percent = &p
			}
			if current && through != nil {
				f, _ := actual[l.LineNo].Mul(days).Div(money.FromInt(int64(through.Day())), 2, money.HalfEven)
				ls.Forecast = &f
			}
			st.Lines = append(st.Lines, ls)
		}
		return nil
	})
	return st, err
}

var hundred = money.FromInt(100)

// actuals returns the cost of each line's scope and month in the version's
// metric and currency. Costs of the scope in other currencies are never
// added to it; they are returned per currency so that the status can show
// what the budget does not cover.
func actuals(ctx context.Context, tx pgx.Tx, v dbgen.CtBudgetVersion, lines []dbgen.CtBudgetLine) (map[int32]money.Decimal, error) {
	out, _, err := actualsByCurrency(ctx, tx, v, lines)
	return out, err
}

func actualsByCurrency(ctx context.Context, tx pgx.Tx, v dbgen.CtBudgetVersion, lines []dbgen.CtBudgetLine) (map[int32]money.Decimal, map[int32]map[string]money.Decimal, error) {
	out := map[int32]money.Decimal{}
	other := map[int32]map[string]money.Decimal{}
	byDim := map[string][]dbgen.CtBudgetLine{}
	for _, l := range lines {
		byDim[l.ScopeDimension] = append(byDim[l.ScopeDimension], l)
	}
	dims := make([]string, 0, len(byDim))
	for d := range byDim {
		dims = append(dims, d)
	}
	sort.Strings(dims)
	for _, dim := range dims {
		group := byDim[dim]
		from, to := group[0].PeriodMonth, group[0].PeriodMonth
		values := map[string]bool{}
		for _, l := range group {
			if l.PeriodMonth.Before(from) {
				from = l.PeriodMonth
			}
			if l.PeriodMonth.After(to) {
				to = l.PeriodMonth
			}
			values[l.ScopeValue] = true
		}
		var filters []semantic.Filter
		if dim != "" {
			f := semantic.Filter{Dimension: dim}
			for val := range values {
				f.Values = append(f.Values, val)
			}
			sort.Strings(f.Values)
			filters = append(filters, f)
		}
		c, err := semantic.SeriesSQL(v.Metric, dim, semantic.Month, from, to.AddDate(0, 1, 0), filters)
		if err != nil {
			return nil, nil, err
		}
		rows, err := cost.ReadSeries(ctx, tx, c)
		if err != nil {
			return nil, nil, err
		}
		amounts := map[string]money.Decimal{}
		others := map[string]map[string]money.Decimal{}
		for _, r := range rows {
			k := r.Period.Format("2006-01") + "\x00" + r.Value
			if r.Currency == v.Currency {
				amounts[k] = amounts[k].Add(r.Amount)
				continue
			}
			if others[k] == nil {
				others[k] = map[string]money.Decimal{}
			}
			others[k][r.Currency] = others[k][r.Currency].Add(r.Amount)
		}
		for _, l := range group {
			k := l.PeriodMonth.Format("2006-01") + "\x00" + l.ScopeValue
			out[l.LineNo] = amounts[k]
			if len(others[k]) > 0 {
				other[l.LineNo] = others[k]
			}
		}
	}
	return out, other, nil
}

// Evaluator raises budget.threshold_crossed events after each pipeline run,
// for the active version's lines of the current and the previous month.
type Evaluator struct {
	Pool   *pgxpool.Pool
	Logger *slog.Logger
	Now    func() time.Time
}

// Name implements the pipeline's analyzer.
func (e *Evaluator) Name() string { return "budget" }

// Analyze implements the pipeline's analyzer.
func (e *Evaluator) Analyze(ctx context.Context, tenant tenancy.ID, runID string, _ []dbgen.CtDataSource) ([]string, error) {
	now := time.Now().UTC()
	if e.Now != nil {
		now = e.Now().UTC()
	}
	n, err := e.Evaluate(ctx, tenant, now)
	if err != nil {
		return nil, fmt.Errorf("budget thresholds: %w", err)
	}
	if e.Logger != nil && n > 0 {
		e.Logger.InfoContext(ctx, "budget thresholds crossed", slog.String("tenant_id", tenant.String()),
			slog.String("run_id", runID), slog.Int("alerts", n))
	}
	return nil, nil
}

// Evaluate records newly crossed thresholds and returns how many events it
// emitted: one per line, for the highest threshold newly crossed.
func (e *Evaluator) Evaluate(ctx context.Context, tenant tenancy.ID, now time.Time) (int, error) {
	month := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	emitted := 0
	err := db.InTenantTx(ctx, e.Pool, tenant, func(tx pgx.Tx) error {
		q := dbgen.New(tx)
		v, err := q.GetActiveBudgetVersion(ctx)
		if db.IsNotFound(err) {
			return nil
		}
		if err != nil {
			return err
		}
		lines, err := q.ListBudgetLinesForMonths(ctx, dbgen.ListBudgetLinesForMonthsParams{
			VersionID: v.VersionID, FromMonth: month.AddDate(0, -1, 0), ToMonth: month})
		if err != nil || len(lines) == 0 {
			return err
		}
		done, err := q.ListBudgetAlerts(ctx, v.VersionID)
		if err != nil {
			return err
		}
		crossed := map[[2]int32]bool{}
		for _, a := range done {
			crossed[[2]int32{a.LineNo, a.Threshold}] = true
		}
		actual, err := actuals(ctx, tx, v, lines)
		if err != nil {
			return err
		}
		for _, l := range lines {
			if l.Amount.Sign() <= 0 {
				continue
			}
			var fresh []int32
			for _, t := range l.Thresholds {
				// actual / amount >= t / 100, without dividing.
				if actual[l.LineNo].Mul(hundred).Cmp(l.Amount.Mul(money.FromInt(int64(t)))) >= 0 && !crossed[[2]int32{l.LineNo, t}] {
					fresh = append(fresh, t)
				}
			}
			if len(fresh) == 0 {
				continue
			}
			top := fresh[len(fresh)-1]
			severity := events.Warning
			if top >= 100 {
				severity = events.Critical
			}
			pct, _ := actual[l.LineNo].Mul(hundred).Div(l.Amount, 2, money.HalfEven)
			id, err := events.Emit(ctx, q, events.Event{Type: events.BudgetThresholdCrossed, Severity: severity,
				SubjectType: "budget_line", SubjectID: fmt.Sprintf("%s/%d", v.VersionID, l.LineNo),
				Payload: map[string]any{"version_id": v.VersionID, "version_no": v.VersionNo, "line_no": l.LineNo,
					"dimension": l.ScopeDimension, "value": l.ScopeValue, "month": l.PeriodMonth.Format("2006-01"),
					"currency": v.Currency, "metric": v.Metric, "amount": l.Amount.Round(2, money.HalfEven),
					"actual": actual[l.LineNo].Round(2, money.HalfEven), "percent": pct, "threshold": top}})
			if err != nil {
				return err
			}
			for _, t := range fresh {
				if _, err := q.InsertBudgetAlert(ctx, dbgen.InsertBudgetAlertParams{VersionID: v.VersionID, LineNo: l.LineNo,
					Threshold: t, ActualAmount: actual[l.LineNo], EventID: id}); err != nil {
					return err
				}
			}
			emitted++
		}
		return nil
	})
	return emitted, err
}
