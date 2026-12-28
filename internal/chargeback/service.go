package chargeback

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hungxqt/cost-telemetry/internal/audit"
	"github.com/hungxqt/cost-telemetry/internal/db"
	"github.com/hungxqt/cost-telemetry/internal/db/dbgen"
	"github.com/hungxqt/cost-telemetry/internal/events"
	"github.com/hungxqt/cost-telemetry/internal/identity"
	"github.com/hungxqt/cost-telemetry/internal/platform/money"
	"github.com/hungxqt/cost-telemetry/internal/rbac"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

// DimensionSetting is the tenant setting that selects what is mapped to
// cost centers: "sub_account_id" (default) or "tag:<key>".
const DimensionSetting = "chargeback.dimension"

// DefaultDimension maps accounts to cost centers.
const DefaultDimension = "sub_account_id"

// Tolerance is the largest accepted difference between an invoice and the
// mart, as a share of the invoice (0.5%, the reconciliation target of F02).
var Tolerance = mustParse("0.005")

// Errors returned to the API.
var (
	ErrInvalid      = errors.New("chargeback: invalid request")
	ErrNotFound     = errors.New("chargeback: not found")
	ErrState        = errors.New("chargeback: not allowed in the current state")
	ErrUnreconciled = errors.New("chargeback: the period does not reconcile; give an override reason to close it anyway")
)

var (
	idPattern       = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)
	tagKeyPattern   = regexp.MustCompile(`^[A-Za-z0-9_.:/=+@ -]{1,128}$`)
	currencyPattern = regexp.MustCompile(`^[A-Z]{3}$`)
)

// Service implements chargeback and period close.
type Service struct {
	Pool     *pgxpool.Pool
	Identity *identity.Service
	Now      func() time.Time
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

func record(ctx context.Context, q *dbgen.Queries, actor identity.Actor, action, targetType, id string, details map[string]any) error {
	return audit.Record(ctx, q, audit.Event{ActorType: audit.ActorUser, ActorID: actor.UserID, Action: action,
		TargetType: targetType, TargetID: id, RequestID: actor.RequestID, Details: details})
}

func isForeignKey(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "23503"
}

// ParsePeriod parses YYYY-MM.
func ParsePeriod(s string) (time.Time, error) {
	t, err := time.Parse("2006-01", s)
	if err != nil {
		return time.Time{}, fmt.Errorf("%w: billing period must be YYYY-MM", ErrInvalid)
	}
	return t, nil
}

// ---------------------------------------------------------------- cost centers

// CostCenter receives a share of the cost.
type CostCenter struct {
	ID        string `json:"cost_center_id"`
	Name      string `json:"name"`
	GLAccount string `json:"gl_account"`
	Active    bool   `json:"active"`
}

// CostCenters lists the tenant's cost centers.
func (s *Service) CostCenters(ctx context.Context, tenant tenancy.ID) ([]CostCenter, error) {
	out := []CostCenter{}
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		rows, err := q.ListCostCenters(ctx)
		for _, r := range rows {
			out = append(out, CostCenter{ID: r.CostCenterID, Name: r.Name, GLAccount: r.GlAccount, Active: r.Active})
		}
		return err
	})
	return out, err
}

// SaveCostCenter creates or updates a cost center.
func (s *Service) SaveCostCenter(ctx context.Context, tenant tenancy.ID, actor identity.Actor, c CostCenter) (CostCenter, error) {
	c.Name, c.GLAccount = strings.TrimSpace(c.Name), strings.TrimSpace(c.GLAccount)
	if !idPattern.MatchString(c.ID) || c.Name == "" || len(c.Name) > 200 || len(c.GLAccount) > 64 {
		return c, fmt.Errorf("%w: cost_center_id must match %s, name 1-200 characters, gl_account at most 64", ErrInvalid, idPattern)
	}
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		if _, err := q.UpsertCostCenter(ctx, dbgen.UpsertCostCenterParams{CostCenterID: c.ID, Name: c.Name, GlAccount: c.GLAccount,
			Active: c.Active}); err != nil {
			return err
		}
		return record(ctx, q, actor, "chargeback.cost_center_saved", "cost_center", c.ID,
			map[string]any{"name": c.Name, "gl_account": c.GLAccount, "active": c.Active})
	})
	return c, err
}

// Mapping maps values of the chargeback dimension to cost centers.
type Mapping struct {
	Dimension string         `json:"dimension"`
	Values    []MappingValue `json:"values"`
}

// MappingValue is one mapped value.
type MappingValue struct {
	Value        string `json:"value"`
	CostCenterID string `json:"cost_center_id"`
}

// ValidDimension reports whether d is sub_account_id or tag:<key>.
func ValidDimension(d string) bool {
	if d == DefaultDimension {
		return true
	}
	key, ok := strings.CutPrefix(d, "tag:")
	return ok && tagKeyPattern.MatchString(key)
}

