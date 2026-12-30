package remediation

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/hungxqt/cost-telemetry/internal/audit"
	"github.com/hungxqt/cost-telemetry/internal/db"
	"github.com/hungxqt/cost-telemetry/internal/db/dbgen"
	"github.com/hungxqt/cost-telemetry/internal/events"
	"github.com/hungxqt/cost-telemetry/internal/identity"
	"github.com/hungxqt/cost-telemetry/internal/playbook"
	"github.com/hungxqt/cost-telemetry/internal/rbac"
	"github.com/hungxqt/cost-telemetry/internal/sources"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

// KindExecutionPolicy is the approval kind of an execution policy version
// that allows automation, or replaces one that does.
const KindExecutionPolicy = "execution_policy"

// PolicyVersion is a version of the execution policy.
type PolicyVersion struct {
	Version           int32           `json:"version"`
	Policy            playbook.Policy `json:"policy"`
	Status            string          `json:"status"`
	Reason            string          `json:"reason"`
	CreatedBy         string          `json:"created_by,omitempty"`
	CreatedAt         *time.Time      `json:"created_at,omitempty"`
	ApprovalRequestID *string         `json:"approval_request_id,omitempty"`
	ActivatedAt       *time.Time      `json:"activated_at,omitempty"`
}

// PolicyView is the policy in force and the version waiting for approval.
type PolicyView struct {
	Active  PolicyVersion  `json:"active"`
	Pending *PolicyVersion `json:"pending,omitempty"`
}

func toVersion(r dbgen.CtExecutionPolicy) (PolicyVersion, error) {
	v := PolicyVersion{Version: r.Version, Status: r.Status, Reason: r.Reason, CreatedBy: r.CreatedBy, CreatedAt: &r.CreatedAt,
		ApprovalRequestID: r.ApprovalRequestID, ActivatedAt: r.ActivatedAt}
	if err := json.Unmarshal(r.Policy, &v.Policy); err != nil {
		return v, fmt.Errorf("remediation: policy version %d is unreadable: %w", r.Version, err)
	}
	v.Policy = v.Policy.Normalize()
	return v, nil
}

// Policy returns the execution policy. A tenant that never saved one has
// the read-only default, shown as version 0.
func (s *Service) Policy(ctx context.Context, tenant tenancy.ID) (PolicyView, error) {
	if err := s.enabled(); err != nil {
		return PolicyView{}, err
	}
	out := PolicyView{Active: PolicyVersion{Policy: playbook.DefaultPolicy(), Status: "active", Reason: "default"}}
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		row, err := q.GetActiveExecutionPolicy(ctx)
		switch {
		case err == nil:
			if out.Active, err = toVersion(row); err != nil {
				return err
			}
		case !db.IsNotFound(err):
			return err
		}
		pending, err := q.GetPendingExecutionPolicy(ctx)
		switch {
		case err == nil:
			v, err := toVersion(pending)
			if err != nil {
				return err
			}
			out.Pending = &v
		case !db.IsNotFound(err):
			return err
		}
		return nil
	})
	return out, err
}

type policyPayload struct {
	Version int32  `json:"version"`
	Mode    string `json:"mode"`
	From    string `json:"from_mode"`
	Rules   int    `json:"rules"`
}

