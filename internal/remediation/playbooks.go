package remediation

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/hungxqt/cost-telemetry/internal/audit"
	"github.com/hungxqt/cost-telemetry/internal/db"
	"github.com/hungxqt/cost-telemetry/internal/db/dbgen"
	"github.com/hungxqt/cost-telemetry/internal/identity"
	"github.com/hungxqt/cost-telemetry/internal/playbook"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

// Limits of the tenant's own playbooks.
const (
	maxCustomVersions = 500
	maxMappings       = 200
)

// PlaybookInfo is a playbook as the API shows it.
type PlaybookInfo struct {
	playbook.Definition
	Origin      string     `json:"origin"`
	ContentHash string     `json:"content_hash"`
	Status      string     `json:"status"` // active or retired
	Managed     bool       `json:"managed"`
	Versions    []int32    `json:"versions,omitempty"` // of a tenant's playbook, newest first
	CreatedAt   *time.Time `json:"created_at,omitempty"`
}

func info(d playbook.Definition, status string) PlaybookInfo {
	return PlaybookInfo{Definition: d, Origin: d.Origin(), ContentHash: d.ContentHash(), Status: status, Managed: d.Managed()}
}

func decodeDefinition(row dbgen.CtPlaybook) (playbook.Definition, error) {
	var d playbook.Definition
	if err := json.Unmarshal(row.Definition, &d); err != nil {
		return d, fmt.Errorf("remediation: playbook %s@%d is unreadable: %w", row.PlaybookID, row.Version, err)
	}
	// The stored hash was computed when the version was registered. A row
	// that no longer matches it was changed behind the application.
	if d.ContentHash() != row.ContentHash || d.ID != row.PlaybookID || int32(d.Version) != row.Version { //nolint:gosec // versions are small
		return d, fmt.Errorf("remediation: playbook %s@%d does not match its content hash", row.PlaybookID, row.Version)
	}
	return d, nil
}

// resolve returns one version of a playbook and its status. Version 0 means
// the current one: the library's for a built-in playbook, the newest for a
// tenant's. A built-in playbook exists in one version only, the library's.
func resolve(ctx context.Context, q *dbgen.Queries, id string, version int32) (playbook.Definition, string, error) {
	if playbook.IsBuiltinID(id) {
		d, ok := playbook.BuiltinByID(id)
		if !ok || (version != 0 && int32(d.Version) != version) { //nolint:gosec // versions are small
			return playbook.Definition{}, "", ErrNotFound
		}
		return d, "active", nil
	}
	if version == 0 {
		latest, err := q.LatestPlaybookVersion(ctx, id)
		if err != nil {
			return playbook.Definition{}, "", err
		}
		version = latest
	}
	row, err := q.GetPlaybookVersion(ctx, dbgen.GetPlaybookVersionParams{PlaybookID: id, Version: version})
	if db.IsNotFound(err) {
		return playbook.Definition{}, "", ErrNotFound
	}
	if err != nil {
		return playbook.Definition{}, "", err
	}
	d, err := decodeDefinition(row)
	return d, row.Status, err
}

// library returns the playbooks a plan can be made from: the built-in ones
// and the newest active version of each of the tenant's, in that order.
func library(ctx context.Context, q *dbgen.Queries) ([]playbook.Definition, error) {
	out := playbook.Builtin()
	rows, err := q.ListPlaybookVersions(ctx)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for _, r := range rows { // newest version of each ID first
		if seen[r.PlaybookID] {
			continue
		}
		seen[r.PlaybookID] = true
		if r.Status != "active" {
			continue
		}
		d, err := decodeDefinition(r)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, nil
}

// Playbooks lists the library: built-in playbooks and the tenant's own.
func (s *Service) Playbooks(ctx context.Context, tenant tenancy.ID) ([]PlaybookInfo, error) {
	if err := s.enabled(); err != nil {
		return nil, err
	}
	out := []PlaybookInfo{}
	for _, d := range playbook.Builtin() {
		out = append(out, info(d, "active"))
	}
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		rows, err := q.ListPlaybookVersions(ctx)
		if err != nil {
			return err
		}
		at := map[string]int{}
		for _, r := range rows {
			if i, ok := at[r.PlaybookID]; ok {
				out[i].Versions = append(out[i].Versions, r.Version)
				continue
			}
			d, err := decodeDefinition(r)
			if err != nil {
				return err
			}
			pb := info(d, r.Status)
			pb.Versions, pb.CreatedAt = []int32{r.Version}, &r.CreatedAt
			at[r.PlaybookID] = len(out)
			out = append(out, pb)
		}
		return nil
	})
	return out, err
}