func tagKey(dimension string) string {
	key, _ := strings.CutPrefix(dimension, "tag:")
	if dimension == DefaultDimension {
		return ""
	}
	return key
}

func dimension(ctx context.Context, q *dbgen.Queries) (string, error) {
	row, err := q.GetTenantSetting(ctx, DimensionSetting)
	if db.IsNotFound(err) {
		return DefaultDimension, nil
	}
	if err != nil {
		return "", err
	}
	var d string
	if err := json.Unmarshal(row.Value, &d); err != nil || !ValidDimension(d) {
		return DefaultDimension, nil //nolint:nilerr // an invalid stored value falls back to accounts
	}
	return d, nil
}

// GetMapping returns the dimension and its mapping.
func (s *Service) GetMapping(ctx context.Context, tenant tenancy.ID) (Mapping, error) {
	m := Mapping{Values: []MappingValue{}}
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		var err error
		if m.Dimension, err = dimension(ctx, q); err != nil {
			return err
		}
		rows, err := q.ListCostCenterMappings(ctx)
		for _, r := range rows {
			m.Values = append(m.Values, MappingValue{Value: r.Value, CostCenterID: r.CostCenterID})
		}
		return err
	})
	return m, err
}

// SetMapping replaces the dimension and its mapping. Locked versions keep
// the mapping they were built with.
func (s *Service) SetMapping(ctx context.Context, tenant tenancy.ID, actor identity.Actor, m Mapping) error {
	if !ValidDimension(m.Dimension) {
		return fmt.Errorf("%w: dimension must be sub_account_id or tag:<key>", ErrInvalid)
	}
	if len(m.Values) > 5000 {
		return fmt.Errorf("%w: at most 5000 mapped values", ErrInvalid)
	}
	seen := map[string]bool{}
	for _, v := range m.Values {
		if v.Value == "" || len(v.Value) > 256 || seen[v.Value] || !idPattern.MatchString(v.CostCenterID) {
			return fmt.Errorf("%w: each value must be 1-256 characters, unique, and map to a cost center", ErrInvalid)
		}
		seen[v.Value] = true
	}
	raw, _ := json.Marshal(m.Dimension)
	return db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		if _, err := q.UpsertTenantSetting(ctx, dbgen.UpsertTenantSettingParams{Key: DimensionSetting, Value: raw}); err != nil {
			return err
		}
		if err := q.DeleteCostCenterMappings(ctx); err != nil {
			return err
		}
		for _, v := range m.Values {
			if err := q.InsertCostCenterMapping(ctx, dbgen.InsertCostCenterMappingParams{Value: v.Value, CostCenterID: v.CostCenterID}); err != nil {
				if isForeignKey(err) {
					return fmt.Errorf("%w: unknown cost center %q", ErrInvalid, v.CostCenterID)
				}
				return err
			}
		}
		return record(ctx, q, actor, "chargeback.mapping_saved", "tenant_setting", DimensionSetting,
			map[string]any{"dimension": m.Dimension, "values": len(m.Values)})
	})
}

// ---------------------------------------------------------------- invoices

// Invoice is an invoice total entered by Finance.
type Invoice struct {
	SourceID  string        `json:"source_id"`
	Period    string        `json:"billing_period"`
	Ref       string        `json:"invoice_ref"`
	Currency  string        `json:"currency"`
	Amount    money.Decimal `json:"amount"`
	EnteredAt time.Time     `json:"entered_at"`
}

// SaveInvoice records or replaces an invoice total.
func (s *Service) SaveInvoice(ctx context.Context, tenant tenancy.ID, actor identity.Actor, inv Invoice) error {
	period, err := ParsePeriod(inv.Period)
	if err != nil {
		return err
	}
	inv.Ref = strings.TrimSpace(inv.Ref)
	if inv.SourceID == "" || inv.Ref == "" || len(inv.Ref) > 100 || !currencyPattern.MatchString(inv.Currency) {
		return fmt.Errorf("%w: source_id, invoice_ref (1-100 characters) and a currency code are required", ErrInvalid)
	}
	return db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		err := q.UpsertInvoice(ctx, dbgen.UpsertInvoiceParams{SourceID: inv.SourceID, BillingPeriod: period, InvoiceRef: inv.Ref,
			Currency: inv.Currency, Amount: inv.Amount, EnteredBy: actor.UserID})
		if isForeignKey(err) {
			return fmt.Errorf("%w: unknown source %q", ErrInvalid, inv.SourceID)
		}
		if err != nil {
			return err
		}
		return record(ctx, q, actor, "chargeback.invoice_saved", "invoice", inv.SourceID+"/"+inv.Period+"/"+inv.Ref,
			map[string]any{"currency": inv.Currency, "amount": inv.Amount})
	})
}

