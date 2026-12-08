// Package distributed contains the coordinator/worker protocol used for
// multi-machine JMeter runs. It is deliberately independent of MCP transport
// and of the single-node server package.
package distributed

import "time"

// JobStatus is the externally visible state of a distributed run.
type JobStatus string

const (
	StatusQueued     JobStatus = "queued"
	StatusAssigned   JobStatus = "assigned"
	StatusRunning    JobStatus = "running"
	StatusCancelling JobStatus = "cancelling"
	StatusSucceeded  JobStatus = "succeeded"
	StatusFailed     JobStatus = "failed"
	StatusCancelled  JobStatus = "cancelled"
	StatusExpired    JobStatus = "expired"
)

func (s JobStatus) terminal() bool {
	return s == StatusSucceeded || s == StatusFailed || s == StatusCancelled || s == StatusExpired
}

// JobSpec is intentionally transport-neutral. Artifact paths are references
// resolved by a worker; the coordinator never accepts an arbitrary local path.
type JobSpec struct {
	JMXArtifact        ArtifactRef       `json:"jmxArtifact"`
	JTLName            string            `json:"jtlName,omitempty"`
	GenerateHTMLReport bool              `json:"generateHtmlReport,omitempty"`
	Properties         map[string]string `json:"properties,omitempty"`
	TimeoutSec         int               `json:"timeoutSec,omitempty"`
	HeapMB             *int64            `json:"heapMb,omitempty"`
}

// ArtifactRef identifies an input or output in an external artifact store.
// URL is optional for stores where the worker resolves Key itself.
type ArtifactRef struct {
	Name   string `json:"name"`
	Key    string `json:"key"`
	URL    string `json:"url,omitempty"`
	SHA256 string `json:"sha256,omitempty"`
	Size   int64  `json:"size,omitempty"`
}

type SubmitJobRequest struct {
	Spec           JobSpec `json:"spec"`
	IdempotencyKey string  `json:"idempotencyKey,omitempty"`
	MaxAttempts    int     `json:"maxAttempts,omitempty"`
	// Submitter is filled by the coordinator from the authenticated principal;
	// clients do not send it.
	Submitter string `json:"-"`
}

type Job struct {
	ID          string    `json:"id"`
	Status      JobStatus `json:"status"`
	Spec        JobSpec   `json:"spec"`
	Submitter   string    `json:"submitter,omitempty"`
	WorkerID    string    `json:"workerId,omitempty"`
	Attempt     int       `json:"attempt"`
	MaxAttempts int       `json:"maxAttempts"`
	// Generation increments on every claim and never resets. It namespaces
	// output artifacts, so a requeued job can never write into an earlier
	// execution's immutable keys. Attempt remains the retry budget.
	Generation     int           `json:"generation"`
	Error          string        `json:"error,omitempty"`
	SubmittedAt    time.Time     `json:"submittedAt"`
	UpdatedAt      time.Time     `json:"updatedAt"`
	LeaseExpiresAt *time.Time    `json:"leaseExpiresAt,omitempty"`
	Artifacts      []ArtifactRef `json:"artifacts"`
	// LeaseToken is issued on each claim and echoed by heartbeat/complete.
	// It is deliberately not serialized: only the claiming worker receives it
	// through ClaimJobResponse, never through job listings or status reads.
	LeaseToken string `json:"-"`
}

type WorkerCapabilities struct {
	OS            string   `json:"os,omitempty"`
	Arch          string   `json:"arch,omitempty"`
	JMeterVersion string   `json:"jmeterVersion,omitempty"`
	Plugins       []string `json:"plugins,omitempty"`
	Slots         int      `json:"slots,omitempty"`
}

type RegisterWorkerRequest struct {
	ID           string             `json:"id,omitempty"`
	Capabilities WorkerCapabilities `json:"capabilities"`
}

type Worker struct {
	ID               string             `json:"id"`
	Capabilities     WorkerCapabilities `json:"capabilities"`
	ActiveJobIDs     []string           `json:"activeJobIds"`
	CancellingJobIDs []string           `json:"cancellingJobIds,omitempty"`
	// LostClaims are claims whose attempt/lease token no longer matches the
	// coordinator. They were reclaimed, cancelled, or completed elsewhere; the
	// worker must stop exactly those executions, not every claim for the job.
	LostClaims []JobClaim `json:"lostClaims,omitempty"`
	LastSeenAt time.Time  `json:"lastSeenAt"`
}

// JobClaim identifies one execution of a job. Both fields are required to
// refresh a lease or report a result, so a completion from an earlier claim
// cannot finish a job that has since been reclaimed by the same worker.
type JobClaim struct {
	JobID      string `json:"jobId"`
	Attempt    int    `json:"attempt"`
	LeaseToken string `json:"leaseToken"`
}

type HeartbeatRequest struct {
	Capabilities *WorkerCapabilities `json:"capabilities,omitempty"`
	Claims       []JobClaim          `json:"claims,omitempty"`
}

type ClaimJobResponse struct {
	Job *Job `json:"job"`
	// LeaseToken is the per-claim credential for heartbeat and complete.
	LeaseToken string `json:"leaseToken,omitempty"`
}

type CompleteJobRequest struct {
	WorkerID   string        `json:"workerId"`
	Attempt    int           `json:"attempt"`
	LeaseToken string        `json:"leaseToken"`
	Status     JobStatus     `json:"status"`
	Error      string        `json:"error,omitempty"`
	Artifacts  []ArtifactRef `json:"artifacts,omitempty"`
}

type ErrorResponse struct {
	OK    bool   `json:"ok"`
	Error string `json:"error"`
}
