//go:build integration

package optimize_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatch"
	cwtypes "github.com/aws/aws-sdk-go-v2/service/cloudwatch/types"
	coh "github.com/aws/aws-sdk-go-v2/service/costoptimizationhub"
	cohtypes "github.com/aws/aws-sdk-go-v2/service/costoptimizationhub/types"

	"github.com/hungxqt/cost-telemetry/internal/audit"
	"github.com/hungxqt/cost-telemetry/internal/db"
	"github.com/hungxqt/cost-telemetry/internal/db/dbgen"
	"github.com/hungxqt/cost-telemetry/internal/db/dbtest"
	"github.com/hungxqt/cost-telemetry/internal/identity"
	"github.com/hungxqt/cost-telemetry/internal/optimize"
	"github.com/hungxqt/cost-telemetry/internal/rbac"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

type fakeCOH struct{ items []cohtypes.Recommendation }

func (f *fakeCOH) ListRecommendations(context.Context, *coh.ListRecommendationsInput, ...func(*coh.Options)) (*coh.ListRecommendationsOutput, error) {
	return &coh.ListRecommendationsOutput{Items: f.items}, nil
}

type fakeCW struct{ queries []cwtypes.MetricDataQuery }

func (f *fakeCW) GetMetricData(_ context.Context, in *cloudwatch.GetMetricDataInput, _ ...func(*cloudwatch.Options)) (*cloudwatch.GetMetricDataOutput, error) {
	f.queries = append(f.queries, in.MetricDataQueries...)
	out := &cloudwatch.GetMetricDataOutput{}
	for _, q := range in.MetricDataQueries {
		vals := make([]float64, 14)
		for i := range vals {
			vals[i] = 2.5 // CPU at most 2.5 %: idle
		}
		out.MetricDataResults = append(out.MetricDataResults, cwtypes.MetricDataResult{Id: q.Id, Values: vals})
	}
	return out, nil
}

func rec(id, resource, action, rtype string, savings float64, owner string) cohtypes.Recommendation {
	return cohtypes.Recommendation{RecommendationId: aws.String(id), AccountId: aws.String("222233334444"),
		Region: aws.String("ap-southeast-1"), ResourceId: aws.String(resource), ActionType: aws.String(action),
		CurrentResourceType: aws.String(rtype), CurrencyCode: aws.String("USD"), EstimatedMonthlySavings: aws.Float64(savings),
		EstimatedMonthlyCost: aws.Float64(120), RollbackPossible: aws.Bool(action != "Delete"), RestartNeeded: aws.Bool(action == "Rightsize"),
		Source: cohtypes.SourceComputeOptimizer, LastRefreshTimestamp: aws.Time(time.Now().Add(-time.Hour)),
		Tags: []cohtypes.Tag{{Key: aws.String("app"), Value: aws.String(owner)}}}
}