// DeleteInvoice removes an invoice total.
func (s *Service) DeleteInvoice(ctx context.Context, tenant tenancy.ID, actor identity.Actor, sourceID, periodText, ref string) error {
	period, err := ParsePeriod(periodText)
	if err != nil {
		return err
	}
	return db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		n, err := q.DeleteInvoice(ctx, dbgen.DeleteInvoiceParams{SourceID: sourceID, BillingPeriod: period, InvoiceRef: ref})
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrNotFound
		}
		return record(ctx, q, actor, "chargeback.invoice_deleted", "invoice", sourceID+"/"+periodText+"/"+ref, nil)
	})
}

// ---------------------------------------------------------------- adjustments

// Adjustment is a manual correction of a period.
type Adjustment struct {
	ID             string        `json:"adjustment_id"`
	Period         string        `json:"billing_period"`
	CostCenterID   string        `json:"cost_center_id"`
	Currency       string        `json:"currency"`
	Amount         money.Decimal `json:"amount"`
	Reason         string        `json:"reason"`
	CreatedBy      string        `json:"created_by"`
	CreatedByEmail string        `json:"created_by_email,omitempty"`
	CreatedAt      time.Time     `json:"created_at"`
	Used           bool          `json:"used"` // part of a version; reverse it with another adjustment
}

// AddAdjustment records an adjustment. It is part of every version
// requested afterwards.
func (s *Service) AddAdjustment(ctx context.Context, tenant tenancy.ID, actor identity.Actor, a Adjustment) (Adjustment, error) {
	period, err := ParsePeriod(a.Period)
	if err != nil {
		return a, err
	}
	a.Reason = strings.TrimSpace(a.Reason)
	if !currencyPattern.MatchString(a.Currency) || a.Amount.IsZero() || len(a.Reason) < 3 || len(a.Reason) > 1000 {
		return a, fmt.Errorf("%w: a currency code, a non-zero amount and a reason (3-1000 characters) are required", ErrInvalid)
	}
	err = db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		centers, err := q.ListCostCenters(ctx)
		if err != nil {
			return err
		}
		active := false
		for _, c := range centers {
			active = active || (c.CostCenterID == a.CostCenterID && c.Active)
		}
		if !active {
			return fmt.Errorf("%w: unknown or inactive cost center %q", ErrInvalid, a.CostCenterID)
		}
		row, err := q.InsertAdjustment(ctx, dbgen.InsertAdjustmentParams{BillingPeriod: period, CostCenterID: a.CostCenterID,
			Currency: a.Currency, Amount: a.Amount, Reason: a.Reason, CreatedBy: actor.UserID})
		if err != nil {
			return err
		}
		a.ID, a.CreatedBy, a.CreatedAt = row.AdjustmentID, row.CreatedBy, row.CreatedAt
		return record(ctx, q, actor, "chargeback.adjustment_added", "adjustment", a.ID,
			map[string]any{"billing_period": a.Period, "cost_center_id": a.CostCenterID, "currency": a.Currency, "amount": a.Amount,
				"reason": a.Reason})
	})
	return a, err
}

// DeleteAdjustment removes an adjustment that no version uses yet; only its
// author may.
func (s *Service) DeleteAdjustment(ctx context.Context, tenant tenancy.ID, actor identity.Actor, id string) error {
	return db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		n, err := q.DeleteUnusedAdjustment(ctx, dbgen.DeleteUnusedAdjustmentParams{AdjustmentID: id, CreatedBy: actor.UserID})
		if err != nil {
			return err
		}
		if n == 0 {
			return fmt.Errorf("%w: only the author can delete an adjustment, and only before a version uses it", ErrState)
		}
		return record(ctx, q, actor, "chargeback.adjustment_deleted", "adjustment", id, nil)
	})
}

// ---------------------------------------------------------------- snapshot

// Reference is an amount the mart is compared with.
type Reference struct {
	Name            string        `json:"name,omitempty"`      // cost_explorer, azure_cost_query, gcp_standard_export
	Assurance       string        `json:"assurance,omitempty"` // provider_api or same_origin
	Amount          money.Decimal `json:"amount"`
	Difference      money.Decimal `json:"difference"` // mart − reference
	WithinTolerance bool          `json:"within_tolerance"`
	Refs            string        `json:"refs,omitempty"`
}

// Reconciliation of one source and currency. An entered invoice decides;
// without one, the provider API comparison of the pipeline (Cost Explorer,
// Azure Cost Management) decides. A same-origin cross-check (the GCP
// standard export) is shown but never decides: without an independent
// reference the period is unreconciled and closing it needs a reason.
type Reconciliation struct {
	SourceID     string        `json:"source_id"`
	Currency     string        `json:"currency"`
	MartBilled   money.Decimal `json:"mart_billed_cost"`
	CostExplorer *Reference    `json:"cost_explorer,omitempty"` // kept for versions closed before multi-cloud support
	ProviderAPI  *Reference    `json:"provider_api,omitempty"`
	CrossCheck   *Reference    `json:"cross_check,omitempty"`
	Invoice      *Reference    `json:"invoice,omitempty"`
	OK           bool          `json:"ok"`
}

