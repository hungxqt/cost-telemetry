package azure

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/hungxqt/cost-telemetry/internal/blob"
	"github.com/hungxqt/cost-telemetry/internal/federation"
	"github.com/hungxqt/cost-telemetry/internal/provider"
)

// newBlobStore returns a read-only store of one container of a customer's
// storage account; keys are relative to root, the export directory. The
// customer's container is never written.
func newBlobStore(endpoint, container, root string, token func(ctx context.Context) (federation.Token, error), client *http.Client) *blob.Azure {
	if client == nil {
		client = federation.NewHTTPClient(5 * time.Minute)
	}
	return &blob.Azure{
		Endpoint: endpoint, Container: container, Root: root, HTTP: client, ReadOnly: true,
		Token: func(ctx context.Context) (string, error) {
			t, err := token(ctx)
			if err != nil {
				return "", err
			}
			return t.Value(), nil
		},
		Classify: blobError,
		WrapTransport: func(err error) error {
			return provider.Wrap(provider.StatusUnavailable, "blob_unreachable", err, "azure blob")
		},
	}
}

func blobError(e *blob.AzureError) error {
	detail := federation.Redact(e.Code)
	if detail == "" {
		detail = federation.Redact(e.Body)
	}
	switch {
	case e.Status == http.StatusNotFound:
		return fmt.Errorf("%w: %s", blob.ErrNotFound, detail)
	case e.Status == http.StatusForbidden || e.Status == http.StatusUnauthorized:
		return provider.Errorf(provider.StatusPermissionDenied, "blob_forbidden",
			"azure blob: access denied (%d %s); grant Storage Blob Data Reader on the container to the identity", e.Status, detail)
	case e.Status == http.StatusTooManyRequests || e.Status >= 500:
		return provider.Errorf(provider.StatusUnavailable, "blob_unavailable", "azure blob: %d %s", e.Status, detail)
	}
	return provider.Errorf(provider.StatusFailed, "blob_error", "azure blob: %d %s", e.Status, detail)
}