func user(t *testing.T, e dbtest.Env, tenant tenancy.ID, email string) identity.Actor {
	t.Helper()
	var id string
	if err := db.InTenant(context.Background(), e.App, tenant, func(q *dbgen.Queries) error {
		u, err := q.CreateUser(context.Background(), dbgen.CreateUserParams{Email: email, DisplayName: email})
		id = u.UserID
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return identity.Actor{UserID: id, RequestID: "req-" + email}
}

func TestFindingsEvidenceOwnersAndActions(t *testing.T) {
	e := dbtest.New(t)
	ctx := context.Background()
	tenant := e.Tenant(t, "acme")
	dbtest.ExecInTenant(t, e.Owner, tenant,
		`INSERT INTO ct.data_sources (source_id, kind, display_name, export_uri, external_id, telemetry_role_name)
		 VALUES ('payer', 'aws_cur2', 'Payer', 'file:///exports/payer', 'external-id-0123456789', 'ct-cost-read-telemetry')`)
	analyst := user(t, e, tenant, "analyst@example.com")
	owner := user(t, e, tenant, "owner@example.com")
	approver := user(t, e, tenant, "finance@example.com")
	ops := user(t, e, tenant, "ops@example.com")
	ids := &identity.Service{Pool: e.App}
	svc := &optimize.Service{Pool: e.App, Identity: ids}
	ids.RegisterKind(identity.KindOptimizationAction, svc.ApprovalKind())
	if err := svc.SetOwners(ctx, tenant, analyst, optimize.Owners{TagKey: "app", Mappings: []optimize.OwnerMapping{{TagValue: "billing", Email: "owner@example.com"}}}); err != nil {
		t.Fatal(err)
	}

	cohClient := &fakeCOH{items: []cohtypes.Recommendation{
		rec("r-rightsize", "i-0abc", "Rightsize", "Ec2Instance", 40, "billing"),
		rec("r-stop", "i-0abc", "Stop", "Ec2Instance", 55.5, "billing"),
		rec("r-delete", "vol-1", "Delete", "EbsVolume", 8, "unknown-app"),
		rec("r-sp", "222233334444", "PurchaseSavingsPlans", "ComputeSavingsPlans", 100, ""),
	}}
	cw := &fakeCW{}
	col := &optimize.Collector{Pool: e.App,
		COH: func(context.Context, tenancy.ID, dbgen.CtDataSource) (optimize.COHAPI, error) { return cohClient, nil },
		CloudWatch: func(_ context.Context, _ tenancy.ID, src dbgen.CtDataSource, account, region string) (optimize.CloudWatchAPI, error) {
			if src.TelemetryRoleName == nil || account != "222233334444" || region != "ap-southeast-1" {
				t.Errorf("telemetry client for %v %s %s", src.TelemetryRoleName, account, region)
			}
			return cw, nil
		}}
	var sources []dbgen.CtDataSource
	_ = db.InTenant(ctx, e.App, tenant, func(q *dbgen.Queries) error {
		var err error
		sources, err = q.ListEnabledDataSources(ctx)
		return err
	})
	if w, err := col.Analyze(ctx, tenant, "run-1", sources); err != nil || len(w) != 0 {
		t.Fatalf("analyze: %v %v", w, err)
	}

	summary := map[string]string{}
	lines, err := svc.Summary(ctx, tenant)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range lines {
		summary[l.Category+"/"+l.Status] = l.MonthlySavings.String()
	}
	// i-0abc counts its best saving (stop 55.5) once, not 55.5 + 40.
	if summary["resource/open"] != "63.5" || summary["commitment/open"] != "100" {
		t.Fatalf("summary = %v", summary)
	}
	findings, err := svc.List(ctx, tenant, optimize.Filter{})
	if err != nil || len(findings) != 3 {
		t.Fatalf("counted findings = %d, %v", len(findings), err)
	}
	var stop optimize.Finding
	for _, f := range findings {
		if f.RecommendationID == "r-stop" {
			stop = f
		}
	}
	if stop.OwnerEmail == nil || *stop.OwnerEmail != "owner@example.com" || stop.Classification != "idle" || stop.Verification != "confirmed" {
		t.Fatalf("stop finding = %+v", stop)
	}
	var ev optimize.Evidence
	if err := json.Unmarshal(stop.Evidence, &ev); err != nil || len(ev.Metrics) != 2 || ev.Metrics[0].Namespace != "AWS/EC2" ||
		ev.Metrics[0].Dimensions["InstanceId"] != "i-0abc" || ev.Metrics[0].Points != 14 || ev.PeriodSeconds != 86400 {
		t.Fatalf("evidence = %s, %v", stop.Evidence, err)
	}
	_, alts, err := svc.Get(ctx, tenant, stop.ID)
	if err != nil || len(alts) != 2 || !alts[0].Counted || alts[1].Counted || alts[1].RecommendationID != "r-rightsize" {
		t.Fatalf("alternatives = %+v, %v", alts, err)
	}

	// The volume disappears from the hub: its finding is resolved and no longer counted.
	cohClient.items = cohClient.items[:2]
	cohClient.items = append(cohClient.items, rec("r-sp", "222233334444", "PurchaseSavingsPlans", "ComputeSavingsPlans", 100, ""))
	if _, err := col.Analyze(ctx, tenant, "run-2", sources); err != nil {
		t.Fatal(err)
	}
	if list, _ := svc.List(ctx, tenant, optimize.Filter{}); len(list) != 2 {
		t.Fatalf("after the volume went away: %d findings", len(list))
	}
	// Two resources with two metrics each, read once: evidence is refreshed daily.
	if len(cw.queries) != 4 {
		t.Errorf("CloudWatch queries = %d", len(cw.queries))
	}

	// Owner workflow.
	analystPerms := rbac.PermissionsOf([]rbac.Role{rbac.FinOpsAnalyst})
	ownerPerms := rbac.PermissionsOf([]rbac.Role{rbac.AppOwner})
	if err := svc.RequestOwner(ctx, tenant, analyst, stop.ID, "please confirm"); err != nil {
		t.Fatal(err)
	}
	if err := svc.Respond(ctx, tenant, ops, ownerPerms, stop.ID, optimize.Response{Decision: "accept"}); !errors.Is(err, optimize.ErrForbidden) {
		t.Fatalf("a non-owner answered: %v", err)
	}
	if err := svc.Respond(ctx, tenant, owner, ownerPerms, stop.ID, optimize.Response{Decision: "reject"}); !errors.Is(err, optimize.ErrInvalid) {
		t.Fatalf("rejection without reason: %v", err)
	}
	if err := svc.Respond(ctx, tenant, owner, ownerPerms, stop.ID, optimize.Response{Decision: "accept", Note: "unused since March"}); err != nil {
		t.Fatal(err)
	}
	var sp optimize.Finding
	for _, f := range findings {
		if f.Category == "commitment" {
			sp = f
		}
	}
	until := time.Now().UTC().AddDate(0, 2, 0).Format("2006-01-02")
	if err := svc.Respond(ctx, tenant, analyst, analystPerms, sp.ID, optimize.Response{Decision: "exception", Note: "migration in Q2", Until: until}); err != nil {
		t.Fatal(err)
	}

	// Action: propose, maker-checker, hand-off, outcome.
	act, err := svc.Propose(ctx, tenant, analyst, stop.ID, optimize.ProposeInput{Summary: "stop i-0abc after the owner's confirmation"})
	if err != nil || act.Risk != "low" || !act.Reversible {
		t.Fatalf("propose = %+v, %v", act, err)
	}
	if _, err := svc.Propose(ctx, tenant, analyst, stop.ID, optimize.ProposeInput{Summary: "again"}); !errors.Is(err, optimize.ErrState) {
		t.Fatalf("second open action: %v", err)
	}
	if _, err := svc.Submit(ctx, tenant, approver, act.ID); !errors.Is(err, optimize.ErrForbidden) {
		t.Fatalf("submit by another user: %v", err)
	}
	req, err := svc.Submit(ctx, tenant, analyst, act.ID)
	if err != nil {
		t.Fatal(err)
	}
	approverPerms := rbac.PermissionsOf([]rbac.Role{rbac.Approver})
	if _, err := ids.Decide(ctx, tenant, analyst, approverPerms, req.ID, true, ""); !errors.Is(err, identity.ErrSelfApproval) {
		t.Fatalf("self approval: %v", err)
	}
	if _, err := ids.Decide(ctx, tenant, approver, rbac.PermissionsOf([]rbac.Role{rbac.TenantAdmin}), req.ID, true, ""); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("approval without actions:approve: %v", err)
	}
	if _, err := ids.Decide(ctx, tenant, approver, approverPerms, req.ID, true, "ok"); err != nil {
		t.Fatal(err)
	}
	csv, err := svc.ExportApproved(ctx, tenant)
	if err != nil || !strings.Contains(string(csv), act.ID) || !strings.Contains(string(csv), "i-0abc") {
		t.Fatalf("export = %s, %v", csv, err)
	}
	if err := svc.RecordOutcome(ctx, tenant, ops, act.ID, optimize.Outcome{Status: "implemented"}); !errors.Is(err, optimize.ErrInvalid) {
		t.Fatalf("implemented without a change ticket: %v", err)
	}
	if err := svc.RecordOutcome(ctx, tenant, ops, act.ID, optimize.Outcome{Status: "implemented", ChangeRef: "CHG-0001"}); err != nil {
		t.Fatal(err)
	}
	f, _, _ := svc.Get(ctx, tenant, stop.ID)
	actions, _ := svc.Actions(ctx, tenant, nil, 10)
	if f.Status != "actioned" || len(actions) != 1 || actions[0].Status != "implemented" || *actions[0].ChangeRef != "CHG-0001" {
		t.Fatalf("finding %s, actions %+v", f.Status, actions)
	}

	entries, err := audit.Reader{Pool: e.App}.List(ctx, tenant, 0, "", 200)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, en := range entries {
		seen[en.Action] = true
	}
	for _, a := range []string{"findings.owners_configured", "findings.owner_requested", "findings.accept", "findings.exception",
		"actions.proposed", "approvals.requested", "actions.approved", "approvals.approved", "actions.implemented"} {
		if !seen[a] {
			t.Errorf("audit lacks %s", a)
		}
	}
}
