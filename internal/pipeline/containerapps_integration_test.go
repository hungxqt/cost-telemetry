//go:build integration

package pipeline_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hungxqt/cost-telemetry/internal/db/dbtest"
	"github.com/hungxqt/cost-telemetry/internal/jobs"
	"github.com/hungxqt/cost-telemetry/internal/pipeline"
)

// TestQueueStarterQueuesOnce: the run is queued once per run ID, a failed
// start keeps it queued, and a drain runs it.
func TestQueueStarterQueuesOnce(t *testing.T) {
	e := dbtest.New(t)
	ctx := context.Background()
	tenant := e.Tenant(t, "tenant-a")
	var starts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		starts.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	s := pipeline.QueueStarter{Pool: e.App, Logger: logger, Kicker: pipeline.ContainerAppsJob{Endpoint: srv.URL, HTTP: srv.Client(),
		JobID: "/subscriptions/12345678-1234-1234-1234-123456789012/resourceGroups/rg/providers/Microsoft.App/jobs/ct-ingest",
		Token: func(context.Context) (string, error) { return "arm", nil }}}
	for range 2 {
		if err := s.Start(ctx, tenant, "job-42", "manual"); err != nil {
			t.Fatalf("a failed start must not fail the request: %v", err)
		}
	}
	if err := s.StartCheck(ctx, tenant, "check-7", "src-1"); err != nil {
		t.Fatal(err)
	}
	if starts.Load() != 3 {
		t.Fatalf("start requests = %d, want 3", starts.Load())
	}
	var got []pipeline.ExecutePayload
	r := &jobs.Runner{Pool: e.App, Logger: logger, Owner: "drain", LeaseDuration: 6 * time.Second, JobTimeout: 10 * time.Second,
		Handlers: map[string]jobs.Handler{pipeline.ExecuteKind: func(_ context.Context, j jobs.Job) error {
			var p pipeline.ExecutePayload
			if err := json.Unmarshal(j.Payload, &p); err != nil {
				return err
			}
			got = append(got, p)
			return nil
		}}}
	r.Concurrency = 1
	n, err := r.Drain(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 || len(got) != 2 {
		t.Fatalf("drained %d jobs: %+v; want one run and one check", n, got)
	}
	seen := map[string]pipeline.ExecutePayload{}
	for _, p := range got {
		seen[p.Mode] = p
	}
	if seen["run"].RunID != "job-42" || seen["run"].Trigger != "manual" || seen["check"].SourceID != "src-1" {
		t.Fatalf("payloads = %+v", got)
	}
}
