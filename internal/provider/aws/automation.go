package aws

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	awssdk "github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials/stscreds"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	ssmtypes "github.com/aws/aws-sdk-go-v2/service/ssm/types"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/aws/smithy-go"

	"github.com/hungxqt/cost-telemetry/internal/playbook"
	"github.com/hungxqt/cost-telemetry/internal/remediation"
)

// SSMAPI is the part of Systems Manager the executor uses. It can start,
// read and stop an automation; it has no operation that changes a resource.
type SSMAPI interface {
	StartAutomationExecution(ctx context.Context, in *ssm.StartAutomationExecutionInput, opts ...func(*ssm.Options)) (*ssm.StartAutomationExecutionOutput, error)
	DescribeAutomationExecutions(ctx context.Context, in *ssm.DescribeAutomationExecutionsInput, opts ...func(*ssm.Options)) (*ssm.DescribeAutomationExecutionsOutput, error)
	GetAutomationExecution(ctx context.Context, in *ssm.GetAutomationExecutionInput, opts ...func(*ssm.Options)) (*ssm.GetAutomationExecutionOutput, error)
	StopAutomationExecution(ctx context.Context, in *ssm.StopAutomationExecutionInput, opts ...func(*ssm.Options)) (*ssm.StopAutomationExecutionOutput, error)
}

// Automation starts Systems Manager Automation documents that the customer
// owns (ADR-0017). It assumes the customer's trigger role with the
// connection's own ExternalId. That role can start the document versions the
// customer listed and nothing else: the change itself is made by the
// document, with an execution role that trusts only Systems Manager. The
// cell never holds a role that can change a customer resource.
type Automation struct {
	Adapter Adapter
	// Client is replaced in tests; nil assumes the trigger role.
	Client func(ctx context.Context, c remediation.ConnectionInfo, region string) (SSMAPI, error)
}

// Mechanism implements remediation.Executor.
func (Automation) Mechanism() string { return playbook.MechanismAWSSSM }

var triggerRole = regexp.MustCompile(`^ct-remediation-trigger[A-Za-z0-9+=,.@_-]{0,40}$`)

func (a Automation) client(ctx context.Context, c remediation.ConnectionInfo, region string) (SSMAPI, error) {
	if a.Client != nil {
		return a.Client(ctx, c, region)
	}
	name := c.Config["trigger_role_name"]
	if !triggerRole.MatchString(name) || !accountPattern(c.AccountID) || c.ExternalID == "" || region == "" {
		return nil, fmt.Errorf("%w: the connection has no valid trigger role, account, ExternalId or Region", remediation.ErrRejected)
	}
	roleARN := "arn:" + partitionOf(c.Source.Row.RoleArn) + ":iam::" + c.AccountID + ":role/" + name
	cfg := a.Adapter.Config.Copy()
	cfg.Region = region
	creds := stscreds.NewAssumeRoleProvider(sts.NewFromConfig(a.Adapter.Config), roleARN, func(o *stscreds.AssumeRoleOptions) {
		// The connection's ExternalId, never the data source's: the role
		// that reads cannot be used to start an automation.
		o.ExternalID = awssdk.String(c.ExternalID)
		o.RoleSessionName = "ct-remediate-" + c.Tenant.String()
		o.Duration = 15 * time.Minute
	})
	cfg.Credentials = awssdk.NewCredentialsCache(creds)
	return ssm.NewFromConfig(cfg), nil
}

// executionTag is the tag key that names an execution on its automation.
// Systems Manager filters automations by tag key, so the ID is in the key.
func executionTag(executionID string) string { return "ct-execution-" + executionID }

// ownerTag marks every automation the cell started. The customer's trigger
// role may stop only automations that carry it.
const (
	ownerTagKey   = "ct-remediation"
	ownerTagValue = "execution"
)

// transient lists error codes after which the outcome of a call is not
// known or the call may succeed later.
var transient = []string{"Throttl", "RequestLimitExceeded", "TooManyUpdates", "InternalServerError", "InternalFailure", "ServiceUnavailable",
	"ExpiredToken", "RequestExpired", "IdempotentParameterMismatch"}

// startError tells a refusal from an unclear outcome. A refusal is an error
// the service returned for the request itself: nothing was started.
// Anything else (a timeout, a broken connection, throttling) may have
// started the automation, and the engine looks it up before trying again.
func startError(err error) error {
	var api smithy.APIError
	if !errors.As(err, &api) {
		return err
	}
	for _, t := range transient {
		if strings.Contains(api.ErrorCode(), t) {
			return err
		}
	}
	if api.ErrorFault() == smithy.FaultServer {
		return err
	}
	return fmt.Errorf("%w: %s: %s", remediation.ErrRejected, api.ErrorCode(), api.ErrorMessage())
}

