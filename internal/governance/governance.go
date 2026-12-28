// Package governance holds the data policy of a tenant (ADR-0014,
// docs/multicloud.md): which data providers' cost data may be copied into the
// cell, where the source data may be and where the cell may process it, how
// long raw files and aggregates are kept, and whether the assistant may send
// cost data to the model.
//
// Copying cost data out of Azure or Google Cloud is denied until a tenant
// administrator allows it: a tenant without a policy may only read AWS
// sources. The pipeline asks the Enforcer before it opens a source, so a
// blocked source is never read and shows "policy_blocked" in its health.
package governance

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hungxqt/cost-telemetry/internal/audit"
	"github.com/hungxqt/cost-telemetry/internal/db"
	"github.com/hungxqt/cost-telemetry/internal/db/dbgen"
	"github.com/hungxqt/cost-telemetry/internal/provider"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

// Errors returned to callers.
var (
	ErrInvalid  = errors.New("governance: invalid request")
	ErrConflict = errors.New("governance: the policy was changed by someone else; reload it")
)

// Defaults of a tenant without a policy.
const (
	DefaultRawRetentionDays         = 400
	DefaultAggregateRetentionMonths = 37
	// MinAggregateRetentionMonths is the collection look-back: a period
	// removed by retention is never collected again.
	MinAggregateRetentionMonths = 13
)

// Policy is the data policy of a tenant.
type Policy struct {
	// AllowedProviders may have their cost data copied into the cell.
	AllowedProviders []string `json:"allowed_providers"`
	// SourceLocations restricts where the source data may be (AWS bucket
	// region, Azure storage region, BigQuery dataset location); empty: any.
	SourceLocations []string `json:"source_locations"`
	// ProcessingRegions restricts the AWS regions where the cell may
	// process the data; empty: any.
	ProcessingRegions        []string `json:"processing_regions"`
	RawRetentionDays         int      `json:"raw_retention_days"`
	AggregateRetentionMonths int      `json:"aggregate_retention_months"`
	AIProcessing             bool     `json:"ai_processing"`
	// Version is 0 for the defaults of a tenant that never set a policy.
	Version   int        `json:"version"`
	Reason    string     `json:"reason,omitempty"`
	UpdatedBy *string    `json:"updated_by,omitempty"`
	UpdatedAt *time.Time `json:"updated_at,omitempty"`
}

// Default is the policy of a tenant that never set one.
func Default() Policy {
	return Policy{AllowedProviders: []string{string(provider.AWS)}, SourceLocations: []string{}, ProcessingRegions: []string{},
		RawRetentionDays: DefaultRawRetentionDays, AggregateRetentionMonths: DefaultAggregateRetentionMonths, AIProcessing: true}
}

func fromRow(r dbgen.CtTenantDataPolicy) Policy {
	at := r.UpdatedAt
	return Policy{AllowedProviders: nonNil(r.AllowedProviders), SourceLocations: nonNil(r.SourceLocations),
		ProcessingRegions: nonNil(r.ProcessingRegions), RawRetentionDays: int(r.RawRetentionDays),
		AggregateRetentionMonths: int(r.AggregateRetentionMonths), AIProcessing: r.AiProcessing, Version: int(r.Version),
		Reason: r.Reason, UpdatedBy: r.UpdatedBy, UpdatedAt: &at}
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// Load reads the tenant's policy in the caller's transaction; a tenant
// without one gets Default.
func Load(ctx context.Context, q *dbgen.Queries) (Policy, error) {
	r, err := q.GetTenantDataPolicy(ctx)
	if errors.Is(err, pgx.ErrNoRows) {
		return Default(), nil
	}
	if err != nil {
		return Policy{}, err
	}
	return fromRow(r), nil
}

// Allows reports whether the policy lets the cell copy p's cost data.
func (p Policy) Allows(name provider.Name) bool {
	return slices.Contains(p.AllowedProviders, string(name))
}

// Input changes the policy. ExpectedVersion is the version that was read
// (0 when the tenant had none), so that concurrent changes are detected.
type Input struct {
	AllowedProviders         []string `json:"allowed_providers"`
	SourceLocations          []string `json:"source_locations"`
	ProcessingRegions        []string `json:"processing_regions"`
	RawRetentionDays         int      `json:"raw_retention_days"`
	AggregateRetentionMonths int      `json:"aggregate_retention_months"`
	AIProcessing             bool     `json:"ai_processing"`
	ExpectedVersion          int      `json:"expected_version"`
	Reason                   string   `json:"reason"`
}

var (
	locationPattern = regexp.MustCompile(`^[a-z0-9-]{2,40}$`)
	regionPattern   = regexp.MustCompile(`^[a-z]{2}(-[a-z]+)+-[0-9]$`)
)

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, args...))
}

