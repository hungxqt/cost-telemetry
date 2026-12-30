package gcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/hungxqt/cost-telemetry/internal/federation"
	"github.com/hungxqt/cost-telemetry/internal/playbook"
	"github.com/hungxqt/cost-telemetry/internal/provider"
	"github.com/hungxqt/cost-telemetry/internal/remediation"
)

// call sends one Google API request and returns the status and the body.
// Only a transport failure is an error.
func (a Adapter) call(ctx context.Context, method, rawURL string, token func(context.Context) (federation.Token, error), body any) (int, []byte, error) {
	tok, err := token(ctx)
	if err != nil {
		return 0, nil, err
	}
	var payload io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		payload = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, payload)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+tok.Value())
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	client := a.HTTP
	if client == nil {
		client = federation.NewHTTPClient(60 * time.Second)
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, provider.Wrap(provider.StatusUnavailable, "google_unreachable", err, "google api")
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return 0, nil, provider.Wrap(provider.StatusUnavailable, "google_read", err, "google api")
	}
	return resp.StatusCode, raw, nil
}

func googleError(status int, body []byte) error {
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return provider.Errorf(provider.StatusPermissionDenied, "google_forbidden", "google api: access denied (%d): %s", status,
			federation.Redact(string(body)))
	case status == http.StatusTooManyRequests || status >= 500:
		return provider.Errorf(provider.StatusUnavailable, "google_unavailable", "google api: %d", status)
	}
	return provider.Errorf(provider.StatusFailed, "google_error", "google api: %d %s", status, federation.Redact(string(body)))
}

// Inspector reads the state of Compute Engine instances for playbook plans
// (ADR-0017). The reading identity needs compute.instances.get, for example
// through roles/compute.viewer on the project.
type Inspector struct {
	Adapter  Adapter
	Endpoint string // https://compute.googleapis.com unless overridden in tests
	// Token is replaced in tests; nil uses the source's reading identity.
	Token func(context.Context) (federation.Token, error)
}

var zonedInstance = regexp.MustCompile(`^//compute\.googleapis\.com/projects/([a-z][a-z0-9-]{4,28}[a-z0-9])/zones/([a-z0-9-]{1,40})/instances/([a-z0-9-]{1,63})$`)

type instanceResponse struct {
	Status      string            `json:"status"`
	MachineType string            `json:"machineType"`
	Labels      map[string]string `json:"labels"`
	Scheduling  struct {
		Preemptible       bool   `json:"preemptible"`
		ProvisioningModel string `json:"provisioningModel"`
	} `json:"scheduling"`
	Disks []struct {
		Type string `json:"type"`
	} `json:"disks"`
	Metadata struct {
		Items []struct {
			Key   string `json:"key"`
			Value string `json:"value"`
		} `json:"items"`
	} `json:"metadata"`
}

// Inspect implements remediation.Inspector.
func (i Inspector) Inspect(ctx context.Context, src provider.Source, t playbook.Target) (playbook.Facts, error) {
	f := playbook.Facts{Tags: map[string]string{}, Attrs: map[string]string{}, Relations: []playbook.Relation{}, Unknown: []string{},
		ObservedAt: time.Now().UTC()}
	if err := i.Adapter.config(src); err != nil {
		return f, err
	}
	m := zonedInstance.FindStringSubmatch(t.ResourceID)
	if t.ResourceType != playbook.TypeGCPInstance || m == nil {
		return f, provider.Errorf(provider.StatusUnsupported, "resource_type", "gcp: only Compute Engine instances can be inspected")
	}
	endpoint := i.Endpoint
	if endpoint == "" {
		endpoint = "https://compute.googleapis.com"
	}
	token := i.Token
	if token == nil {
		token = i.Adapter.Token(src)
	}
	status, body, err := i.Adapter.call(ctx, http.MethodGet,
		fmt.Sprintf("%s/compute/v1/projects/%s/zones/%s/instances/%s", strings.TrimRight(endpoint, "/"), m[1], m[2], m[3]), token, nil)
	if err != nil {
		return f, err
	}
	if status == http.StatusNotFound {
		return f, nil
	}
	if status != http.StatusOK {
		return f, googleError(status, body)
	}
	var in instanceResponse
	if err := json.Unmarshal(body, &in); err != nil {
		return f, provider.Wrap(provider.StatusFailed, "google_decode", err, "gcp: instance")
	}
	f.Exists, f.State = true, in.Status
	if in.Labels != nil {
		f.Tags = in.Labels
	}
	f.Attrs["instance.zone"] = m[2]
	f.Attrs["instance.machine_type"] = in.MachineType[strings.LastIndex(in.MachineType, "/")+1:]
	scratch := 0
	for _, d := range in.Disks {
		if d.Type == "SCRATCH" {
			scratch++
		}
	}
	f.Attrs["instance.local_ssd_count"] = strconv.Itoa(scratch)
	model := in.Scheduling.ProvisioningModel
	if model == "" {
		model = "STANDARD"
	}
	if in.Scheduling.Preemptible {
		model = "SPOT"
	}
	f.Attrs["instance.provisioning_model"] = model
	for _, item := range in.Metadata.Items {
		switch {
		case item.Key == "created-by" && strings.Contains(item.Value, "/instanceGroupManagers/"):
			f.Relations = append(f.Relations, playbook.Relation{Kind: playbook.RelScalingGroup, ID: item.Value})
		case item.Key == "cluster-name" || item.Key == "kube-env":
			f.Relations = append(f.Relations, playbook.Relation{Kind: playbook.RelCluster, ID: "gke:" + item.Key})
		}
	}
	for k, v := range f.Tags {
		if k == "goog-gke-node" || k == "goog-k8s-cluster-name" {
			f.Relations = append(f.Relations, playbook.Relation{Kind: playbook.RelCluster, ID: k + "=" + v})
		}
	}
	return f, nil
}

