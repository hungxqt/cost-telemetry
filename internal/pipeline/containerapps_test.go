package pipeline

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hungxqt/cost-telemetry/internal/jobs"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

const testJobID = "/subscriptions/12345678-1234-1234-1234-123456789012/resourceGroups/rg-ct/providers/Microsoft.App/jobs/ct-a-prod-ingest"

func TestKickStartsTheSavedTemplate(t *testing.T) {
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		body = string(b)
		if r.Method != http.MethodPost || r.URL.Path != testJobID+"/start" || r.URL.Query().Get("api-version") != ContainerAppsAPIVersion ||
			r.Header.Get("Authorization") != "Bearer arm" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusAccepted)
	}))
	defer srv.Close()
	s := ContainerAppsJob{JobID: testJobID, Endpoint: srv.URL, HTTP: srv.Client(),
		Token: func(context.Context) (string, error) { return "arm", nil }}
	if err := s.Kick(context.Background()); err != nil {
		t.Fatal(err)
	}
	// No containers or initContainers field: an override needs jobs/write.
	var m map[string]any
	if err := json.Unmarshal([]byte(body), &m); err != nil || len(m) != 0 {
		t.Fatalf("start body = %q, want {}", body)
	}
}

func TestKickErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"error":{"code":"AuthorizationFailed","message":"no"}}`)
	}))
	defer srv.Close()
	tok := func(context.Context) (string, error) { return "arm", nil }
	s := ContainerAppsJob{JobID: testJobID, Endpoint: srv.URL, HTTP: srv.Client(), Token: tok}
	if err := s.Kick(context.Background()); err == nil || !strings.Contains(err.Error(), "403 AuthorizationFailed") {
		t.Fatalf("forbidden: %v", err)
	}
	for _, bad := range []string{"", "https://evil.example.com/x", testJobID + "/../../x", testJobID + "?x=1"} {
		s := ContainerAppsJob{JobID: bad, Endpoint: srv.URL, HTTP: srv.Client(), Token: tok}
		if err := s.Kick(context.Background()); err == nil || !strings.Contains(err.Error(), "invalid job resource ID") {
			t.Errorf("job ID %q: %v", bad, err)
		}
	}
	if err := (QueueStarter{}).queue(context.Background(), "t", ExecutePayload{RunID: "bad id"}); err == nil {
		t.Fatal("an invalid run ID was queued")
	}
}

func TestExecuteHandlerRejectsBadPayloads(t *testing.T) {
	h := ExecuteHandler(&Pipeline{}, nil)
	ctx := tenancy.WithID(context.Background(), "tenant-a")
	for _, payload := range []string{
		`not json`,
		`{"mode":"run","run_id":"bad id","trigger":"manual"}`,
		`{"mode":"run","run_id":"job-1","trigger":"cli"}`,
		`{"mode":"check","run_id":"check-1"}`,
		`{"mode":"drop","run_id":"job-1"}`,
	} {
		err := h(ctx, jobs.Job{ID: "1", Kind: ExecuteKind, Payload: []byte(payload)})
		if err == nil || !jobs.IsPermanent(err) {
			t.Errorf("%s: err = %v, want a permanent error", payload, err)
		}
	}
	if err := h(context.Background(), jobs.Job{Payload: []byte(`{}`)}); err == nil || !jobs.IsPermanent(err) {
		t.Errorf("no tenant: %v", err)
	}
}

func TestCloudRunJobRunsWithoutOverrides(t *testing.T) {
	const name = "projects/contoso-costs/locations/asia-southeast1/jobs/ct-a-prod-ingest"
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		body = string(b)
		switch {
		case r.Header.Get("Authorization") != "Bearer goog":
			w.WriteHeader(http.StatusUnauthorized)
		case r.Method == http.MethodPost && r.URL.Path == "/v2/"+name+":run":
			_, _ = io.WriteString(w, `{"name":"projects/contoso-costs/locations/asia-southeast1/operations/1"}`)
		default:
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"error":{"code":403,"status":"PERMISSION_DENIED"}}`)
		}
	}))
	defer srv.Close()
	tok := func(context.Context) (string, error) { return "goog", nil }
	j := CloudRunJob{Name: name, Endpoint: srv.URL, HTTP: srv.Client(), Token: tok}
	if err := j.Kick(context.Background()); err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(body), &m); err != nil || len(m) != 0 {
		t.Fatalf("run body = %q, want {} (no overrides)", body)
	}
	j.Name = "projects/contoso-costs/locations/asia-southeast1/jobs/other"
	if err := j.Kick(context.Background()); err == nil || !strings.Contains(err.Error(), "403 PERMISSION_DENIED") {
		t.Fatalf("forbidden: %v", err)
	}
	for _, bad := range []string{"", testJobID, name + "/../x", "projects/x/locations/asia-southeast1/jobs/j", name + ":run"} {
		if err := (CloudRunJob{Name: bad, Endpoint: srv.URL, Token: tok}).Kick(context.Background()); err == nil || !strings.Contains(err.Error(), "invalid Cloud Run job name") {
			t.Errorf("job %q: %v", bad, err)
		}
	}
}
