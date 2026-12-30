package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sfn"
	sfntypes "github.com/aws/aws-sdk-go-v2/service/sfn/types"

	"github.com/hungxqt/cost-telemetry/internal/ingestctl"
	"github.com/hungxqt/cost-telemetry/internal/jobs"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

// JobKind is the job that asks for a pipeline run, for example from the API.
const JobKind = ingestctl.JobKind

// StartInput is the input of the state machine execution. Mode "check"
// tests the connection of SourceID instead of running the pipeline; it runs
// in the same ingest task, with the same tenant isolation, as a run. Mode
// "playbook" runs one playbook operation (ADR-0017): Op is inspect, verify
// or execute and TargetID the plan or execution. The state machine gives the
// task the remediation role for execute only.
type StartInput struct {
	TenantID string `json:"tenant_id"`
	RunID    string `json:"run_id"`
	Trigger  string `json:"trigger"`
	Mode     string `json:"mode"` // "run", "check" or "playbook"
	SourceID string `json:"source_id"`
	Op       string `json:"op"`
	TargetID string `json:"id"`
}

// SFNAPI is the subset of the Step Functions client that is used.
type SFNAPI interface {
	StartExecution(ctx context.Context, in *sfn.StartExecutionInput, opts ...func(*sfn.Options)) (*sfn.StartExecutionOutput, error)
}

// StepFunctionsStarter starts the cell's pipeline state machine. The run ID
// is the execution name, so starting the same run twice is rejected by Step
// Functions instead of running twice.
type StepFunctionsStarter struct {
	Client          SFNAPI
	StateMachineARN string
}

// Start starts one execution.
func (s StepFunctionsStarter) Start(ctx context.Context, tenant tenancy.ID, runID, trigger string) error {
	if !runIDPattern.MatchString(runID) {
		return fmt.Errorf("pipeline: invalid run id %q", runID)
	}
	input, err := json.Marshal(StartInput{TenantID: tenant.String(), RunID: runID, Trigger: trigger, Mode: "run"})
	if err != nil {
		return err
	}
	_, err = s.Client.StartExecution(ctx, &sfn.StartExecutionInput{
		StateMachineArn: aws.String(s.StateMachineARN),
		Name:            aws.String(runID),
		Input:           aws.String(string(input)),
	})
	if err != nil {
		return fmt.Errorf("pipeline: start execution: %w", err)
	}
	return nil
}

// Starter starts a run; StepFunctionsStarter in AWS, the in-process pipeline locally.
type Starter interface {
	Start(ctx context.Context, tenant tenancy.ID, runID, trigger string) error
}

// LocalStarter runs the whole pipeline in the calling process.
type LocalStarter struct{ Pipeline *Pipeline }

// Start implements Starter.
func (l LocalStarter) Start(ctx context.Context, tenant tenancy.ID, runID, trigger string) error {
	return l.Pipeline.Run(ctx, tenant, runID, trigger)
}

// JobHandler returns the ingest.start handler. The run ID is derived from the
// job ID and attempt, so every attempt is a new run (or execution name) and a
// failed run is never resumed by accident.
func JobHandler(s Starter) jobs.Handler {
	return func(ctx context.Context, job jobs.Job) error {
		tenant, err := tenancy.FromContext(ctx)
		if err != nil {
			return jobs.Permanent(err)
		}
		var p ingestctl.JobPayload
		if err := json.Unmarshal(job.Payload, &p); err != nil {
			return jobs.Permanent(fmt.Errorf("decode payload: %w", err))
		}
		if p.Trigger != "manual" && p.Trigger != "schedule" {
			return jobs.Permanent(fmt.Errorf("invalid trigger %q", p.Trigger))
		}
		runID := "job-" + job.ID
		if job.Attempt > 1 {
			runID = fmt.Sprintf("%s-%d", runID, job.Attempt)
		}
		err = s.Start(ctx, tenant, runID, p.Trigger)
		if errors.Is(err, ErrBusy) {
			return fmt.Errorf("%w; retrying later", err)
		}
		return err
	}
}

// CheckStarter tests the connection of a source.
type CheckStarter interface {
	StartCheck(ctx context.Context, tenant tenancy.ID, runID, sourceID string) error
}

// StartCheck starts a "check" execution of the state machine.
func (s StepFunctionsStarter) StartCheck(ctx context.Context, tenant tenancy.ID, runID, sourceID string) error {
	if !runIDPattern.MatchString(runID) {
		return fmt.Errorf("pipeline: invalid run id %q", runID)
	}
	input, err := json.Marshal(StartInput{TenantID: tenant.String(), RunID: runID, Trigger: "manual", Mode: "check", SourceID: sourceID})
	if err != nil {
		return err
	}
	_, err = s.Client.StartExecution(ctx, &sfn.StartExecutionInput{
		StateMachineArn: aws.String(s.StateMachineARN), Name: aws.String(runID), Input: aws.String(string(input)),
	})
	if err != nil {
		return fmt.Errorf("pipeline: start check execution: %w", err)
	}
	return nil
}

var (
	playbookOps = map[string]bool{"inspect": true, "verify": true, "execute": true}
	targetID    = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)
)

func validPlaybook(name, op, id string) error {
	switch {
	case !runIDPattern.MatchString(name):
		return fmt.Errorf("pipeline: invalid start name %q", name)
	case !playbookOps[op]:
		return fmt.Errorf("pipeline: invalid playbook operation %q", op)
	case !targetID.MatchString(id):
		return fmt.Errorf("pipeline: invalid plan or execution ID %q", id)
	}
	return nil
}

// StartPlaybook starts a "playbook" execution of the state machine: one
// ingest task that inspects a plan's resource, verifies an execution or
// advances a managed execution. name is the execution name; a name that was
// started before is not started again and counts as done.
func (s StepFunctionsStarter) StartPlaybook(ctx context.Context, tenant tenancy.ID, name, op, id string) error {
	if err := validPlaybook(name, op, id); err != nil {
		return err
	}
	input, err := json.Marshal(StartInput{TenantID: tenant.String(), RunID: name, Trigger: "manual", Mode: "playbook", Op: op, TargetID: id})
	if err != nil {
		return err
	}
	_, err = s.Client.StartExecution(ctx, &sfn.StartExecutionInput{
		StateMachineArn: aws.String(s.StateMachineARN), Name: aws.String(name), Input: aws.String(string(input)),
	})
	var exists *sfntypes.ExecutionAlreadyExists
	if errors.As(err, &exists) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("pipeline: start playbook execution: %w", err)
	}
	return nil
}

// StartCheck runs the connection test in the calling process.
func (l LocalStarter) StartCheck(ctx context.Context, tenant tenancy.ID, runID, sourceID string) error {
	_, err := l.Pipeline.CheckAndRecord(ctx, tenant, runID, sourceID)
	return err
}

// CheckJobHandler returns the source.check handler.
func CheckJobHandler(s CheckStarter) jobs.Handler {
	return func(ctx context.Context, job jobs.Job) error {
		tenant, err := tenancy.FromContext(ctx)
		if err != nil {
			return jobs.Permanent(err)
		}
		var p struct {
			SourceID string `json:"source_id"`
		}
		if err := json.Unmarshal(job.Payload, &p); err != nil {
			return jobs.Permanent(fmt.Errorf("decode payload: %w", err))
		}
		if p.SourceID == "" {
			return jobs.Permanent(errors.New("the payload has no source_id"))
		}
		return s.StartCheck(ctx, tenant, "check-"+job.ID, p.SourceID)
	}
}
