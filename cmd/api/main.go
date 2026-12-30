// Command api serves the Cost Telemetry HTTP API.
package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"

	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"

	"github.com/hungxqt/cost-telemetry/internal/anomaly"
	"github.com/hungxqt/cost-telemetry/internal/assistant"
	"github.com/hungxqt/cost-telemetry/internal/audit"
	"github.com/hungxqt/cost-telemetry/internal/azureid"
	"github.com/hungxqt/cost-telemetry/internal/budget"
	"github.com/hungxqt/cost-telemetry/internal/chargeback"
	"github.com/hungxqt/cost-telemetry/internal/cost"
	"github.com/hungxqt/cost-telemetry/internal/db"
	"github.com/hungxqt/cost-telemetry/internal/fx"
	"github.com/hungxqt/cost-telemetry/internal/gcpid"
	"github.com/hungxqt/cost-telemetry/internal/governance"
	"github.com/hungxqt/cost-telemetry/internal/httpapi"
	"github.com/hungxqt/cost-telemetry/internal/identity"
	"github.com/hungxqt/cost-telemetry/internal/ingestctl"
	"github.com/hungxqt/cost-telemetry/internal/notify"
	"github.com/hungxqt/cost-telemetry/internal/oidcauth"
	"github.com/hungxqt/cost-telemetry/internal/optimize"
	"github.com/hungxqt/cost-telemetry/internal/platform/app"
	"github.com/hungxqt/cost-telemetry/internal/platform/config"
	"github.com/hungxqt/cost-telemetry/internal/platform/httpserver"
	"github.com/hungxqt/cost-telemetry/internal/platform/money"
	"github.com/hungxqt/cost-telemetry/internal/remediation"
	"github.com/hungxqt/cost-telemetry/internal/report"
	"github.com/hungxqt/cost-telemetry/internal/secretref"
	"github.com/hungxqt/cost-telemetry/internal/sources"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
	"github.com/hungxqt/cost-telemetry/internal/ticket"
	webui "github.com/hungxqt/cost-telemetry/web"
)

