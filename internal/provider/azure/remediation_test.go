package azure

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
	subscription = "00000000-0000-4000-8000-00000000a001"
	vmID         = "/subscriptions/" + subscription + "/resourceGroups/rg-apps/providers/Microsoft.Compute/virtualMachines/vm-batch-1"
	jobID        = "0b0c0d0e-1111-4222-8333-444455556666"
)

func azureSource() provider.Source {
	return provider.Source{Tenant: "acme", Row: dbgen.CtDataSource{SourceID: "azure", Kind: string(provider.KindAzureFOCUS), Provider: "azure"},
		Azure: &dbgen.CtDataSourceAzure{EntraTenantID: "00000000-0000-4000-8000-000000000001", ClientID: "00000000-0000-4000-8000-000000000002"}}
}

func TestInspectVirtualMachine(t *testing.T) {
	status, body := http.StatusOK, `{"tags":{"Environment":"dev","aks-managed-poolName":"np1"},"properties":{
		"hardwareProfile":{"vmSize":"Standard_D4s_v5"},"priority":"Spot",
		"storageProfile":{"osDisk":{"diffDiskSettings":{"option":"Local"}}},
		"virtualMachineScaleSet":{"id":"/subscriptions/x/vmss/pool"},"availabilitySet":{"id":"/subscriptions/x/as/1"},
		"instanceView":{"statuses":[{"code":"ProvisioningState/succeeded"},{"code":"PowerState/running"}]}}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != vmID || r.URL.Query().Get("$expand") != "instanceView" || r.Header.Get("Authorization") != "Bearer test-token" {
			t.Errorf("request %s %s", r.Method, r.URL)
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	defer srv.Close()
	i := Inspector{Adapter: Adapter{ManagementEndpoint: srv.URL, HTTP: srv.Client()}, Token: token}
	tgt := playbook.Target{Provider: "azure", AccountID: subscription, ResourceType: playbook.TypeAzureVM, ResourceID: vmID}
	f, err := i.Inspect(context.Background(), azureSource(), tgt)
	if err != nil {
		t.Fatal(err)
	}
	if !f.Exists || f.State != "running" || f.Attrs["vm.size"] != "Standard_D4s_v5" || f.Attrs["vm.os_disk_ephemeral"] != "true" ||
		f.Attrs["vm.priority"] != "Spot" || f.Attrs["vm.in_availability_set"] != "true" || len(f.Related(playbook.RelScalingGroup)) != 1 ||
		len(f.Related(playbook.RelCluster)) != 1 {
		t.Fatalf("facts = %+v", f)
	}
	// Azure tag keys are case-insensitive.
	f.Provider = "azure"
	if env, ok := playbook.Environment("environment", f); !ok || env != "dev" {
		t.Errorf("environment = %q, %v", env, ok)
	}
	status, body = http.StatusOK, `{"properties":{"hardwareProfile":{"vmSize":"Standard_B2s"},"instanceView":{"statuses":[{"code":"PowerState/deallocated"}]}}}`
	f, _ = i.Inspect(context.Background(), azureSource(), tgt)
	if f.State != "deallocated" || f.Attrs["vm.priority"] != "Regular" || f.Attrs["vm.os_disk_ephemeral"] != "false" || f.Attrs["vm.in_availability_set"] != "false" {
		t.Fatalf("plain VM = %+v", f)
	}
	status = http.StatusNotFound
	if f, err := i.Inspect(context.Background(), azureSource(), tgt); err != nil || f.Exists {
		t.Fatalf("missing VM: %+v, %v", f, err)
	}
	status = http.StatusForbidden
	_, err = i.Inspect(context.Background(), azureSource(), tgt)
	if st, _ := provider.StatusOf(err); st != provider.StatusPermissionDenied {
		t.Fatalf("denied VM: %v", err)
	}
	tgt.ResourceID = "/subscriptions/" + subscription + "/resourceGroups/rg/providers/Microsoft.Sql/servers/x"
	if _, err := i.Inspect(context.Background(), azureSource(), tgt); err == nil {
		t.Fatal("a resource that is not a VM was inspected")
	}
}

func TestRunbookJobs(t *testing.T) {
	var (
		gotMethod, gotPath string
		gotBody            map[string]any
		status             = http.StatusCreated
		reply              = `{}`
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath, gotBody = r.Method, r.URL.Path, nil
		if r.URL.Query().Get("api-version") != automationAPIVersion {
			t.Errorf("api-version = %s", r.URL.Query().Get("api-version"))
		}
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &gotBody)
		w.WriteHeader(status)
		_, _ = io.WriteString(w, reply)
	}))
	defer srv.Close()
	r := Runbooks{Adapter: Adapter{ManagementEndpoint: srv.URL, HTTP: srv.Client()},
		Token: func(remediation.ConnectionInfo) func(context.Context) (federation.Token, error) { return token }}
	conn := remediation.ConnectionInfo{AccountID: subscription, Config: map[string]string{"resource_group": "rg-ops", "automation_account": "aa-finops"}}
	in := remediation.StartInput{ExecutionID: jobID, Automation: "CT-Vm-Deallocate", Parameters: map[string]string{"ResourceId": vmID, "ExecutionId": jobID}}
	jobPath := "/subscriptions/" + subscription + "/resourceGroups/rg-ops/providers/Microsoft.Automation/automationAccounts/aa-finops/jobs/" + jobID

	// The job is named after the execution, so creating it twice creates one job.
	id, err := r.Start(context.Background(), conn, in)
	props, _ := gotBody["properties"].(map[string]any)
	if err != nil || id != jobID || gotMethod != http.MethodPut || gotPath != jobPath ||
		props["runbook"].(map[string]any)["name"] != "CT-Vm-Deallocate" || props["parameters"].(map[string]any)["ResourceId"] != vmID {
		t.Fatalf("start = %q, %v: %s %s %v", id, err, gotMethod, gotPath, gotBody)
	}
	status = http.StatusConflict
	if id, err := r.Start(context.Background(), conn, in); err != nil || id != jobID {
		t.Fatalf("start of an existing job: %q, %v", id, err)
	}
	for code, refused := range map[int]bool{http.StatusForbidden: true, http.StatusBadRequest: true, http.StatusNotFound: true,
		http.StatusTooManyRequests: false, http.StatusBadGateway: false} {
		status = code
		_, err := r.Start(context.Background(), conn, in)
		if err == nil || errors.Is(err, remediation.ErrRejected) != refused {
			t.Errorf("%d: %v, want refused = %v", code, err, refused)
		}
	}

	status = http.StatusNotFound
	if _, found, err := r.Lookup(context.Background(), conn, in); err != nil || found {
		t.Fatalf("lookup of a job that does not exist: %v, %v", found, err)
	}
	run := remediation.Run{ExternalID: jobID}
	if _, err := r.Status(context.Background(), conn, run); !errors.Is(err, remediation.ErrLost) {
		t.Fatalf("status of a job that does not exist: %v", err)
	}
	status = http.StatusOK
	for state, want := range map[string]string{"New": playbook.RunRunning, "Activating": playbook.RunRunning, "Running": playbook.RunRunning,
		"Stopping": playbook.RunRunning, "Completed": playbook.RunSucceeded, "Failed": playbook.RunFailed, "Suspended": playbook.RunFailed,
		"Blocked": playbook.RunFailed, "Stopped": playbook.RunCancelled} {
		reply = `{"properties":{"status":"` + state + `","exception":"boom"}}`
		st, err := r.Status(context.Background(), conn, run)
		if err != nil || st.State != want {
			t.Errorf("%s: %+v, %v, want %s", state, st, err, want)
		}
		if want == playbook.RunFailed && !strings.Contains(st.Detail, "boom") {
			t.Errorf("%s: the exception is missing: %q", state, st.Detail)
		}
	}
	if id, found, err := r.Lookup(context.Background(), conn, in); err != nil || !found || id != jobID {
		t.Fatalf("lookup = %q, %v, %v", id, found, err)
	}
	if err := r.Stop(context.Background(), conn, run); err != nil || gotMethod != http.MethodPost || gotPath != jobPath+"/stop" {
		t.Fatalf("stop: %v, %s %s", err, gotMethod, gotPath)
	}
	// A connection that does not name the account cannot build a request.
	if _, err := r.Start(context.Background(), remediation.ConnectionInfo{AccountID: subscription, Config: map[string]string{"resource_group": "../x"}}, in); !errors.Is(err, remediation.ErrRejected) {
		t.Fatalf("incomplete connection: %v", err)
	}
}

func TestRunbookIdentityIsNotTheReader(t *testing.T) {
	src := azureSource()
	conn := remediation.ConnectionInfo{AccountID: subscription, Source: src, Config: map[string]string{"client_id": src.Azure.ClientID}}
	r := Runbooks{Adapter: Adapter{Entra: &federation.Entra{}}}
	if _, err := r.token(conn)(context.Background()); !errors.Is(err, remediation.ErrRejected) || !strings.Contains(err.Error(), "differ") {
		t.Fatalf("the reading identity was accepted for starting runbooks: %v", err)
	}
	conn.Config["client_id"] = "00000000-0000-4000-8000-000000000009"
	// A cell without outbound federation has no way to act as that identity.
	if _, err := (Runbooks{}).token(conn)(context.Background()); !errors.Is(err, remediation.ErrRejected) {
		t.Fatalf("no federation: %v", err)
	}
	conn.Config["client_id"] = "not-a-guid"
	if _, err := r.token(conn)(context.Background()); !errors.Is(err, remediation.ErrRejected) {
		t.Fatalf("invalid client ID: %v", err)
	}
}
