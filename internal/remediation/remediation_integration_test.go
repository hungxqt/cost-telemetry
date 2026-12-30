//go:build integration

package remediation_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/hungxqt/cost-telemetry/internal/audit"
	"github.com/hungxqt/cost-telemetry/internal/db"
	"github.com/hungxqt/cost-telemetry/internal/db/dbgen"
	"github.com/hungxqt/cost-telemetry/internal/db/dbtest"
	"github.com/hungxqt/cost-telemetry/internal/identity"
	"github.com/hungxqt/cost-telemetry/internal/jobs"
	"github.com/hungxqt/cost-telemetry/internal/optimize"
	"github.com/hungxqt/cost-telemetry/internal/playbook"
	"github.com/hungxqt/cost-telemetry/internal/provider"
	"github.com/hungxqt/cost-telemetry/internal/rbac"
	"github.com/hungxqt/cost-telemetry/internal/remediation"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
	"github.com/hungxqt/cost-telemetry/internal/ticket"
)

// clock is the time of the service and the engine. It starts at the real
// time, which the database also uses, and only moves forward.
type clock struct {
	mu     sync.Mutex
	offset time.Duration
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return time.Now().UTC().Add(c.offset)
}

func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.offset += d
}

// inspector returns the state of resources by ID, as a test sets it.
type inspector struct {
	mu    sync.Mutex
	facts map[string]playbook.Facts
	err   error
	calls int
}

func (i *inspector) Inspect(_ context.Context, _ provider.Source, t playbook.Target) (playbook.Facts, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.calls++
	if i.err != nil {
		return playbook.Facts{}, i.err
	}
	return i.facts[t.ResourceID], nil
}

func (i *inspector) set(id string, f playbook.Facts) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.facts[id] = f
}

// executor is a provider's automation service. It starts nothing: it
// records what it was asked and answers as a test scripts it.
type executor struct {
	mu       sync.Mutex
	started  map[string]remediation.StartInput // by execution ID
	starts   int
	stops    int
	startErr error
	lookup   bool            // whether Lookup finds what Start created
	states   []string        // consumed one per Status call; the last one repeats
	onDone   func(id string) // called when Status first reports succeeded
	done     map[string]bool
}

func (x *executor) Mechanism() string { return playbook.MechanismAWSSSM }

func (x *executor) Start(_ context.Context, c remediation.ConnectionInfo, in remediation.StartInput) (string, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.starts++
	if x.startErr != nil {
		return "", x.startErr
	}
	if c.ExternalID == "" || c.Config["trigger_role_name"] == "" {
		return "", fmt.Errorf("%w: the connection is incomplete", remediation.ErrRejected)
	}
	x.started[in.ExecutionID] = in
	return "auto-" + in.ExecutionID[:8], nil
}

func (x *executor) Lookup(_ context.Context, _ remediation.ConnectionInfo, in remediation.StartInput) (string, bool, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if _, ok := x.started[in.ExecutionID]; ok && x.lookup {
		return "auto-" + in.ExecutionID[:8], true, nil
	}
	return "", false, nil
}

func (x *executor) Status(_ context.Context, _ remediation.ConnectionInfo, r remediation.Run) (remediation.RunStatus, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	state := playbook.RunRunning
	if len(x.states) > 0 {
		state = x.states[0]
		if len(x.states) > 1 {
			x.states = x.states[1:]
		}
	}
	if state == playbook.RunSucceeded && !x.done[r.ExternalID] && x.onDone != nil {
		x.done[r.ExternalID] = true
		x.onDone(r.ExternalID)
	}
	return remediation.RunStatus{State: state, Detail: "provider says " + state, Outputs: map[string]string{"Result": state}}, nil
}

func (x *executor) Stop(context.Context, remediation.ConnectionInfo, remediation.Run) error {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.stops++
	return nil
}

func (x *executor) script(states ...string) {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.states, x.startErr = states, nil
}

type fixture struct {
	t        *testing.T
	e        dbtest.Env
	tenant   tenancy.ID
	clock    *clock
	ids      *identity.Service
	opt      *optimize.Service
	rem      *remediation.Service
	engine   *remediation.Engine
	insp     *inspector
	exec     *executor
	analyst  identity.Actor
	approver identity.Actor
	ops      identity.Actor
	admin    identity.Actor
	n        int
}

var (
	approverPerms = rbac.PermissionsOf([]rbac.Role{rbac.Approver})
	adminPerms    = rbac.PermissionsOf([]rbac.Role{rbac.TenantAdmin})
	opsPerms      = rbac.PermissionsOf([]rbac.Role{rbac.Operations})
)