func main() {
	if err := run(context.Background(), os.LookupEnv, os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "api: %v\n", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, lookup config.LookupFunc, logOut io.Writer) error {
	ctx, stop := app.SignalContext(ctx)
	defer stop()

	rt, err := app.Start(ctx, "api", lookup, logOut)
	if err != nil {
		return err
	}
	defer rt.Close(ctx)

	httpCfg, err := config.LoadHTTP(lookup)
	if err != nil {
		return fmt.Errorf("load HTTP configuration: %w", err)
	}
	dbCfg, err := config.LoadDatabase(lookup, "CT_DATABASE")
	if err != nil {
		return fmt.Errorf("load database configuration: %w", err)
	}
	authCfg, err := config.LoadAuth(lookup, rt.Base.Environment)
	if err != nil {
		return fmt.Errorf("load auth configuration: %w", err)
	}
	notifyCfg, err := config.LoadNotify(lookup, rt.Base.Environment)
	if err != nil {
		return fmt.Errorf("load notification configuration: %w", err)
	}
	aiCfg, err := config.LoadAI(lookup)
	if err != nil {
		return fmt.Errorf("load AI configuration: %w", err)
	}
	aiPolicy, err := assistant.NewPolicy(rt.Base.Environment, aiCfg)
	if err != nil {
		return fmt.Errorf("invalid AI policy: %w", err)
	}
	aiLimits := assistant.Limits{UserDailyQuestions: aiCfg.UserDailyQuestions}
	if aiCfg.TenantMonthlyBudget != "" {
		b, err := money.Parse(aiCfg.TenantMonthlyBudget)
		if err != nil {
			return err
		}
		aiLimits.TenantMonthlyBudget = &b
	}
	fedCfg, err := config.LoadFederation(lookup, rt.Base.Environment)
	if err != nil {
		return fmt.Errorf("load federation configuration: %w", err)
	}
	remCfg, err := config.LoadRemediation(lookup, rt.Hosting.Cloud)
	if err != nil {
		return fmt.Errorf("load remediation configuration: %w", err)
	}
	pool, err := db.Open(ctx, dbCfg, "ct-api")
	if err != nil {
		return err
	}
	defer pool.Close()

	ids := &identity.Service{Pool: pool, IdleTimeout: authCfg.SessionIdle, MaxAge: authCfg.SessionMaxAge}
	budgets := &budget.Service{Pool: pool, Identity: ids, Logger: rt.Logger}
	ids.RegisterKind(identity.KindBudgetVersion, budgets.ApprovalKind())
	optimizer := &optimize.Service{Pool: pool, Identity: ids}
	ids.RegisterKind(identity.KindOptimizationAction, optimizer.ApprovalKind())
	charges := &chargeback.Service{Pool: pool, Identity: ids}
	ids.RegisterKind(identity.KindPeriodVersion, charges.ApprovalKind())
	// Optimization Playbooks (ADR-0017). With the mode off nothing is wired:
	// actions have no plans and the routes answer "not configured". The API
	// never reaches into a customer account in any mode; plans are inspected
	// and automations started by the ingest tasks.
	var playbooks httpapi.RemediationService
	if remCfg.Mode != config.RemediationOff {
		rem := &remediation.Service{Pool: pool, Identity: ids, Mode: remCfg.Mode, Logger: rt.Logger}
		optimizer.Plans = rem
		ids.RegisterKind(remediation.KindExecutionPolicy, rem.ApprovalKind())
		playbooks = rem
		rt.Logger.InfoContext(ctx, "optimization playbooks enabled", slog.String("remediation_mode", remCfg.Mode))
		if remCfg.Mode == config.RemediationManaged {
			rt.Logger.WarnContext(ctx, "managed remediation is enabled: tenants that opt in can start automation in their own accounts; "+
				"this deployment is no longer read-only for them")
		}
	}
	login := httpapi.AuthConfig{CookieSecure: authCfg.CookieSecure}
	if authCfg.DefaultTenant != "" {
		login.DefaultTenant = tenancy.ID(authCfg.DefaultTenant)
	}
	var auth httpapi.Authenticator
	switch authCfg.Mode {
	case "oidc":
		flow := &oidcauth.Flow{Identity: ids, RedirectURL: authCfg.RedirectURL}
		if region, ok := lookup("CT_AWS_REGION"); ok && region != "" {
			awsCfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(region))
			if err != nil {
				return fmt.Errorf("load AWS configuration: %w", err)
			}
			flow.Secrets = secretsmanager.NewFromConfig(awsCfg)
		}
		if rt.Identity != nil {
			flow.CloudSecrets = &secretref.Resolver{Lookup: lookup, KeyVault: rt.Identity.Bearer(azureid.ResourceKeyVault)}
		}
		if rt.Google != nil {
			flow.CloudSecrets = &secretref.Resolver{Lookup: lookup, SecretManager: rt.Google.Bearer(gcpid.ScopeCloudPlatform)}
		}
		login.Flow = flow
		auth = httpapi.SessionAuthenticator{Sessions: ids}
	case "local":
		tenant, err := tenancy.ParseID(authCfg.LocalTenant)
		if err != nil {
			return err
		}
		auth = httpapi.LocalAuthenticator{Tenant: tenant}
		rt.Logger.WarnContext(ctx, "local authentication is enabled: every request acts as the local developer",
			slog.String("tenant_id", tenant.String()))
	}

	// Break-glass sign-in creates cookie sessions, so it needs session authentication.
	var breakglass httpapi.BreakglassService
	if authCfg.Mode == "oidc" && authCfg.Breakglass {
		breakglass = ids
	}
	costSvc := &cost.Service{Pool: pool, Cache: cost.NewCache(1024)}
	region, _ := lookup("CT_AWS_REGION")
	handler, err := httpapi.NewHandler(httpapi.Deps{
		Logger:       rt.Logger,
		DB:           pool,
		Build:        rt.Build,
		MaxBodyBytes: httpCfg.MaxBodyBytes,
		HSTS:         httpCfg.HSTS,
		Auth:         auth,
		Cost:         costSvc,
		Ingest:       ingestctl.Control{Pool: pool},
		Identity:     ids,
		Audit:        audit.Reader{Pool: pool},
		Login:        login,
		Budgets:      budgets,
		Anomalies:    &anomaly.Service{Pool: pool},
		Notifications: &notify.Service{Pool: pool, Policy: notify.Policy{
			WebhookHosts: notifyCfg.WebhookHosts, AllowHTTP: rt.Base.Environment == config.EnvLocal,
			EmailEnabled: notifyCfg.EmailTransport != "none",
		}},
		Breakglass:   breakglass,
		Optimization: optimizer,
		Assistant:    &assistant.Service{Pool: pool, Policy: aiPolicy, Limits: aiLimits},
		Chargeback:   charges,
		Reports:      &report.Service{Pool: pool},
		Tickets:      &ticket.Service{Pool: pool, Actions: optimizer, Logger: rt.Logger},
		// The API never reads customer data: it records sources and requests;
		// the ingest tasks read them. File sources are a CLI-only feature.
		Sources: &sources.Service{Pool: pool, Logger: rt.Logger, Federation: sources.Federation{
			Issuer: fedCfg.Issuer, SubjectTemplate: fedCfg.SubjectTemplate, Isolation: fedCfg.Isolation}},
		Governance:  &governance.Service{Pool: pool, Region: region},
		FX:          &fx.Service{Pool: pool, Cost: costSvc},
		Remediation: playbooks,
		SPA:         webui.FS(),
	})
	if err != nil {
		return err
	}
	return httpserver.Run(ctx, httpCfg, handler, rt.Logger)
}
