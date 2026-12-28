package optimize

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sort"
	"time"

	"github.com/hungxqt/cost-telemetry/internal/db"
	"github.com/hungxqt/cost-telemetry/internal/db/dbgen"
	"github.com/hungxqt/cost-telemetry/internal/events"
	"github.com/hungxqt/cost-telemetry/internal/platform/money"
	"github.com/hungxqt/cost-telemetry/internal/provider"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

// Recommendation is a provider-neutral optimization recommendation of Azure
// Advisor or Google Cloud Recommender. Amounts are exact decimals in the
// recommendation's currency; MonthlySavings is never negative.
type Recommendation struct {
	ID                      string
	AccountID               string // subscription or project
	Region                  string
	ResourceID              string // full provider resource ID
	ResourceType            string // for example Microsoft.Compute/virtualMachines
	ActionType              string // Rightsize, Stop, Delete, PurchaseReservedInstances...
	CurrentSummary          string
	RecommendedSummary      string
	RecommendedResourceType string
	Currency                string
	MonthlyCost             money.Decimal
	MonthlySavings          money.Decimal
	ImplementationEffort    string
	RestartNeeded           bool
	RollbackPossible        bool
	Tags                    map[string]string
	Origin                  string
	RefreshedAt             *time.Time
}

// Recommender lists the cost recommendations of a source's sub accounts.
type Recommender interface {
	// FindingSource is the findings.source value: azure_advisor or gcp_recommender.
	FindingSource() string
	Recommendations(ctx context.Context, src provider.Source, accounts []string) ([]Recommendation, error)
}

// MetricsReader reads the daily utilization of a finding's resource from the
// provider's monitoring service. Keys of the statistics are those of Classify.
type MetricsReader interface {
	EvidenceSource() string // azure_monitor or cloud_monitoring
	Daily(ctx context.Context, src provider.Source, f dbgen.CtFinding, start, end time.Time) (map[string]Stats, []MetricProof, error)
}

// subAccounts returns the sub accounts the source published in the last
// billing periods, the scope of its recommendations.
func subAccounts(ctx context.Context, q *dbgen.Queries, sourceID string, from time.Time) ([]string, error) {
	cells, err := q.ListSourceCoverage(ctx, dbgen.ListSourceCoverageParams{SourceID: sourceID, FromPeriod: from})
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var out []string
	for _, c := range cells {
		if c.SubAccountID != "" && !seen[c.SubAccountID] {
			seen[c.SubAccountID] = true
			out = append(out, c.SubAccountID)
		}
	}
	sort.Strings(out)
	return out, nil
}

// analyzeOthers imports the recommendations of the Azure and GCP sources.
// allowed keeps the sources that the tenant's data policy lets the cell read.
func (c *Collector) allowed(ctx context.Context, srcs []provider.Source) []provider.Source {
	if c.Policy == nil {
		return srcs
	}
	out := srcs[:0:0]
	for _, s := range srcs {
		if err := c.Policy.Allow(ctx, s); err == nil {
			out = append(out, s)
		} else if c.Logger != nil {
			c.Logger.InfoContext(ctx, "source skipped by the data policy", slog.String("source_id", s.Row.SourceID), slog.String("reason", err.Error()))
		}
	}
	return out
}

func (c *Collector) analyzeOthers(ctx context.Context, tenant tenancy.ID, srcs []provider.Source) []string {
	var warnings []string
	for _, src := range srcs {
		r, ok := c.Recommenders[src.Provider()]
		if !ok || r == nil {
			continue
		}
		var accounts []string
		if err := db.InTenant(ctx, c.Pool, tenant, func(q *dbgen.Queries) error {
			var err error
			accounts, err = subAccounts(ctx, q, src.Row.SourceID, c.now().AddDate(0, -2, 0))
			return err
		}); err != nil {
			warnings = append(warnings, fmt.Sprintf("source %s: %v", src.Row.SourceID, err))
			continue
		}
		if len(accounts) == 0 {
			continue
		}
		recs, err := r.Recommendations(ctx, src, accounts)
		if err == nil {
			_, err = c.ImportRecommendations(ctx, tenant, src.Row.SourceID, string(src.Provider()), r.FindingSource(), recs)
		}
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("source %s: %s recommendations: %v", src.Row.SourceID, src.Provider(), err))
		}
	}
	return warnings
}

