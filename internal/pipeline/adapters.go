package pipeline

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/hungxqt/cost-telemetry/internal/cost"
	"github.com/hungxqt/cost-telemetry/internal/db"
	"github.com/hungxqt/cost-telemetry/internal/db/dbgen"
	"github.com/hungxqt/cost-telemetry/internal/provider"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

// Adapter is the implementation of one data provider used by the pipeline.
type Adapter interface {
	// Collector opens the export of a source.
	Collector(ctx context.Context, src provider.Source) (provider.Collector, error)
	// Reference returns the reconciliation reference of a source, or nil
	// when the source has none.
	Reference(ctx context.Context, src provider.Source) (cost.Reference, error)
}

// Policy decides whether a source may be read: data residency and the
// cross-cloud transfer policy of the tenant (internal/governance). It runs
// before any data leaves the provider.
type Policy interface {
	Allow(ctx context.Context, src provider.Source) error
}

// references names the reconciliation reference of each kind, for outcomes
// recorded without a reference (unsupported, not configured).
var references = map[provider.Kind]string{
	provider.KindAWSCUR2:    "cost_explorer",
	provider.KindAzureFOCUS: "azure_cost_query",
	provider.KindGCPFOCUS:   "gcp_standard_export",
}

// loadSources returns the enabled sources of a tenant with their provider
// configuration. A source whose configuration row is missing is returned
// with a nil configuration; its adapter reports it as not configured.
func loadSources(ctx context.Context, q *dbgen.Queries, tenant tenancy.ID) ([]provider.Source, error) {
	rows, err := q.ListEnabledDataSources(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]provider.Source, 0, len(rows))
	for _, r := range rows {
		src := provider.Source{Tenant: tenant, Row: r}
		switch provider.Kind(r.Kind) {
		case provider.KindAzureFOCUS:
			cfg, err := q.GetDataSourceAzure(ctx, r.SourceID)
			if err != nil && !db.IsNotFound(err) {
				return nil, err
			}
			if err == nil {
				src.Azure = &cfg
			}
		case provider.KindGCPFOCUS:
			cfg, err := q.GetDataSourceGCP(ctx, r.SourceID)
			if err != nil && !db.IsNotFound(err) {
				return nil, err
			}
			if err == nil {
				src.GCP = &cfg
			}
		}
		out = append(out, src)
	}
	return out, nil
}

// LoadSource returns one source of a tenant with its configuration.
func LoadSource(ctx context.Context, q *dbgen.Queries, tenant tenancy.ID, sourceID string) (provider.Source, error) {
	r, err := q.GetDataSource(ctx, sourceID)
	if err != nil {
		return provider.Source{}, err
	}
	src := provider.Source{Tenant: tenant, Row: r}
	switch provider.Kind(r.Kind) {
	case provider.KindAzureFOCUS:
		cfg, err := q.GetDataSourceAzure(ctx, sourceID)
		if err == nil {
			src.Azure = &cfg
		} else if !db.IsNotFound(err) {
			return provider.Source{}, err
		}
	case provider.KindGCPFOCUS:
		cfg, err := q.GetDataSourceGCP(ctx, sourceID)
		if err == nil {
			src.GCP = &cfg
		} else if !db.IsNotFound(err) {
			return provider.Source{}, err
		}
	}
	return src, nil
}

func (p *Pipeline) adapter(src provider.Source) (Adapter, error) {
	a, ok := p.Adapters[src.Kind()]
	if !ok || a == nil {
		return nil, provider.Errorf(provider.StatusUnsupported, "no_adapter", "this cell has no adapter for %s sources", src.Kind())
	}
	return a, nil
}

// Check tests the connection of a source with its adapter's Checker, or by
// listing its deliveries when the adapter has none. Nothing is copied.
func (p *Pipeline) Check(ctx context.Context, tenant tenancy.ID, sourceID string) (provider.CheckResult, error) {
	var src provider.Source
	if err := db.InTenant(ctx, p.Pool, tenant, func(q *dbgen.Queries) error {
		var err error
		src, err = LoadSource(ctx, q, tenant, sourceID)
		return err
	}); err != nil {
		return provider.CheckResult{}, err
	}
	var res provider.CheckResult
	step := func(name string, err error, ok string) bool {
		s, _ := provider.StatusOf(err)
		detail := ok
		if err != nil {
			detail = err.Error()
		}
		res.Steps = append(res.Steps, provider.CheckStep{Name: name, Status: s, Detail: detail})
		return err == nil
	}
	if p.Policy != nil && !step("policy", p.Policy.Allow(ctx, src), "the tenant's data policy allows this source") {
		return res, nil
	}
	a, err := p.adapter(src)
	if !step("adapter", err, string(src.Kind())) {
		return res, nil
	}
	coll, err := a.Collector(ctx, src)
	if !step("open", err, "authenticated and opened the export") {
		return res, nil
	}
	if c, ok := coll.(provider.Checker); ok {
		r, err := c.Check(ctx)
		res.Steps = append(res.Steps, r.Steps...)
		if err != nil {
			step("check", err, "")
		}
		return res, nil
	}
	ds, err := coll.Deliveries(ctx, p.lookbackStart())
	if !step("list", err, fmt.Sprintf("%d billing periods with a complete delivery", len(ds))) {
		return res, nil
	}
	return res, nil
}

// failure is why a source or a billing period could not be processed.
type failure struct {
	Step    string `json:"step"`
	Status  string `json:"status"`
	Code    string `json:"code,omitempty"`
	Message string `json:"message"`
	At      string `json:"at"`
}

func newFailure(step string, err error, now time.Time) *failure {
	s, code := provider.StatusOf(err)
	msg := err.Error()
	if len(msg) > 1000 {
		msg = msg[:1000]
	}
	return &failure{Step: step, Status: string(s), Code: code, Message: msg, At: now.Format(time.RFC3339)}
}

// CheckAndRecord tests a source and records a failed test in its health,
// so that the UI shows which step failed. The steps are logged.
func (p *Pipeline) CheckAndRecord(ctx context.Context, tenant tenancy.ID, runID, sourceID string) (provider.CheckResult, error) {
	res, err := p.Check(ctx, tenant, sourceID)
	if err != nil {
		return res, err
	}
	for _, s := range res.Steps {
		p.log(tenant, runID).InfoContext(ctx, "source check step", slog.String("source_id", sourceID),
			slog.String("step", s.Name), slog.String("status", string(s.Status)), slog.String("detail", s.Detail))
	}
	err = db.InTenant(ctx, p.Pool, tenant, func(q *dbgen.Queries) error {
		if res.OK() {
			return q.UpsertSourceHealth(ctx, dbgen.UpsertSourceHealthParams{SourceID: sourceID, Status: string(provider.StatusOK),
				ReasonCode: "check_passed", Message: "connection test passed", RunID: &runID, Success: true})
		}
		for _, s := range res.Steps {
			if s.Status == provider.StatusOK {
				continue
			}
			msg := s.Name + ": " + s.Detail
			if len(msg) > 2000 {
				msg = msg[:2000]
			}
			status := string(s.Status)
			switch s.Status {
			case provider.StatusStale, provider.StatusUnsupported:
				status = string(provider.StatusFailed)
			}
			return q.UpsertSourceHealth(ctx, dbgen.UpsertSourceHealthParams{SourceID: sourceID, Status: status,
				ReasonCode: "check_" + s.Name, Message: msg, RunID: &runID, Success: false})
		}
		return nil
	})
	return res, err
}