func within(diff, reference money.Decimal) bool {
	if reference.IsZero() {
		return diff.IsZero()
	}
	a, r := diff, reference
	if a.Sign() < 0 {
		a = a.Neg()
	}
	if r.Sign() < 0 {
		r = r.Neg()
	}
	return a.Cmp(r.Mul(Tolerance)) <= 0
}

type snapshot struct {
	dimension string
	lines     []Line
	recon     []Reconciliation
	runs      map[string]string
	centers   map[string]CenterInfo
}

func (sn snapshot) reconciled() bool {
	for _, r := range sn.recon {
		if !r.OK {
			return false
		}
	}
	return true
}

func (s *Service) snapshot(ctx context.Context, q *dbgen.Queries, period time.Time) (snapshot, error) {
	sn := snapshot{runs: map[string]string{}, centers: map[string]CenterInfo{}}
	var err error
	if sn.dimension, err = dimension(ctx, q); err != nil {
		return sn, err
	}
	centers, err := q.ListCostCenters(ctx)
	if err != nil {
		return sn, err
	}
	for _, c := range centers {
		sn.centers[c.CostCenterID] = CenterInfo{Name: c.Name, GLAccount: c.GlAccount}
	}
	maps, err := q.ListCostCenterMappings(ctx)
	if err != nil {
		return sn, err
	}
	mapping := map[string]string{}
	for _, m := range maps {
		mapping[m.Value] = m.CostCenterID
	}
	rows, err := q.PeriodUsageLines(ctx, dbgen.PeriodUsageLinesParams{TagKey: tagKey(sn.dimension), BillingPeriod: period})
	if err != nil {
		return sn, err
	}
	usage := make([]Usage, 0, len(rows))
	for _, r := range rows {
		usage = append(usage, Usage{DimValue: r.DimValue, SubAccountID: r.SubAccountID, ServiceCode: r.ServiceCode,
			Currency: r.Currency, Billed: r.BilledCost, Effective: r.EffectiveCost})
	}
	adjs, err := q.ListAdjustments(ctx, period)
	if err != nil {
		return sn, err
	}
	in := make([]AdjustmentInput, 0, len(adjs))
	for _, a := range adjs {
		in = append(in, AdjustmentInput{ID: a.AdjustmentID, CostCenterID: a.CostCenterID, Currency: a.Currency, Reason: a.Reason, Amount: a.Amount})
	}
	sn.lines = BuildLines(usage, mapping, sn.centers, in)

	totals, err := q.PeriodSourceTotals(ctx, period)
	if err != nil {
		return sn, err
	}
	ce, err := q.PeriodReconciliation(ctx, period)
	if err != nil {
		return sn, err
	}
	inv, err := q.InvoiceTotals(ctx, period)
	if err != nil {
		return sn, err
	}
	for _, t := range totals {
		r := Reconciliation{SourceID: t.SourceID, Currency: t.Currency, MartBilled: t.BilledCost}
		sn.runs[t.SourceID] = t.RunID
		for _, c := range ce {
			if c.SourceID != t.SourceID || c.Currency != t.Currency {
				continue
			}
			ref := &Reference{Name: c.Reference, Assurance: c.Assurance, Amount: c.ReferenceAmount, Difference: c.Difference,
				WithinTolerance: c.WithinTolerance}
			switch {
			case c.Assurance == "provider_api" && c.Reference == "cost_explorer":
				r.CostExplorer, r.ProviderAPI = ref, ref
			case c.Assurance == "provider_api":
				r.ProviderAPI = ref
			default:
				r.CrossCheck = ref
			}
		}
		for _, i := range inv {
			if i.SourceID == t.SourceID && i.Currency == t.Currency {
				d := t.BilledCost.Sub(i.Amount)
				r.Invoice = &Reference{Amount: i.Amount, Difference: d, WithinTolerance: within(d, i.Amount), Refs: i.Refs}
			}
		}
		switch {
		case r.Invoice != nil:
			r.OK = r.Invoice.WithinTolerance
		case r.ProviderAPI != nil:
			r.OK = r.ProviderAPI.WithinTolerance
		}
		sn.recon = append(sn.recon, r)
	}
	if sn.recon == nil {
		sn.recon = []Reconciliation{}
	}
	return sn, nil
}

// ---------------------------------------------------------------- periods