// SetPolicy saves a new version of the execution policy. A version that
// allows automation, or replaces one that does, takes effect only after a
// second person approves it; until then the active version stays in force.
// Moving between read-only and assisted takes effect at once.
func (s *Service) SetPolicy(ctx context.Context, tenant tenancy.ID, actor identity.Actor, p playbook.Policy, reason string) (PolicyView, error) {
	if err := s.enabled(); err != nil {
		return PolicyView{}, err
	}
	reason = strings.TrimSpace(reason)
	if len(reason) < 3 || len(reason) > 1000 {
		return PolicyView{}, fmt.Errorf("%w: a reason of 3-1000 characters is required", ErrInvalid)
	}
	p = p.Normalize()
	if err := p.Validate(); err != nil {
		return PolicyView{}, fmt.Errorf("%w: %s", ErrInvalid, strings.TrimPrefix(err.Error(), playbook.ErrInvalid.Error()+": "))
	}
	if p.Mode == playbook.ModeManaged && s.Mode != playbook.ModeManaged {
		return PolicyView{}, denied(playbook.DenyDeployment, "managed remediation is not enabled in this deployment")
	}
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		active, _, err := loadPolicy(ctx, q)
		if err != nil {
			return err
		}
		if _, err := q.GetPendingExecutionPolicy(ctx); err == nil {
			return fmt.Errorf("%w: a policy version is waiting for approval; it must be decided first", ErrState)
		} else if !db.IsNotFound(err) {
			return err
		}
		// A managed policy names the tenant's playbooks by exact version;
		// each must exist and be active.
		for i, r := range p.Rules {
			for _, ref := range r.Playbooks {
				id, ver, _ := strings.Cut(ref, "@")
				var version int32
				if ver != "" {
					if _, err := fmt.Sscanf(ver, "%d", &version); err != nil {
						return fmt.Errorf("%w: rules[%d].playbooks: %q", ErrInvalid, i, ref)
					}
				}
				if _, status, err := resolve(ctx, q, id, version); err != nil || status != "active" {
					return fmt.Errorf("%w: rules[%d].playbooks: %q is not an active playbook version", ErrInvalid, i, ref)
				}
			}
		}
		version, err := q.NextExecutionPolicyVersion(ctx)
		if err != nil {
			return err
		}
		insert := dbgen.InsertExecutionPolicyParams{Version: version, Policy: mustJSON(p), Mode: p.Mode, Status: "active", Reason: reason,
			CreatedBy: actor.UserID}
		details := map[string]any{"version": version, "mode": p.Mode, "from_mode": active.Mode, "rules": len(p.Rules), "reason": reason}
		if playbook.TouchesManaged(active, p) {
			summary := fmt.Sprintf("Execution policy v%d: %s -> %s, %d rule(s). %s", version, active.Mode, p.Mode, len(p.Rules), reason)
			req, err := s.Identity.RequestApproval(ctx, q, actor, KindExecutionPolicy, summary,
				policyPayload{Version: version, Mode: p.Mode, From: active.Mode, Rules: len(p.Rules)})
			if err != nil {
				return err
			}
			insert.Status, insert.ApprovalRequestID = "pending", &req.ID
			details["approval_request_id"] = req.ID
		} else if err := q.SupersedeActiveExecutionPolicy(ctx); err != nil {
			return err
		}
		if _, err := q.InsertExecutionPolicy(ctx, insert); err != nil {
			if db.IsUniqueViolation(err) {
				return fmt.Errorf("%w: the policy was changed meanwhile; read it again", ErrState)
			}
			return err
		}
		action := "remediation.policy_activated"
		if insert.Status == "pending" {
			action = "remediation.policy_proposed"
		}
		return audit.Record(ctx, q, userEvent(actor, action, "execution_policy", fmt.Sprint(version), details))
	})
	if err != nil {
		return PolicyView{}, err
	}
	return s.Policy(ctx, tenant)
}

// ApprovalKind is the maker-checker handler of execution policy versions.
// The checker needs remediation:approve and is never the maker.
func (s *Service) ApprovalKind() identity.ApprovalKind {
	return identity.ApprovalKind{Permission: rbac.RemediationApprove, Apply: s.applyPolicyDecision}
}

func (s *Service) applyPolicyDecision(ctx context.Context, q *dbgen.Queries, actor identity.Actor, req identity.Approval, approved bool) error {
	var p policyPayload
	if err := json.Unmarshal(req.Payload, &p); err != nil {
		return err
	}
	row, err := q.GetExecutionPolicyForUpdate(ctx, p.Version)
	if err != nil {
		return err
	}
	if row.CreatedBy == actor.UserID {
		return identity.ErrSelfApproval
	}
	if row.Status != "pending" || row.ApprovalRequestID == nil || *row.ApprovalRequestID != req.ID {
		return identity.ErrNotPending
	}
	status, action := "rejected", "remediation.policy_rejected"
	if approved {
		// The deployment may have changed since the version was proposed.
		if row.Mode == playbook.ModeManaged && s.Mode != playbook.ModeManaged {
			return fmt.Errorf("%w: managed remediation is not enabled in this deployment", identity.ErrNotPending)
		}
		status, action = "active", "remediation.policy_activated"
		if err := q.SupersedeActiveExecutionPolicy(ctx); err != nil {
			return err
		}
	}
	if n, err := q.SetExecutionPolicyStatus(ctx, dbgen.SetExecutionPolicyStatusParams{Status: status, Version: p.Version}); err != nil || n == 0 {
		if err == nil {
			err = identity.ErrNotPending
		}
		return err
	}
	return audit.Record(ctx, q, userEvent(actor, action, "execution_policy", fmt.Sprint(p.Version), map[string]any{
		"version": p.Version, "mode": row.Mode, "approval_request_id": req.ID, "proposed_by": row.CreatedBy}))
}

