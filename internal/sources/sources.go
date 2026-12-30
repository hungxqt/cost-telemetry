// Package sources manages the cost data sources of a tenant for the API and
// the CLI: onboarding with server-generated identifiers, health, snapshots,
// coverage of billing scopes, reloads and connection tests. It never reads
// customer data itself: the pipeline does, in the ingest tasks.
package sources

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hungxqt/cost-telemetry/internal/audit"
	"github.com/hungxqt/cost-telemetry/internal/blob"
	"github.com/hungxqt/cost-telemetry/internal/db"
	"github.com/hungxqt/cost-telemetry/internal/db/dbgen"
	"github.com/hungxqt/cost-telemetry/internal/ingestctl"
	"github.com/hungxqt/cost-telemetry/internal/jobs"
	"github.com/hungxqt/cost-telemetry/internal/provider"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

// Errors returned to callers.
var (
	ErrInvalid  = errors.New("sources: invalid request")
	ErrNotFound = errors.New("sources: not found")
	ErrConflict = errors.New("sources: conflict")
)

// CheckJobKind is the job that tests the connection of a source.
const CheckJobKind = "source.check"

// CheckPayload is the payload of a source.check job.
type CheckPayload struct {
	SourceID string `json:"source_id"`
}

// Federation describes the cell's outbound identity, so that customers can
// configure the trust of their Azure or Google Cloud identity.
type Federation struct {
	Issuer string `json:"issuer"` // the cell account's outbound federation issuer URL
	// SubjectTemplate is the role ARN that signs a tenant's tokens, with
	// {tenant}: the tenant role in shared cells, or the ingest role.
	SubjectTemplate string `json:"subject_template"`
	Isolation       string `json:"isolation"`
}

// Subject returns the token subject of a tenant.
func (f Federation) Subject(tenant tenancy.ID) string {
	return strings.ReplaceAll(f.SubjectTemplate, "{tenant}", tenant.String())
}

// Service manages data sources.
type Service struct {
	Pool             *pgxpool.Pool
	Logger           *slog.Logger
	AllowFileSources bool // local development only
	Federation       Federation
	Now              func() time.Time
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

// Actor is who changes sources: a user of the API, or an operator using the CLI.
type Actor struct {
	Type      string // audit.ActorUser or audit.ActorOperator
	ID        string
	RequestID string
}

func (a Actor) record(ctx context.Context, q *dbgen.Queries, action, id string, details map[string]any) error {
	t := a.Type
	if t == "" {
		t = audit.ActorUser
	}
	return audit.Record(ctx, q, audit.Event{ActorType: t, ActorID: a.ID, Action: action, TargetType: "data_source",
		TargetID: id, RequestID: a.RequestID, Details: details})
}

func (a Actor) userID() *string {
	if a.Type != audit.ActorUser || a.ID == "" {
		return nil
	}
	id := a.ID
	return &id
}

// ------------------------------------------------------------------ create

// AWSInput configures a CUR 2.0 source.
type AWSInput struct {
	ExportURI string `json:"export_uri"` // s3://bucket/prefix/export-name
	RoleARN   string `json:"role_arn"`
	Region    string `json:"region"`
	ScopeType string `json:"scope_type"` // payer or linked_account
	ScopeID   string `json:"scope_id"`   // the account ID
}

// AzureInput configures an Azure Cost Management FOCUS export.
type AzureInput struct {
	EntraTenantID  string `json:"entra_tenant_id"`
	ClientID       string `json:"client_id"`
	StorageAccount string `json:"storage_account"`
	Container      string `json:"container"`
	RootPath       string `json:"root_path"`
	ExportName     string `json:"export_name"`
	BillingScope   string `json:"billing_scope"` // resource ID of the export scope
	ScopeType      string `json:"scope_type"`
	Reconcile      bool   `json:"reconcile"` // compare with the Cost Management Query API
	// StorageRegion is the Azure region of the storage account, for example
	// westeurope; required by tenants whose data policy restricts locations.
	StorageRegion string `json:"storage_region,omitempty"`
	// LocalDir is a local copy of the container (file://, local only); the
	// export is at <LocalDir>/<RootPath>/<ExportName>.
	LocalDir string `json:"local_dir,omitempty"`
}

// GCPInput configures a Cloud Billing FOCUS export in BigQuery.
type GCPInput struct {
	BillingAccountID    string `json:"billing_account_id"`
	ProjectID           string `json:"project_id"`
	DatasetID           string `json:"dataset_id"`
	TableID             string `json:"table_id"`
	JobProjectID        string `json:"job_project_id"`
	Location            string `json:"location"`
	WIFProvider         string `json:"wif_provider"`
	ServiceAccount      string `json:"service_account"`
	MaxBytesBilled      int64  `json:"max_bytes_billed"`
	StandardExportTable string `json:"standard_export_table"`
	// LocalDir holds local query results (file://, local only):
	// <LocalDir>/billing_period=YYYY-MM/<watermark>/*.parquet.
	LocalDir string `json:"local_dir,omitempty"`
}

// CreateInput is a new source.
type CreateInput struct {
	ID    string      `json:"id"`
	Name  string      `json:"name"`
	Kind  string      `json:"kind"`
	AWS   *AWSInput   `json:"aws,omitempty"`
	Azure *AzureInput `json:"azure,omitempty"`
	GCP   *GCPInput   `json:"gcp,omitempty"`
}

var (
	idPattern          = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	uuidPattern        = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	storagePattern     = regexp.MustCompile(`^[a-z0-9]{3,24}$`)
	azureRegionPattern = regexp.MustCompile(`^[a-z0-9]{2,40}$`)
	containerPattern   = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{1,61}[a-z0-9])?$`)
	rootPathPattern    = regexp.MustCompile(`^([A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)*)?$`)
	exportNamePattern  = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	azureScopePattern  = regexp.MustCompile(`^/(subscriptions|providers/Microsoft\.Billing/billingAccounts)/[A-Za-z0-9/:._-]+$`)
	roleARNPattern     = regexp.MustCompile(`^arn:aws[a-z-]*:iam::[0-9]{12}:role/[A-Za-z0-9+=,.@_/-]+$`)
	regionPattern      = regexp.MustCompile(`^[a-z]{2}(-[a-z]+)+-[0-9]$`)
	gcpBillingPattern  = regexp.MustCompile(`^[0-9A-F]{6}-[0-9A-F]{6}-[0-9A-F]{6}$`)
	gcpProjectPattern  = regexp.MustCompile(`^[a-z][a-z0-9-]{4,28}[a-z0-9]$`)
	bqNamePattern      = regexp.MustCompile(`^[A-Za-z0-9_]{1,1000}$`)
	bqLocationPattern  = regexp.MustCompile(`^[A-Za-z0-9-]{2,40}$`)
	wifPattern         = regexp.MustCompile(`^//iam\.googleapis\.com/projects/[0-9]{1,20}/locations/global/workloadIdentityPools/[a-z0-9-]{4,32}/providers/[a-z0-9-]{4,32}$`)
	saPattern          = regexp.MustCompile(`^[a-z][a-z0-9-]{4,29}@[a-z][a-z0-9-]{4,28}[a-z0-9]\.iam\.gserviceaccount\.com$`)
	stdTablePattern    = regexp.MustCompile(`^[a-z][a-z0-9-]{4,28}[a-z0-9]\.[A-Za-z0-9_]{1,1000}\.[A-Za-z0-9_]{1,1000}$`)
	s3URIPattern       = regexp.MustCompile(`^s3://[a-z0-9][a-z0-9.-]{1,61}[a-z0-9](/[A-Za-z0-9!_.*'()/-]+)?/[A-Za-z0-9_-]{1,128}/?$`)
)

