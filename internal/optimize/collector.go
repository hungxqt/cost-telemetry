package optimize

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatch"
	cwtypes "github.com/aws/aws-sdk-go-v2/service/cloudwatch/types"
	coh "github.com/aws/aws-sdk-go-v2/service/costoptimizationhub"
	cohtypes "github.com/aws/aws-sdk-go-v2/service/costoptimizationhub/types"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hungxqt/cost-telemetry/internal/db"
	"github.com/hungxqt/cost-telemetry/internal/db/dbgen"
	"github.com/hungxqt/cost-telemetry/internal/events"
	"github.com/hungxqt/cost-telemetry/internal/platform/money"
	"github.com/hungxqt/cost-telemetry/internal/provider"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

// COHAPI is the subset of the Cost Optimization Hub client that is used.
type COHAPI interface {
	ListRecommendations(ctx context.Context, in *coh.ListRecommendationsInput, opts ...func(*coh.Options)) (*coh.ListRecommendationsOutput, error)
}

// CloudWatchAPI is the subset of the CloudWatch client that is used.
type CloudWatchAPI interface {
	GetMetricData(ctx context.Context, in *cloudwatch.GetMetricDataInput, opts ...func(*cloudwatch.Options)) (*cloudwatch.GetMetricDataOutput, error)
}

// OwnerTagSetting is the tenant setting with the tag key that names owners,
// a JSON string such as "owner" or "app".
const OwnerTagSetting = "optimization.owner_tag_key"

// Collector imports recommendations and evidence after each pipeline run.
type Collector struct {
	Pool *pgxpool.Pool
	// COH returns the Cost Optimization Hub client of a data source (its
	// payer or delegated administrator account), or nil to skip it.
	COH func(ctx context.Context, tenant tenancy.ID, src dbgen.CtDataSource) (COHAPI, error)
	// CloudWatch returns a client for one workload account and Region through
	// the source's telemetry role, or nil when the source has none.
	CloudWatch func(ctx context.Context, tenant tenancy.ID, src dbgen.CtDataSource, account, region string) (CloudWatchAPI, error)
	// Recommenders and Metrics serve the Azure and Google Cloud sources.
	Recommenders map[provider.Name]Recommender
	Metrics      map[provider.Name]MetricsReader
	// Policy, when set, is the tenant's data policy: Azure and Google Cloud
	// sources it blocks are not read for recommendations or metrics either.
	Policy interface {
		Allow(ctx context.Context, src provider.Source) error
	}
	Logger *slog.Logger
	// LookbackDays of CloudWatch evidence; default 14.
	LookbackDays int
	// MaxEvidence bounds the findings checked per run, largest savings first;
	// default 200. Evidence is refreshed once a day.
	MaxEvidence int
	Now         func() time.Time
}

// Name implements the pipeline's analyzer.
func (c *Collector) Name() string { return "optimization" }

func (c *Collector) now() time.Time {
	if c.Now != nil {
		return c.Now().UTC()
	}
	return time.Now().UTC()
}

// Analyze implements the pipeline's analyzer. AWS errors are warnings: the
// cost data of the run is already complete.
func (c *Collector) Analyze(ctx context.Context, tenant tenancy.ID, runID string, sources []dbgen.CtDataSource) ([]string, error) {
	var warnings []string
	if c.Policy != nil {
		// The tenant's data policy applies to recommendations and metrics too.
		allowed := sources[:0:0]
		for _, src := range sources {
			if c.Policy.Allow(ctx, provider.Source{Tenant: tenant, Row: src}) == nil {
				allowed = append(allowed, src)
			}
		}
		sources = allowed
	}
	for _, src := range sources {
		if c.COH == nil {
			break
		}
		client, err := c.COH(ctx, tenant, src)
		if err == nil && client != nil {
			var recs []cohtypes.Recommendation
			if recs, err = ListAll(ctx, client); err == nil {
				_, err = c.Import(ctx, tenant, src.SourceID, recs)
			}
		}
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("source %s: cost optimization hub: %v", src.SourceID, err))
		}
	}
	var others []provider.Source
	if len(c.Recommenders) > 0 || len(c.Metrics) > 0 {
		var err error
		if others, err = c.loadOthers(ctx, tenant); err != nil {
			return warnings, err
		}
		others = c.allowed(ctx, others)
		warnings = append(warnings, c.analyzeOthers(ctx, tenant, others)...)
	}
	if c.CloudWatch != nil || len(c.Metrics) > 0 {
		w, err := c.collectEvidence(ctx, tenant, sources, others)
		if err != nil {
			return warnings, fmt.Errorf("optimization evidence: %w", err)
		}
		warnings = append(warnings, w...)
	}
	if c.Logger != nil {
		c.Logger.InfoContext(ctx, "optimization findings refreshed", slog.String("tenant_id", tenant.String()), slog.String("run_id", runID))
	}
	return warnings, nil
}