// SetKillSwitch turns the tenant's kill switch on or off. On takes effect at
// once and needs only remediation:stop, so that anyone on call can stop new
// automation; off also needs remediation:manage. The switch stops new
// executions at both gates. It does not stop an automation that is already
// running in the customer's account: that is a cancellation.
func (s *Service) SetKillSwitch(ctx context.Context, tenant tenancy.ID, actor identity.Actor, perms map[rbac.Permission]bool, on bool, reason string) (KillSwitch, error) {
	if err := s.enabled(); err != nil {
		return KillSwitch{}, err
	}
	reason = strings.TrimSpace(reason)
	if len(reason) < 3 || len(reason) > 500 {
		return KillSwitch{}, fmt.Errorf("%w: a reason of 3-500 characters is required", ErrInvalid)
	}
	if !on && !perms[rbac.RemediationManage] {
		return KillSwitch{}, fmt.Errorf("%w: turning the kill switch off needs remediation:manage", ErrForbidden)
	}
	now := s.now()
	k := KillSwitch{On: on, Reason: reason, By: actor.UserID, At: &now}
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		if _, err := q.UpsertTenantSetting(ctx, dbgen.UpsertTenantSettingParams{Key: KillSwitchSetting, Value: mustJSON(k)}); err != nil {
			return err
		}
		action, severity := "remediation.kill_switch_off", events.Info
		if on {
			action, severity = "remediation.kill_switch_on", events.Critical
		}
		if err := audit.Record(ctx, q, userEvent(actor, action, "tenant", tenant.String(), map[string]any{"reason": reason})); err != nil {
			return err
		}
		_, err := events.Emit(ctx, q, events.Event{Type: EventKillSwitch, Severity: severity, SubjectType: "tenant", SubjectID: tenant.String(),
			Payload: map[string]any{"on": on, "reason": reason}})
		return err
	})
	if err == nil && s.Logger != nil {
		s.Logger.WarnContext(ctx, "remediation kill switch changed", "on", on, "tenant_id", tenant.String(), "alarm", "remediation_kill_switch")
	}
	return k, err
}

// ---- connections ----------------------------------------------------------------

// Connection is a remediation connection as the API shows it. ExternalID is
// returned once, when the connection is created.
type Connection struct {
	ID         string            `json:"connection_id"`
	Provider   string            `json:"provider"`
	AccountID  string            `json:"account_id"`
	SourceID   string            `json:"source_id"`
	Mechanism  string            `json:"mechanism"`
	Regions    []string          `json:"regions"`
	Config     map[string]string `json:"config"`
	Enabled    bool              `json:"enabled"`
	ExternalID string            `json:"external_id,omitempty"`
	CreatedAt  time.Time         `json:"created_at"`
	UpdatedAt  time.Time         `json:"updated_at"`
}

func toConnection(r dbgen.CtRemediationConnection) Connection {
	c := Connection{ID: r.ConnectionID, Provider: r.Provider, AccountID: r.AccountID, SourceID: r.SourceID, Mechanism: r.Mechanism,
		Regions: r.Regions, Config: map[string]string{}, Enabled: r.Enabled, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt}
	_ = json.Unmarshal(r.Config, &c.Config)
	if c.Regions == nil {
		c.Regions = []string{}
	}
	return c
}

// ConnectionInput creates or changes a connection.
type ConnectionInput struct {
	Provider  string            `json:"provider"`
	AccountID string            `json:"account_id"`
	SourceID  string            `json:"source_id"`
	Regions   []string          `json:"regions"`
	Config    map[string]string `json:"config"`
	Enabled   *bool             `json:"enabled"`
}