var awsScopes = map[string]bool{"": true, "payer": true, "linked_account": true}

var azureScopes = map[string]bool{"billing_account": true, "billing_profile": true, "invoice_section": true,
	"enrollment": true, "department": true, "enrollment_account": true, "customer": true, "subscription": true,
	"resource_group": true}

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, args...))
}

func hasDotSegment(p string) bool {
	for _, s := range strings.Split(p, "/") {
		if s == "." || s == ".." {
			return true
		}
	}
	return false
}

// NewAudience returns a random federation audience.
func NewAudience() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return "ct-src-" + hex.EncodeToString(b[:])
}

// NewExternalID returns a random ExternalId for an AWS source.
func NewExternalID() string {
	var b [20]byte
	_, _ = rand.Read(b[:])
	return "ct-" + hex.EncodeToString(b[:])
}

// row is a validated source ready to insert.
type row struct {
	params dbgen.CreateDataSourceParams
	azure  *dbgen.CreateDataSourceAzureParams
	gcp    *dbgen.CreateDataSourceGCPParams
}

func (s *Service) validate(in CreateInput) (row, error) {
	var r row
	if !idPattern.MatchString(in.ID) {
		return r, invalid("id must be 1 to 63 lower-case letters, digits or hyphens")
	}
	if in.Name == "" {
		in.Name = in.ID
	}
	if len(in.Name) > 200 {
		return r, invalid("name is longer than 200 characters")
	}
	p := dbgen.CreateDataSourceParams{SourceID: in.ID, Kind: in.Kind, DisplayName: in.Name}
	switch provider.Kind(in.Kind) {
	case provider.KindAWSCUR2:
		a := in.AWS
		if a == nil || in.Azure != nil || in.GCP != nil {
			return r, invalid("an aws_cur2 source needs the aws configuration only")
		}
		if !awsScopes[a.ScopeType] {
			return r, invalid("aws scope_type must be payer or linked_account")
		}
		p.Provider, p.ScopeType, p.ScopeID = string(provider.AWS), a.ScopeType, a.ScopeID
		if strings.HasPrefix(a.ExportURI, "file://") {
			if !s.AllowFileSources {
				return r, invalid("file:// sources are only allowed in the local environment")
			}
		} else {
			if !s3URIPattern.MatchString(a.ExportURI) {
				return r, invalid("export_uri must be s3://<bucket>/<prefix>/<export-name>")
			}
			if !roleARNPattern.MatchString(a.RoleARN) {
				return r, invalid("role_arn must be the ARN of the read-only role in the customer account")
			}
			role := a.RoleARN
			p.RoleArn = &role
		}
		if a.Region != "" {
			if !regionPattern.MatchString(a.Region) {
				return r, invalid("region %q is not an AWS Region", a.Region)
			}
			region := a.Region
			p.BucketRegion = &region
		}
		p.ExportUri = strings.TrimRight(a.ExportURI, "/")
		ext := NewExternalID()
		p.ExternalID = &ext
		loc := "aws:" + p.ExportUri
		p.LocationKey = &loc
	case provider.KindAzureFOCUS:
		a := in.Azure
		if a == nil || in.AWS != nil || in.GCP != nil {
			return r, invalid("an azure_focus source needs the azure configuration only")
		}
		if !uuidPattern.MatchString(a.EntraTenantID) || !uuidPattern.MatchString(a.ClientID) {
			return r, invalid("entra_tenant_id and client_id must be lower-case GUIDs")
		}
		if !storagePattern.MatchString(a.StorageAccount) || !containerPattern.MatchString(a.Container) {
			return r, invalid("storage_account and container must be valid Azure Storage names")
		}
		a.RootPath = strings.Trim(a.RootPath, "/")
		if !rootPathPattern.MatchString(a.RootPath) || len(a.RootPath) > 512 || hasDotSegment(a.RootPath) {
			return r, invalid("root_path must be a directory path without '..'")
		}
		if !exportNamePattern.MatchString(a.ExportName) {
			return r, invalid("export_name must be the name of the Cost Management export")
		}
		if !azureScopePattern.MatchString(a.BillingScope) || len(a.BillingScope) > 512 || strings.Contains(a.BillingScope, "..") {
			return r, invalid("billing_scope must be the resource ID of the export scope, for example /subscriptions/<id>")
		}
		if strings.Contains(strings.ToLower(a.BillingScope), "/managementgroups/") {
			return r, invalid("FOCUS exports are not supported at management group scope; use a billing account, billing profile or subscription")
		}
		a.StorageRegion = strings.ToLower(strings.TrimSpace(a.StorageRegion))
		if a.StorageRegion != "" && !azureRegionPattern.MatchString(a.StorageRegion) {
			return r, invalid("storage_region must be an Azure region name such as westeurope")
		}
		if !azureScopes[a.ScopeType] {
			return r, invalid("azure scope_type must be one of billing_account, billing_profile, invoice_section, enrollment, department, enrollment_account, customer, subscription, resource_group")
		}
		p.Provider, p.ScopeType, p.ScopeID = string(provider.Azure), a.ScopeType, a.BillingScope
		p.ExportUri = fmt.Sprintf("https://%s.blob.core.windows.net/%s/%s", a.StorageAccount, a.Container,
			strings.Trim(a.RootPath+"/"+a.ExportName, "/"))
		if a.LocalDir != "" {
			if !s.AllowFileSources {
				return r, invalid("local_dir is only allowed in the local environment")
			}
			p.ExportUri = blob.FileURI(strings.TrimRight(a.LocalDir, "/"))
		} else {
			aud := NewAudience()
			p.FederationAudience = &aud
		}
		loc := "azure:" + a.StorageAccount + "/" + a.Container + "/" + strings.Trim(a.RootPath+"/"+a.ExportName, "/")
		p.LocationKey = &loc
		r.azure = &dbgen.CreateDataSourceAzureParams{SourceID: in.ID, EntraTenantID: a.EntraTenantID, ClientID: a.ClientID,
			StorageAccount: a.StorageAccount, Container: a.Container, RootPath: a.RootPath, ExportName: a.ExportName,
			BillingScope: a.BillingScope, Reconcile: a.Reconcile}
		if a.StorageRegion != "" {
			r.azure.StorageRegion = &a.StorageRegion
		}
	case provider.KindGCPFOCUS:
		g := in.GCP
		if g == nil || in.AWS != nil || in.Azure != nil {
			return r, invalid("a gcp_focus source needs the gcp configuration only")
		}
		if !gcpBillingPattern.MatchString(g.BillingAccountID) {
			return r, invalid("billing_account_id must look like 012345-6789AB-CDEF01")
		}
		if !gcpProjectPattern.MatchString(g.ProjectID) || !gcpProjectPattern.MatchString(g.JobProjectID) {
			return r, invalid("project_id and job_project_id must be Google Cloud project IDs")
		}
		if !bqNamePattern.MatchString(g.DatasetID) || !bqNamePattern.MatchString(g.TableID) || !bqLocationPattern.MatchString(g.Location) {
			return r, invalid("dataset_id, table_id and location must be BigQuery names")
		}
		// Empty in a cell on GCP, which reads the source with its own service
		// account (ADR-0016).
		if g.WIFProvider != "" && !wifPattern.MatchString(g.WIFProvider) {
			return r, invalid("wif_provider must be //iam.googleapis.com/projects/<number>/locations/global/workloadIdentityPools/<pool>/providers/<provider>")
		}
		var sa, std *string
		if g.ServiceAccount != "" {
			if !saPattern.MatchString(g.ServiceAccount) {
				return r, invalid("service_account must be a service account e-mail")
			}
			v := g.ServiceAccount
			sa = &v
		}
		if g.StandardExportTable != "" {
			if !stdTablePattern.MatchString(g.StandardExportTable) {
				return r, invalid("standard_export_table must be project.dataset.table")
			}
			v := g.StandardExportTable
			std = &v
		}
		if g.MaxBytesBilled == 0 {
			g.MaxBytesBilled = 10 << 30
		}
		if g.MaxBytesBilled < 10<<20 || g.MaxBytesBilled > 10<<40 {
			return r, invalid("max_bytes_billed must be between 10 MiB and 10 TiB")
		}
		p.Provider, p.ScopeType, p.ScopeID = string(provider.GCP), "billing_account", g.BillingAccountID
		p.ExportUri = "bigquery://" + g.ProjectID + "/" + g.DatasetID + "/" + g.TableID
		if g.LocalDir != "" {
			if !s.AllowFileSources {
				return r, invalid("local_dir is only allowed in the local environment")
			}
			p.ExportUri = blob.FileURI(strings.TrimRight(g.LocalDir, "/"))
		} else {
			aud := NewAudience()
			p.FederationAudience = &aud
		}
		loc := "gcp:" + g.ProjectID + "." + g.DatasetID + "." + g.TableID
		p.LocationKey = &loc
		r.gcp = &dbgen.CreateDataSourceGCPParams{SourceID: in.ID, BillingAccountID: g.BillingAccountID, ProjectID: g.ProjectID,
			DatasetID: g.DatasetID, TableID: g.TableID, JobProjectID: g.JobProjectID, Location: g.Location,
			WifProvider: g.WIFProvider, ServiceAccountEmail: sa, MaxBytesBilled: g.MaxBytesBilled, StandardExportTable: std}
	default:
		return r, invalid("kind must be aws_cur2, azure_focus or gcp_focus")
	}
	r.params = p
	return r, nil
}