// PeriodSummary is a period in the list.
type PeriodSummary struct {
	Period         string `json:"billing_period"`
	Status         string `json:"status"`
	CurrentVersion *int32 `json:"current_version,omitempty"`
	Pending        bool   `json:"pending"`
}

// Periods lists periods that have been closed or have a pending version.
func (s *Service) Periods(ctx context.Context, tenant tenancy.ID) ([]PeriodSummary, error) {
	out := []PeriodSummary{}
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		rows, err := q.ListPeriods(ctx)
		for _, r := range rows {
			out = append(out, PeriodSummary{Period: r.BillingPeriod.Format("2006-01"), Status: r.Status, CurrentVersion: r.CurrentVersion,
				Pending: r.Pending > 0})
		}
		return err
	})
	return out, err
}

// Version is a closed or restated state of a period.
type Version struct {
	Version           int32           `json:"version"`
	Kind              string          `json:"kind"`
	Status            string          `json:"status"`
	Reason            string          `json:"reason"`
	OverrideReason    string          `json:"override_reason,omitempty"`
	Dimension         string          `json:"dimension"`
	Basis             string          `json:"basis"`
	ContentHash       string          `json:"content_hash"`
	LineCount         int32           `json:"line_count"`
	Totals            json.RawMessage `json:"totals"`
	Reconciliation    json.RawMessage `json:"reconciliation"`
	SourceRuns        json.RawMessage `json:"source_runs"`
	RequestedBy       string          `json:"requested_by"`
	RequestedByEmail  string          `json:"requested_by_email,omitempty"`
	RequestedAt       time.Time       `json:"requested_at"`
	ApprovalRequestID *string         `json:"approval_request_id,omitempty"`
	DecidedBy         *string         `json:"decided_by,omitempty"`
	DecidedAt         *time.Time      `json:"decided_at,omitempty"`
}

func toVersion(v dbgen.CtPeriodVersion, email string) Version {
	return Version{Version: v.Version, Kind: v.Kind, Status: v.Status, Reason: v.Reason, OverrideReason: v.OverrideReason,
		Dimension: v.Dimension, Basis: v.Basis, ContentHash: v.ContentHash, LineCount: v.LineCount, Totals: v.Totals,
		Reconciliation: v.Reconciliation, SourceRuns: v.SourceRuns, RequestedBy: v.RequestedBy, RequestedByEmail: email,
		RequestedAt: v.RequestedAt, ApprovalRequestID: v.ApprovalRequestID, DecidedBy: v.DecidedBy, DecidedAt: v.DecidedAt}
}

// Drift compares the current data of a locked period with its version.
type Drift struct {
	Currency   string        `json:"currency"`
	Locked     money.Decimal `json:"locked"`
	Current    money.Decimal `json:"current"`
	Difference money.Decimal `json:"difference"`
}

// PeriodDetail is everything about one period.
type PeriodDetail struct {
	Period         string           `json:"billing_period"`
	Status         string           `json:"status"`
	CurrentVersion *int32           `json:"current_version,omitempty"`
	Ended          bool             `json:"ended"`
	Dimension      string           `json:"dimension"`
	Versions       []Version        `json:"versions"`
	Reconciliation []Reconciliation `json:"reconciliation"`
	Preview        []CenterTotal    `json:"preview"` // current data, not stored
	PreviewTotals  []Total          `json:"preview_totals"`
	Drift          []Drift          `json:"drift"`
	Adjustments    []Adjustment     `json:"adjustments"`
	Invoices       []Invoice        `json:"invoices"`
}