// ImportRecommendations upserts the recommendations of one Azure or GCP
// source like Import does for AWS: deactivates those it no longer returns,
// recomputes which findings count and resolves owners, in one transaction.
func (c *Collector) ImportRecommendations(ctx context.Context, tenant tenancy.ID, sourceID, providerName, source string, recs []Recommendation) (ImportResult, error) {
	var res ImportResult
	seen := []string{}
	err := db.InTenant(ctx, c.Pool, tenant, func(q *dbgen.Queries) error {
		for _, r := range recs {
			if r.ID == "" || r.AccountID == "" || len(r.Currency) != 3 {
				continue
			}
			tags := map[string]string{}
			for k, v := range r.Tags {
				if k != "" {
					tags[clip(k, 128)] = clip(v, 256)
				}
			}
			rawTags, err := json.Marshal(tags)
			if err != nil {
				return err
			}
			savings := r.MonthlySavings
			if savings.Sign() < 0 {
				savings = money.Decimal{}
			}
			var pct *money.Decimal
			if r.MonthlyCost.Sign() > 0 {
				p, err := savings.Mul(money.FromInt(100)).Div(r.MonthlyCost, 4, money.HalfEven)
				if err == nil {
					pct = &p
				}
			}
			id := clip(r.ID, 512)
			row, err := q.UpsertFinding(ctx, dbgen.UpsertFindingParams{
				Source: source, Provider: providerName, SourceID: sourceID, RecommendationID: id,
				ResourceKey: clip(r.AccountID+"/"+r.Region+"/"+r.ResourceID, 1100),
				Category:    CategoryOf(r.ActionType, r.ResourceType), AccountID: clip(r.AccountID, 256), Region: clip(r.Region, 64),
				ResourceID: clip(r.ResourceID, 512), ResourceArn: clip(r.ResourceID, 1024), ResourceType: clip(r.ResourceType, 100),
				ActionType: clip(r.ActionType, 64), CurrentSummary: clip(r.CurrentSummary, 1000),
				RecommendedSummary: clip(r.RecommendedSummary, 1000), RecommendedResourceType: clip(r.RecommendedResourceType, 100),
				Currency: r.Currency, MonthlyCost: r.MonthlyCost, MonthlySavings: savings, SavingsPercent: pct,
				ImplementationEffort: clip(r.ImplementationEffort, 32), RestartNeeded: r.RestartNeeded, RollbackPossible: r.RollbackPossible,
				Tags: rawTags, Origin: clip(r.Origin, 64), SourceRefreshedAt: r.RefreshedAt,
			})
			if err != nil {
				return fmt.Errorf("upsert recommendation %s: %w", id, err)
			}
			res.Seen++
			seen = append(seen, id)
			if row.Inserted {
				res.New++
			}
		}
		if _, err := q.DeactivateMissingFindings(ctx, dbgen.DeactivateMissingFindingsParams{SourceID: sourceID, Seen: seen}); err != nil {
			return err
		}
		if err := recount(ctx, q); err != nil {
			return err
		}
		if err := resolveOwners(ctx, q); err != nil {
			return err
		}
		if res.New == 0 {
			return nil
		}
		// The event reports the source's own savings, per currency: savings
		// in different currencies are never added.
		// A resource with several recommendations counts its largest only.
		best := map[string]Recommendation{}
		for _, r := range recs {
			k := r.Currency + "|" + r.AccountID + "/" + r.Region + "/" + r.ResourceID
			if b, ok := best[k]; !ok || r.MonthlySavings.Cmp(b.MonthlySavings) > 0 {
				best[k] = r
			}
		}
		bySaving := map[string]money.Decimal{}
		for _, r := range best {
			if r.MonthlySavings.Sign() > 0 {
				bySaving[r.Currency] = bySaving[r.Currency].Add(r.MonthlySavings)
			}
		}
		for cur, amt := range bySaving {
			if _, err := events.Emit(ctx, q, events.Event{Type: events.FindingsRefreshed, SubjectType: "data_source", SubjectID: sourceID,
				Payload: map[string]any{"source_id": sourceID, "provider": providerName, "new_findings": res.New, "findings": res.Seen,
					"monthly_savings": amt.Round(2, money.HalfEven), "currency": cur}}); err != nil {
				return err
			}
		}
		return nil
	})
	return res, err
}

// loadOthers returns the enabled Azure and GCP sources with their configuration.
func (c *Collector) loadOthers(ctx context.Context, tenant tenancy.ID) ([]provider.Source, error) {
	var out []provider.Source
	err := db.InTenant(ctx, c.Pool, tenant, func(q *dbgen.Queries) error {
		all, err := provider.LoadSources(ctx, q, tenant)
		for _, s := range all {
			if s.Provider() != provider.AWS && !s.Local() {
				out = append(out, s)
			}
		}
		return err
	})
	return out, err
}

// otherEvidence reads the utilization of an Azure or GCP finding.
func (c *Collector) otherEvidence(ctx context.Context, tenant tenancy.ID, srcs map[string]provider.Source, f dbgen.CtFinding, start, end time.Time) ([]string, error) {
	src, ok := srcs[f.SourceID]
	reader := c.Metrics[provider.Name(f.Provider)]
	if !ok || reader == nil {
		return nil, nil
	}
	ev := Evidence{Source: reader.EvidenceSource(), AccountID: f.AccountID, Region: f.Region, PeriodSeconds: 86400, Start: start, End: end,
		Metrics: []MetricProof{}}
	class := Unknown
	var warnings []string
	stats, proofs, err := reader.Daily(ctx, src, f, start, end)
	switch {
	case err != nil:
		ev.Error = clip(err.Error(), 500)
		warnings = append(warnings, fmt.Sprintf("%s %s: %s: %v", f.Provider, f.AccountID, reader.EvidenceSource(), err))
	case stats == nil:
		ev.Error = "no utilization rule for this resource type"
	default:
		ev.Metrics = proofs
		class = Classify(f.ResourceType, stats)
	}
	raw, err := json.Marshal(ev)
	if err != nil {
		return warnings, err
	}
	return warnings, db.InTenant(ctx, c.Pool, tenant, func(q *dbgen.Queries) error {
		return q.SetFindingEvidence(ctx, dbgen.SetFindingEvidenceParams{FindingID: f.FindingID, Classification: class,
			Verification: Verify(f.ActionType, class), Evidence: raw})
	})
}