func clean(values []string, max int, valid func(string) bool, what string) ([]string, error) {
	out := []string{}
	for _, v := range values {
		v = strings.ToLower(strings.TrimSpace(v))
		if v == "" {
			continue
		}
		if !valid(v) {
			return nil, invalid("%q is not a valid %s", v, what)
		}
		if !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	if len(out) > max {
		return nil, invalid("at most %d %ss", max, what)
	}
	slices.Sort(out)
	return out, nil
}

// Validate normalises the input: lowercase, sorted, without duplicates.
func (in Input) Validate() (Input, error) {
	var err error
	if in.AllowedProviders, err = clean(in.AllowedProviders, 3, func(s string) bool {
		_, ok := provider.Describe(provider.Name(s))
		return ok
	}, "provider"); err != nil {
		return in, err
	}
	if in.SourceLocations, err = clean(in.SourceLocations, 50, locationPattern.MatchString, "location"); err != nil {
		return in, err
	}
	if in.ProcessingRegions, err = clean(in.ProcessingRegions, 20, regionPattern.MatchString, "AWS region"); err != nil {
		return in, err
	}
	if in.RawRetentionDays < 30 || in.RawRetentionDays > 3650 {
		return in, invalid("raw_retention_days must be between 30 and 3650")
	}
	if in.AggregateRetentionMonths < MinAggregateRetentionMonths || in.AggregateRetentionMonths > 120 {
		return in, invalid("aggregate_retention_months must be between %d and 120", MinAggregateRetentionMonths)
	}
	in.Reason = strings.TrimSpace(in.Reason)
	if len(in.Reason) < 3 || len(in.Reason) > 1000 {
		return in, invalid("a reason of 3 to 1000 characters is required")
	}
	if in.ExpectedVersion < 0 {
		return in, invalid("expected_version must not be negative")
	}
	return in, nil
}

// Actor is who changes the policy: a user of the API or an operator.
type Actor struct {
	Type      string // audit.ActorUser or audit.ActorOperator
	ID        string
	RequestID string
}

func (a Actor) userID() *string {
	if a.Type != audit.ActorUser || a.ID == "" {
		return nil
	}
	id := a.ID
	return &id
}

// Service reads and changes data policies.
type Service struct {
	Pool *pgxpool.Pool
	// Region is the AWS region where this cell processes data.
	Region string
}

// Status is the policy with what the cell needs to explain it.
type Status struct {
	Policy           Policy     `json:"policy"`
	ProcessingRegion string     `json:"processing_region"`
	Retention        *Retention `json:"last_retention,omitempty"`
}

// Retention is the outcome of the latest retention pass.
type Retention struct {
	RunID             string    `json:"run_id"`
	RawCutoff         string    `json:"raw_cutoff"`
	AggregateCutoff   string    `json:"aggregate_cutoff"`
	RawObjectsDeleted int       `json:"raw_objects_deleted"`
	GoldFilesRemoved  int       `json:"gold_files_removed"`
	MartRowsDeleted   int64     `json:"mart_rows_deleted"`
	Status            string    `json:"status"`
	Message           string    `json:"message,omitempty"`
	FinishedAt        time.Time `json:"finished_at"`
}

// Get returns the tenant's policy and the latest retention pass.
func (s *Service) Get(ctx context.Context, tenant tenancy.ID) (Status, error) {
	st := Status{ProcessingRegion: s.Region}
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		var err error
		if st.Policy, err = Load(ctx, q); err != nil {
			return err
		}
		r, err := q.LatestRetentionRun(ctx)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		st.Retention = &Retention{RunID: r.RunID, RawCutoff: r.RawCutoff.Format(time.DateOnly),
			AggregateCutoff: r.AggregateCutoff.Format(time.DateOnly), RawObjectsDeleted: int(r.RawObjectsDeleted),
			GoldFilesRemoved: int(r.GoldFilesRemoved), MartRowsDeleted: r.MartRowsDeleted, Status: r.Status,
			Message: r.Message, FinishedAt: r.FinishedAt}
		return nil
	})
	return st, err
}