// Create adds a source and returns it with the identifiers to configure on
// the customer side (ExternalId, or federation issuer, subject and audience).
func (s *Service) Create(ctx context.Context, tenant tenancy.ID, actor Actor, in CreateInput) (Source, error) {
	r, err := s.validate(in)
	if err != nil {
		return Source{}, err
	}
	err = db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		if _, err := q.CreateDataSource(ctx, r.params); err != nil {
			if db.IsUniqueViolation(err) {
				return fmt.Errorf("%w: a source with this ID or export location exists", ErrConflict)
			}
			return err
		}
		if r.azure != nil {
			if err := q.CreateDataSourceAzure(ctx, *r.azure); err != nil {
				return err
			}
		}
		if r.gcp != nil {
			if err := q.CreateDataSourceGCP(ctx, *r.gcp); err != nil {
				return err
			}
		}
		return actor.record(ctx, q, "sources.created", in.ID, map[string]any{"kind": in.Kind, "export_uri": r.params.ExportUri})
	})
	if err != nil {
		return Source{}, err
	}
	return s.Get(ctx, tenant, in.ID)
}

// ------------------------------------------------------------------- read

// Identity is what the customer's side must trust.
type Identity struct {
	Method     string `json:"method"` // assume_role, workload_identity or local
	ExternalID string `json:"external_id,omitempty"`
	Issuer     string `json:"issuer,omitempty"`
	Subject    string `json:"subject,omitempty"`
	Audience   string `json:"audience,omitempty"`
}