// Period returns a period with its versions and a preview of the current data.
func (s *Service) Period(ctx context.Context, tenant tenancy.ID, period time.Time) (PeriodDetail, error) {
	d := PeriodDetail{Period: period.Format("2006-01"), Status: "open", Ended: !s.now().Before(period.AddDate(0, 1, 0)),
		Versions: []Version{}, Drift: []Drift{}, Adjustments: []Adjustment{}, Invoices: []Invoice{}}
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		p, err := q.GetPeriod(ctx, period)
		if err == nil {
			d.Status, d.CurrentVersion = p.Status, p.CurrentVersion
		} else if !db.IsNotFound(err) {
			return err
		}
		vs, err := q.ListPeriodVersions(ctx, period)
		if err != nil {
			return err
		}
		var locked json.RawMessage
		for _, v := range vs {
			d.Versions = append(d.Versions, toVersion(dbgen.CtPeriodVersion{TenantID: v.TenantID, BillingPeriod: v.BillingPeriod,
				Version: v.Version, Kind: v.Kind, Status: v.Status, Reason: v.Reason, OverrideReason: v.OverrideReason,
				Dimension: v.Dimension, Basis: v.Basis, SourceRuns: v.SourceRuns, Reconciliation: v.Reconciliation, Totals: v.Totals,
				LineCount: v.LineCount, ContentHash: v.ContentHash, RequestedBy: v.RequestedBy, RequestedAt: v.RequestedAt,
				ApprovalRequestID: v.ApprovalRequestID, DecidedBy: v.DecidedBy, DecidedAt: v.DecidedAt}, v.RequestedByEmail))
			if d.CurrentVersion != nil && v.Version == *d.CurrentVersion {
				locked = v.Totals
			}
		}
		sn, err := s.snapshot(ctx, q, period)
		if err != nil {
			return err
		}
		d.Dimension, d.Reconciliation = sn.dimension, sn.recon
		d.Preview, d.PreviewTotals = CenterTotals(sn.lines, sn.centers), Totals(sn.lines)
		if locked != nil {
			var lt []Total
			if err := json.Unmarshal(locked, &lt); err != nil {
				return err
			}
			d.Drift = drift(lt, d.PreviewTotals)
		}
		adjs, err := q.ListAdjustments(ctx, period)
		if err != nil {
			return err
		}
		for _, a := range adjs {
			d.Adjustments = append(d.Adjustments, Adjustment{ID: a.AdjustmentID, Period: d.Period, CostCenterID: a.CostCenterID,
				Currency: a.Currency, Amount: a.Amount, Reason: a.Reason, CreatedBy: a.CreatedBy, CreatedByEmail: a.CreatedByEmail,
				CreatedAt: a.CreatedAt, Used: a.Used})
		}
		invs, err := q.ListInvoices(ctx, period)
		for _, i := range invs {
			d.Invoices = append(d.Invoices, Invoice{SourceID: i.SourceID, Period: d.Period, Ref: i.InvoiceRef, Currency: i.Currency,
				Amount: i.Amount, EnteredAt: i.EnteredAt})
		}
		return err
	})
	return d, err
}

func drift(locked, current []Total) []Drift {
	by := map[string]*Drift{}
	for _, t := range locked {
		by[t.Currency] = &Drift{Currency: t.Currency, Locked: t.Total}
	}
	for _, t := range current {
		if _, ok := by[t.Currency]; !ok {
			by[t.Currency] = &Drift{Currency: t.Currency}
		}
		by[t.Currency].Current = t.Total
	}
	out := []Drift{}
	for _, d := range by {
		d.Difference = d.Current.Sub(d.Locked)
		if !d.Difference.IsZero() {
			out = append(out, *d)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Currency < out[j].Currency })
	return out
}

// VersionDetail is a version with its lines. Verified is true when the
// stored lines still produce the stored content hash.
type VersionDetail struct {
	Version
	Lines    []Line                `json:"lines"`
	Centers  []CenterTotal         `json:"cost_centers"`
	Names    map[string]CenterInfo `json:"-"`
	Verified bool                  `json:"verified"`
}

func loadVersion(ctx context.Context, q *dbgen.Queries, period time.Time, version int32) (VersionDetail, error) {
	v, err := q.GetPeriodVersion(ctx, dbgen.GetPeriodVersionParams{BillingPeriod: period, Version: version})
	if db.IsNotFound(err) {
		return VersionDetail{}, ErrNotFound
	}
	if err != nil {
		return VersionDetail{}, err
	}
	rows, err := q.ListPeriodVersionLines(ctx, dbgen.ListPeriodVersionLinesParams{BillingPeriod: period, Version: version})
	if err != nil {
		return VersionDetail{}, err
	}
	d := VersionDetail{Version: toVersion(v, ""), Lines: make([]Line, 0, len(rows)), Names: map[string]CenterInfo{}}
	for _, r := range rows {
		l := Line{No: int(r.LineNo), Kind: r.Kind, CostCenterID: r.CostCenterID, SubAccountID: r.SubAccountID, ServiceCode: r.ServiceCode,
			Description: r.Description, Currency: r.Currency, BilledCost: r.BilledCost, Amount: r.Amount}
		if r.AdjustmentID != nil {
			l.AdjustmentID = *r.AdjustmentID
		}
		d.Lines = append(d.Lines, l)
	}
	if err := json.Unmarshal(v.CostCenters, &d.Names); err != nil {
		return d, err
	}
	d.Centers = CenterTotals(d.Lines, d.Names)
	d.Verified = ContentHash(period, v.Dimension, d.Lines) == v.ContentHash && int(v.LineCount) == len(d.Lines)
	return d, nil
}

// GetVersion returns a version with its lines.
func (s *Service) GetVersion(ctx context.Context, tenant tenancy.ID, period time.Time, version int32) (VersionDetail, error) {
	var d VersionDetail
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		var err error
		d, err = loadVersion(ctx, q, period, version)
		return err
	})
	return d, err
}