// Playbook returns one version of a playbook; version 0 is the current one.
func (s *Service) Playbook(ctx context.Context, tenant tenancy.ID, id string, version int32) (PlaybookInfo, error) {
	if err := s.enabled(); err != nil {
		return PlaybookInfo{}, err
	}
	var out PlaybookInfo
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		d, status, err := resolve(ctx, q, id, version)
		if err != nil {
			return err
		}
		out = info(d, status)
		return nil
	})
	return out, err
}

// RegisterPlaybook stores a new version of one of the tenant's playbooks.
// The definition is a declaration, validated in full: it names built-in
// checks, uses declared placeholders only and holds no code. Its version
// must be the next one, so a version is never replaced.
func (s *Service) RegisterPlaybook(ctx context.Context, tenant tenancy.ID, actor identity.Actor, d playbook.Definition) (PlaybookInfo, error) {
	if err := s.enabled(); err != nil {
		return PlaybookInfo{}, err
	}
	var out PlaybookInfo
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		if _, err := s.requireAssisted(ctx, q); err != nil {
			return err
		}
		latest, err := q.LatestPlaybookVersion(ctx, d.ID)
		if err != nil {
			return err
		}
		if d.Version == 0 {
			d.Version = int(latest) + 1
		}
		if err := d.Validate(true); err != nil {
			return fmt.Errorf("%w: %s", ErrInvalid, strings.TrimPrefix(err.Error(), playbook.ErrInvalid.Error()+": "))
		}
		if d.Version != int(latest)+1 {
			return fmt.Errorf("%w: the next version of %s is %d", ErrInvalid, d.ID, latest+1)
		}
		rows, err := q.ListPlaybookVersions(ctx)
		if err != nil {
			return err
		}
		if len(rows) >= maxCustomVersions {
			return fmt.Errorf("%w: the tenant already has %d playbook versions", ErrState, len(rows))
		}
		raw, err := json.Marshal(d)
		if err != nil {
			return err
		}
		row, err := q.InsertPlaybook(ctx, dbgen.InsertPlaybookParams{PlaybookID: d.ID, Version: int32(d.Version), Provider: d.Provider, //nolint:gosec // validated above
			Definition: raw, ContentHash: d.ContentHash(), CreatedBy: actor.UserID})
		if db.IsUniqueViolation(err) {
			return fmt.Errorf("%w: version %d of %s was registered meanwhile", ErrState, d.Version, d.ID)
		}
		if err != nil {
			return err
		}
		out = info(d, row.Status)
		out.CreatedAt = &row.CreatedAt
		return audit.Record(ctx, q, userEvent(actor, "playbooks.registered", "playbook", d.Ref(), map[string]any{
			"playbook_id": d.ID, "version": d.Version, "content_hash": row.ContentHash, "provider": d.Provider, "risk": d.Risk,
			"managed": d.Managed()}))
	})
	return out, err
}

// RetirePlaybook stops new plans from using a tenant's playbook. Its
// versions stay for the plans that name them, and no execution starts from
// a retired playbook.
func (s *Service) RetirePlaybook(ctx context.Context, tenant tenancy.ID, actor identity.Actor, id string) error {
	if err := s.enabled(); err != nil {
		return err
	}
	if playbook.IsBuiltinID(id) {
		return fmt.Errorf("%w: a built-in playbook cannot be retired; leave it out of the policy's rules instead", ErrInvalid)
	}
	return db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		n, err := q.RetirePlaybook(ctx, id)
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrNotFound
		}
		return audit.Record(ctx, q, userEvent(actor, "playbooks.retired", "playbook", id, map[string]any{"versions": n}))
	})
}

// Mapping chooses the default playbook of one kind of recommendation and
// parameter values to propose with it.
type Mapping struct {
	Provider     string            `json:"provider"`
	ResourceType string            `json:"resource_type"`
	ActionType   string            `json:"action_type"`
	PlaybookID   string            `json:"playbook_id"`
	Defaults     map[string]string `json:"defaults"`
}

// Mappings returns the tenant's mappings.
func (s *Service) Mappings(ctx context.Context, tenant tenancy.ID) ([]Mapping, error) {
	if err := s.enabled(); err != nil {
		return nil, err
	}
	out := []Mapping{}
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		rows, err := q.ListPlaybookMappings(ctx)
		for _, r := range rows {
			m := Mapping{Provider: r.Provider, ResourceType: r.ResourceType, ActionType: r.ActionType, PlaybookID: r.PlaybookID,
				Defaults: map[string]string{}}
			_ = json.Unmarshal(r.Defaults, &m.Defaults)
			out = append(out, m)
		}
		return err
	})
	return out, err
}

