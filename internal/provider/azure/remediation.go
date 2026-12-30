package azure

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

// API versions of the calls below.
const (
	computeAPIVersion    = "2024-07-01"
	automationAPIVersion = "2023-11-01"
)

func (a Adapter) managementBase() string {
	if a.ManagementEndpoint != "" {
		return strings.TrimRight(a.ManagementEndpoint, "/")
	}
	return "https://management.azure.com"
}

// arm sends one Azure Resource Manager request and returns the status and
// the body. Only a transport failure is an error.
func (a Adapter) arm(ctx context.Context, method, rawURL string, token func(context.Context) (federation.Token, error), body any) (int, []byte, error) {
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
		return 0, nil, provider.Wrap(provider.StatusUnavailable, "arm_unreachable", err, "azure resource manager")
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return 0, nil, provider.Wrap(provider.StatusUnavailable, "arm_read", err, "azure resource manager")
	}
	return resp.StatusCode, raw, nil
}

func armError(status int, body []byte) error {
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return provider.Errorf(provider.StatusPermissionDenied, "arm_forbidden", "azure resource manager: access denied (%d): %s", status,
			federation.Redact(string(body)))
	case status == http.StatusTooManyRequests || status >= 500:
		return provider.Errorf(provider.StatusUnavailable, "arm_unavailable", "azure resource manager: %d", status)
	}
	return provider.Errorf(provider.StatusFailed, "arm_error", "azure resource manager: %d %s", status, federation.Redact(string(body)))
}

// Inspector reads the state of Azure virtual machines for playbook plans
// (ADR-0017), with the identity that reads Advisor and Azure Monitor: the
// Reader role is enough.
type Inspector struct {
	Adapter Adapter
	// Token is replaced in tests; nil uses the source's reading identity.
	Token func(context.Context) (federation.Token, error)
}

type vmResponse struct {
	Tags       map[string]string `json:"tags"`
	Properties struct {
		HardwareProfile struct {
			VMSize string `json:"vmSize"`
		} `json:"hardwareProfile"`
		StorageProfile struct {
			OSDisk struct {
				DiffDiskSettings *struct {
					Option string `json:"option"`
				} `json:"diffDiskSettings"`
			} `json:"osDisk"`
		} `json:"storageProfile"`
		Priority               string `json:"priority"`
		VirtualMachineScaleSet *struct {
			ID string `json:"id"`
		} `json:"virtualMachineScaleSet"`
		AvailabilitySet *struct {
			ID string `json:"id"`
		} `json:"availabilitySet"`
		InstanceView struct {
			Statuses []struct {
				Code string `json:"code"`
			} `json:"statuses"`
		} `json:"instanceView"`
	} `json:"properties"`
}

