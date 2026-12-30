package gcp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hungxqt/cost-telemetry/internal/db/dbgen"
	"github.com/hungxqt/cost-telemetry/internal/federation"
	"github.com/hungxqt/cost-telemetry/internal/playbook"
	"github.com/hungxqt/cost-telemetry/internal/provider"
	"github.com/hungxqt/cost-telemetry/internal/remediation"
)

const (
	instanceID  = "//compute.googleapis.com/projects/demo-shop-dev/zones/asia-southeast1-b/instances/batch-1"
	executionID = "0b0c0d0e-1111-4222-8333-444455556666"
	workflowRun = "projects/demo-shop-dev/locations/asia-southeast1/workflows/ct-compute-stop/executions/abc-123"
)

func gcpSource() provider.Source {
	sa := "ct-reader@demo-billing.iam.gserviceaccount.com"
	return provider.Source{Tenant: "acme", Row: dbgen.CtDataSource{SourceID: "gcp", Kind: string(provider.KindGCPFOCUS), Provider: "gcp"},
		GCP: &dbgen.CtDataSourceGcp{ServiceAccountEmail: &sa}}
}

func TestInspectComputeInstance(t *testing.T) {
	status, body := http.StatusOK, `{"status":"RUNNING","machineType":"https://www.googleapis.com/compute/v1/projects/p/zones/z/machineTypes/e2-standard-4",
		"labels":{"environment":"dev","goog-gke-node":""},"scheduling":{"preemptible":true,"provisioningModel":"SPOT"},
		"disks":[{"type":"PERSISTENT"},{"type":"SCRATCH"},{"type":"SCRATCH"}],
		"metadata":{"items":[{"key":"created-by","value":"projects/1/zones/z/instanceGroupManagers/pool"}]}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/compute/v1/projects/demo-shop-dev/zones/asia-southeast1-b/instances/batch-1" || r.Header.Get("Authorization") != "Bearer gcp-token" {
			t.Errorf("request %s %s", r.Method, r.URL)
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	defer srv.Close()
	i := Inspector{Adapter: Adapter{HTTP: srv.Client()}, Endpoint: srv.URL, Token: token}
	tgt := playbook.Target{Provider: "gcp", AccountID: "demo-shop-dev", ResourceType: playbook.TypeGCPInstance, ResourceID: instanceID}
	f, err := i.Inspect(context.Background(), gcpSource(), tgt)
	if err != nil {
		t.Fatal(err)
	}
	if !f.Exists || f.State != "RUNNING" || f.Attrs["instance.machine_type"] != "e2-standard-4" || f.Attrs["instance.zone"] != "asia-southeast1-b" ||
		f.Attrs["instance.local_ssd_count"] != "2" || f.Attrs["instance.provisioning_model"] != "SPOT" || f.Tags["environment"] != "dev" ||
		len(f.Related(playbook.RelScalingGroup)) != 1 || len(f.Related(playbook.RelCluster)) != 1 {
		t.Fatalf("facts = %+v", f)
	}
	body = `{"status":"TERMINATED","machineType":"zones/z/machineTypes/n2-standard-2","disks":[{"type":"PERSISTENT"}]}`
	f, _ = i.Inspect(context.Background(), gcpSource(), tgt)
	if f.State != "TERMINATED" || f.Attrs["instance.local_ssd_count"] != "0" || f.Attrs["instance.provisioning_model"] != "STANDARD" || len(f.Relations) != 0 {
		t.Fatalf("plain instance = %+v", f)
	}
	status = http.StatusNotFound
	if f, err := i.Inspect(context.Background(), gcpSource(), tgt); err != nil || f.Exists {
		t.Fatalf("missing instance: %+v, %v", f, err)
	}
	status = http.StatusForbidden
	_, err = i.Inspect(context.Background(), gcpSource(), tgt)
	if st, _ := provider.StatusOf(err); st != provider.StatusPermissionDenied {
		t.Fatalf("denied instance: %v", err)
	}
	tgt.ResourceID = "//compute.googleapis.com/projects/demo-shop-dev/regions/asia-southeast1/disks/d1"
	if _, err := i.Inspect(context.Background(), gcpSource(), tgt); err == nil {
		t.Fatal("a resource that is not an instance was inspected")
	}
}

func TestWorkflowExecutions(t *testing.T) {
	var (
		gotMethod, gotPath string
		gotBody            map[string]any
		status             = http.StatusOK
		reply              = `{"name":"` + workflowRun + `","state":"ACTIVE"}`
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath, gotBody = r.Method, r.URL.Path, nil
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &gotBody)
		w.WriteHeader(status)
		_, _ = io.WriteString(w, reply)
	}))
	defer srv.Close()
	w := Workflows{Adapter: Adapter{HTTP: srv.Client()}, Endpoint: srv.URL,
		Token: func(remediation.ConnectionInfo) func(context.Context) (federation.Token, error) { return token }}
	conn := remediation.ConnectionInfo{AccountID: "demo-shop-dev", Config: map[string]string{"location": "asia-southeast1"}}
	in := remediation.StartInput{ExecutionID: executionID, Automation: "ct-compute-stop",
		Parameters: map[string]string{"project": "demo-shop-dev", "zone": "asia-southeast1-b", "instance": "batch-1"}}

	id, err := w.Start(context.Background(), conn, in)
	var argument map[string]string
	_ = json.Unmarshal([]byte(gotBody["argument"].(string)), &argument)
	if err != nil || id != workflowRun || gotMethod != http.MethodPost ||
		gotPath != "/v1/projects/demo-shop-dev/locations/asia-southeast1/workflows/ct-compute-stop/executions" ||
		argument["instance"] != "batch-1" || gotBody["labels"].(map[string]any)[executionLabel] != executionID {
		t.Fatalf("start = %q, %v: %s %s %v", id, err, gotMethod, gotPath, gotBody)
	}
	for code, refused := range map[int]bool{http.StatusForbidden: true, http.StatusNotFound: true, http.StatusBadRequest: true,
		http.StatusTooManyRequests: false, http.StatusServiceUnavailable: false} {
		status = code
		_, err := w.Start(context.Background(), conn, in)
		if err == nil || errors.Is(err, remediation.ErrRejected) != refused {
			t.Errorf("%d: %v, want refused = %v", code, err, refused)
		}
	}

	// The lookup matches the execution's label among the newest executions.
	status, reply = http.StatusOK, `{"executions":[{"name":"projects/demo-shop-dev/locations/asia-southeast1/workflows/ct-compute-stop/executions/other","labels":{"ct_execution_id":"someone-else"}},
		{"name":"`+workflowRun+`","labels":{"ct_execution_id":"`+executionID+`"}}]}`
	if id, found, err := w.Lookup(context.Background(), conn, in); err != nil || !found || id != workflowRun {
		t.Fatalf("lookup = %q, %v, %v", id, found, err)
	}
	reply = `{"executions":[]}`
	if _, found, err := w.Lookup(context.Background(), conn, in); err != nil || found {
		t.Fatalf("lookup with nothing started: %v, %v", found, err)
	}

	run := remediation.Run{ExternalID: workflowRun}
	for state, want := range map[string]string{"ACTIVE": playbook.RunRunning, "QUEUED": playbook.RunRunning, "UNAVAILABLE": playbook.RunRunning,
		"SUCCEEDED": playbook.RunSucceeded, "FAILED": playbook.RunFailed, "CANCELLED": playbook.RunCancelled} {
		reply = `{"name":"` + workflowRun + `","state":"` + state + `","result":"\"stopped\"","error":{"payload":"quota exceeded"}}`
		st, err := w.Status(context.Background(), conn, run)
		if err != nil || st.State != want {
			t.Errorf("%s: %+v, %v, want %s", state, st, err, want)
		}
		if state == "FAILED" && !strings.Contains(st.Detail, "quota exceeded") {
			t.Errorf("the error payload is missing: %q", st.Detail)
		}
	}
	if err := w.Stop(context.Background(), conn, run); err != nil || gotMethod != http.MethodPost || gotPath != "/v1/"+workflowRun+":cancel" {
		t.Fatalf("stop: %v, %s %s", err, gotMethod, gotPath)
	}
	status = http.StatusNotFound
	if _, err := w.Status(context.Background(), conn, run); !errors.Is(err, remediation.ErrLost) {
		t.Fatalf("status of an unknown execution: %v", err)
	}
	// An execution name that is not one never becomes a request path.
	if _, err := w.Status(context.Background(), conn, remediation.Run{ExternalID: "../../v1/projects/other"}); !errors.Is(err, remediation.ErrLost) {
		t.Fatalf("invalid execution name: %v", err)
	}
	if _, err := w.Start(context.Background(), remediation.ConnectionInfo{AccountID: "demo-shop-dev", Config: map[string]string{"location": "x/y"}}, in); !errors.Is(err, remediation.ErrRejected) {
		t.Fatalf("invalid location: %v", err)
	}
	// The workflows may live in a project of their own.
	status, reply = http.StatusOK, `{"name":"projects/demo-ops/locations/asia-southeast1/workflows/ct-compute-stop/executions/abc-123","state":"ACTIVE"}`
	own := remediation.ConnectionInfo{AccountID: "demo-shop-dev", Config: map[string]string{"location": "asia-southeast1", "workflow_project": "demo-ops"}}
	if _, err := w.Start(context.Background(), own, in); err != nil || gotPath != "/v1/projects/demo-ops/locations/asia-southeast1/workflows/ct-compute-stop/executions" {
		t.Fatalf("workflow project: %v, path %s", err, gotPath)
	}
	own.Config["workflow_project"] = "Not/A-Project"
	if _, err := w.Start(context.Background(), own, in); !errors.Is(err, remediation.ErrRejected) {
		t.Fatalf("invalid workflow project: %v", err)
	}
}

func TestWorkflowIdentityIsNotTheReader(t *testing.T) {
	src := gcpSource()
	conn := remediation.ConnectionInfo{AccountID: "demo-shop-dev", Source: src, Config: map[string]string{"service_account": *src.GCP.ServiceAccountEmail}}
	w := Workflows{Adapter: Adapter{Google: &federation.Google{}}}
	if _, err := w.token(conn)(context.Background()); !errors.Is(err, remediation.ErrRejected) || !strings.Contains(err.Error(), "differ") {
		t.Fatalf("the reading service account was accepted for starting workflows: %v", err)
	}
	conn.Config["service_account"] = "ct-trigger@demo-shop-dev.iam.gserviceaccount.com"
	if _, err := (Workflows{}).token(conn)(context.Background()); !errors.Is(err, remediation.ErrRejected) {
		t.Fatalf("no token exchange client: %v", err)
	}
}