// Health is the latest outcome of reading a source.
type Health struct {
	Status              string     `json:"status"`
	ReasonCode          string     `json:"reason_code,omitempty"`
	Message             string     `json:"message,omitempty"`
	LastAttemptAt       *time.Time `json:"last_attempt_at,omitempty"`
	LastSuccessAt       *time.Time `json:"last_success_at,omitempty"`
	ConsecutiveFailures int32      `json:"consecutive_failures"`
	DataThrough         string     `json:"data_through,omitempty"`
}

// Reconciliation is the latest reconciliation outcome of a source.
type Reconciliation struct {
	Reference  string    `json:"reference"`
	Assurance  string    `json:"assurance"`
	Status     string    `json:"status"`
	Reconciled bool      `json:"reconciled"` // an independent reference passed
	Message    string    `json:"message,omitempty"`
	CheckedAt  time.Time `json:"checked_at"`
}

// Source is a data source as shown to users. It never contains a secret.
type Source struct {
	ID             string           `json:"id"`
	Name           string           `json:"name"`
	Kind           string           `json:"kind"`
	Provider       string           `json:"provider"`
	Enabled        bool             `json:"enabled"`
	ScopeType      string           `json:"scope_type"`
	ScopeID        string           `json:"scope_id"`
	Location       string           `json:"location"`
	Identity       Identity         `json:"identity"`
	Health         Health           `json:"health"`
	Reconciliation []Reconciliation `json:"reconciliation"`
	CreatedAt      time.Time        `json:"created_at"`
}

// staleAfter is how old the last successful read may be before a source is
// stale: exports are daily, so two days and a margin.
const staleAfter = 54 * time.Hour

