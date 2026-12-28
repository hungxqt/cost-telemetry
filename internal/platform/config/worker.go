package config

import (
	"regexp"
	"strings"
	"time"
)

// Worker holds the settings of cmd/worker.
type Worker struct {
	Concurrency   int
	PollInterval  time.Duration
	LeaseDuration time.Duration
	JobTimeout    time.Duration
	ShutdownGrace time.Duration
	// PipelineStarter is "none" or "stepfunctions". With "none" the worker
	// does not handle ingest.start; locally "ingest work" does.
	PipelineStarter      string
	PipelineStateMachine string
	AWSRegion            string
	// AuditArchiveURI is the Object Lock bucket of the audit export
	// (s3://<bucket>, or file:///<dir> in local); empty disables export.
	AuditArchiveURI     string
	AuditExportInterval time.Duration
}

var stateMachineARN = regexp.MustCompile(`^arn:aws[a-z-]*:states:[a-z0-9-]+:[0-9]{12}:stateMachine:[A-Za-z0-9_-]{1,80}$`)

// LoadWorker reads the CT_WORKER_* and CT_PIPELINE_* variables.
func LoadWorker(lookup LookupFunc) (Worker, error) {
	r := reader{lookup: lookup}
	w := Worker{
		Concurrency:          int(r.int64("CT_WORKER_CONCURRENCY", 4, 1, 64)),
		PollInterval:         r.duration("CT_WORKER_POLL_INTERVAL", 2*time.Second),
		LeaseDuration:        r.duration("CT_WORKER_LEASE_DURATION", 60*time.Second),
		JobTimeout:           r.duration("CT_WORKER_JOB_TIMEOUT", 15*time.Minute),
		ShutdownGrace:        r.duration("CT_WORKER_SHUTDOWN_GRACE", 20*time.Second),
		PipelineStarter:      r.oneOf("CT_PIPELINE_STARTER", "none", "none", "stepfunctions"),
		PipelineStateMachine: r.str("CT_PIPELINE_STATE_MACHINE_ARN", ""),
		AWSRegion:            r.str("CT_AWS_REGION", ""),
		AuditArchiveURI:      r.str("CT_AUDIT_ARCHIVE_URI", ""),
		AuditExportInterval:  r.duration("CT_AUDIT_EXPORT_INTERVAL", time.Hour),
	}
	if a := w.AuditArchiveURI; a != "" && !strings.HasPrefix(a, "s3://") && !strings.HasPrefix(a, "file://") {
		r.fail("CT_AUDIT_ARCHIVE_URI", "must start with s3:// or file://")
	}
	if strings.HasPrefix(w.AuditArchiveURI, "s3://") && !ValidRegion(w.AWSRegion) {
		r.fail("CT_AWS_REGION", "is required with an s3:// audit archive")
	}
	if w.PipelineStarter == "stepfunctions" {
		if !stateMachineARN.MatchString(w.PipelineStateMachine) {
			r.fail("CT_PIPELINE_STATE_MACHINE_ARN", "must be a state machine ARN when CT_PIPELINE_STARTER=stepfunctions")
		}
		if !ValidRegion(w.AWSRegion) {
			r.fail("CT_AWS_REGION", "is required when CT_PIPELINE_STARTER=stepfunctions")
		}
	}
	if w.LeaseDuration < 6*time.Second {
		r.fail("CT_WORKER_LEASE_DURATION", "must be at least 6s")
	}
	return w, r.err()
}