var (
	awsAccount    = regexp.MustCompile(`^[0-9]{12}$`)
	guid          = regexp.MustCompile(`^[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$`)
	gcpProject    = regexp.MustCompile(`^[a-z][a-z0-9-]{4,28}[a-z0-9]$`)
	regionName    = regexp.MustCompile(`^[a-z][a-z0-9-]{1,40}$`)
	roleName      = regexp.MustCompile(`^ct-remediation-trigger[A-Za-z0-9+=,.@_-]{0,40}$`)
	documentName  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{2,127}$`)
	documentVer   = regexp.MustCompile(`^[1-9][0-9]{0,5}$`)
	azureName     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.()-]{0,89}$`)
	gcpLocation   = regexp.MustCompile(`^[a-z]+-[a-z]+[0-9]+$`)
	serviceAcct   = regexp.MustCompile(`^[a-z][a-z0-9-]{4,28}[a-z0-9]@[a-z][a-z0-9-]{4,28}[a-z0-9]\.iam\.gserviceaccount\.com$`)
	documentsKey  = "document_versions"
	mechanismOf   = map[string]string{"aws": playbook.MechanismAWSSSM, "azure": playbook.MechanismAzureRunbook, "gcp": playbook.MechanismGCPWorkflow}
	connectionKey = map[string][]string{
		// trigger_role_name: the role the cell assumes; document_versions: a
		// JSON object, document name -> pinned version.
		playbook.MechanismAWSSSM: {"trigger_role_name", documentsKey},
		// client_id: the identity that starts runbooks, different from the
		// one that reads.
		playbook.MechanismAzureRunbook: {"resource_group", "automation_account", "client_id"},
		// service_account: impersonated to start workflows. workflow_project:
		// the project of the workflows when it is not the connection's
		// project, so that they can live in a project of their own.
		playbook.MechanismGCPWorkflow: {"location", "service_account", "workflow_project"},
	}
)

// DocumentVersions decodes the pinned versions of an AWS connection.
func DocumentVersions(config map[string]string) (map[string]string, error) {
	out := map[string]string{}
	if config[documentsKey] == "" {
		return out, nil
	}
	if err := json.Unmarshal([]byte(config[documentsKey]), &out); err != nil {
		return nil, fmt.Errorf("document_versions must be a JSON object of document name to version")
	}
	return out, nil
}

func validateConnection(in *ConnectionInput) error {
	mech, ok := mechanismOf[in.Provider]
	if !ok {
		return fmt.Errorf("%w: provider must be aws, azure or gcp", ErrInvalid)
	}
	account := map[string]*regexp.Regexp{"aws": awsAccount, "azure": guid, "gcp": gcpProject}[in.Provider]
	if !account.MatchString(in.AccountID) {
		return fmt.Errorf("%w: account_id is not an AWS account ID, an Azure subscription ID or a Google Cloud project ID", ErrInvalid)
	}
	if len(in.Regions) > 50 {
		return fmt.Errorf("%w: at most 50 regions", ErrInvalid)
	}
	for _, r := range in.Regions {
		if !regionName.MatchString(r) {
			return fmt.Errorf("%w: %q is not a region", ErrInvalid, r)
		}
	}
	if in.Regions == nil {
		in.Regions = []string{}
	}
	slices.Sort(in.Regions)
	in.Regions = slices.Compact(in.Regions)
	for k := range in.Config {
		if !slices.Contains(connectionKey[mech], k) {
			return fmt.Errorf("%w: config has no key %q for %s (allowed: %s)", ErrInvalid, k, mech, strings.Join(connectionKey[mech], ", "))
		}
	}
	bad := func(key, what string) error { return fmt.Errorf("%w: config.%s must be %s", ErrInvalid, key, what) }
	switch mech {
	case playbook.MechanismAWSSSM:
		if in.Config["trigger_role_name"] == "" {
			in.Config["trigger_role_name"] = "ct-remediation-trigger"
		}
		if !roleName.MatchString(in.Config["trigger_role_name"]) {
			return bad("trigger_role_name", "a role name that starts with ct-remediation-trigger")
		}
		docs, err := DocumentVersions(in.Config)
		if err != nil {
			return fmt.Errorf("%w: %s", ErrInvalid, err.Error())
		}
		if len(docs) > 50 {
			return bad(documentsKey, "at most 50 documents")
		}
		for name, v := range docs {
			// A number, never $DEFAULT or $LATEST: the customer approved one
			// version, and the trigger role's policy names it.
			if !documentName.MatchString(name) || !documentVer.MatchString(v) {
				return bad(documentsKey, "document names with a numeric version, for example {\"CT-EbsGp2ToGp3\": \"1\"}")
			}
		}
		in.Config[documentsKey] = string(mustJSON(docs))
	case playbook.MechanismAzureRunbook:
		if !azureName.MatchString(in.Config["resource_group"]) || !azureName.MatchString(in.Config["automation_account"]) {
			return bad("resource_group and automation_account", "the names of the Automation account and its resource group")
		}
		if !guid.MatchString(in.Config["client_id"]) {
			return bad("client_id", "the client ID of the identity that starts runbooks")
		}
	case playbook.MechanismGCPWorkflow:
		if !gcpLocation.MatchString(in.Config["location"]) {
			return bad("location", "a Workflows location such as asia-southeast1")
		}
		if !serviceAcct.MatchString(in.Config["service_account"]) {
			return bad("service_account", "the e-mail of the service account that starts workflows")
		}
		if p, ok := in.Config["workflow_project"]; ok && !gcpProject.MatchString(p) {
			return bad("workflow_project", "the ID of the project that holds the workflows")
		}
	}
	return nil
}