// Start implements remediation.Executor.
func (a Automation) Start(ctx context.Context, c remediation.ConnectionInfo, in remediation.StartInput) (string, error) {
	versions, err := remediation.DocumentVersions(c.Config)
	if err != nil {
		return "", fmt.Errorf("%w: %s", remediation.ErrRejected, err.Error())
	}
	version := versions[in.Automation]
	if version == "" {
		// Never $DEFAULT or $LATEST: the customer pins what may run.
		return "", fmt.Errorf("%w: the connection pins no version of document %s", remediation.ErrRejected, in.Automation)
	}
	client, err := a.client(ctx, c, in.Region)
	if err != nil {
		return "", err
	}
	params := make(map[string][]string, len(in.Parameters))
	for k, v := range in.Parameters {
		params[k] = []string{v}
	}
	out, err := client.StartAutomationExecution(ctx, &ssm.StartAutomationExecutionInput{
		DocumentName: awssdk.String(in.Automation), DocumentVersion: awssdk.String(version), Parameters: params,
		// The execution's ID is the idempotency token: a repeated call
		// returns the automation the first one started.
		ClientToken: awssdk.String(in.ExecutionID),
		Tags: []ssmtypes.Tag{{Key: awssdk.String(executionTag(in.ExecutionID)), Value: awssdk.String(in.PlanHash)},
			{Key: awssdk.String(ownerTagKey), Value: awssdk.String(ownerTagValue)}},
	})
	if err != nil {
		return "", startError(err)
	}
	if id := awssdk.ToString(out.AutomationExecutionId); id != "" {
		return id, nil
	}
	return "", errors.New("aws: Systems Manager returned no automation execution ID")
}

// Lookup implements remediation.Executor: it finds the automation by the
// execution's tag.
func (a Automation) Lookup(ctx context.Context, c remediation.ConnectionInfo, in remediation.StartInput) (string, bool, error) {
	client, err := a.client(ctx, c, in.Region)
	if err != nil {
		return "", false, err
	}
	out, err := client.DescribeAutomationExecutions(ctx, &ssm.DescribeAutomationExecutionsInput{MaxResults: awssdk.Int32(10),
		Filters: []ssmtypes.AutomationExecutionFilter{{Key: ssmtypes.AutomationExecutionFilterKeyTagKey, Values: []string{executionTag(in.ExecutionID)}}}})
	if err != nil {
		return "", false, startError(err)
	}
	for _, m := range out.AutomationExecutionMetadataList {
		if id := awssdk.ToString(m.AutomationExecutionId); id != "" && awssdk.ToString(m.DocumentName) == in.Automation {
			return id, true, nil
		}
	}
	return "", false, nil
}

// runState reduces the statuses of an automation to what the engine acts on.
func runState(s ssmtypes.AutomationExecutionStatus) string {
	switch s {
	case ssmtypes.AutomationExecutionStatusSuccess, ssmtypes.AutomationExecutionStatusCompletedWithSuccess:
		return playbook.RunSucceeded
	case ssmtypes.AutomationExecutionStatusFailed, ssmtypes.AutomationExecutionStatusCompletedWithFailure,
		ssmtypes.AutomationExecutionStatusRejected, ssmtypes.AutomationExecutionStatusExited,
		ssmtypes.AutomationExecutionStatusChangeCalendarOverrideRejected:
		return playbook.RunFailed
	case ssmtypes.AutomationExecutionStatusTimedout:
		return playbook.RunTimedOut
	case ssmtypes.AutomationExecutionStatusCancelled:
		return playbook.RunCancelled
	case ssmtypes.AutomationExecutionStatusWaiting, ssmtypes.AutomationExecutionStatusPendingApproval,
		ssmtypes.AutomationExecutionStatusPendingChangeCalendarOverride:
		return playbook.RunWaiting
	}
	// Pending, InProgress, Cancelling and any status added later.
	return playbook.RunRunning
}

// Status implements remediation.Executor.
func (a Automation) Status(ctx context.Context, c remediation.ConnectionInfo, r remediation.Run) (remediation.RunStatus, error) {
	client, err := a.client(ctx, c, r.Region)
	if err != nil {
		return remediation.RunStatus{}, err
	}
	out, err := client.GetAutomationExecution(ctx, &ssm.GetAutomationExecutionInput{AutomationExecutionId: awssdk.String(r.ExternalID)})
	if apiCode(err) == "AutomationExecutionNotFoundException" {
		return remediation.RunStatus{}, remediation.ErrLost
	}
	if err != nil {
		return remediation.RunStatus{}, err
	}
	ex := out.AutomationExecution
	if ex == nil {
		return remediation.RunStatus{}, remediation.ErrLost
	}
	st := remediation.RunStatus{State: runState(ex.AutomationExecutionStatus), Detail: awssdk.ToString(ex.FailureMessage), Outputs: map[string]string{}}
	if st.Detail == "" {
		st.Detail = string(ex.AutomationExecutionStatus)
	}
	keys := make([]string, 0, len(ex.Outputs))
	for k := range ex.Outputs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys[:min(len(keys), 20)] {
		v := strings.Join(ex.Outputs[k], ",")
		st.Outputs[k] = v[:min(len(v), 512)]
	}
	return st, nil
}

// Stop implements remediation.Executor. It asks Systems Manager to cancel
// the automation; a step that is already running still completes.
func (a Automation) Stop(ctx context.Context, c remediation.ConnectionInfo, r remediation.Run) error {
	client, err := a.client(ctx, c, r.Region)
	if err != nil {
		return err
	}
	_, err = client.StopAutomationExecution(ctx, &ssm.StopAutomationExecutionInput{AutomationExecutionId: awssdk.String(r.ExternalID),
		Type: ssmtypes.StopTypeCancel})
	if apiCode(err) == "AutomationExecutionNotFoundException" {
		return remediation.ErrLost
	}
	return err
}
