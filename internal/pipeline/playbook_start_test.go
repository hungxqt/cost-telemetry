package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sfn"
	sfntypes "github.com/aws/aws-sdk-go-v2/service/sfn/types"

	"github.com/hungxqt/cost-telemetry/internal/jobs"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

type fakeSFN struct {
	in  *sfn.StartExecutionInput
	err error
}

func (f *fakeSFN) StartExecution(_ context.Context, in *sfn.StartExecutionInput, _ ...func(*sfn.Options)) (*sfn.StartExecutionOutput, error) {
	f.in = in
	return &sfn.StartExecutionOutput{}, f.err
}

const planID = "0b0c0d0e-1111-4222-8333-444455556666"

func TestStartPlaybookExecution(t *testing.T) {
	api := &fakeSFN{}
	s := StepFunctionsStarter{Client: api, StateMachineARN: "arn:aws:states:ap-southeast-1:123456789012:stateMachine:ct-pipeline"}
	if err := s.StartPlaybook(context.Background(), "acme", "pb-execute-job1", "execute", planID); err != nil {
		t.Fatal(err)
	}
	var got StartInput
	if err := json.Unmarshal([]byte(aws.ToString(api.in.Input)), &got); err != nil {
		t.Fatal(err)
	}
	// The state machine chooses the command and the task role from mode and
	// op; nothing else in the input can change what the task does.
	if got.Mode != "playbook" || got.Op != "execute" || got.TargetID != planID || got.TenantID != "acme" || aws.ToString(api.in.Name) != "pb-execute-job1" {
		t.Fatalf("input = %+v, name %s", got, aws.ToString(api.in.Name))
	}
	// A job that is claimed again starts the same name: that is done, not an error.
	api.err = &sfntypes.ExecutionAlreadyExists{}
	if err := s.StartPlaybook(context.Background(), "acme", "pb-execute-job1", "execute", planID); err != nil {
		t.Fatalf("an execution that already exists: %v", err)
	}
	api.err = errors.New("throttled")
	if err := s.StartPlaybook(context.Background(), "acme", "pb-execute-job1", "execute", planID); err == nil {
		t.Fatal("a failed start was reported as done")
	}
	api.in = nil
	for name, args := range map[string][3]string{
		"operation": {"pb-x", "delete", planID},
		"target":    {"pb-x", "execute", "vol-0abc; rm -rf /"},
		"name":      {"pb x", "execute", planID},
	} {
		if err := s.StartPlaybook(context.Background(), "acme", args[0], args[1], args[2]); err == nil || api.in != nil {
			t.Errorf("invalid %s was started: %v", name, err)
		}
	}
}

type recordingRunner struct{ op, id string }

func (r *recordingRunner) Run(_ context.Context, _ tenancy.ID, op, id string) error {
	r.op, r.id = op, id
	return nil
}

func TestExecuteHandlerRunsPlaybookOperations(t *testing.T) {
	ctx := tenancy.WithID(context.Background(), "acme")
	payload := func(p ExecutePayload) jobs.Job {
		raw, _ := json.Marshal(p)
		return jobs.Job{ID: "j1", Payload: raw}
	}
	op := ExecutePayload{Mode: "playbook", RunID: "pb-verify-j1", Op: "verify", TargetID: planID}
	r := &recordingRunner{}
	if err := ExecuteHandler(nil, r)(ctx, payload(op)); err != nil || r.op != "verify" || r.id != planID {
		t.Fatalf("playbook operation: %v, %+v", err, r)
	}
	// A cell without a remediation mode refuses, and so does a malformed job.
	if err := ExecuteHandler(nil, nil)(ctx, payload(op)); !jobs.IsPermanent(err) {
		t.Fatalf("cell without a remediation mode: %v", err)
	}
	op.Op = "execute; id"
	if err := ExecuteHandler(nil, r)(ctx, payload(op)); !jobs.IsPermanent(err) {
		t.Fatalf("invalid operation: %v", err)
	}
}