// Inspect implements remediation.Inspector.
func (i Inspector) Inspect(ctx context.Context, src provider.Source, t playbook.Target) (playbook.Facts, error) {
	f := playbook.Facts{Tags: map[string]string{}, Attrs: map[string]string{}, Relations: []playbook.Relation{}, Unknown: []string{},
		ObservedAt: time.Now().UTC()}
	if err := i.Adapter.config(src); err != nil {
		return f, err
	}
	if t.ResourceType != playbook.TypeAzureVM || !vmResourcePattern.MatchString(t.ResourceID) {
		return f, provider.Errorf(provider.StatusUnsupported, "resource_type", "azure: only virtual machines can be inspected")
	}
	token := i.Token
	if token == nil {
		token = i.Adapter.ManagementToken(src)
	}
	status, body, err := i.Adapter.arm(ctx, http.MethodGet,
		i.Adapter.managementBase()+t.ResourceID+"?api-version="+computeAPIVersion+"&$expand=instanceView", token, nil)
	if err != nil {
		return f, err
	}
	if status == http.StatusNotFound {
		return f, nil
	}
	if status != http.StatusOK {
		return f, armError(status, body)
	}
	var vm vmResponse
	if err := json.Unmarshal(body, &vm); err != nil {
		return f, provider.Wrap(provider.StatusFailed, "arm_decode", err, "azure: virtual machine")
	}
	f.Exists = true
	if vm.Tags != nil {
		f.Tags = vm.Tags
	}
	f.State = "unknown"
	for _, s := range vm.Properties.InstanceView.Statuses {
		if state, ok := strings.CutPrefix(s.Code, "PowerState/"); ok {
			f.State = state
		}
	}
	p := vm.Properties
	f.Attrs["vm.size"] = p.HardwareProfile.VMSize
	f.Attrs["vm.os_disk_ephemeral"] = strconv.FormatBool(p.StorageProfile.OSDisk.DiffDiskSettings != nil && p.StorageProfile.OSDisk.DiffDiskSettings.Option != "")
	priority := p.Priority
	if priority == "" {
		priority = "Regular"
	}
	f.Attrs["vm.priority"] = priority
	f.Attrs["vm.in_availability_set"] = strconv.FormatBool(p.AvailabilitySet != nil && p.AvailabilitySet.ID != "")
	if p.VirtualMachineScaleSet != nil && p.VirtualMachineScaleSet.ID != "" {
		f.Relations = append(f.Relations, playbook.Relation{Kind: playbook.RelScalingGroup, ID: p.VirtualMachineScaleSet.ID})
	}
	for k := range f.Tags {
		if l := strings.ToLower(k); strings.HasPrefix(l, "aks-managed") || strings.HasPrefix(l, "kubernetes.io") || strings.HasPrefix(l, "k8s-azure") {
			f.Relations = append(f.Relations, playbook.Relation{Kind: playbook.RelCluster, ID: k})
		}
	}
	return f, nil
}

// Runbooks starts Azure Automation runbooks that the customer owns
// (ADR-0017). It uses the identity the connection names, which the customer
// grants the Automation Job Operator role on the Automation account. That
// identity is not the one that reads: the reader cannot start a runbook. The
// runbook changes resources with the Automation account's own identity.
type Runbooks struct {
	Adapter Adapter
	// Token is replaced in tests; nil uses the connection's identity.
	Token func(c remediation.ConnectionInfo) func(context.Context) (federation.Token, error)
}

// Mechanism implements remediation.Executor.
func (Runbooks) Mechanism() string { return playbook.MechanismAzureRunbook }

