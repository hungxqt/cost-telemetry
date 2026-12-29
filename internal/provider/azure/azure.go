// Package azure is the Microsoft Azure data provider: Cost Management
// exports of the "Cost and usage details (FOCUS)" dataset in Blob Storage,
// the Cost Management Query API for reconciliation, Azure Advisor for
// recommendations and Azure Monitor for resource metrics.
//
// Access is keyless. In a cell on AWS the cell's outbound identity token is a
// federated client assertion for the customer's user-assigned managed
// identity (or app registration). In a cell on Azure (ADR-0015) sources of
// the cell's own Entra tenant are read with the ingest managed identity.
// Endpoints are built from validated names only.
package azure

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/hungxqt/cost-telemetry/internal/azureid"
	"github.com/hungxqt/cost-telemetry/internal/blob"
	"github.com/hungxqt/cost-telemetry/internal/cost"
	"github.com/hungxqt/cost-telemetry/internal/federation"
	"github.com/hungxqt/cost-telemetry/internal/provider"
)

// Adapter reads Azure sources.
type Adapter struct {
	Entra *federation.Entra // nil: only file:// sources work, unless Identity is set
	// Identity is the ingest managed identity of an Azure cell and
	// IdentityTenantID its Entra tenant. When set, it reads every source
	// instead of Entra federation.
	Identity         *azureid.Source
	IdentityTenantID string
	HTTP             *http.Client
	AllowFileSources bool
	// BlobEndpoint formats the Blob endpoint of an account; default
	// https://%s.blob.core.windows.net. ManagementEndpoint is
	// https://management.azure.com. Both are overridden in tests only.
	BlobEndpoint       string
	ManagementEndpoint string
}

func (a Adapter) request(src provider.Source) federation.Request {
	r := federation.Request{Tenant: src.Tenant, SourceID: src.Row.SourceID}
	if src.Row.FederationAudience != nil {
		r.Audience = *src.Row.FederationAudience
	}
	return r
}

func (a Adapter) token(src provider.Source, scope string) func(context.Context) (federation.Token, error) {
	return func(ctx context.Context) (federation.Token, error) {
		if a.Identity != nil {
			return a.cellToken(ctx, src, scope)
		}
		if a.Entra == nil {
			return federation.Token{}, provider.Errorf(provider.StatusNotConfigured, "federation_off",
				"azure: outbound identity federation is not configured in this cell")
		}
		return a.Entra.AccessToken(ctx, a.request(src), src.Azure.EntraTenantID, src.Azure.ClientID, scope)
	}
}

// cellToken returns a token of the cell's own managed identity. The source
// must name that identity, so that a source configured for federation is
// not silently read with other permissions.
func (a Adapter) cellToken(ctx context.Context, src provider.Source, scope string) (federation.Token, error) {
	if src.Azure == nil || !strings.EqualFold(src.Azure.EntraTenantID, a.IdentityTenantID) || !strings.EqualFold(src.Azure.ClientID, a.Identity.ClientID) {
		return federation.Token{}, provider.Errorf(provider.StatusNotConfigured, "cell_identity",
			"azure: this cell reads Azure sources of its own tenant %s with its ingest identity; set the source's tenant_id to %s and client_id to %s, and grant that identity read access (ADR-0015)",
			a.IdentityTenantID, a.IdentityTenantID, a.Identity.ClientID)
	}
	t, err := a.Identity.Token(ctx, strings.TrimSuffix(scope, "/.default"))
	if err != nil {
		return federation.Token{}, provider.Wrap(provider.StatusUnavailable, "identity_token", err, "azure: managed identity token")
	}
	return federation.NewToken(t.Value(), t.Expiry), nil
}

func (a Adapter) config(src provider.Source) error {
	if src.Kind() != provider.KindAzureFOCUS {
		return fmt.Errorf("azure: source %s is a %s source", src.Row.SourceID, src.Kind())
	}
	if src.Azure == nil {
		return provider.Errorf(provider.StatusNotConfigured, "no_config", "azure: source %s has no Azure configuration", src.Row.SourceID)
	}
	return nil
}