func (s *Service) toSource(tenant tenancy.ID, r dbgen.CtDataSource, h *dbgen.CtSourceHealth, through map[string]string,
	recon []dbgen.CtSourceReconciliationStatus) Source {
	out := Source{ID: r.SourceID, Name: r.DisplayName, Kind: r.Kind, Provider: r.Provider, Enabled: r.Enabled,
		ScopeType: r.ScopeType, ScopeID: r.ScopeID, Location: r.ExportUri, CreatedAt: r.CreatedAt, Reconciliation: []Reconciliation{}}
	switch {
	case strings.HasPrefix(r.ExportUri, "file://"):
		out.Identity = Identity{Method: "local"}
	case r.Provider == string(provider.AWS):
		out.Identity = Identity{Method: "assume_role"}
		if r.ExternalID != nil {
			out.Identity.ExternalID = *r.ExternalID
		}
	default:
		out.Identity = Identity{Method: "workload_identity", Issuer: s.Federation.Issuer, Subject: s.Federation.Subject(tenant)}
		if r.FederationAudience != nil {
			out.Identity.Audience = *r.FederationAudience
		}
	}
	out.Health = Health{Status: string(provider.StatusNotConfigured), Message: "the source has not been read yet", DataThrough: through[r.SourceID]}
	if h != nil {
		at, ok := h.LastAttemptAt, h.LastSuccessAt
		out.Health = Health{Status: h.Status, ReasonCode: h.ReasonCode, Message: h.Message, LastAttemptAt: &at,
			LastSuccessAt: ok, ConsecutiveFailures: h.ConsecutiveFailures, DataThrough: through[r.SourceID]}
		if h.Status == string(provider.StatusOK) && (ok == nil || s.now().Sub(*ok) > staleAfter) {
			out.Health.Status = string(provider.StatusStale)
			out.Health.Message = "no successful read in the last two days"
		}
	}
	if !r.Enabled {
		out.Health.Status, out.Health.Message = "disabled", "the source is disabled"
	}
	for _, c := range recon {
		if c.SourceID != r.SourceID {
			continue
		}
		out.Reconciliation = append(out.Reconciliation, Reconciliation{Reference: c.Reference, Assurance: c.Assurance,
			Status: c.Status, Reconciled: c.Status == "passed" && (c.Assurance == "invoice" || c.Assurance == "provider_api"),
			Message: c.Message, CheckedAt: c.CheckedAt})
	}
	return out
}

func (s *Service) load(ctx context.Context, q *dbgen.Queries) (map[string]dbgen.CtSourceHealth, map[string]string, []dbgen.CtSourceReconciliationStatus, error) {
	hs, err := q.ListSourceHealth(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	health := map[string]dbgen.CtSourceHealth{}
	for _, h := range hs {
		health[h.SourceID] = h
	}
	th, err := q.SourceDataThrough(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	through := map[string]string{}
	for _, t := range th {
		through[t.SourceID] = t.DataThrough.Format("2006-01-02")
	}
	recon, err := q.ListReconciliationStatus(ctx)
	return health, through, recon, err
}

// List returns every source of the tenant.
func (s *Service) List(ctx context.Context, tenant tenancy.ID) ([]Source, error) {
	out := []Source{}
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		rows, err := q.ListDataSources(ctx)
		if err != nil {
			return err
		}
		health, through, recon, err := s.load(ctx, q)
		if err != nil {
			return err
		}
		for _, r := range rows {
			var h *dbgen.CtSourceHealth
			if v, ok := health[r.SourceID]; ok {
				h = &v
			}
			out = append(out, s.toSource(tenant, r, h, through, recon))
		}
		return nil
	})
	return out, err
}

// Get returns one source.
func (s *Service) Get(ctx context.Context, tenant tenancy.ID, id string) (Source, error) {
	var out Source
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		r, err := q.GetDataSource(ctx, id)
		if db.IsNotFound(err) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		health, through, recon, err := s.load(ctx, q)
		if err != nil {
			return err
		}
		var h *dbgen.CtSourceHealth
		if v, ok := health[r.SourceID]; ok {
			h = &v
		}
		out = s.toSource(tenant, r, h, through, recon)
		return nil
	})
	return out, err
}

// SetEnabled enables or disables a source. A disabled source is not read;
// its published data stays until the tenant's retention removes it.
func (s *Service) SetEnabled(ctx context.Context, tenant tenancy.ID, actor Actor, id string, enabled bool) error {
	return db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		n, err := q.SetDataSourceEnabled(ctx, dbgen.SetDataSourceEnabledParams{SourceID: id, Enabled: enabled})
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrNotFound
		}
		action := "sources.disabled"
		if enabled {
			action = "sources.enabled"
		}
		return actor.record(ctx, q, action, id, nil)
	})
}