// Journal returns the journal CSV of a version. With delta, it is the
// change from the previous approved version.
func (s *Service) Journal(ctx context.Context, tenant tenancy.ID, period time.Time, version int32, delta bool) ([]byte, string, error) {
	var out []byte
	name := fmt.Sprintf("journal-%s-v%d.csv", period.Format("2006-01"), version)
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		d, err := loadVersion(ctx, q, period, version)
		if err != nil {
			return err
		}
		if !d.Verified {
			return fmt.Errorf("chargeback: version %d of %s does not match its content hash", version, period.Format("2006-01"))
		}
		if !delta {
			out = JournalCSV(period, version, d.Lines, d.Names, 0, nil)
			return nil
		}
		vs, err := q.ListPeriodVersions(ctx, period)
		if err != nil {
			return err
		}
		var base int32
		for _, v := range vs {
			if v.Status == "approved" && v.Version < version {
				base = v.Version
			}
		}
		if base == 0 {
			return fmt.Errorf("%w: no earlier approved version to compare with", ErrState)
		}
		b, err := loadVersion(ctx, q, period, base)
		if err != nil {
			return err
		}
		out = JournalCSV(period, version, d.Lines, d.Names, base, b.Lines)
		name = fmt.Sprintf("journal-%s-v%d-delta-v%d.csv", period.Format("2006-01"), version, base)
		return nil
	})
	return out, name, err
}

// ---------------------------------------------------------------- close and restate

type versionPayload struct {
	Period      string `json:"billing_period"`
	Version     int32  `json:"version"`
	Kind        string `json:"kind"`
	ContentHash string `json:"content_hash"`
}

// Request asks for a new version of a period: kind "close" for an open
// period, "restatement" for a locked one. The version is built from the
// current data and adjustments, stored, and sent for approval.
func (s *Service) Request(ctx context.Context, tenant tenancy.ID, actor identity.Actor, period time.Time, kind, reason, override string) (Version, identity.Approval, error) {
	reason, override = strings.TrimSpace(reason), strings.TrimSpace(override)
	switch {
	case kind != "close" && kind != "restatement":
		return Version{}, identity.Approval{}, fmt.Errorf("%w: kind must be close or restatement", ErrInvalid)
	case len(reason) > 1000 || len(override) > 1000:
		return Version{}, identity.Approval{}, fmt.Errorf("%w: reason too long", ErrInvalid)
	case kind == "restatement" && len(reason) < 10:
		return Version{}, identity.Approval{}, fmt.Errorf("%w: a restatement needs a reason of at least 10 characters", ErrInvalid)
	case s.now().Before(period.AddDate(0, 1, 0)):
		return Version{}, identity.Approval{}, fmt.Errorf("%w: the period has not ended", ErrState)
	}
	var out Version
	var appr identity.Approval
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		if err := q.EnsurePeriod(ctx, period); err != nil {
			return err
		}
		p, err := q.GetPeriodForUpdate(ctx, period)
		if err != nil {
			return err
		}
		if (kind == "close") != (p.Status == "open") {
			return fmt.Errorf("%w: an open period is closed, a locked period is restated", ErrState)
		}
		vs, err := q.ListPeriodVersions(ctx, period)
		if err != nil {
			return err
		}
		for _, v := range vs {
			if v.Status == "pending" {
				return fmt.Errorf("%w: version %d is waiting for approval", ErrState, v.Version)
			}
		}
		sn, err := s.snapshot(ctx, q, period)
		if err != nil {
			return err
		}
		if len(sn.lines) == 0 {
			return fmt.Errorf("%w: the period has no cost data", ErrState)
		}
		if !sn.reconciled() {
			if len(override) < 10 {
				return ErrUnreconciled
			}
		} else {
			override = ""
		}
		no, err := q.NextPeriodVersion(ctx, period)
		if err != nil {
			return err
		}
		totals := Totals(sn.lines)
		hash := ContentHash(period, sn.dimension, sn.lines)
		runs, _ := json.Marshal(sn.runs)
		recon, _ := json.Marshal(sn.recon)
		tot, _ := json.Marshal(totals)
		centers, _ := json.Marshal(sn.centers)
		row, err := q.InsertPeriodVersion(ctx, dbgen.InsertPeriodVersionParams{BillingPeriod: period, Version: no, Kind: kind,
			Reason: reason, OverrideReason: override, Dimension: sn.dimension, SourceRuns: runs, Reconciliation: recon, Totals: tot,
			CostCenters: centers, LineCount: int32(len(sn.lines)), ContentHash: hash, RequestedBy: actor.UserID}) //nolint:gosec // bounded by the mart
		if err != nil {
			return err
		}
		for start := 0; start < len(sn.lines); start += 2000 {
			raw, err := json.Marshal(sn.lines[start:min(start+2000, len(sn.lines))])
			if err != nil {
				return err
			}
			if err := q.InsertPeriodVersionLines(ctx, dbgen.InsertPeriodVersionLinesParams{BillingPeriod: period, Version: no, Lines: raw}); err != nil {
				return err
			}
		}
		label := map[string]string{"close": "Close", "restatement": "Restate"}[kind]
		var parts []string
		for _, t := range totals {
			parts = append(parts, t.Total.StringFixed(2, money.HalfEven)+" "+t.Currency)
		}
		summary := fmt.Sprintf("%s %s v%d: %s (%d lines)", label, period.Format("2006-01"), no, strings.Join(parts, "; "), len(sn.lines))
		if override != "" {
			summary += "; not reconciled: " + override
		}
		appr, err = s.Identity.RequestApproval(ctx, q, actor, identity.KindPeriodVersion, summary,
			versionPayload{Period: period.Format("2006-01"), Version: no, Kind: kind, ContentHash: hash})
		if err != nil {
			return err
		}
		if err := q.SetPeriodVersionApproval(ctx, dbgen.SetPeriodVersionApprovalParams{ApprovalRequestID: &appr.ID,
			BillingPeriod: period, Version: no}); err != nil {
			return err
		}
		row.ApprovalRequestID = &appr.ID
		out = toVersion(row, "")
		return record(ctx, q, actor, "chargeback."+kind+"_requested", "period_version", fmt.Sprintf("%s/v%d", period.Format("2006-01"), no),
			map[string]any{"content_hash": hash, "lines": len(sn.lines), "totals": totals, "override_reason": override, "reason": reason})
	})
	return out, appr, err
}