// Set replaces the tenant's policy and audits the change with the previous
// and the new values.
func (s *Service) Set(ctx context.Context, tenant tenancy.ID, actor Actor, in Input) (Policy, error) {
	in, err := in.Validate()
	if err != nil {
		return Policy{}, err
	}
	var out Policy
	err = db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		before, err := Load(ctx, q)
		if err != nil {
			return err
		}
		if before.Version != in.ExpectedVersion {
			return ErrConflict
		}
		var row dbgen.CtTenantDataPolicy
		if in.ExpectedVersion == 0 {
			row, err = q.UpsertTenantDataPolicy(ctx, dbgen.UpsertTenantDataPolicyParams{AllowedProviders: in.AllowedProviders,
				SourceLocations: in.SourceLocations, ProcessingRegions: in.ProcessingRegions,
				RawRetentionDays: int32(in.RawRetentionDays), AggregateRetentionMonths: int32(in.AggregateRetentionMonths), //nolint:gosec // validated ranges
				AiProcessing: in.AIProcessing, Reason: in.Reason, UpdatedBy: actor.userID(), ExpectedVersion: 0})
		} else {
			row, err = q.UpdateTenantDataPolicy(ctx, dbgen.UpdateTenantDataPolicyParams{AllowedProviders: in.AllowedProviders,
				SourceLocations: in.SourceLocations, ProcessingRegions: in.ProcessingRegions,
				RawRetentionDays: int32(in.RawRetentionDays), AggregateRetentionMonths: int32(in.AggregateRetentionMonths), //nolint:gosec // validated ranges
				AiProcessing: in.AIProcessing, Reason: in.Reason, UpdatedBy: actor.userID(),
				ExpectedVersion: int32(in.ExpectedVersion)}) //nolint:gosec // a version fits in int32
		}
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrConflict
		}
		if err != nil {
			return err
		}
		out = fromRow(row)
		t := actor.Type
		if t == "" {
			t = audit.ActorUser
		}
		return audit.Record(ctx, q, audit.Event{ActorType: t, ActorID: actor.ID, Action: "data_policy.updated",
			TargetType: "data_policy", TargetID: tenant.String(), RequestID: actor.RequestID, Details: map[string]any{
				"version": out.Version, "reason": in.Reason,
				"before": summary(before), "after": summary(out),
			}})
	})
	return out, err
}

func summary(p Policy) map[string]any {
	return map[string]any{"allowed_providers": p.AllowedProviders, "source_locations": p.SourceLocations,
		"processing_regions": p.ProcessingRegions, "raw_retention_days": p.RawRetentionDays,
		"aggregate_retention_months": p.AggregateRetentionMonths, "ai_processing": p.AIProcessing}
}

// ---------------------------------------------------------------- enforcement

// Enforcer applies the tenant's policy before a source is read; it
// implements the pipeline's Policy.
type Enforcer struct {
	Pool   *pgxpool.Pool
	Region string // AWS region where this cell processes data
}

// Allow returns a policy_blocked provider error when the tenant's policy
// does not allow reading src in this cell.
func (e *Enforcer) Allow(ctx context.Context, src provider.Source) error {
	var p Policy
	if err := db.InTenant(ctx, e.Pool, src.Tenant, func(q *dbgen.Queries) error {
		var err error
		p, err = Load(ctx, q)
		return err
	}); err != nil {
		return err
	}
	return Decide(p, e.Region, src)
}

// Decide applies p to src for a cell in region. Locations that are not
// known (a source without a declared region) are denied when the policy
// restricts locations.
func Decide(p Policy, region string, src provider.Source) error {
	name := src.Provider()
	if !p.Allows(name) {
		display := string(name)
		if d, ok := provider.Describe(name); ok {
			display = d.DisplayName
		}
		return provider.Errorf(provider.StatusPolicyBlocked, "transfer_not_allowed",
			"the tenant's data policy does not allow copying %s cost data into this cell; a tenant administrator can allow it", display)
	}
	if len(p.ProcessingRegions) > 0 {
		if region == "" {
			return provider.Errorf(provider.StatusPolicyBlocked, "processing_region_unknown",
				"the tenant restricts processing regions and this cell has no configured region")
		}
		if !slices.Contains(p.ProcessingRegions, strings.ToLower(region)) {
			return provider.Errorf(provider.StatusPolicyBlocked, "processing_region_not_allowed",
				"the tenant does not allow processing its data in %s", region)
		}
	}
	if len(p.SourceLocations) > 0 {
		loc := Location(src)
		if loc == "" {
			return provider.Errorf(provider.StatusPolicyBlocked, "source_location_unknown",
				"the tenant restricts data locations and source %s declares none", src.Row.SourceID)
		}
		if !slices.Contains(p.SourceLocations, loc) {
			return provider.Errorf(provider.StatusPolicyBlocked, "source_location_not_allowed",
				"source %s is in %s, which the tenant's data policy does not allow", src.Row.SourceID, loc)
		}
	}
	return nil
}

// Location returns where a source's data is, lowercase, or "" when unknown:
// the export bucket region for AWS, the declared storage region for Azure
// and the dataset location for Google Cloud.
func Location(src provider.Source) string {
	var loc string
	switch src.Provider() {
	case provider.AWS:
		if src.Row.BucketRegion != nil {
			loc = *src.Row.BucketRegion
		}
	case provider.Azure:
		if src.Azure != nil && src.Azure.StorageRegion != nil {
			loc = *src.Azure.StorageRegion
		}
	case provider.GCP:
		if src.GCP != nil {
			loc = src.GCP.Location
		}
	}
	return strings.ToLower(strings.TrimSpace(loc))
}

// AIProcessingAllowed reports whether the tenant lets the assistant send its
// cost data to the model, in the caller's transaction.
func AIProcessingAllowed(ctx context.Context, q *dbgen.Queries) (bool, error) {
	p, err := Load(ctx, q)
	if err != nil {
		return false, err
	}
	return p.AIProcessing, nil
}