// SetMappings replaces the tenant's mappings. Each must name an active
// playbook that covers the kind of recommendation.
func (s *Service) SetMappings(ctx context.Context, tenant tenancy.ID, actor identity.Actor, list []Mapping) error {
	if err := s.enabled(); err != nil {
		return err
	}
	if len(list) > maxMappings {
		return fmt.Errorf("%w: at most %d mappings", ErrInvalid, maxMappings)
	}
	return db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		if _, err := s.requireAssisted(ctx, q); err != nil {
			return err
		}
		defs, err := library(ctx, q)
		if err != nil {
			return err
		}
		if err := q.DeletePlaybookMappings(ctx); err != nil {
			return err
		}
		seen := map[string]bool{}
		for i, m := range list {
			key := m.Provider + "\x00" + m.ResourceType + "\x00" + m.ActionType
			if seen[key] {
				return fmt.Errorf("%w: mappings[%d] repeats %s %s %s", ErrInvalid, i, m.Provider, m.ResourceType, m.ActionType)
			}
			seen[key] = true
			at := slices.IndexFunc(defs, func(d playbook.Definition) bool { return d.ID == m.PlaybookID })
			if at < 0 {
				return fmt.Errorf("%w: mappings[%d]: no active playbook %q", ErrInvalid, i, m.PlaybookID)
			}
			if !defs[at].AppliesToFinding(m.Provider, m.ResourceType, m.ActionType) {
				return fmt.Errorf("%w: mappings[%d]: playbook %s does not cover %s %s %s", ErrInvalid, i, m.PlaybookID, m.Provider,
					m.ResourceType, m.ActionType)
			}
			if err := playbook.CheckValues(defs[at], m.Defaults); err != nil {
				return fmt.Errorf("%w: mappings[%d]: %s", ErrInvalid, i, strings.TrimPrefix(err.Error(), playbook.ErrInvalid.Error()+": "))
			}
			if m.Defaults == nil {
				m.Defaults = map[string]string{}
			}
			if err := q.InsertPlaybookMapping(ctx, dbgen.InsertPlaybookMappingParams{Provider: m.Provider, ResourceType: m.ResourceType,
				ActionType: m.ActionType, PlaybookID: m.PlaybookID, Defaults: mustJSON(m.Defaults), UpdatedBy: actor.UserID}); err != nil {
				return err
			}
		}
		return audit.Record(ctx, q, userEvent(actor, "playbooks.mappings_saved", "tenant", tenant.String(), map[string]any{"mappings": len(list)}))
	})
}

// choose returns the playbook of a new plan: the one asked for, or the
// tenant's mapping for the kind of recommendation, or the library's first.
// It also returns the mapping's parameter defaults.
func choose(ctx context.Context, q *dbgen.Queries, id, provider, resourceType, actionType string) (playbook.Definition, map[string]string, error) {
	defs, err := library(ctx, q)
	if err != nil {
		return playbook.Definition{}, nil, err
	}
	applicable := playbook.Applicable(defs, provider, resourceType, actionType)
	var defaults map[string]string
	m, err := q.GetPlaybookMapping(ctx, dbgen.GetPlaybookMappingParams{Provider: provider, ResourceType: resourceType, ActionType: actionType})
	switch {
	case err == nil:
		if id == "" || id == m.PlaybookID {
			id = m.PlaybookID
			_ = json.Unmarshal(m.Defaults, &defaults)
		}
	case !db.IsNotFound(err):
		return playbook.Definition{}, nil, err
	}
	if id == "" {
		if len(applicable) == 0 {
			return playbook.Definition{}, nil, fmt.Errorf("%w: no playbook covers %s %s; the action follows the existing hand-off", ErrInvalid,
				actionType, resourceType)
		}
		return applicable[0], defaults, nil
	}
	at := slices.IndexFunc(applicable, func(d playbook.Definition) bool { return d.ID == id })
	if at < 0 {
		// A mapping can outlive its playbook; fall back instead of failing.
		if i := slices.IndexFunc(defs, func(d playbook.Definition) bool { return d.ID == id }); i < 0 && len(applicable) > 0 && defaults != nil {
			return applicable[0], nil, nil
		}
		return playbook.Definition{}, nil, fmt.Errorf("%w: playbook %q does not exist, is retired or does not cover %s %s", ErrInvalid, id,
			actionType, resourceType)
	}
	return applicable[at], defaults, nil
}
