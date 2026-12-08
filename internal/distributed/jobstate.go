package distributed

import (
	"errors"
	"fmt"
	"time"
)

// Job state-transition rules shared by MemoryStore and SQLiteStore. Each
// backend keeps its own locking/transaction strategy; these helpers only
// encode the decisions so the two implementations cannot drift apart.

// applyCancel transitions a non-terminal job: queued jobs cancel immediately,
// active jobs enter cancelling until the worker acknowledges. It reports
// false when the job is already terminal (caller returns it unchanged).
func applyCancel(job *Job, now time.Time) bool {
	if job.Status.terminal() {
		return false
	}
	if job.Status == StatusQueued {
		job.Status = StatusCancelled
	} else {
		job.Status = StatusCancelling
	}
	job.UpdatedAt = now
	return true
}

// assignJob mutates job into the assigned state for a fresh claim: attempt
// and generation both advance so stale completions and artifact keys from
// earlier attempts can never collide.
func assignJob(job *Job, workerID, leaseToken string, now, leaseExpiresAt time.Time) {
	job.Status = StatusAssigned
	job.Attempt++
	job.Generation++
	job.LeaseToken = leaseToken
	job.WorkerID = workerID
	job.UpdatedAt = now
	job.LeaseExpiresAt = &leaseExpiresAt
}

// heartbeatClaimLost reports whether a heartbeat claim is stale and the
// worker should stop that execution. owned reports whether the job is still
// in the worker's active set. A terminal job only reports a lost claim when
// the attempt/token pair differs — a heartbeat racing a successful completion
// needs no lease refresh.
func heartbeatClaimLost(job *Job, claim JobClaim, owned bool) bool {
	if job.Status.terminal() {
		return claim.Attempt != job.Attempt || claim.LeaseToken != job.LeaseToken
	}
	return claim.Attempt != job.Attempt || claim.LeaseToken == "" ||
		claim.LeaseToken != job.LeaseToken || !owned
}

// refreshClaimedJob extends the lease of a claim accepted by Heartbeat and
// promotes assigned jobs to running.
func refreshClaimedJob(job *Job, now, leaseExpiresAt time.Time) {
	if job.Status == StatusAssigned {
		job.Status = StatusRunning
	}
	job.UpdatedAt = now
	job.LeaseExpiresAt = &leaseExpiresAt
}

// validateCompleteRequest checks worker identity, the terminal target status
// and the attempt+lease token identifying the exact claim that produced the
// result. Without both, a late completion from attempt 1 would finish the
// job after attempt 2 has already been claimed.
func validateCompleteRequest(job *Job, req CompleteJobRequest) error {
	if req.WorkerID == "" || req.WorkerID != job.WorkerID {
		return ErrConflict
	}
	if req.Status != StatusSucceeded && req.Status != StatusFailed && req.Status != StatusCancelled {
		return errors.New("status must be succeeded, failed, or cancelled")
	}
	if req.Attempt != job.Attempt || req.LeaseToken == "" || req.LeaseToken != job.LeaseToken {
		return ErrConflict
	}
	return nil
}

// applyComplete mutates job into its terminal state. Callers must return
// early for already-terminal jobs after validateCompleteRequest succeeds.
func applyComplete(job *Job, req CompleteJobRequest, now time.Time) {
	if job.Status == StatusCancelling {
		req.Status = StatusCancelled
	}
	job.Status = req.Status
	job.Error = req.Error
	job.Artifacts = append([]ArtifactRef{}, req.Artifacts...)
	job.UpdatedAt = now
	job.LeaseExpiresAt = nil
}

// leaseExpiryOutcome decides the state a job enters when its worker lease
// expires: cancelling jobs become cancelled, jobs out of attempts dead-letter
// as expired, everything else is requeued. Requeued jobs drop the worker
// binding; terminal outcomes keep WorkerID for audit.
func leaseExpiryOutcome(job *Job) (status JobStatus, workerID, errText string) {
	switch {
	case job.Status == StatusCancelling:
		return StatusCancelled, job.WorkerID, ""
	case job.Attempt >= job.MaxAttempts:
		return StatusExpired, job.WorkerID,
			fmt.Sprintf("worker lease expired after %d attempt(s)", job.Attempt)
	default:
		return StatusQueued, "", ""
	}
}

// applyLeaseExpiry writes leaseExpiryOutcome onto job and clears the lease.
func applyLeaseExpiry(job *Job, now time.Time) {
	status, workerID, errText := leaseExpiryOutcome(job)
	job.Status = status
	job.WorkerID = workerID
	job.Error = errText
	job.LeaseToken = ""
	job.LeaseExpiresAt = nil
	job.UpdatedAt = now
}

// resetJobForRequeue returns a terminal dead-letter job to the queue with a
// fresh attempt budget. Generation is deliberately retained: the next claim
// increments it, so new output artifacts never collide with the previous
// execution's immutable keys.
func resetJobForRequeue(job *Job, now time.Time) {
	job.Status = StatusQueued
	job.WorkerID = ""
	job.Attempt = 0
	job.Error = ""
	job.Artifacts = []ArtifactRef{}
	job.LeaseToken = ""
	job.LeaseExpiresAt = nil
	job.UpdatedAt = now
}