// Workflows starts Google Cloud Workflows that the customer owns
// (ADR-0017). It acts as the service account the connection names, which the
// customer grants roles/workflows.invoker. That account is not the one that
// reads. The workflow changes resources with its own service account. Only
// a cell on AWS uses it: there the token's subject is the remediation role.
//
// Workflows has no idempotency token. The engine looks an execution up by
// its label before it starts one; the customer's workflows are written so
// that running twice is harmless (stopping a stopped instance does nothing).
type Workflows struct {
	Adapter  Adapter
	Endpoint string // https://workflowexecutions.googleapis.com unless overridden in tests
	// Token is replaced in tests; nil uses the connection's service account.
	Token func(c remediation.ConnectionInfo) func(context.Context) (federation.Token, error)
}

// Mechanism implements remediation.Executor.
func (Workflows) Mechanism() string { return playbook.MechanismGCPWorkflow }

var (
	workflowName  = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,62}$`)
	locationName  = regexp.MustCompile(`^[a-z]+-[a-z]+[0-9]+$`)
	executionName = regexp.MustCompile(`^projects/[a-z0-9-]{6,30}/locations/[a-z0-9-]+/workflows/[a-z][a-z0-9_-]{0,62}/executions/[A-Za-z0-9_-]{1,128}$`)
)

// executionLabel carries the execution's ID on the workflow execution.
const executionLabel = "ct_execution_id"

func (w Workflows) base() string {
	if w.Endpoint != "" {
		return strings.TrimRight(w.Endpoint, "/")
	}
	return "https://workflowexecutions.googleapis.com"
}

// token returns a token of the connection's service account.
func (w Workflows) token(c remediation.ConnectionInfo) func(context.Context) (federation.Token, error) {
	if w.Token != nil {
		return w.Token(c)
	}
	return func(ctx context.Context) (federation.Token, error) {
		a, src := w.Adapter, c.Source
		sa := c.Config["service_account"]
		req := federation.Request{Tenant: src.Tenant, SourceID: src.Row.SourceID}
		if src.Row.FederationAudience != nil {
			req.Audience = *src.Row.FederationAudience
		}
		switch {
		case src.GCP == nil || sa == "":
			return federation.Token{}, fmt.Errorf("%w: the connection has no Google Cloud source or service account", remediation.ErrRejected)
		case src.GCP.ServiceAccountEmail != nil && strings.EqualFold(*src.GCP.ServiceAccountEmail, sa):
			return federation.Token{}, fmt.Errorf("%w: the service account that starts workflows must differ from the one that reads", remediation.ErrRejected)
		case a.Google == nil:
			return federation.Token{}, fmt.Errorf("%w: no token exchange client is configured in this cell", remediation.ErrRejected)
		case a.Identity != nil:
			// A cell on Google Cloud has one identity. Impersonating the
			// connection's account from it would let the process that
			// reads also start workflows (ADR-0017).
			return federation.Token{}, fmt.Errorf("%w: a cell on Google Cloud does not start workflows", remediation.ErrRejected)
		}
		return a.Google.AccessToken(ctx, req, src.GCP.WifProvider, sa)
	}
}

func (w Workflows) parent(c remediation.ConnectionInfo, workflow string) (string, error) {
	location := c.Config["location"]
	// The workflows live in the connection's project unless the customer
	// keeps them in a project of their own.
	project := c.Config["workflow_project"]
	if project == "" {
		project = c.AccountID
	}
	if !projectIDPattern.MatchString(project) || !locationName.MatchString(location) || !workflowName.MatchString(workflow) {
		return "", fmt.Errorf("%w: the connection does not name a project and location, or the workflow name is invalid", remediation.ErrRejected)
	}
	return fmt.Sprintf("projects/%s/locations/%s/workflows/%s", project, location, workflow), nil
}

func refused(status int) bool {
	return status >= 400 && status < 500 && status != http.StatusTooManyRequests && status != http.StatusRequestTimeout
}

type workflowExecution struct {
	Name   string            `json:"name"`
	State  string            `json:"state"`
	Result string            `json:"result"`
	Labels map[string]string `json:"labels"`
	Error  *struct {
		Payload string `json:"payload"`
		Context string `json:"context"`
	} `json:"error"`
}

// Start implements remediation.Executor.
func (w Workflows) Start(ctx context.Context, c remediation.ConnectionInfo, in remediation.StartInput) (string, error) {
	parent, err := w.parent(c, in.Automation)
	if err != nil {
		return "", err
	}
	argument, err := json.Marshal(in.Parameters)
	if err != nil {
		return "", err
	}
	status, raw, err := w.Adapter.call(ctx, http.MethodPost, w.base()+"/v1/"+parent+"/executions", w.token(c),
		map[string]any{"argument": string(argument), "labels": map[string]string{executionLabel: in.ExecutionID}})
	switch {
	case err != nil:
		return "", err
	case status == http.StatusOK:
		var ex workflowExecution
		if err := json.Unmarshal(raw, &ex); err != nil || !executionName.MatchString(ex.Name) {
			return "", fmt.Errorf("gcp: Workflows returned no execution name")
		}
		return ex.Name, nil
	case refused(status):
		return "", fmt.Errorf("%w: %d %s", remediation.ErrRejected, status, federation.Redact(string(raw)))
	}
	return "", googleError(status, raw)
}

// Lookup implements remediation.Executor. It reads the newest executions of
// the workflow and matches the label; an execution is looked up within
// minutes of its start, so it is among them.
func (w Workflows) Lookup(ctx context.Context, c remediation.ConnectionInfo, in remediation.StartInput) (string, bool, error) {
	parent, err := w.parent(c, in.Automation)
	if err != nil {
		return "", false, err
	}
	status, raw, err := w.Adapter.call(ctx, http.MethodGet, w.base()+"/v1/"+parent+"/executions?pageSize=100&view=FULL", w.token(c), nil)
	if err != nil {
		return "", false, err
	}
	if status != http.StatusOK {
		if refused(status) {
			return "", false, fmt.Errorf("%w: %d %s", remediation.ErrRejected, status, federation.Redact(string(raw)))
		}
		return "", false, googleError(status, raw)
	}
	var list struct {
		Executions []workflowExecution `json:"executions"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		return "", false, err
	}
	for _, ex := range list.Executions {
		if ex.Labels[executionLabel] == in.ExecutionID && executionName.MatchString(ex.Name) {
			return ex.Name, true, nil
		}
	}
	return "", false, nil
}