var (
	guidValue = regexp.MustCompile(`^[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$`)
	armName   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.()-]{0,89}$`)
)

// token returns a Resource Manager token of the connection's identity.
func (r Runbooks) token(c remediation.ConnectionInfo) func(context.Context) (federation.Token, error) {
	if r.Token != nil {
		return r.Token(c)
	}
	return func(ctx context.Context) (federation.Token, error) {
		a, src := r.Adapter, c.Source
		clientID := c.Config["client_id"]
		switch {
		case src.Azure == nil || !guidValue.MatchString(clientID):
			return federation.Token{}, fmt.Errorf("%w: the connection has no Azure source or client_id", remediation.ErrRejected)
		case strings.EqualFold(clientID, src.Azure.ClientID):
			return federation.Token{}, fmt.Errorf("%w: the identity that starts runbooks must differ from the identity that reads", remediation.ErrRejected)
		case a.Identity != nil:
			// A cell on Azure has one identity, which reads. It has no way to
			// act as a second identity, so it cannot keep the two apart.
			return federation.Token{}, fmt.Errorf("%w: a cell hosted on Azure cannot start runbooks yet (ADR-0017)", remediation.ErrRejected)
		case a.Entra == nil:
			return federation.Token{}, fmt.Errorf("%w: outbound identity federation is not configured in this cell", remediation.ErrRejected)
		}
		return a.Entra.AccessToken(ctx, a.request(src), src.Azure.EntraTenantID, clientID, federation.ScopeManagement)
	}
}

func (r Runbooks) jobURL(c remediation.ConnectionInfo, job, suffix string) (string, error) {
	rg, account := c.Config["resource_group"], c.Config["automation_account"]
	if !guidValue.MatchString(c.AccountID) || !armName.MatchString(rg) || !armName.MatchString(account) || !guidValue.MatchString(job) {
		return "", fmt.Errorf("%w: the connection does not name a subscription, resource group and Automation account", remediation.ErrRejected)
	}
	return fmt.Sprintf("%s/subscriptions/%s/resourceGroups/%s/providers/Microsoft.Automation/automationAccounts/%s/jobs/%s%s?api-version=%s",
		r.Adapter.managementBase(), c.AccountID, rg, account, job, suffix, automationAPIVersion), nil
}

// rejected reports whether a status means the request itself was refused.
func rejected(status int) bool {
	return status >= 400 && status < 500 && status != http.StatusTooManyRequests && status != http.StatusRequestTimeout
}

// Start implements remediation.Executor. The job is named after the
// execution, so creating it twice creates one job.
func (r Runbooks) Start(ctx context.Context, c remediation.ConnectionInfo, in remediation.StartInput) (string, error) {
	u, err := r.jobURL(c, in.ExecutionID, "")
	if err != nil {
		return "", err
	}
	body := map[string]any{"properties": map[string]any{"runbook": map[string]string{"name": in.Automation}, "parameters": in.Parameters}}
	status, raw, err := r.Adapter.arm(ctx, http.MethodPut, u, r.token(c), body)
	switch {
	case err != nil:
		return "", err
	case status == http.StatusCreated || status == http.StatusOK || status == http.StatusConflict:
		return in.ExecutionID, nil
	case rejected(status):
		return "", fmt.Errorf("%w: %d %s", remediation.ErrRejected, status, federation.Redact(string(raw)))
	}
	return "", armError(status, raw)
}

type jobResponse struct {
	Properties struct {
		Status    string `json:"status"`
		Exception string `json:"exception"`
		Runbook   struct {
			Name string `json:"name"`
		} `json:"runbook"`
	} `json:"properties"`
}

func (r Runbooks) job(ctx context.Context, c remediation.ConnectionInfo, id string) (jobResponse, bool, error) {
	var j jobResponse
	u, err := r.jobURL(c, id, "")
	if err != nil {
		return j, false, err
	}
	status, raw, err := r.Adapter.arm(ctx, http.MethodGet, u, r.token(c), nil)
	switch {
	case err != nil:
		return j, false, err
	case status == http.StatusNotFound:
		return j, false, nil
	case status != http.StatusOK:
		return j, false, armError(status, raw)
	}
	return j, true, json.Unmarshal(raw, &j)
}

// Lookup implements remediation.Executor.
func (r Runbooks) Lookup(ctx context.Context, c remediation.ConnectionInfo, in remediation.StartInput) (string, bool, error) {
	_, found, err := r.job(ctx, c, in.ExecutionID)
	return in.ExecutionID, found, err
}

// Status implements remediation.Executor.
func (r Runbooks) Status(ctx context.Context, c remediation.ConnectionInfo, run remediation.Run) (remediation.RunStatus, error) {
	j, found, err := r.job(ctx, c, run.ExternalID)
	if err != nil {
		return remediation.RunStatus{}, err
	}
	if !found {
		return remediation.RunStatus{}, remediation.ErrLost
	}
	st := remediation.RunStatus{State: playbook.RunRunning, Detail: j.Properties.Status}
	switch j.Properties.Status {
	case "Completed":
		st.State = playbook.RunSucceeded
	case "Failed", "Suspended", "Blocked", "Disconnected":
		// A suspended job waits for someone to resume it; nothing resumes it here.
		st.State, st.Detail = playbook.RunFailed, strings.TrimSpace(j.Properties.Status+": "+j.Properties.Exception)
	case "Stopped":
		st.State = playbook.RunCancelled
	}
	return st, nil
}

// Stop implements remediation.Executor.
func (r Runbooks) Stop(ctx context.Context, c remediation.ConnectionInfo, run remediation.Run) error {
	u, err := r.jobURL(c, run.ExternalID, "/stop")
	if err != nil {
		return err
	}
	status, raw, err := r.Adapter.arm(ctx, http.MethodPost, u, r.token(c), nil)
	switch {
	case err != nil:
		return err
	case status == http.StatusNotFound:
		return remediation.ErrLost
	case status >= 300:
		return armError(status, raw)
	}
	return nil
}