// RequestReload asks the next run to collect a billing period (or every
// period when period is nil) again, and requests that run.
func (s *Service) RequestReload(ctx context.Context, tenant tenancy.ID, actor Actor, id string, period *time.Time, reason string) (string, error) {
	if len(reason) < 3 || len(reason) > 1000 {
		return "", invalid("reason must be 3 to 1000 characters")
	}
	if period != nil && period.Day() != 1 {
		return "", invalid("period must be the first day of a month")
	}
	var reqID string
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		if _, err := q.GetDataSource(ctx, id); db.IsNotFound(err) {
			return ErrNotFound
		} else if err != nil {
			return err
		}
		var err error
		reqID, err = q.CreateReloadRequest(ctx, dbgen.CreateReloadRequestParams{SourceID: id, BillingPeriod: period,
			Reason: reason, RequestedBy: actor.userID()})
		if err != nil {
			return err
		}
		details := map[string]any{"reason": reason, "request_id": reqID}
		if period != nil {
			details["billing_period"] = period.Format("2006-01")
		}
		if err := actor.record(ctx, q, "sources.reload_requested", id, details); err != nil {
			return err
		}
		_, _, err = jobs.Enqueue(ctx, q, ingestctl.JobKind, ingestctl.JobPayload{Trigger: "manual"},
			jobs.Options{MaxAttempts: 6, DedupeKey: "pipeline"})
		return err
	})
	return reqID, err
}

// RequestCheck enqueues a connection test of a source.
func (s *Service) RequestCheck(ctx context.Context, tenant tenancy.ID, actor Actor, id string) (string, error) {
	var jobID string
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		if _, err := q.GetDataSource(ctx, id); db.IsNotFound(err) {
			return ErrNotFound
		} else if err != nil {
			return err
		}
		var err error
		jobID, _, err = jobs.Enqueue(ctx, q, CheckJobKind, CheckPayload{SourceID: id},
			jobs.Options{MaxAttempts: 1, DedupeKey: "check:" + id})
		if err != nil {
			return err
		}
		return actor.record(ctx, q, "sources.check_requested", id, map[string]any{"job_id": jobID})
	})
	return jobID, err
}

// --------------------------------------------------------------- lineage

// Snapshot is one delivery of a source with its data quality results.
type Snapshot struct {
	ID                   string          `json:"id"`
	BillingPeriod        string          `json:"billing_period"`
	DeliveryID           string          `json:"delivery_id"`
	DeliveredAt          *time.Time      `json:"delivered_at,omitempty"`
	SchemaVersion        string          `json:"schema_version"`
	NormalizationVersion string          `json:"normalization_version"`
	Format               string          `json:"format"`
	Status               string          `json:"status"`
	StatusReason         string          `json:"status_reason,omitempty"`
	SourceRows           *int64          `json:"source_rows,omitempty"`
	RowsRead             *int64          `json:"rows_read,omitempty"`
	FileCount            int32           `json:"file_count"`
	ByteCount            int64           `json:"byte_count"`
	RunID                string          `json:"run_id"`
	CreatedAt            time.Time       `json:"created_at"`
	PublishedAt          *time.Time      `json:"published_at,omitempty"`
	Checks               []QualityResult `json:"checks"`
}

// QualityResult is one data quality check.
type QualityResult struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Detail string `json:"detail"`
}

// Snapshots lists the latest snapshots of a source.
func (s *Service) Snapshots(ctx context.Context, tenant tenancy.ID, id string, limit int) ([]Snapshot, error) {
	out := []Snapshot{}
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		if _, err := q.GetDataSource(ctx, id); db.IsNotFound(err) {
			return ErrNotFound
		} else if err != nil {
			return err
		}
		rows, err := q.ListSnapshots(ctx, dbgen.ListSnapshotsParams{SourceID: id, MaxRows: int32(min(max(limit, 1), 100))})
		if err != nil {
			return err
		}
		for _, r := range rows {
			sn := Snapshot{ID: r.SnapshotID, BillingPeriod: r.BillingPeriod.Format("2006-01"), DeliveryID: r.DeliveryID,
				DeliveredAt: r.DeliveredAt, SchemaVersion: r.SchemaVersion, NormalizationVersion: r.NormalizationVersion,
				Format: r.FileFormat, Status: r.Status, SourceRows: r.SourceRows, RowsRead: r.RowsRead, FileCount: r.FileCount,
				ByteCount: r.ByteCount, RunID: r.RunID, CreatedAt: r.CreatedAt, PublishedAt: r.PublishedAt, Checks: []QualityResult{}}
			if r.StatusReason != nil {
				sn.StatusReason = *r.StatusReason
			}
			checks, err := q.ListDataQualityResults(ctx, r.SnapshotID)
			if err != nil {
				return err
			}
			for _, c := range checks {
				sn.Checks = append(sn.Checks, QualityResult{Name: c.CheckName, Status: c.Status, Detail: c.Detail})
			}
			out = append(out, sn)
		}
		return nil
	})
	return out, err
}

// CoverageCell is one billing scope cell of a source.
type CoverageCell struct {
	BillingPeriod    string `json:"billing_period"`
	Provider         string `json:"provider"`
	BillingAccountID string `json:"billing_account_id"`
	SubAccountID     string `json:"sub_account_id"`
	Currency         string `json:"currency"`
	Status           string `json:"status"`
	OwnerSourceID    string `json:"owner_source_id,omitempty"`
	SourceID         string `json:"source_id"`
	BilledCost       string `json:"billed_cost"`
	LineItems        int64  `json:"line_items"`
}

