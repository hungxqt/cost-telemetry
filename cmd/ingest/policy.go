package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hungxqt/cost-telemetry/internal/audit"
	"github.com/hungxqt/cost-telemetry/internal/governance"
	"github.com/hungxqt/cost-telemetry/internal/provider"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

func policyActor() governance.Actor {
	a := operator()
	return governance.Actor{Type: audit.ActorOperator, ID: a.ID}
}

func splitList(s string) []string {
	out := []string{}
	for _, v := range strings.Split(s, ",") {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

// policyCmd shows or changes a tenant's data policy:
//
//	ingest policy get -tenant T
//	ingest policy set -tenant T -providers aws,azure [-locations westeurope,eu]
//	                  [-regions eu-west-1] [-raw-days 400] [-aggregate-months 37] [-ai=false] -reason TEXT
//
// set starts from the current policy: flags that are not given keep their
// value.
func policyCmd(ctx context.Context, pool *pgxpool.Pool, args []string, out io.Writer) error {
	if len(args) == 0 || (args[0] != "get" && args[0] != "set") {
		return errors.New("usage: ingest policy get|set -tenant T [flags]")
	}
	fs := flag.NewFlagSet("policy "+args[0], flag.ContinueOnError)
	tenantFlag := fs.String("tenant", "", "tenant ID")
	providers := fs.String("providers", "", "data providers whose cost data may be copied into the cell, for example aws,azure,gcp")
	locations := fs.String("locations", "", "allowed source data locations (\"-\" for any)")
	regions := fs.String("regions", "", "AWS regions where the cell may process the data (\"-\" for any)")
	rawDays := fs.Int("raw-days", 0, "days to keep raw export files")
	aggMonths := fs.Int("aggregate-months", 0, "months to keep aggregates")
	ai := fs.String("ai", "", "true or false: may the assistant send cost data to the model")
	reason := fs.String("reason", "", "why the policy changes (audited)")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	tenant, err := tenancy.ParseID(*tenantFlag)
	if err != nil {
		return err
	}
	svc := &governance.Service{Pool: pool}
	st, err := svc.Get(ctx, tenant)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	if args[0] == "get" {
		return enc.Encode(st)
	}
	p := st.Policy
	in := governance.Input{AllowedProviders: p.AllowedProviders, SourceLocations: p.SourceLocations,
		ProcessingRegions: p.ProcessingRegions, RawRetentionDays: p.RawRetentionDays,
		AggregateRetentionMonths: p.AggregateRetentionMonths, AIProcessing: p.AIProcessing, ExpectedVersion: p.Version,
		Reason: *reason}
	if *providers != "" {
		in.AllowedProviders = splitList(*providers)
	}
	switch *locations {
	case "":
	case "-":
		in.SourceLocations = []string{}
	default:
		in.SourceLocations = splitList(*locations)
	}
	switch *regions {
	case "":
	case "-":
		in.ProcessingRegions = []string{}
	default:
		in.ProcessingRegions = splitList(*regions)
	}
	if *rawDays != 0 {
		in.RawRetentionDays = *rawDays
	}
	if *aggMonths != 0 {
		in.AggregateRetentionMonths = *aggMonths
	}
	switch *ai {
	case "":
	case "true":
		in.AIProcessing = true
	case "false":
		in.AIProcessing = false
	default:
		return errors.New("-ai must be true or false")
	}
	np, err := svc.Set(ctx, tenant, policyActor(), in)
	if err != nil {
		return err
	}
	return enc.Encode(np)
}

// allowDemoProviders lets a local demo tenant read its synthetic Azure and
// Google Cloud sources.
func allowDemoProviders(ctx context.Context, pool *pgxpool.Pool, tenant tenancy.ID, out io.Writer) error {
	svc := &governance.Service{Pool: pool}
	st, err := svc.Get(ctx, tenant)
	if err != nil {
		return err
	}
	p := st.Policy
	if p.Allows(provider.AWS) && p.Allows(provider.Azure) && p.Allows(provider.GCP) {
		return nil
	}
	_, err = svc.Set(ctx, tenant, policyActor(), governance.Input{AllowedProviders: []string{"aws", "azure", "gcp"},
		SourceLocations: p.SourceLocations, ProcessingRegions: p.ProcessingRegions, RawRetentionDays: p.RawRetentionDays,
		AggregateRetentionMonths: p.AggregateRetentionMonths, AIProcessing: p.AIProcessing, ExpectedVersion: p.Version,
		Reason: "local demo with synthetic Azure and Google Cloud data"})
	if err != nil {
		return fmt.Errorf("allow the demo providers: %w", err)
	}
	_, err = fmt.Fprintln(out, "data policy: Azure and Google Cloud cost data allowed for this tenant")
	return err
}