func exportPrefix(src provider.Source) string {
	return strings.Trim(src.Azure.RootPath+"/"+src.Azure.ExportName, "/")
}

// store returns the export directory as a read-only store.
func (a Adapter) store(src provider.Source) (blob.Store, error) {
	if src.Local() {
		if !a.AllowFileSources {
			return nil, provider.Errorf(provider.StatusPolicyBlocked, "file_source", "file:// data sources are only allowed in the local environment")
		}
		// A local copy of the container: the export directory is under it,
		// as in Blob Storage.
		loc, err := blob.ParseLocation(src.Row.ExportUri)
		if err != nil {
			return nil, provider.Wrap(provider.StatusNotConfigured, "export_uri", err, "invalid export URI")
		}
		fs, err := blob.NewFS(loc.Path)
		if err != nil {
			return nil, err
		}
		return blob.Sub(fs, exportPrefix(src))
	}
	format := a.BlobEndpoint
	if format == "" {
		format = "https://%s.blob.core.windows.net"
	}
	return newBlobStore(fmt.Sprintf(format, src.Azure.StorageAccount), src.Azure.Container, exportPrefix(src),
		a.token(src, federation.ScopeStorage), a.HTTP), nil
}

// Collector implements the pipeline's adapter.
func (a Adapter) Collector(_ context.Context, src provider.Source) (provider.Collector, error) {
	if err := a.config(src); err != nil {
		return nil, err
	}
	store, err := a.store(src)
	if err != nil {
		return nil, err
	}
	// Blob names in the manifest are relative to the container, so the
	// export directory is stripped from them.
	return &collector{Export: Export{Store: store, Prefix: exportPrefix(src)}}, nil
}

type collector struct{ Export }

// Check implements provider.Checker: authenticate, list the export
// directory and read the manifests, without downloading data files.
func (c *collector) Check(ctx context.Context) (provider.CheckResult, error) {
	var res provider.CheckResult
	objs, err := c.Store.List(ctx, "")
	if err != nil {
		s, _ := provider.StatusOf(err)
		res.Steps = append(res.Steps, provider.CheckStep{Name: "list_export", Status: s, Detail: err.Error()})
		return res, nil
	}
	manifests := 0
	for _, o := range objs {
		if isManifest(o.Key) {
			manifests++
		}
	}
	res.Steps = append(res.Steps, provider.CheckStep{Name: "list_export", Status: provider.StatusOK,
		Detail: fmt.Sprintf("%d files, %d export runs", len(objs), manifests)})
	ds, err := c.Deliveries(ctx, time.Time{})
	if err != nil {
		s, _ := provider.StatusOf(err)
		res.Steps = append(res.Steps, provider.CheckStep{Name: "read_manifests", Status: s, Detail: err.Error()})
		return res, nil
	}
	if len(ds) == 0 {
		res.Steps = append(res.Steps, provider.CheckStep{Name: "read_manifests", Status: provider.StatusNoData,
			Detail: "no complete export run yet; run the export once from the Azure portal"})
		return res, nil
	}
	last := ds[len(ds)-1]
	res.Steps = append(res.Steps, provider.CheckStep{Name: "read_manifests", Status: provider.StatusOK,
		Detail: fmt.Sprintf("%d billing periods; latest %s, schema %s, %s", len(ds), last.Period.Format("2006-01"), last.SchemaVersion, last.Format)})
	return res, nil
}

// Reference implements the pipeline's adapter: the Cost Management Query
// API when reconciliation is turned on for the source.
func (a Adapter) Reference(_ context.Context, src provider.Source) (cost.Reference, error) {
	if err := a.config(src); err != nil {
		return nil, err
	}
	if src.Local() || !src.Azure.Reconcile {
		return nil, nil
	}
	return CostQuery{Endpoint: a.ManagementEndpoint, Scope: src.Azure.BillingScope,
		Token: a.token(src, federation.ScopeManagement), HTTP: a.HTTP}, nil
}

// ManagementToken returns a token for Azure Resource Manager APIs (Advisor,
// Monitor) of a source.
func (a Adapter) ManagementToken(src provider.Source) func(context.Context) (federation.Token, error) {
	return a.token(src, federation.ScopeManagement)
}