func newUser(t *testing.T, e dbtest.Env, tenant tenancy.ID, email string) identity.Actor {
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

func setup(t *testing.T, e dbtest.Env, name, mode string) *fixture {
	t.Helper()
	f := &fixture{t: t, e: e, tenant: e.Tenant(t, name), clock: &clock{}}
	f.analyst = newUser(t, e, f.tenant, "analyst@example.com")
	f.approver = newUser(t, e, f.tenant, "approver@example.com")
	f.ops = newUser(t, e, f.tenant, "ops@example.com")
	f.admin = newUser(t, e, f.tenant, "admin@example.com")
	dbtest.ExecInTenant(t, e.Owner, f.tenant,
		`INSERT INTO ct.data_sources (source_id, kind, display_name, export_uri, role_arn, external_id, telemetry_role_name)
		 VALUES ('payer', 'aws_cur2', 'Payer', 's3://exports/payer/cur', 'arn:aws:iam::999999999999:role/ct-cost-read',
		         'source-external-id-0123456789', 'ct-cost-read-telemetry')`)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	f.ids = &identity.Service{Pool: e.App}
	f.rem = &remediation.Service{Pool: e.App, Identity: f.ids, Mode: mode, Logger: logger, Now: f.clock.Now}
	f.opt = &optimize.Service{Pool: e.App, Identity: f.ids, Plans: f.rem}
	f.ids.RegisterKind(identity.KindOptimizationAction, f.opt.ApprovalKind())
	f.ids.RegisterKind(remediation.KindExecutionPolicy, f.rem.ApprovalKind())
	f.insp = &inspector{facts: map[string]playbook.Facts{}}
	f.exec = &executor{started: map[string]remediation.StartInput{}, done: map[string]bool{}, lookup: true}
	f.engine = &remediation.Engine{Pool: e.App, Mode: mode, Logger: logger, Now: f.clock.Now,
		Inspectors: map[string]remediation.Inspector{"aws": f.insp}, Executors: map[string]remediation.Executor{playbook.MechanismAWSSSM: f.exec},
		// Waiting between looks at an automation moves the clock instead.
		Sleep: func(_ context.Context, d time.Duration) error { f.clock.Advance(d); return nil }}
	return f
}

func volume(volType string) playbook.Facts {
	return playbook.Facts{Exists: true, State: "in-use", Tags: map[string]string{"environment": "dev"},
		Attrs: map[string]string{"volume.type": volType, "volume.size_gib": "100", "volume.iops": "300", "volume.throughput": "",
			"volume.multi_attach": "false", "volume.modification_state": "", "volume.modification_at": "", "volume.snapshot_count": "0",
			"volume.latest_snapshot_at": ""}}
}

func gp3() playbook.Facts {
	f := volume("gp3")
	f.Attrs["volume.iops"], f.Attrs["volume.throughput"], f.Attrs["volume.modification_state"] = "3000", "125", "completed"
	return f
}

func instance(state string) playbook.Facts {
	return playbook.Facts{Exists: true, State: state, Tags: map[string]string{"environment": "dev"},
		Attrs: map[string]string{"instance.type": "m5.large", "instance.root_device_type": "ebs", "instance.instance_store_volumes": "0",
			"instance.stop_protection": "false", "instance.lifecycle": "on-demand", "instance.public_ip_ephemeral": "false"}}
}

// action creates an accepted finding for a new resource and proposes an action.
func (f *fixture) action(resourceType, actionType string) (string, string) {
	f.t.Helper()
	f.n++
	prefix := map[string]string{playbook.TypeEBSVolume: "vol", playbook.TypeEC2Instance: "i"}[resourceType]
	resource := fmt.Sprintf("%s-%04d", prefix, f.n)
	finding := fmt.Sprintf("00000000-0000-0000-0000-%012d", f.n)
	dbtest.ExecInTenant(f.t, f.e.Owner, f.tenant, fmt.Sprintf(
		`INSERT INTO ct.findings (finding_id, source, source_id, recommendation_id, resource_key, category, account_id, region, resource_id,
		     resource_type, action_type, currency, monthly_cost, monthly_savings, status, classification, verification, evidence_at, lookback_days)
		 VALUES ('%s', 'aws_coh', 'payer', 'rec-%d', '111122223333/ap-southeast-1/%s', 'resource', '111122223333', 'ap-southeast-1', '%s',
		         '%s', '%s', 'USD', 120, 40, 'accepted', 'idle', 'confirmed', now() - interval '2 hours', 14)`,
		finding, f.n, resource, resource, resourceType, actionType))
	a, err := f.opt.Propose(context.Background(), f.tenant, f.analyst, finding, optimize.ProposeInput{Summary: "optimize " + resource})
	if err != nil {
		f.t.Fatal(err)
	}
	return a.ID, resource
}

func (f *fixture) decide(requestID string) {
	f.t.Helper()
	if _, err := f.ids.Decide(context.Background(), f.tenant, f.approver, approverPerms, requestID, true, "ok"); err != nil {
		f.t.Fatalf("approve %s: %v", requestID, err)
	}
}

// approved creates an action with a ready plan and has it approved.
func (f *fixture) approved(resourceType, actionType string, facts playbook.Facts, in remediation.CreatePlanInput) (string, string, remediation.Plan) {
	f.t.Helper()
	ctx := context.Background()
	actionID, resource := f.action(resourceType, actionType)
	f.insp.set(resource, facts)
	plan, err := f.rem.CreatePlan(ctx, f.tenant, f.analyst, actionID, in)
	if err != nil {
		f.t.Fatalf("create plan: %v", err)
	}
	if err := f.engine.Inspect(ctx, f.tenant, plan.ID); err != nil {
		f.t.Fatalf("inspect: %v", err)
	}
	view, err := f.rem.PlanOf(ctx, f.tenant, actionID)
	if err != nil || view.Plan == nil || view.Plan.Status != playbook.PlanReady {
		f.t.Fatalf("plan after inspection: %+v, %v", view.Plan, err)
	}
	req, err := f.opt.Submit(ctx, f.tenant, f.analyst, actionID)
	if err != nil {
		f.t.Fatalf("submit: %v", err)
	}
	f.decide(req.ID)
	return actionID, resource, *view.Plan
}

func (f *fixture) one(query string, args ...any) string {
	f.t.Helper()
	var out string
	if err := db.InTenantTx(context.Background(), f.e.App, f.tenant, func(tx pgx.Tx) error {
		return tx.QueryRow(context.Background(), query, args...).Scan(&out)
	}); err != nil {
		f.t.Fatalf("%s: %v", query, err)
	}
	return out
}

func (f *fixture) execution(id string) remediation.Execution {
	f.t.Helper()
	ex, err := f.rem.Execution(context.Background(), f.tenant, id)
	if err != nil {
		f.t.Fatal(err)
	}
	return ex
}

func reasonOf(err error) string {
	var no *remediation.DeniedError
	if errors.As(err, &no) {
		return no.Reason
	}
	return ""
}

func (f *fixture) setPolicy(p playbook.Policy) remediation.PolicyView {
	f.t.Helper()
	v, err := f.rem.SetPolicy(context.Background(), f.tenant, f.admin, p, "test policy")
	if err != nil {
		f.t.Fatalf("set policy: %v", err)
	}
	if v.Pending != nil {
		f.decide(*v.Pending.ApprovalRequestID)
	}
	return v
}

func TestAssistedPlansBindApprovalsAndVerifyManualChanges(t *testing.T) {
	e := dbtest.New(t)
	ctx := context.Background()
	f := setup(t, e, "acme", playbook.ModeAssisted)

	// The feature is off in a deployment without a mode, whatever the tenant wants.
	off := &remediation.Service{Pool: e.App, Mode: playbook.ModeOff}
	if _, err := off.PlanOf(ctx, f.tenant, "00000000-0000-0000-0000-000000000000"); !errors.Is(err, remediation.ErrDisabled) {
		t.Fatalf("mode off: %v", err)
	}
	if st, err := off.Status(ctx, f.tenant); err != nil || st.EffectiveMode != playbook.ModeOff {
		t.Fatalf("status with mode off: %+v, %v", st, err)
	}

	// A tenant is read-only until its administrator says otherwise.
	actionID, resource := f.action(playbook.TypeEBSVolume, playbook.ActionUpgrade)
	f.insp.set(resource, volume("gp2"))
	if _, err := f.rem.CreatePlan(ctx, f.tenant, f.analyst, actionID, remediation.CreatePlanInput{}); reasonOf(err) != playbook.DenyTenantMode {
		t.Fatalf("plan in a read-only tenant: %v", err)
	}
	if st, _ := f.rem.Status(ctx, f.tenant); st.EffectiveMode != playbook.ModeReadOnly || st.DeploymentMode != playbook.ModeAssisted {
		t.Fatalf("status: %+v", st)
	}
	// Assisted needs no second person; managed is refused by this deployment.
	if v := f.setPolicy(playbook.Policy{Mode: playbook.ModeAssisted}); v.Pending != nil || v.Active.Policy.Mode != playbook.ModeAssisted || v.Active.Version != 1 {
		t.Fatalf("assisted policy: %+v", v)
	}
	if _, err := f.rem.SetPolicy(ctx, f.tenant, f.admin, playbook.Policy{Mode: playbook.ModeManaged}, "try managed"); reasonOf(err) != playbook.DenyDeployment {
		t.Fatalf("managed policy in an assisted deployment: %v", err)
	}

	plan, err := f.rem.CreatePlan(ctx, f.tenant, f.analyst, actionID, remediation.CreatePlanInput{})
	if err != nil || plan.Status != "inspecting" || plan.PlaybookID != "aws.ebs.gp2-to-gp3" || plan.PlanHash != "" {
		t.Fatalf("plan = %+v, %v", plan, err)
	}
	if n := f.one(`SELECT count(*)::text FROM ct.jobs WHERE kind = 'playbook.inspect'`); n != "1" {
		t.Fatalf("%s inspect jobs", n)
	}
	// A plan that is not ready cannot be approved.
	if _, err := f.opt.Submit(ctx, f.tenant, f.analyst, actionID); !errors.Is(err, optimize.ErrState) {
		t.Fatalf("submit while inspecting: %v", err)
	}
	if err := f.engine.Inspect(ctx, f.tenant, plan.ID); err != nil {
		t.Fatal(err)
	}
	view, err := f.rem.PlanOf(ctx, f.tenant, actionID)
	if err != nil || view.Plan.Status != playbook.PlanReady || len(view.Plan.PlanHash) != 64 || view.Plan.Parameters["target_iops"] != "3000" ||
		view.Plan.Change.After["volume.type"] != "gp3" || view.Apply != nil || view.Mode != playbook.ModeAssisted {
		t.Fatalf("view = %+v, %v", view.Plan, err)
	}
	if n := f.one(`SELECT count(*)::text FROM ct.outbox_events WHERE event_type = 'optimization.plan_ready'`); n != "1" {
		t.Fatalf("%s plan_ready events", n)
	}
	// Inspecting again changes nothing: the plan is no longer being inspected.
	if err := f.engine.Inspect(ctx, f.tenant, plan.ID); err != nil || f.insp.calls != 1 {
		t.Fatalf("second inspection: %v, %d calls", err, f.insp.calls)
	}

	// The approval request names the plan by its hash, and the approval is
	// valid for the time the policy sets.
	req, err := f.opt.Submit(ctx, f.tenant, f.analyst, actionID)
	if err != nil || !strings.Contains(string(req.Payload), view.Plan.PlanHash) || !strings.Contains(req.Summary, "aws.ebs.gp2-to-gp3@1") {
		t.Fatalf("approval request = %+v, %v", req, err)
	}
	// While the request is open the plan cannot change under the approver.
	if _, err := f.rem.CreatePlan(ctx, f.tenant, f.analyst, actionID, remediation.CreatePlanInput{}); !errors.Is(err, remediation.ErrState) {
		t.Fatalf("new plan while pending approval: %v", err)
	}
	if _, err := f.ids.Decide(ctx, f.tenant, f.analyst, approverPerms, req.ID, true, ""); !errors.Is(err, identity.ErrSelfApproval) {
		t.Fatalf("self approval: %v", err)
	}
	f.decide(req.ID)
	view, _ = f.rem.PlanOf(ctx, f.tenant, actionID)
	if !view.Approval.Valid || view.Approval.PlanHash != view.Plan.PlanHash || view.Approval.Until.Sub(f.clock.Now()) < 71*time.Hour ||
		view.Approval.Until.Sub(f.clock.Now()) > 73*time.Hour || view.ActionStatus != "approved" {
		t.Fatalf("approval = %+v (%s)", view.Approval, view.ActionStatus)
	}
	firstHash := view.Plan.PlanHash

	// A new plan on the approved action withdraws the approval: it covered
	// the earlier plan.
	second, err := f.rem.CreatePlan(ctx, f.tenant, f.analyst, actionID, remediation.CreatePlanInput{Parameters: map[string]string{"target_iops": "4000"}})
	if err != nil {
		t.Fatal(err)
	}
	view, _ = f.rem.PlanOf(ctx, f.tenant, actionID)
	if view.ActionStatus != "proposed" || view.Approval.Valid || view.Approval.PlanHash != "" || len(view.History) != 2 || view.History[1].Status != "superseded" {
		t.Fatalf("after a new plan: %s, %+v, %+v", view.ActionStatus, view.Approval, view.History)
	}
	if n := f.one(`SELECT count(*)::text FROM ct.audit_events WHERE action = 'actions.approval_invalidated'`); n != "1" {
		t.Fatalf("%s approval_invalidated events", n)
	}
	if err := f.engine.Inspect(ctx, f.tenant, second.ID); err != nil {
		t.Fatal(err)
	}
	view, _ = f.rem.PlanOf(ctx, f.tenant, actionID)
	if view.Plan.PlanHash == firstHash || view.Plan.Parameters["target_iops"] != "4000" || len(view.Plan.Savings.Incurred) != 1 {
		t.Fatalf("second plan = %+v", view.Plan)
	}
	req, err = f.opt.Submit(ctx, f.tenant, f.analyst, actionID)
	if err != nil {
		t.Fatal(err)
	}
	f.decide(req.ID)

	// The ticket of the action gets the playbook's steps as its checklist.
	tickets := &ticket.Service{Pool: e.App, Actions: f.opt, Now: f.clock.Now}
	tk, err := tickets.Create(ctx, f.tenant, f.analyst, ticket.CreateInput{Title: "gp3 " + resource, Priority: "p3", ActionID: actionID, Locale: "en"})
	if err != nil {
		t.Fatal(err)
	}
	got, _ := tickets.Get(ctx, f.tenant, tk.ID)
	if len(got.Checklist) < 6 || !strings.Contains(got.Checklist[1].Text, "rollback automation") ||
		!strings.Contains(got.Checklist[4].Text, "Modify the volume to gp3") {
		t.Fatalf("checklist = %+v", got.Checklist)
	}

	// The hand-off names the plan and the approval.
	name, doc, err := f.rem.ExportPlan(ctx, f.tenant, actionID, "en")
	if err != nil || !strings.HasSuffix(name, ".md") || !strings.Contains(string(doc), view.Plan.PlanHash) ||
		!strings.Contains(string(doc), "--iops 4000") || !strings.Contains(string(doc), "approved, valid until") {
		t.Fatalf("export %s: %v\n%s", name, err, doc)
	}

	// Operations record what the customer's people did: a manual execution,
	// then a read-only verification against the plan.
	if err := f.opt.RecordOutcome(ctx, f.tenant, f.ops, actionID, optimize.Outcome{Status: "implemented", ChangeRef: "CHG-1042"}); err != nil {
		t.Fatal(err)
	}
	list, err := f.rem.Executions(ctx, f.tenant, actionID)
	if err != nil || len(list) != 1 || list[0].Mode != playbook.ExecManual || list[0].Status != playbook.ExecSucceeded ||
		list[0].Verification != playbook.VerifyPending || list[0].ChangeRef != "CHG-1042" {
		t.Fatalf("manual execution = %+v, %v", list, err)
	}
	after := volume("gp3")
	after.Attrs["volume.iops"], after.Attrs["volume.throughput"], after.Attrs["volume.modification_state"] = "3000", "125", "optimizing"
	f.insp.set(resource, after)
	if err := f.engine.Verify(ctx, f.tenant, list[0].ID); err != nil {
		t.Fatal(err)
	}
	// The plan asked for 4,000 IOPS; the volume has 3,000.
	if ex := f.execution(list[0].ID); ex.Verification != playbook.VerifyFailed {
		t.Fatalf("verification of the wrong IOPS: %s", ex.Verification)
	}
	if view, _ := f.rem.PlanOf(ctx, f.tenant, actionID); view.ActionStatus != "implemented" {
		t.Fatalf("a failed verification changed the action: %s", view.ActionStatus)
	}
	if n := f.one(`SELECT count(*)::text FROM ct.outbox_events WHERE event_type = 'optimization.execution_verified' AND severity = 'warning'`); n != "1" {
		t.Fatalf("%s warning events for the failed verification", n)
	}
	got, _ = tickets.Get(ctx, f.tenant, tk.ID)
	kinds := 0
	for _, ev := range got.Events {
		if ev.Kind == "execution" {
			kinds++
		}
	}
	if kinds != 2 {
		t.Fatalf("%d execution entries in the ticket's timeline, want 2", kinds)
	}

	// In an assisted deployment nothing can be started.
	if _, err := f.rem.RequestExecution(ctx, f.tenant, f.ops, actionID, remediation.ExecutionInput{Kind: playbook.KindApply}); reasonOf(err) != playbook.DenyDeployment {
		t.Fatalf("execution in an assisted deployment: %v", err)
	}
	if f.exec.starts != 0 {
		t.Fatal("an automation was started in an assisted deployment")
	}

	// Another tenant sees none of it.
	other := e.Tenant(t, "globex")
	if _, err := f.rem.PlanOf(ctx, other, actionID); !errors.Is(err, remediation.ErrNotFound) {
		t.Fatalf("plan read from another tenant: %v", err)
	}
	if _, err := f.rem.Execution(ctx, other, list[0].ID); !errors.Is(err, remediation.ErrNotFound) {
		t.Fatalf("execution read from another tenant: %v", err)
	}
	if v, err := audit.Verify(ctx, e.App, f.tenant); err != nil || !v.Valid {
		t.Fatalf("audit chain: %+v, %v", v, err)
	}
}

func managedPolicy() playbook.Policy {
	return playbook.Policy{Mode: playbook.ModeManaged, RequireChangeRef: true,
		Rules:  []playbook.Rule{{Providers: []string{"aws"}, Accounts: []string{"111122223333"}, Environments: []string{"dev"}, MaxRisk: playbook.RiskMedium}},
		Limits: playbook.Limits{MaxConcurrent: 10, MaxPerDay: 200, MaxPerAccountPerDay: 200}}
}

var idle = []string{"not_standby", "no_periodic_workload", "owner_informed"}

func TestManagedExecutionsGatesAndRecovery(t *testing.T) {
	e := dbtest.New(t)
	ctx := context.Background()
	f := setup(t, e, "acme", playbook.ModeManaged)
	apply := remediation.ExecutionInput{Kind: playbook.KindApply, ChangeRef: "CHG-7"}

	// A policy that allows automation needs a second person, who is not its author.
	v, err := f.rem.SetPolicy(ctx, f.tenant, f.admin, managedPolicy(), "allow automation in dev")
	if err != nil || v.Pending == nil || v.Active.Policy.Mode != playbook.ModeReadOnly {
		t.Fatalf("managed policy: %+v, %v", v, err)
	}
	if _, err := f.ids.Decide(ctx, f.tenant, f.admin, adminPerms, *v.Pending.ApprovalRequestID, true, ""); !errors.Is(err, identity.ErrSelfApproval) {
		t.Fatalf("the author approved the policy: %v", err)
	}
	// An administrator who is not the author still lacks remediation:approve.
	admin2 := newUser(t, e, f.tenant, "admin2@example.com")
	if _, err := f.ids.Decide(ctx, f.tenant, admin2, adminPerms, *v.Pending.ApprovalRequestID, true, ""); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("an administrator approved the policy: %v", err)
	}
	if _, err := f.rem.SetPolicy(ctx, f.tenant, f.admin, managedPolicy(), "again"); !errors.Is(err, remediation.ErrState) {
		t.Fatalf("second pending version: %v", err)
	}
	f.decide(*v.Pending.ApprovalRequestID)
	if st, _ := f.rem.Status(ctx, f.tenant); st.EffectiveMode != playbook.ModeManaged || st.PolicyVersion != 1 {
		t.Fatalf("status = %+v", st)
	}

	actionID, resource, plan := f.approved(playbook.TypeEC2Instance, playbook.ActionStop, instance("running"), remediation.CreatePlanInput{Attestations: idle})
	// Without a connection there is nowhere to start anything.
	if _, err := f.rem.RequestExecution(ctx, f.tenant, f.ops, actionID, apply); reasonOf(err) != remediation.ReasonNoConnection {
		t.Fatalf("execution without a connection: %v", err)
	}
	conn, err := f.rem.CreateConnection(ctx, f.tenant, f.admin, remediation.ConnectionInput{Provider: "aws", AccountID: "111122223333", SourceID: "payer",
		Config: map[string]string{"document_versions": `{"CT-Ec2StopInstance":"3","CT-Ec2StartInstance":"2","CT-EbsGp2ToGp3":"1"}`}})
	if err != nil || len(conn.ExternalID) < 32 || conn.ExternalID == "source-external-id-0123456789" || conn.Config["trigger_role_name"] != "ct-remediation-trigger" {
		t.Fatalf("connection = %+v, %v", conn, err)
	}
	if list, _ := f.rem.Connections(ctx, f.tenant); len(list) != 1 || list[0].ExternalID != "" {
		t.Fatalf("the ExternalId is shown again: %+v", list)
	}
	if n := f.one(`SELECT count(*)::text FROM ct.audit_events WHERE details::text LIKE '%' || $1 || '%'`, conn.ExternalID); n != "0" {
		t.Fatal("the ExternalId is in the audit log")
	}
	for name, in := range map[string]remediation.ConnectionInput{
		"latest version": {Provider: "aws", AccountID: "444455556666", SourceID: "payer", Config: map[string]string{"document_versions": `{"CT-X":"$LATEST"}`}},
		"other role":     {Provider: "aws", AccountID: "444455556666", SourceID: "payer", Config: map[string]string{"trigger_role_name": "AdministratorAccess"}},
		"account":        {Provider: "aws", AccountID: "not-an-account", SourceID: "payer"},
		"source":         {Provider: "aws", AccountID: "444455556666", SourceID: "missing"},
		"unknown key":    {Provider: "aws", AccountID: "444455556666", SourceID: "payer", Config: map[string]string{"role_arn": "x"}},
	} {
		if _, err := f.rem.CreateConnection(ctx, f.tenant, f.admin, in); !errors.Is(err, remediation.ErrInvalid) {
			t.Errorf("connection with %s: %v", name, err)
		}
	}

	// The policy asks for the customer's change ticket.
	if _, err := f.rem.RequestExecution(ctx, f.tenant, f.ops, actionID, remediation.ExecutionInput{Kind: playbook.KindApply}); reasonOf(err) != playbook.DenyChangeRef {
		t.Fatalf("execution without a change ticket: %v", err)
	}
	if n := f.one(`SELECT count(*)::text FROM ct.audit_events WHERE action = 'executions.denied' AND outcome = 'denied'`); n != "2" {
		t.Fatalf("%s denied executions in the audit log, want 2", n)
	}
	view, _ := f.rem.PlanOf(ctx, f.tenant, actionID)
	if view.Apply == nil || !view.Apply.Allowed || view.Rollback == nil || view.Rollback.Reason != remediation.ReasonActionState {
		t.Fatalf("gates = %+v, %+v", view.Apply, view.Rollback)
	}

	// ---- the happy path: request, gate, start, watch, verify, sync ----
	ex, err := f.rem.RequestExecution(ctx, f.tenant, f.ops, actionID, apply)
	if err != nil || ex.Status != playbook.ExecPending || ex.Mechanism != playbook.MechanismAWSSSM {
		t.Fatalf("execution = %+v, %v", ex, err)
	}
	// The resource is locked while the execution is in flight.
	if _, err := f.rem.RequestExecution(ctx, f.tenant, f.ops, actionID, apply); reasonOf(err) != remediation.ReasonResourceBusy {
		t.Fatalf("second execution on the resource: %v", err)
	}
	f.exec.script(playbook.RunRunning, playbook.RunWaiting, playbook.RunSucceeded)
	f.exec.onDone = func(string) { f.insp.set(resource, instance("stopped")) }
	if err := f.engine.Advance(ctx, f.tenant, ex.ID); err != nil {
		t.Fatal(err)
	}
	done := f.execution(ex.ID)
	if done.Status != playbook.ExecSucceeded || done.Verification != playbook.VerifyPassed || done.ExternalID == "" || done.StartedAt == nil {
		t.Fatalf("execution = %+v", done)
	}
	sent := f.exec.started[ex.ID]
	if f.exec.starts != 1 || sent.Automation != "CT-Ec2StopInstance" || sent.Parameters["InstanceId"] != resource ||
		sent.Parameters["ExecutionId"] != ex.ID || sent.PlanHash != plan.PlanHash || sent.Region != "ap-southeast-1" {
		t.Fatalf("start = %+v (%d starts)", sent, f.exec.starts)
	}
	var evidence map[string]json.RawMessage
	if err := json.Unmarshal(done.Evidence, &evidence); err != nil || evidence["before"] == nil || evidence["after"] == nil ||
		evidence["verification"] == nil || evidence["automation"] == nil || evidence["outputs"] == nil {
		t.Fatalf("evidence keys = %v, %v", evidence, err)
	}
	// The action learns the result; nothing else about it changes.
	if view, _ := f.rem.PlanOf(ctx, f.tenant, actionID); view.ActionStatus != "implemented" {
		t.Fatalf("action after the automation: %s", view.ActionStatus)
	}
	if got := f.one(`SELECT f.status || '/' || a.change_ref FROM ct.actions a JOIN ct.findings f USING (tenant_id, finding_id) WHERE a.action_id = $1`, actionID); got != "actioned/CHG-7" {
		t.Fatalf("finding and change ticket = %s", got)
	}
	// Running the engine again does nothing: a finished execution never runs twice.
	if err := f.engine.Advance(ctx, f.tenant, ex.ID); err != nil || f.exec.starts != 1 {
		t.Fatalf("second advance: %v, %d starts", err, f.exec.starts)
	}
	for _, action := range []string{"executions.requested", "executions.started", "executions.finished", "executions.verified", "actions.implemented"} {
		if n := f.one(`SELECT count(*)::text FROM ct.audit_events WHERE action = $1 AND (target_id = $2 OR target_id = $3)`, action, ex.ID, actionID); n != "1" {
			t.Errorf("%s audit events for %s", n, action)
		}
	}

	// ---- rollback: no new approval, but the same gates ----
	tickets := &ticket.Service{Pool: e.App, Actions: f.opt, Now: f.clock.Now}
	tk, err := tickets.Create(ctx, f.tenant, f.analyst, ticket.CreateInput{Title: "stop " + resource, Priority: "p3", ActionID: actionID})
	if err != nil {
		t.Fatal(err)
	}
	resolved := "resolved"
	if _, err := tickets.Apply(ctx, f.tenant, f.ops, opsPerms, tk.ID, ticket.Update{Status: &resolved}); err != nil {
		t.Fatal(err)
	}
	rb, err := f.rem.RequestExecution(ctx, f.tenant, f.ops, actionID, remediation.ExecutionInput{Kind: playbook.KindRollback, ChangeRef: "CHG-8"})
	if err != nil || rb.ParentID == nil || *rb.ParentID != ex.ID {
		t.Fatalf("rollback = %+v, %v", rb, err)
	}
	f.exec.script(playbook.RunSucceeded)
	f.exec.onDone = func(string) { f.insp.set(resource, instance("running")) }
	if err := f.engine.Advance(ctx, f.tenant, rb.ID); err != nil {
		t.Fatal(err)
	}
	if done := f.execution(rb.ID); done.Status != playbook.ExecSucceeded || done.Verification != playbook.VerifyPassed ||
		f.exec.started[rb.ID].Automation != "CT-Ec2StartInstance" {
		t.Fatalf("rollback = %+v", done)
	}
	if got := f.one(`SELECT a.status || '/' || f.status || '/' || t.status FROM ct.actions a JOIN ct.findings f USING (tenant_id, finding_id)
		JOIN ct.tickets t ON t.action_id = a.action_id WHERE a.action_id = $1`, actionID); got != "rolled_back/accepted/rolled_back" {
		t.Fatalf("after the rollback: %s", got)
	}
	if n := f.one(`SELECT count(*)::text FROM ct.ticket_followups WHERE ticket_id = $1 AND status = 'pending'`, tk.ID); n != "0" {
		t.Fatalf("%s follow-ups still pending after the rollback", n)
	}

	// ---- the kill switch stops new executions at both gates ----
	actionID, resource, _ = f.approved(playbook.TypeEBSVolume, playbook.ActionUpgrade, volume("gp2"), remediation.CreatePlanInput{})
	queued, err := f.rem.RequestExecution(ctx, f.tenant, f.ops, actionID, apply)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.rem.SetKillSwitch(ctx, f.tenant, f.ops, opsPerms, true, "incident 42"); err != nil {
		t.Fatalf("operations could not stop automation: %v", err)
	}
	starts := f.exec.starts
	if err := f.engine.Advance(ctx, f.tenant, queued.ID); err != nil {
		t.Fatal(err)
	}
	if blocked := f.execution(queued.ID); blocked.Status != playbook.ExecBlocked || blocked.ReasonCode != playbook.DenyKillSwitch || f.exec.starts != starts {
		t.Fatalf("queued execution under the kill switch: %+v (%d starts)", blocked, f.exec.starts-starts)
	}
	if _, err := f.rem.RequestExecution(ctx, f.tenant, f.ops, actionID, apply); reasonOf(err) != playbook.DenyKillSwitch {
		t.Fatalf("request under the kill switch: %v", err)
	}
	if _, err := f.rem.SetKillSwitch(ctx, f.tenant, f.ops, opsPerms, false, "all clear"); !errors.Is(err, remediation.ErrForbidden) {
		t.Fatalf("operations turned the kill switch off: %v", err)
	}
	if _, err := f.rem.SetKillSwitch(ctx, f.tenant, f.admin, adminPerms, false, "all clear"); err != nil {
		t.Fatal(err)
	}

	// ---- the resource changed after the approval ----
	drift, err := f.rem.RequestExecution(ctx, f.tenant, f.ops, actionID, apply)
	if err != nil {
		t.Fatalf("a blocked execution kept the resource locked: %v", err)
	}
	changed := volume("gp2")
	changed.Attrs["volume.size_gib"] = "500"
	f.insp.set(resource, changed)
	if err := f.engine.Advance(ctx, f.tenant, drift.ID); err != nil {
		t.Fatal(err)
	}
	if got := f.execution(drift.ID); got.Status != playbook.ExecBlocked || got.ReasonCode != playbook.ReasonResourceDrift || f.exec.starts != starts {
		t.Fatalf("drifted resource: %+v", got)
	}
	// A protection tag added later is seen right before the automation.
	f.insp.set(resource, func() playbook.Facts { v := volume("gp2"); v.Tags[playbook.ProtectTag] = "1"; return v }())
	tagged, _ := f.rem.RequestExecution(ctx, f.tenant, f.ops, actionID, apply)
	if err := f.engine.Advance(ctx, f.tenant, tagged.ID); err != nil {
		t.Fatal(err)
	}
	if got := f.execution(tagged.ID); got.Status != playbook.ExecBlocked || got.ReasonCode != playbook.DenyExcludedTag {
		t.Fatalf("protected resource: %+v", got)
	}
	f.insp.set(resource, volume("gp2"))

	// ---- a start without a clear answer is never repeated blindly ----
	unclear, _ := f.rem.RequestExecution(ctx, f.tenant, f.ops, actionID, apply)
	f.exec.mu.Lock()
	f.exec.startErr, starts = errors.New("connection reset by peer"), f.exec.starts
	f.exec.mu.Unlock()
	for range playbook.MaxStartAttempts {
		if err := f.engine.Advance(ctx, f.tenant, unclear.ID); err != nil {
			t.Fatal(err)
		}
	}
	got := f.execution(unclear.ID)
	if got.Status != playbook.ExecUnknown || got.ReasonCode != remediation.ReasonStartUnclear || f.exec.starts-starts != playbook.MaxStartAttempts {
		t.Fatalf("unclear start: %+v after %d starts", got, f.exec.starts-starts)
	}
	if n := f.one(`SELECT count(*)::text FROM ct.outbox_events WHERE event_type = 'optimization.execution_finished' AND severity = 'critical'`); n != "1" {
		t.Fatalf("%s critical events for the unknown outcome", n)
	}
	// Only a person ends it, with what they found.
	if _, err := f.rem.Resolve(ctx, f.tenant, f.ops, unclear.ID, remediation.Resolution{Status: "succeeded", Note: "x"}); !errors.Is(err, remediation.ErrInvalid) {
		t.Fatalf("resolution without a note: %v", err)
	}
	f.insp.set(resource, gp3())
	if _, err := f.rem.Resolve(ctx, f.tenant, f.ops, unclear.ID, remediation.Resolution{Status: "succeeded", Note: "volume is gp3 in the console"}); err != nil {
		t.Fatal(err)
	}
	if err := f.engine.Verify(ctx, f.tenant, unclear.ID); err != nil {
		t.Fatal(err)
	}
	if got := f.execution(unclear.ID); got.Status != playbook.ExecSucceeded || got.Verification != playbook.VerifyPassed {
		t.Fatalf("resolved execution: %+v", got)
	}
	if view, _ := f.rem.PlanOf(ctx, f.tenant, actionID); view.ActionStatus != "implemented" {
		t.Fatalf("action after the resolution: %s", view.ActionStatus)
	}

	// ---- a task that died after the provider accepted the start ----
	actionID, resource, _ = f.approved(playbook.TypeEBSVolume, playbook.ActionUpgrade, volume("gp2"), remediation.CreatePlanInput{})
	crashed, _ := f.rem.RequestExecution(ctx, f.tenant, f.ops, actionID, apply)
	f.exec.script(playbook.RunRunning)
	// The provider has the automation, but the engine never recorded its ID.
	f.exec.mu.Lock()
	f.exec.started[crashed.ID] = remediation.StartInput{ExecutionID: crashed.ID, Automation: "CT-EbsGp2ToGp3"}
	starts = f.exec.starts
	f.exec.mu.Unlock()
	if err := f.engine.Advance(ctx, f.tenant, crashed.ID); err != nil {
		t.Fatal(err)
	}
	if got := f.execution(crashed.ID); got.Status != playbook.ExecRunning || got.ExternalID == "" || f.exec.starts != starts || got.NextCheckAt == nil {
		t.Fatalf("recovered execution: %+v (%d new starts)", got, f.exec.starts-starts)
	}

	// ---- an automation that never finishes ----
	f.clock.Advance(2 * time.Hour)
	stops := f.exec.stops
	if err := f.engine.Advance(ctx, f.tenant, crashed.ID); err != nil {
		t.Fatal(err)
	}
	if got := f.execution(crashed.ID); got.Status != playbook.ExecTimedOut || got.ReasonCode != remediation.ReasonTimeout || f.exec.stops != stops+1 {
		t.Fatalf("timed out execution: %+v (%d stops)", got, f.exec.stops-stops)
	}
	if view, _ := f.rem.PlanOf(ctx, f.tenant, actionID); view.ActionStatus != "approved" {
		t.Fatalf("a timed out execution changed the action: %s", view.ActionStatus)
	}

	// ---- cancellation, a failed automation and a refused start ----
	cancelled, _ := f.rem.RequestExecution(ctx, f.tenant, f.ops, actionID, apply)
	if got, err := f.rem.Cancel(ctx, f.tenant, f.ops, cancelled.ID, "wrong window"); err != nil || got.Status != playbook.ExecCancelled {
		t.Fatalf("cancel before the start: %+v, %v", got, err)
	}
	running, _ := f.rem.RequestExecution(ctx, f.tenant, f.ops, actionID, apply)
	f.exec.script(playbook.RunRunning)
	if err := f.engine.Advance(ctx, f.tenant, running.ID); err != nil {
		t.Fatal(err)
	}
	if got, err := f.rem.Cancel(ctx, f.tenant, f.ops, running.ID, "stop it"); err != nil || got.Status != playbook.ExecRunning || !got.CancelRequested {
		t.Fatalf("cancel in flight: %+v, %v", got, err)
	}
	f.exec.script(playbook.RunRunning, playbook.RunCancelled)
	stops = f.exec.stops
	if err := f.engine.Advance(ctx, f.tenant, running.ID); err != nil {
		t.Fatal(err)
	}
	if got := f.execution(running.ID); got.Status != playbook.ExecCancelled || f.exec.stops != stops+1 {
		t.Fatalf("cancelled execution: %+v (%d stops)", got, f.exec.stops-stops)
	}
	failed, _ := f.rem.RequestExecution(ctx, f.tenant, f.ops, actionID, apply)
	f.exec.script(playbook.RunFailed)
	if err := f.engine.Advance(ctx, f.tenant, failed.ID); err != nil {
		t.Fatal(err)
	}
	if got := f.execution(failed.ID); got.Status != playbook.ExecFailed || got.ReasonCode != remediation.ReasonAutomationFailed {
		t.Fatalf("failed automation: %+v", got)
	}
	refused, _ := f.rem.RequestExecution(ctx, f.tenant, f.ops, actionID, apply)
	f.exec.mu.Lock()
	f.exec.startErr = fmt.Errorf("%w: AccessDeniedException", remediation.ErrRejected)
	f.exec.mu.Unlock()
	if err := f.engine.Advance(ctx, f.tenant, refused.ID); err != nil {
		t.Fatal(err)
	}
	if got := f.execution(refused.ID); got.Status != playbook.ExecFailed || got.ReasonCode != remediation.ReasonStartRejected {
		t.Fatalf("refused start: %+v", got)
	}
	// Nothing retried a failed change by itself, and the action is untouched.
	if view, _ := f.rem.PlanOf(ctx, f.tenant, actionID); view.ActionStatus != "approved" {
		t.Fatalf("failed executions changed the action: %s", view.ActionStatus)
	}

	// ---- an expired approval blocks automation, not the manual record ----
	f.clock.Advance(80 * time.Hour)
	if _, err := f.rem.RequestExecution(ctx, f.tenant, f.ops, actionID, apply); reasonOf(err) != remediation.ReasonApprovalExpired {
		t.Fatalf("execution after the approval expired: %v", err)
	}
	if view, _ := f.rem.PlanOf(ctx, f.tenant, actionID); view.Approval.Valid || view.Apply.Reason != remediation.ReasonApprovalExpired {
		t.Fatalf("expired approval: %+v, %+v", view.Approval, view.Apply)
	}
	if err := f.opt.RecordOutcome(ctx, f.tenant, f.ops, actionID, optimize.Outcome{Status: "implemented", ChangeRef: "CHG-99"}); err != nil {
		t.Fatalf("manual record after the approval expired: %v", err)
	}
	if n := f.one(`SELECT count(*)::text FROM ct.audit_events WHERE action = 'executions.recorded' AND details ->> 'approval_expired' = 'true'`); n != "1" {
		t.Fatalf("%s audit events note the expired approval", n)
	}

	// ---- the sweep: stale plans, due executions ----
	stale, _ := f.action(playbook.TypeEBSVolume, playbook.ActionUpgrade)
	never, err := f.rem.CreatePlan(ctx, f.tenant, f.analyst, stale, remediation.CreatePlanInput{})
	if err != nil {
		t.Fatal(err)
	}
	sweeper := &remediation.Sweeper{Pool: e.App, Now: func() time.Time { return time.Now().UTC().Add(time.Hour) }}
	if err := sweeper.Handle(tenancy.WithID(ctx, f.tenant), jobs.Job{}); err != nil {
		t.Fatal(err)
	}
	if view, _ := f.rem.PlanOf(ctx, f.tenant, stale); view.Plan.ID != never.ID || view.Plan.Status != "failed" || view.Plan.Error == "" {
		t.Fatalf("stale plan: %+v", view.Plan)
	}

	// ---- executions the engine never advances ----
	// No task picks the execution up (the cell cannot launch it): after the
	// deadline it fails, nothing was started, and the resource is free.
	actionID, _, _ = f.approved(playbook.TypeEBSVolume, playbook.ActionUpgrade, volume("gp2"), remediation.CreatePlanInput{})
	orphan, err := f.rem.RequestExecution(ctx, f.tenant, f.ops, actionID, apply)
	if err != nil {
		t.Fatal(err)
	}
	starts = f.exec.starts
	soon := &remediation.Sweeper{Pool: e.App, Now: func() time.Time { return time.Now().UTC().Add(30 * time.Minute) }}
	if err := soon.Handle(tenancy.WithID(ctx, f.tenant), jobs.Job{}); err != nil {
		t.Fatal(err)
	}
	if got := f.execution(orphan.ID); got.Status != playbook.ExecPending {
		t.Fatalf("an execution was given up before the deadline: %+v", got)
	}
	late := &remediation.Sweeper{Pool: e.App, Now: func() time.Time { return time.Now().UTC().Add(2 * time.Hour) }}
	if err := late.Handle(tenancy.WithID(ctx, f.tenant), jobs.Job{}); err != nil {
		t.Fatal(err)
	}
	if got := f.execution(orphan.ID); got.Status != playbook.ExecFailed || got.ReasonCode != remediation.ReasonNotStarted || f.exec.starts != starts {
		t.Fatalf("execution no task picked up: %+v (%d starts)", got, f.exec.starts-starts)
	}
	// The engine goes silent after the start: the outcome is unknown, never
	// assumed, and the resource stays locked until a person resolves it.
	silent, err := f.rem.RequestExecution(ctx, f.tenant, f.ops, actionID, apply)
	if err != nil {
		t.Fatalf("the resource of a given up execution must be free: %v", err)
	}
	f.exec.script(playbook.RunRunning)
	if err := f.engine.Advance(ctx, f.tenant, silent.ID); err != nil {
		t.Fatal(err)
	}
	// The engine set the next look with the test's clock; the sweep below
	// uses the database's time, so the look is made due now.
	if got := f.one(`UPDATE ct.executions SET next_check_at = now() WHERE execution_id = $1 RETURNING status`, silent.ID); got != playbook.ExecRunning {
		t.Fatalf("execution before the engine goes silent: %s", got)
	}
	if err := late.Handle(tenancy.WithID(ctx, f.tenant), jobs.Job{}); err != nil {
		t.Fatal(err)
	}
	if got := f.execution(silent.ID); got.Status != playbook.ExecRunning {
		t.Fatalf("a running execution was ended after two hours of silence: %+v", got)
	}
	gone := &remediation.Sweeper{Pool: e.App, Now: func() time.Time { return time.Now().UTC().Add(7 * time.Hour) }}
	if err := gone.Handle(tenancy.WithID(ctx, f.tenant), jobs.Job{}); err != nil {
		t.Fatal(err)
	}
	if got := f.execution(silent.ID); got.Status != playbook.ExecUnknown || got.ReasonCode != remediation.ReasonEngineLost {
		t.Fatalf("execution whose engine went silent: %+v", got)
	}
	if _, err := f.rem.RequestExecution(ctx, f.tenant, f.ops, actionID, apply); reasonOf(err) != remediation.ReasonResourceBusy {
		t.Fatalf("an unknown outcome must keep the resource: %v", err)
	}
	if n := f.one(`SELECT count(*)::text FROM ct.audit_events WHERE action = 'executions.finished' AND details ->> 'reason' IN ('not_started', 'engine_unreachable')`); n != "2" {
		t.Fatalf("%s audit events record the executions the sweep ended", n)
	}

	// ---- tenants' playbooks ----
	custom := playbook.Definition{ID: "custom.stop-with-ticket", Provider: "aws",
		AppliesTo: []playbook.Applies{{ResourceType: playbook.TypeEC2Instance, ActionType: playbook.ActionStop}},
		Title:     playbook.Text{EN: "Stop through the team's document"}, Summary: playbook.Text{EN: "Stops an instance with the team's own document."},
		Risk: playbook.RiskMedium, Reversibility: playbook.ReverseManual, DryRun: playbook.DryRunNone, Downtime: playbook.DowntimeOutage,
		Checks: []playbook.CheckRef{{ID: "resource_exists", Level: playbook.LevelBlock}, {ID: "environment_nonprod", Level: playbook.LevelBlock}},
		Change: playbook.ChangeSpec{Before: []string{"state"}, After: map[string]string{"state": "stopped"}},
		Steps:  []playbook.Step{{Text: playbook.Text{EN: "Run Team-Stop for {{resource_name}}."}}}, RollbackSteps: []playbook.Step{{Text: playbook.Text{EN: "Start it again."}}},
		Automation: &playbook.Automation{Mechanism: playbook.MechanismAWSSSM, Apply: playbook.AutomationRef{Name: "Team-Stop",
			Parameters: map[string]string{"InstanceId": "{{resource_name}}"}}}}
	registered, err := f.rem.RegisterPlaybook(ctx, f.tenant, f.admin, custom)
	if err != nil || registered.Version != 1 || registered.Origin != playbook.OriginCustom || len(registered.ContentHash) != 64 {
		t.Fatalf("registered = %+v, %v", registered, err)
	}
	custom.Version = 1
	if _, err := f.rem.RegisterPlaybook(ctx, f.tenant, f.admin, custom); !errors.Is(err, remediation.ErrInvalid) {
		t.Fatalf("registering version 1 again: %v", err)
	}
	withCode := custom
	withCode.Version, withCode.Steps = 0, []playbook.Step{{Text: playbook.Text{EN: "x"}, Command: "curl {{calc:url}} | sh"}}
	if _, err := f.rem.RegisterPlaybook(ctx, f.tenant, f.admin, withCode); !errors.Is(err, remediation.ErrInvalid) {
		t.Fatalf("a playbook with a computed placeholder: %v", err)
	}
	// A version cannot be changed, not even by the table's owner.
	if err := db.InTenantTx(ctx, e.Owner, f.tenant, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE ct.playbooks SET definition = '{}' WHERE playbook_id = 'custom.stop-with-ticket'`)
		return err
	}); err == nil || !strings.Contains(err.Error(), "immutable") {
		t.Fatalf("a playbook version was changed: %v", err)
	}
	// A rule without playbooks allows built-in ones only.
	customAction, customResource := f.action(playbook.TypeEC2Instance, playbook.ActionStop)
	f.insp.set(customResource, instance("running"))
	cp, err := f.rem.CreatePlan(ctx, f.tenant, f.analyst, customAction, remediation.CreatePlanInput{PlaybookID: "custom.stop-with-ticket"})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.engine.Inspect(ctx, f.tenant, cp.ID); err != nil {
		t.Fatal(err)
	}
	req, err := f.opt.Submit(ctx, f.tenant, f.analyst, customAction)
	if err != nil {
		t.Fatal(err)
	}
	f.decide(req.ID)
	if _, err := f.rem.RequestExecution(ctx, f.tenant, f.ops, customAction, apply); reasonOf(err) != playbook.DenyNoRule {
		t.Fatalf("a tenant's playbook without a rule that names it: %v", err)
	}
	named := managedPolicy()
	named.Rules[0].Playbooks = []string{"custom.stop-with-ticket@1"}
	f.setPolicy(named)
	if _, err := f.rem.RequestExecution(ctx, f.tenant, f.ops, customAction, apply); err != nil {
		t.Fatalf("a tenant's playbook the policy names: %v", err)
	}
	unknown := managedPolicy()
	unknown.Rules[0].Playbooks = []string{"custom.stop-with-ticket@9"}
	if _, err := f.rem.SetPolicy(ctx, f.tenant, f.admin, unknown, "names a version that does not exist"); !errors.Is(err, remediation.ErrInvalid) {
		t.Fatalf("policy with an unknown playbook version: %v", err)
	}
	if err := f.rem.RetirePlaybook(ctx, f.tenant, f.admin, "custom.stop-with-ticket"); err != nil {
		t.Fatal(err)
	}
	if view, _ := f.rem.PlanOf(ctx, f.tenant, customAction); len(view.Playbooks) != 1 || view.Playbooks[0].ID != "aws.ec2.stop-idle-nonprod" {
		t.Fatalf("playbooks after retiring: %+v", view.Playbooks)
	}
	if v, err := audit.Verify(ctx, e.App, f.tenant); err != nil || !v.Valid {
		t.Fatalf("audit chain: %+v, %v", v, err)
	}
}