// Connections lists the tenant's remediation connections.
func (s *Service) Connections(ctx context.Context, tenant tenancy.ID) ([]Connection, error) {
	if err := s.enabled(); err != nil {
		return nil, err
	}
	out := []Connection{}
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		rows, err := q.ListRemediationConnections(ctx)
		for _, r := range rows {
			out = append(out, toConnection(r))
		}
		return err
	})
	return out, err
}

// CreateConnection records where the customer's automation of one account
// is reached. For AWS it generates the ExternalId of the trigger role's
// trust policy, different from the data source's, and returns it this once.
func (s *Service) CreateConnection(ctx context.Context, tenant tenancy.ID, actor identity.Actor, in ConnectionInput) (Connection, error) {
	if err := s.enabled(); err != nil {
		return Connection{}, err
	}
	if s.Mode != playbook.ModeManaged {
		return Connection{}, denied(playbook.DenyDeployment, "managed remediation is not enabled in this deployment")
	}
	if in.Config == nil {
		in.Config = map[string]string{}
	}
	if err := validateConnection(&in); err != nil {
		return Connection{}, err
	}
	var out Connection
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		src, err := q.GetDataSource(ctx, in.SourceID)
		if db.IsNotFound(err) || (err == nil && src.Provider != in.Provider) {
			return fmt.Errorf("%w: source_id must be a %s data source of the tenant", ErrInvalid, in.Provider)
		}
		if err != nil {
			return err
		}
		var external *string
		if in.Provider == "aws" {
			id := sources.NewExternalID()
			external = &id
		}
		row, err := q.InsertRemediationConnection(ctx, dbgen.InsertRemediationConnectionParams{Provider: in.Provider, AccountID: in.AccountID,
			SourceID: in.SourceID, Mechanism: mechanismOf[in.Provider], Regions: in.Regions, ExternalID: external,
			Config: mustJSON(in.Config), CreatedBy: actor.UserID})
		if db.IsUniqueViolation(err) {
			return fmt.Errorf("%w: account %s already has a connection", ErrState, in.AccountID)
		}
		if err != nil {
			return err
		}
		out = toConnection(row)
		out.ExternalID = deref(external)
		// The ExternalId is a shared secret of the trust policy: not audited.
		return audit.Record(ctx, q, userEvent(actor, "remediation.connection_created", "remediation_connection", row.ConnectionID, map[string]any{
			"provider": in.Provider, "account_id": in.AccountID, "mechanism": row.Mechanism, "regions": in.Regions, "source_id": in.SourceID}))
	})
	return out, err
}

// UpdateConnection changes the regions, the configuration or whether the
// connection is enabled. The account and the ExternalId never change.
func (s *Service) UpdateConnection(ctx context.Context, tenant tenancy.ID, actor identity.Actor, id string, in ConnectionInput) (Connection, error) {
	if err := s.enabled(); err != nil {
		return Connection{}, err
	}
	var out Connection
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		row, err := q.GetRemediationConnection(ctx, id)
		if db.IsNotFound(err) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		cur := toConnection(row)
		in.Provider, in.AccountID = cur.Provider, cur.AccountID
		if in.Regions == nil {
			in.Regions = cur.Regions
		}
		if in.Config == nil {
			in.Config = cur.Config
		}
		enabled := cur.Enabled
		if in.Enabled != nil {
			enabled = *in.Enabled
		}
		if err := validateConnection(&in); err != nil {
			return err
		}
		row, err = q.UpdateRemediationConnection(ctx, dbgen.UpdateRemediationConnectionParams{ConnectionID: id, Regions: in.Regions,
			Config: mustJSON(in.Config), Enabled: enabled})
		if err != nil {
			return err
		}
		out = toConnection(row)
		return audit.Record(ctx, q, userEvent(actor, "remediation.connection_updated", "remediation_connection", id, map[string]any{
			"account_id": cur.AccountID, "regions": in.Regions, "config": in.Config, "enabled": enabled, "was_enabled": cur.Enabled}))
	})
	return out, err
}