// ListAll reads every recommendation, including the alternatives for each
// resource, so that deduplication is explicit and traceable here.
func ListAll(ctx context.Context, client COHAPI) ([]cohtypes.Recommendation, error) {
	in := &coh.ListRecommendationsInput{IncludeAllRecommendations: true, MaxResults: aws.Int32(1000)}
	var out []cohtypes.Recommendation
	for page := 0; page < 50; page++ {
		res, err := client.ListRecommendations(ctx, in)
		if err != nil {
			return nil, err
		}
		out = append(out, res.Items...)
		if res.NextToken == nil || *res.NextToken == "" {
			break
		}
		in.NextToken = res.NextToken
	}
	return out, nil
}

// fromDouble converts an IEEE double of the AWS API through its shortest
// round-trip text (ADR-0011).
func fromDouble(text string) money.Decimal {
	v, err := money.Parse(text)
	if err != nil {
		return money.Decimal{}
	}
	return v.Round(10, money.HalfAwayFromZero)
}

func clip(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// ImportResult describes one import.
type ImportResult struct {
	Seen, New int
	Savings   money.Decimal // counted savings after the import
	Currency  string
}

// Import upserts the recommendations of one source, deactivates those it no
// longer returns, recomputes which findings count and resolves owners, in
// one transaction.
func (c *Collector) Import(ctx context.Context, tenant tenancy.ID, sourceID string, recs []cohtypes.Recommendation) (ImportResult, error) {
	var res ImportResult
	seen := []string{}
	err := db.InTenant(ctx, c.Pool, tenant, func(q *dbgen.Queries) error {
		for _, r := range recs {
			id, account := aws.ToString(r.RecommendationId), aws.ToString(r.AccountId)
			resourceID := aws.ToString(r.ResourceId)
			if id == "" || len(account) != 12 {
				continue
			}
			if resourceID == "" {
				resourceID = aws.ToString(r.ResourceArn)
			}
			action, rtype := aws.ToString(r.ActionType), aws.ToString(r.CurrentResourceType)
			tags := map[string]string{}
			for _, tg := range r.Tags {
				if k := aws.ToString(tg.Key); k != "" {
					tags[k] = clip(aws.ToString(tg.Value), 256)
				}
			}
			rawTags, err := json.Marshal(tags)
			if err != nil {
				return err
			}
			currency := aws.ToString(r.CurrencyCode)
			if len(currency) != 3 {
				currency = "USD"
			}
			var pct *money.Decimal
			if r.EstimatedSavingsPercentage != nil {
				p := fromDouble(strconv.FormatFloat(*r.EstimatedSavingsPercentage, 'g', -1, 64)).Round(4, money.HalfEven)
				pct = &p
			}
			savings := fromDouble(strconv.FormatFloat(aws.ToFloat64(r.EstimatedMonthlySavings), 'g', -1, 64))
			if savings.Sign() < 0 {
				savings = money.Decimal{}
			}
			row, err := q.UpsertFinding(ctx, dbgen.UpsertFindingParams{
				Source: "aws_coh", Provider: "aws", SourceID: sourceID, RecommendationID: clip(id, 512),
				ResourceKey: clip(account+"/"+aws.ToString(r.Region)+"/"+resourceID, 1100),
				Category:    CategoryOf(action, rtype), AccountID: account, Region: clip(aws.ToString(r.Region), 32),
				ResourceID: clip(resourceID, 512), ResourceArn: clip(aws.ToString(r.ResourceArn), 1024), ResourceType: clip(rtype, 100),
				ActionType: clip(action, 64), CurrentSummary: clip(aws.ToString(r.CurrentResourceSummary), 1000),
				RecommendedSummary:      clip(aws.ToString(r.RecommendedResourceSummary), 1000),
				RecommendedResourceType: clip(aws.ToString(r.RecommendedResourceType), 100), Currency: currency,
				MonthlyCost:    fromDouble(strconv.FormatFloat(aws.ToFloat64(r.EstimatedMonthlyCost), 'g', -1, 64)),
				MonthlySavings: savings, SavingsPercent: pct, ImplementationEffort: clip(aws.ToString(r.ImplementationEffort), 32),
				RestartNeeded: aws.ToBool(r.RestartNeeded), RollbackPossible: aws.ToBool(r.RollbackPossible),
				LookbackDays: r.RecommendationLookbackPeriodInDays, Tags: rawTags, Origin: clip(string(r.Source), 64),
				SourceRefreshedAt: r.LastRefreshTimestamp,
			})
			if err != nil {
				return fmt.Errorf("upsert recommendation %s: %w", id, err)
			}
			res.Seen++
			seen = append(seen, clip(id, 512))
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
		if _, err := q.ReopenExpiredExceptions(ctx); err != nil {
			return err
		}
		rows, err := q.SummarizeFindings(ctx)
		if err != nil {
			return err
		}
		for _, s := range rows {
			if s.Category == CategoryResource && s.Status != "rejected" && s.Status != "resolved" {
				res.Savings, res.Currency = res.Savings.Add(s.MonthlySavings), s.Currency
			}
		}
		if res.New == 0 {
			return nil
		}
		_, err = events.Emit(ctx, q, events.Event{Type: events.FindingsRefreshed, SubjectType: "data_source", SubjectID: sourceID,
			Payload: map[string]any{"source_id": sourceID, "new_findings": res.New, "findings": res.Seen,
				"monthly_savings": res.Savings.Round(2, money.HalfEven), "currency": res.Currency}})
		return err
	})
	return res, err
}

// recount marks, per resource, the active finding with the largest saving.
func recount(ctx context.Context, q *dbgen.Queries) error {
	rows, err := q.ListActiveFindingsForDedupe(ctx)
	if err != nil {
		return err
	}
	cands := make([]Candidate, 0, len(rows))
	for _, r := range rows {
		cands = append(cands, Candidate{ID: r.FindingID, ResourceKey: r.ResourceKey, RecommendationID: r.RecommendationID, Savings: r.MonthlySavings})
	}
	counted := Counted(cands)
	var yes, no []string
	for _, c := range cands {
		if counted[c.ID] {
			yes = append(yes, c.ID)
		} else {
			no = append(no, c.ID)
		}
	}
	if err := q.SetFindingCounted(ctx, dbgen.SetFindingCountedParams{Counted: true, FindingIds: append([]string{}, yes...)}); err != nil {
		return err
	}
	return q.SetFindingCounted(ctx, dbgen.SetFindingCountedParams{Counted: false, FindingIds: append([]string{}, no...)})
}

func resolveOwners(ctx context.Context, q *dbgen.Queries) error {
	key := ""
	s, err := q.GetTenantSetting(ctx, OwnerTagSetting)
	switch {
	case err == nil:
		if err := json.Unmarshal(s.Value, &key); err != nil {
			return fmt.Errorf("setting %s must be a JSON string: %w", OwnerTagSetting, err)
		}
	case !db.IsNotFound(err):
		return err
	}
	_, err = q.ResolveFindingOwners(ctx, key)
	return err
}

// Evidence is what a finding's verification is based on.
type Evidence struct {
	Source        string        `json:"source"`
	AccountID     string        `json:"account_id"`
	Region        string        `json:"region"`
	PeriodSeconds int32         `json:"period_seconds"`
	Start         time.Time     `json:"start"`
	End           time.Time     `json:"end"`
	Metrics       []MetricProof `json:"metrics"`
	Error         string        `json:"error,omitempty"`
}

// MetricProof is one CloudWatch query and its statistics.
type MetricProof struct {
	Query
	Points int           `json:"points"`
	Avg    money.Decimal `json:"avg"`
	Max    money.Decimal `json:"max"`
	Sum    money.Decimal `json:"sum"`
}

// CollectEvidence reads CloudWatch for the counted resource findings with the
// largest savings whose evidence is older than a day.
func (c *Collector) CollectEvidence(ctx context.Context, tenant tenancy.ID, sources []dbgen.CtDataSource) ([]string, error) {
	return c.collectEvidence(ctx, tenant, sources, nil)
}

func (c *Collector) collectEvidence(ctx context.Context, tenant tenancy.ID, sources []dbgen.CtDataSource, others []provider.Source) ([]string, error) {
	otherByID := map[string]provider.Source{}
	for _, s := range others {
		otherByID[s.Row.SourceID] = s
	}
	limit := c.MaxEvidence
	if limit <= 0 {
		limit = 200
	}
	lookback := c.LookbackDays
	if lookback <= 0 {
		lookback = 14
	}
	byID := map[string]dbgen.CtDataSource{}
	for _, s := range sources {
		byID[s.SourceID] = s
	}
	var findings []dbgen.CtFinding
	if err := db.InTenant(ctx, c.Pool, tenant, func(q *dbgen.Queries) error {
		var err error
		fresh := c.now().Add(-24 * time.Hour)
		findings, err = q.ListFindingsNeedingEvidence(ctx, dbgen.ListFindingsNeedingEvidenceParams{
			FreshAfter: &fresh, MaxRows: int32(min(limit, 1000))}) //nolint:gosec // at most 1000
		return err
	}); err != nil {
		return nil, err
	}
	end := c.now().Truncate(24 * time.Hour)
	start := end.AddDate(0, 0, -lookback)
	clients := map[string]CloudWatchAPI{}
	failed := map[string]bool{}
	var warnings []string
	for _, f := range findings {
		src, ok := byID[f.SourceID]
		if !ok {
			continue
		}
		if f.Provider != string(provider.AWS) {
			w, err := c.otherEvidence(ctx, tenant, otherByID, f, start, end)
			if err != nil {
				return warnings, err
			}
			warnings = append(warnings, w...)
			continue
		}
		if c.CloudWatch == nil {
			continue
		}
		queries := Queries(f.ResourceType, f.ResourceID, f.ResourceArn)
		ev := Evidence{Source: "cloudwatch", AccountID: f.AccountID, Region: f.Region, PeriodSeconds: 86400, Start: start, End: end,
			Metrics: []MetricProof{}}
		class := Unknown
		if len(queries) > 0 {
			key := f.SourceID + "/" + f.AccountID + "/" + f.Region
			client, known := clients[key]
			if !known && !failed[key] {
				var err error
				client, err = c.CloudWatch(ctx, tenant, src, f.AccountID, f.Region)
				if err != nil {
					warnings = append(warnings, fmt.Sprintf("account %s %s: telemetry role: %v", f.AccountID, f.Region, err))
					failed[key] = true
				}
				clients[key] = client
			}
			switch {
			case client == nil && failed[key]:
				ev.Error = "telemetry role not reachable"
			case client == nil:
				ev.Error = "no telemetry role configured for the source"
			default:
				stats, proofs, err := fetch(ctx, client, queries, start, end)
				if err != nil {
					ev.Error = clip(err.Error(), 500)
					warnings = append(warnings, fmt.Sprintf("account %s %s: cloudwatch: %v", f.AccountID, f.Region, err))
				} else {
					ev.Metrics = proofs
					class = Classify(f.ResourceType, stats)
				}
			}
		}
		raw, err := json.Marshal(ev)
		if err != nil {
			return warnings, err
		}
		if err := db.InTenant(ctx, c.Pool, tenant, func(q *dbgen.Queries) error {
			return q.SetFindingEvidence(ctx, dbgen.SetFindingEvidenceParams{FindingID: f.FindingID, Classification: class,
				Verification: Verify(f.ActionType, class), Evidence: raw})
		}); err != nil {
			return warnings, err
		}
	}
	return warnings, nil
}

// fetch runs the queries of one resource with daily periods.
func fetch(ctx context.Context, client CloudWatchAPI, queries []Query, start, end time.Time) (map[string]Stats, []MetricProof, error) {
	in := &cloudwatch.GetMetricDataInput{StartTime: aws.Time(start), EndTime: aws.Time(end)}
	for i, q := range queries {
		var dims []cwtypes.Dimension
		for _, k := range sortedKeys(q.Dimensions) {
			dims = append(dims, cwtypes.Dimension{Name: aws.String(k), Value: aws.String(q.Dimensions[k])})
		}
		in.MetricDataQueries = append(in.MetricDataQueries, cwtypes.MetricDataQuery{
			Id: aws.String("m" + strconv.Itoa(i)), ReturnData: aws.Bool(true),
			MetricStat: &cwtypes.MetricStat{Period: aws.Int32(86400), Stat: aws.String(q.Stat),
				Metric: &cwtypes.Metric{Namespace: aws.String(q.Namespace), MetricName: aws.String(q.Metric), Dimensions: dims}},
		})
	}
	values := map[string][]money.Decimal{}
	for page := 0; page < 10; page++ {
		out, err := client.GetMetricData(ctx, in)
		if err != nil {
			return nil, nil, err
		}
		for _, r := range out.MetricDataResults {
			id := aws.ToString(r.Id)
			for _, v := range r.Values {
				values[id] = append(values[id], fromDouble(strconv.FormatFloat(v, 'g', -1, 64)))
			}
		}
		if out.NextToken == nil || *out.NextToken == "" {
			break
		}
		in.NextToken = out.NextToken
	}
	stats := map[string]Stats{}
	proofs := make([]MetricProof, 0, len(queries))
	for i, q := range queries {
		s := Summarize(values["m"+strconv.Itoa(i)])
		stats[q.Key()] = s
		proofs = append(proofs, MetricProof{Query: q, Points: s.Points, Avg: s.Avg, Max: s.Max, Sum: s.Sum})
	}
	return stats, proofs, nil
}

// TelemetryRoleARN is the read-only role of a workload account.
func TelemetryRoleARN(partition, account, roleName string) string {
	if partition == "" {
		partition = "aws"
	}
	return "arn:" + partition + ":iam::" + account + ":role/" + strings.TrimPrefix(roleName, "/")
}