// Status implements remediation.Executor.
func (w Workflows) Status(ctx context.Context, c remediation.ConnectionInfo, r remediation.Run) (remediation.RunStatus, error) {
	if !executionName.MatchString(r.ExternalID) {
		return remediation.RunStatus{}, remediation.ErrLost
	}
	status, raw, err := w.Adapter.call(ctx, http.MethodGet, w.base()+"/v1/"+r.ExternalID, w.token(c), nil)
	switch {
	case err != nil:
		return remediation.RunStatus{}, err
	case status == http.StatusNotFound:
		return remediation.RunStatus{}, remediation.ErrLost
	case status != http.StatusOK:
		return remediation.RunStatus{}, googleError(status, raw)
	}
	var ex workflowExecution
	if err := json.Unmarshal(raw, &ex); err != nil {
		return remediation.RunStatus{}, err
	}
	st := remediation.RunStatus{State: playbook.RunRunning, Detail: ex.State, Outputs: map[string]string{}}
	switch ex.State {
	case "SUCCEEDED":
		st.State = playbook.RunSucceeded
		st.Outputs["result"] = ex.Result[:min(len(ex.Result), 512)]
	case "FAILED":
		st.State = playbook.RunFailed
		if ex.Error != nil {
			st.Detail = ex.Error.Payload[:min(len(ex.Error.Payload), 1000)]
		}
	case "CANCELLED":
		st.State = playbook.RunCancelled
	}
	return st, nil
}

// Stop implements remediation.Executor.
func (w Workflows) Stop(ctx context.Context, c remediation.ConnectionInfo, r remediation.Run) error {
	if !executionName.MatchString(r.ExternalID) {
		return remediation.ErrLost
	}
	status, raw, err := w.Adapter.call(ctx, http.MethodPost, w.base()+"/v1/"+r.ExternalID+":cancel", w.token(c), map[string]any{})
	switch {
	case err != nil:
		return err
	case status == http.StatusNotFound:
		return remediation.ErrLost
	case status >= 300:
		return googleError(status, raw)
	}
	return nil
}