// ApprovalKind is the maker-checker handler of period versions.
func (s *Service) ApprovalKind() identity.ApprovalKind {
	return identity.ApprovalKind{Permission: rbac.ChargebackApprove, Apply: s.applyDecision}
}

func (s *Service) applyDecision(ctx context.Context, q *dbgen.Queries, actor identity.Actor, req identity.Approval, approved bool) error {
	var p versionPayload
	if err := json.Unmarshal(req.Payload, &p); err != nil {
		return err
	}
	period, err := ParsePeriod(p.Period)
	if err != nil {
		return err
	}
	v, err := q.GetPeriodVersionForUpdate(ctx, dbgen.GetPeriodVersionForUpdateParams{BillingPeriod: period, Version: p.Version})
	if err != nil {
		return err
	}
	if v.RequestedBy == actor.UserID {
		return identity.ErrSelfApproval
	}
	if v.Status != "pending" || v.ApprovalRequestID == nil || *v.ApprovalRequestID != req.ID || v.ContentHash != p.ContentHash {
		return identity.ErrNotPending
	}
	status := "rejected"
	if approved {
		status = "approved"
	}
	if err := q.DecidePeriodVersion(ctx, dbgen.DecidePeriodVersionParams{Status: status, DecidedBy: &actor.UserID,
		BillingPeriod: period, Version: v.Version}); err != nil {
		return err
	}
	target := fmt.Sprintf("%s/v%d", p.Period, v.Version)
	if err := record(ctx, q, actor, "chargeback.version_"+status, "period_version", target,
		map[string]any{"approval_request_id": req.ID, "content_hash": v.ContentHash}); err != nil {
		return err
	}
	if !approved {
		return nil
	}
	version := v.Version
	if err := q.SetPeriodLocked(ctx, dbgen.SetPeriodLockedParams{Version: &version, BillingPeriod: period}); err != nil {
		return err
	}
	typ := events.PeriodLocked
	if v.Kind == "restatement" {
		typ = events.PeriodRestated
	}
	_, err = events.Emit(ctx, q, events.Event{Type: typ, SubjectType: "period_version", SubjectID: target,
		Payload: map[string]any{"billing_period": p.Period, "version": v.Version, "kind": v.Kind, "totals": v.Totals,
			"content_hash": v.ContentHash}})
	return err
}

// Check is the result of re-verifying stored data.
type Check struct {
	Checked int      `json:"checked"`
	Failed  []string `json:"failed"`
}

// VerifyVersions recomputes the content hash of every version of a tenant,
// for example after a restore (docs/runbooks/restore.md).
func VerifyVersions(ctx context.Context, pool *pgxpool.Pool, tenant tenancy.ID) (Check, error) {
	c := Check{Failed: []string{}}
	err := db.InTenant(ctx, pool, tenant, func(q *dbgen.Queries) error {
		all, err := q.ListAllPeriodVersions(ctx)
		if err != nil {
			return err
		}
		for _, v := range all {
			d, err := loadVersion(ctx, q, v.BillingPeriod, v.Version)
			if err != nil {
				return err
			}
			c.Checked++
			if !d.Verified {
				c.Failed = append(c.Failed, fmt.Sprintf("%s/v%d", v.BillingPeriod.Format("2006-01"), v.Version))
			}
		}
		return nil
	})
	return c, err
}