func toCell(c dbgen.CtSourceCoverage) CoverageCell {
	out := CoverageCell{BillingPeriod: c.BillingPeriod.Format("2006-01"), Provider: c.Provider, BillingAccountID: c.BillingAccountID,
		SubAccountID: c.SubAccountID, Currency: c.Currency, Status: c.Status, SourceID: c.SourceID,
		BilledCost: c.BilledCost.String(), LineItems: c.LineItems}
	if c.OwnerSourceID != nil {
		out.OwnerSourceID = *c.OwnerSourceID
	}
	return out
}

// Coverage lists the billing scope cells of a source from period from.
func (s *Service) Coverage(ctx context.Context, tenant tenancy.ID, id string, from time.Time) ([]CoverageCell, error) {
	out := []CoverageCell{}
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		rows, err := q.ListSourceCoverage(ctx, dbgen.ListSourceCoverageParams{SourceID: id, FromPeriod: from})
		if err != nil {
			return err
		}
		for _, r := range rows {
			out = append(out, toCell(r))
		}
		return nil
	})
	return out, err
}

// Conflicts lists the cells that overlap another source and wait for a decision.
func (s *Service) Conflicts(ctx context.Context, tenant tenancy.ID) ([]CoverageCell, error) {
	out := []CoverageCell{}
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		rows, err := q.ListCoverageConflicts(ctx)
		if err != nil {
			return err
		}
		for _, r := range rows {
			out = append(out, toCell(r))
		}
		return nil
	})
	return out, err
}

// AuthorityRule names the authoritative source of a billing scope.
type AuthorityRule struct {
	Provider         string `json:"provider"`
	BillingAccountID string `json:"billing_account_id"`
	SubAccountID     string `json:"sub_account_id"` // "" for the whole billing account
	SourceID         string `json:"source_id"`
	Reason           string `json:"reason"`
}

// Authorities lists the scope authority rules.
func (s *Service) Authorities(ctx context.Context, tenant tenancy.ID) ([]AuthorityRule, error) {
	out := []AuthorityRule{}
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		rows, err := q.ListScopeAuthority(ctx)
		for _, r := range rows {
			out = append(out, AuthorityRule{Provider: r.Provider, BillingAccountID: r.BillingAccountID,
				SubAccountID: r.SubAccountID, SourceID: r.SourceID, Reason: r.Reason})
		}
		return err
	})
	return out, err
}

// SetAuthority records which source is authoritative for a billing scope
// and reloads every source of that provider so that the mart follows it.
func (s *Service) SetAuthority(ctx context.Context, tenant tenancy.ID, actor Actor, r AuthorityRule) error {
	if _, err := provider.ParseName(r.Provider); err != nil {
		return invalid("%v", err)
	}
	if r.BillingAccountID == "" || len(r.BillingAccountID) > 256 || len(r.SubAccountID) > 256 {
		return invalid("billing_account_id is required")
	}
	if len(r.Reason) < 3 || len(r.Reason) > 1000 {
		return invalid("reason must be 3 to 1000 characters")
	}
	return db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		src, err := q.GetDataSource(ctx, r.SourceID)
		if db.IsNotFound(err) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if src.Provider != r.Provider {
			return invalid("source %s is a %s source", r.SourceID, src.Provider)
		}
		if err := q.UpsertScopeAuthority(ctx, dbgen.UpsertScopeAuthorityParams{Provider: r.Provider, BillingAccountID: r.BillingAccountID,
			SubAccountID: r.SubAccountID, SourceID: r.SourceID, Reason: r.Reason, CreatedBy: actor.userID()}); err != nil {
			return err
		}
		raw, _ := json.Marshal(r)
		if err := actor.record(ctx, q, "sources.authority_set", r.SourceID, map[string]any{"rule": json.RawMessage(raw)}); err != nil {
			return err
		}
		return reloadProvider(ctx, q, r.Provider, "scope authority changed")
	})
}

func reloadProvider(ctx context.Context, q *dbgen.Queries, prov, reason string) error {
	all, err := q.ListEnabledDataSources(ctx)
	if err != nil {
		return err
	}
	for _, src := range all {
		if src.Provider != prov {
			continue
		}
		if _, err := q.CreateReloadRequest(ctx, dbgen.CreateReloadRequestParams{SourceID: src.SourceID, Reason: reason}); err != nil {
			return err
		}
	}
	_, _, err = jobs.Enqueue(ctx, q, ingestctl.JobKind, ingestctl.JobPayload{Trigger: "manual"},
		jobs.Options{MaxAttempts: 6, DedupeKey: "pipeline"})
	return err
}

// LineageItem is one snapshot behind the mart rows of a date range.
type LineageItem struct {
	SourceID             string     `json:"source_id"`
	Provider             string     `json:"provider"`
	BillingPeriod        string     `json:"billing_period"`
	SnapshotID           string     `json:"snapshot_id"`
	DeliveryID           string     `json:"delivery_id"`
	SchemaVersion        string     `json:"schema_version"`
	NormalizationVersion string     `json:"normalization_version"`
	RunID                string     `json:"run_id"`
	PublishedAt          *time.Time `json:"published_at,omitempty"`
	LineItems            int64      `json:"line_items"`
}

