// Command agent runs the AI assistant.
//
// Phase 0 skeleton: it validates the Bedrock data residency policy and exits
// cleanly when AI is disabled. The Converse tool-use loop arrives in phase 5
// (ADR-0006). Core FinOps features never depend on this process.
package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"

	"github.com/hungxqt/cost-telemetry/internal/assistant"
	"github.com/hungxqt/cost-telemetry/internal/platform/app"
	"github.com/hungxqt/cost-telemetry/internal/platform/config"
)

func main() {
	if err := run(context.Background(), os.LookupEnv, os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "agent: %v\n", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, lookup config.LookupFunc, logOut io.Writer) error {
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

	rt.Logger.InfoContext(ctx, "agent started",
		slog.String("region", policy.Region),
		slog.String("model_id", policy.ModelID),
		slog.String("model_routing", string(policy.ModelRouting)),
		slog.Bool("guardrail_configured", policy.GuardrailID != ""),
		slog.Bool("cross_region_approved", policy.CrossRegionApprovalRef != ""),
	)
	<-ctx.Done()
	rt.Logger.InfoContext(ctx, "agent stopping")
	return nil
}
