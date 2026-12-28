package config

import (
	"testing"
)

func TestLoadWorker(t *testing.T) {
	w, err := LoadWorker(env(map[string]string{}))
	if err != nil || w.PipelineStarter != "none" || w.Concurrency != 4 {
		t.Fatalf("defaults: %+v, %v", w, err)
	}
	if _, err := LoadWorker(env(map[string]string{"CT_PIPELINE_STARTER": "stepfunctions"})); err == nil {
		t.Error("stepfunctions without an ARN must fail")
	}
	_, err = LoadWorker(env(map[string]string{
		"CT_PIPELINE_STARTER":           "stepfunctions",
		"CT_PIPELINE_STATE_MACHINE_ARN": "arn:aws:states:ap-southeast-1:111122223333:stateMachine:ct-dev-pipeline",
		"CT_AWS_REGION":                 "ap-southeast-1",
	}))
	if err != nil {
		t.Errorf("valid stepfunctions config: %v", err)
	}
}
