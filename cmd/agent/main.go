// Command agent runs the AI assistant (ADR-0006).
//
//	agent                                  answer queued questions (assistant.answer jobs)
//	agent eval -tenant T [-cases FILE] [-min-pass 90]
//	                                       run the evaluation set against the real model
//
// It validates the Bedrock data residency policy first and exits cleanly when
// AI is disabled. Core FinOps features never depend on this process.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"time"

	awsconfig "github.com/aws/aws-sdk-go-v2/config"

	"github.com/hungxqt/cost-telemetry/internal/anomaly"
	"github.com/hungxqt/cost-telemetry/internal/assistant"
	"github.com/hungxqt/cost-telemetry/internal/budget"
	"github.com/hungxqt/cost-telemetry/internal/cost"
	"github.com/hungxqt/cost-telemetry/internal/db"
	"github.com/hungxqt/cost-telemetry/internal/jobs"
	"github.com/hungxqt/cost-telemetry/internal/optimize"
	"github.com/hungxqt/cost-telemetry/internal/platform/app"
	"github.com/hungxqt/cost-telemetry/internal/platform/config"
	"github.com/hungxqt/cost-telemetry/internal/platform/money"
	"github.com/hungxqt/cost-telemetry/internal/rbac"
	"github.com/hungxqt/cost-telemetry/internal/sources"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

func main() {
	if err := run(context.Background(), os.Args[1:], os.LookupEnv, os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "agent: %v\n", err)
		os.Exit(1)
	}
}

// Prices reads the configured token prices.
func prices(cfg config.AI) (assistant.Prices, error) {
	var p assistant.Prices
	if cfg.PriceInputPerMTok == "" || cfg.PriceOutputPerMTok == "" {
		return p, nil
	}
	in, err := money.Parse(cfg.PriceInputPerMTok)
	if err != nil {
		return p, err
	}
	out, err := money.Parse(cfg.PriceOutputPerMTok)
	if err != nil {
		return p, err
	}
	return assistant.Prices{InputPerMTok: &in, OutputPerMTok: &out}, nil
}

func run(ctx context.Context, args []string, lookup config.LookupFunc, logOut io.Writer) error {
	ctx, stop := app.SignalContext(ctx)
	defer stop()

	rt, err := app.Start(ctx, "agent", lookup, logOut)
	if err != nil {
		return err
	}
	defer rt.Close(ctx)

	aiCfg, err := config.LoadAI(lookup)
	if err != nil {
		return fmt.Errorf("load AI configuration: %w", err)
	}
	policy, err := assistant.NewPolicy(rt.Base.Environment, aiCfg)
	if err != nil {
		return fmt.Errorf("invalid AI policy: %w", err)
	}
	if !policy.Enabled {
		rt.Logger.InfoContext(ctx, "AI assistant disabled by configuration; exiting")
		return nil
	}
	pr, err := prices(aiCfg)
	if err != nil {
		return err
	}
	dbCfg, err := config.LoadDatabase(lookup, "CT_DATABASE")
	if err != nil {
		return fmt.Errorf("load database configuration: %w", err)
	}
	wcfg, err := config.LoadWorker(lookup)
	if err != nil {
		return fmt.Errorf("load worker configuration: %w", err)
	}
	pool, err := db.Open(ctx, dbCfg, "ct-agent")
	if err != nil {
		return err
	}
	defer pool.Close()
	awsCfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(policy.Region))
	if err != nil {
		return fmt.Errorf("load AWS configuration: %w", err)
	}
	agent := &assistant.Agent{
		Model: assistant.NewBedrock(awsCfg, policy), Policy: policy, MaxRounds: aiCfg.MaxToolRounds,
		Timeout: 90 * time.Second, Logger: rt.Logger,
		Tools: assistant.NewToolbox(assistant.Services{Cost: &cost.Service{Pool: pool, Cache: cost.NewCache(256)}, Anomalies: &anomaly.Service{Pool: pool},
			Sources: &sources.Service{Pool: pool},
			Budgets: &budget.Service{Pool: pool}, Findings: &optimize.Service{Pool: pool}}),
	}
	rt.Logger.InfoContext(ctx, "agent started",
		slog.String("region", policy.Region), slog.String("model_id", policy.ModelID),
		slog.String("model_routing", string(policy.ModelRouting)), slog.Bool("guardrail_configured", policy.GuardrailID != ""),
		slog.Bool("cross_region_approved", policy.CrossRegionApprovalRef != ""), slog.String("prompt_version", assistant.PromptVersion))

	if len(args) > 0 && args[0] == "eval" {
		return eval(ctx, rt, agent, args[1:])
	}
	if len(args) > 0 {
		return fmt.Errorf("unknown command %q (use eval, or no command to answer questions)", args[0])
	}
	worker := &assistant.Worker{Pool: pool, Agent: agent, Prices: pr, Logger: rt.Logger}
	host, _ := os.Hostname()
	r := &jobs.Runner{Pool: pool, Logger: rt.Logger, Owner: "agent-" + host, Concurrency: min(wcfg.Concurrency, 4),
		PollInterval: wcfg.PollInterval, LeaseDuration: 3 * time.Minute, JobTimeout: 2 * time.Minute, ShutdownGrace: wcfg.ShutdownGrace,
		Handlers: map[string]jobs.Handler{assistant.AnswerKind: worker.Handle}}
	return r.Run(ctx)
}

// eval runs the evaluation set as a FinOps analyst of tenant, against the
// configured model. It costs model tokens; it is not part of CI.
func eval(ctx context.Context, rt *app.Runtime, agent *assistant.Agent, args []string) error {
	fs := flag.NewFlagSet("eval", flag.ContinueOnError)
	tenantFlag := fs.String("tenant", "", "tenant with cost data")
	casesPath := fs.String("cases", "", "evaluation set (YAML); empty: the built-in set")
	minPass := fs.Int("min-pass", 90, "minimum share of passing cases, in percent")
	if err := fs.Parse(args); err != nil {
		return err
	}
	tenant, err := tenancy.ParseID(*tenantFlag)
	if err != nil {
		return err
	}
	cases, err := assistant.LoadEvalCases(*casesPath, agent.Tools)
	if err != nil {
		return err
	}
	tc := assistant.ToolContext{Tenant: tenant, Now: time.Now().UTC(),
		Permissions: rbac.PermissionsOf([]rbac.Role{rbac.FinOpsAnalyst, rbac.Approver})}
	rep := assistant.Evaluate(ctx, agent, tc, cases)
	for _, f := range rep.Failures {
		rt.Logger.WarnContext(ctx, "evaluation case failed", slog.String("case", f.ID), slog.String("reason", f.Reason))
	}
	rt.Logger.InfoContext(ctx, "evaluation finished", slog.Int("cases", rep.Cases), slog.Int("passed", rep.Passed),
		slog.Int("min_pass_percent", *minPass), slog.String("prompt_version", assistant.PromptVersion))
	if !rep.Meets(*minPass) {
		return errors.New("the evaluation set is below the threshold")
	}
	return nil
}