// Lineage lists the snapshots behind the mart rows of [start, end).
func (s *Service) Lineage(ctx context.Context, tenant tenancy.ID, start, end time.Time) ([]LineageItem, error) {
	out := []LineageItem{}
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		rows, err := q.MartLineage(ctx, dbgen.MartLineageParams{StartDate: start, EndDate: end})
		if err != nil {
			return err
		}
		for _, r := range rows {
			item := LineageItem{SourceID: r.SourceID, Provider: r.Provider, BillingPeriod: r.BillingPeriod.Format("2006-01"),
				SnapshotID: r.SnapshotID, LineItems: r.LineItems, PublishedAt: r.PublishedAt}
			if r.DeliveryID != nil {
				item.DeliveryID = *r.DeliveryID
			}
			if r.SchemaVersion != nil {
				item.SchemaVersion = *r.SchemaVersion
			}
			if r.NormalizationVersion != nil {
				item.NormalizationVersion = *r.NormalizationVersion
			}
			if r.RunID != nil {
				item.RunID = *r.RunID
			}
			out = append(out, item)
		}
		return nil
	})
	return out, err
}

// ProviderStatus is the state of one data provider for a tenant, without
// any source configuration: what the dashboard shows to every reader.
type ProviderStatus struct {
	Provider    string           `json:"provider"`
	DisplayName string           `json:"display_name"`
	Status      string           `json:"status"` // not_connected, ok, stale, partial, failed, ...
	Sources     int              `json:"sources"`
	Healthy     int              `json:"healthy"`
	LastSuccess *time.Time       `json:"last_success_at,omitempty"`
	DataThrough string           `json:"data_through,omitempty"`
	Reconciled  string           `json:"reconciliation"` // reconciled, cross_checked, mismatch, not_reconciled, unsupported
	Statuses    map[string]int   `json:"statuses"`
	Messages    []string         `json:"messages"`
	Capability  map[string]bool  `json:"capabilities"`
	Details     []ProviderSource `json:"sources_detail"`
}

// ProviderSource is the health of one source in a provider summary.
type ProviderSource struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Status      string `json:"status"`
	DataThrough string `json:"data_through,omitempty"`
}

// severity orders source statuses for the provider summary: the worst wins.
var severity = map[string]int{"ok": 0, "no_data": 1, "stale": 2, "overlap_conflict": 3, "partial": 4, "not_configured": 5,
	"unavailable": 6, "schema_unsupported": 7, "policy_blocked": 7, "permission_denied": 8, "failed": 9}

// Providers summarises the health of every provider for the tenant.
func (s *Service) Providers(ctx context.Context, tenant tenancy.ID) ([]ProviderStatus, error) {
	list, err := s.List(ctx, tenant)
	if err != nil {
		return nil, err
	}
	out := []ProviderStatus{}
	for _, d := range provider.All() {
		ps := ProviderStatus{Provider: string(d.Name), DisplayName: d.DisplayName, Status: "not_connected",
			Statuses: map[string]int{}, Messages: []string{}, Capability: map[string]bool{}, Details: []ProviderSource{},
			Reconciled: "not_reconciled"}
		for c, sup := range d.Capabilities {
			ps.Capability[string(c)] = sup.Supported
		}
		if !d.Supports(provider.CapReconciliation) {
			ps.Reconciled = "unsupported"
		}
		worst := -1
		recon := map[string]bool{}
		for _, src := range list {
			if src.Provider != string(d.Name) || !src.Enabled {
				continue
			}
			ps.Sources++
			ps.Statuses[src.Health.Status]++
			ps.Details = append(ps.Details, ProviderSource{ID: src.ID, Name: src.Name, Status: src.Health.Status, DataThrough: src.Health.DataThrough})
			if src.Health.Status == string(provider.StatusOK) {
				ps.Healthy++
			}
			if sev, ok := severity[src.Health.Status]; ok && sev > worst {
				worst, ps.Status = sev, src.Health.Status
			} else if !ok && worst < 0 {
				ps.Status = src.Health.Status
			}
			if src.Health.Status != string(provider.StatusOK) && src.Health.Message != "" {
				ps.Messages = append(ps.Messages, src.ID+": "+src.Health.Message)
			}
			if src.Health.LastSuccessAt != nil && (ps.LastSuccess == nil || src.Health.LastSuccessAt.After(*ps.LastSuccess)) {
				t := *src.Health.LastSuccessAt
				ps.LastSuccess = &t
			}
			if src.Health.DataThrough > ps.DataThrough {
				ps.DataThrough = src.Health.DataThrough
			}
			for _, r := range src.Reconciliation {
				switch {
				case r.Reconciled:
					recon["reconciled"] = true
				case r.Status == "passed" && r.Assurance == provider.AssuranceSameOrigin:
					recon["cross_checked"] = true
				case r.Status == "mismatch":
					recon["mismatch"] = true
				}
			}
		}
		switch {
		case recon["mismatch"]:
			ps.Reconciled = "mismatch"
		case recon["reconciled"]:
			ps.Reconciled = "reconciled"
		case recon["cross_checked"]:
			ps.Reconciled = "cross_checked"
		}
		out = append(out, ps)
	}
	return out, nil
}
