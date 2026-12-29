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
	// PipelineStarter is "none", "stepfunctions" or "containerapps". With
	// "none" the worker does not handle ingest.start; locally "ingest work"
	// does. With "containerapps" (ADR-0015) it queues pipeline.execute and
	// starts the ingest job PipelineJobID, the job's ARM resource ID.
	PipelineStarter      string
	PipelineStateMachine string
	PipelineJobID        string
	AWSRegion            string
	// AuditArchiveURI is the write-once store of the audit export: an Object
	// Lock bucket (s3://<bucket>), an immutable container
	// (azblob://<account>/<container>), or file:///<dir> in local; empty
	// disables export.
	AuditArchiveURI     string
	AuditExportInterval time.Duration
}

var (
	stateMachineARN  = regexp.MustCompile(`^arn:aws[a-z-]*:states:[a-z0-9-]+:[0-9]{12}:stateMachine:[A-Za-z0-9_-]{1,80}$`)
	containerAppsJob = regexp.MustCompile(`^/subscriptions/[0-9a-fA-F-]{36}/resourceGroups/[-\w.()]{1,90}/providers/Microsoft\.App/jobs/[a-z][a-z0-9-]{0,30}[a-z0-9]$`)
)

// LoadWorker reads the CT_WORKER_* and CT_PIPELINE_* variables.
func LoadWorker(lookup LookupFunc) (Worker, error) {
	r := reader{lookup: lookup}
	w := Worker{
		Concurrency:          int(r.int64("CT_WORKER_CONCURRENCY", 4, 1, 64)),
		PollInterval:         r.duration("CT_WORKER_POLL_INTERVAL", 2*time.Second),
		LeaseDuration:        r.duration("CT_WORKER_LEASE_DURATION", 60*time.Second),
		JobTimeout:           r.duration("CT_WORKER_JOB_TIMEOUT", 15*time.Minute),
		ShutdownGrace:        r.duration("CT_WORKER_SHUTDOWN_GRACE", 20*time.Second),
		PipelineStarter:      r.oneOf("CT_PIPELINE_STARTER", "none", "none", "stepfunctions", "containerapps"),
		PipelineStateMachine: r.str("CT_PIPELINE_STATE_MACHINE_ARN", ""),
		PipelineJobID:        r.str("CT_PIPELINE_JOB_ID", ""),
		AWSRegion:            r.str("CT_AWS_REGION", ""),
		AuditArchiveURI:      r.str("CT_AUDIT_ARCHIVE_URI", ""),
		AuditExportInterval:  r.duration("CT_AUDIT_EXPORT_INTERVAL", time.Hour),
	}
	if a := w.AuditArchiveURI; a != "" && !strings.HasPrefix(a, "s3://") && !strings.HasPrefix(a, "azblob://") && !strings.HasPrefix(a, "file://") {
		r.fail("CT_AUDIT_ARCHIVE_URI", "must start with s3://, azblob:// or file://")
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
	if w.PipelineStarter == "containerapps" && !containerAppsJob.MatchString(w.PipelineJobID) {
		r.fail("CT_PIPELINE_JOB_ID", "must be the ARM resource ID of the ingest Container Apps job when CT_PIPELINE_STARTER=containerapps")
	}
	if w.LeaseDuration < 6*time.Second {
		r.fail("CT_WORKER_LEASE_DURATION", "must be at least 6s")
	}
	return w, r.err()
}
