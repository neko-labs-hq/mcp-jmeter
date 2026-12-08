package distributed

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// WorkerStats collects agent counters for an optional worker-side /metrics
// endpoint. All fields are atomic; the zero value is ready to use.
type WorkerStats struct {
	JobsClaimed   atomic.Int64
	JobsSucceeded atomic.Int64
	JobsFailed    atomic.Int64
	JobsCancelled atomic.Int64
	Heartbeats    atomic.Int64
	HeartbeatErrs atomic.Int64
	ClaimErrors   atomic.Int64
	ActiveJobs    atomic.Int64
}

// WritePrometheus renders the counters in Prometheus text format.
func (s *WorkerStats) WritePrometheus(w io.Writer) {
	var b strings.Builder
	b.WriteString("# TYPE mcpjmeter_worker_jobs counter\n")
	fmt.Fprintf(&b, "mcpjmeter_worker_jobs{result=\"claimed\"} %d\n", s.JobsClaimed.Load())
	fmt.Fprintf(&b, "mcpjmeter_worker_jobs{result=\"succeeded\"} %d\n", s.JobsSucceeded.Load())
	fmt.Fprintf(&b, "mcpjmeter_worker_jobs{result=\"failed\"} %d\n", s.JobsFailed.Load())
	fmt.Fprintf(&b, "mcpjmeter_worker_jobs{result=\"cancelled\"} %d\n", s.JobsCancelled.Load())
	b.WriteString("# TYPE mcpjmeter_worker_active_jobs gauge\n")
	fmt.Fprintf(&b, "mcpjmeter_worker_active_jobs %d\n", s.ActiveJobs.Load())
	b.WriteString("# TYPE mcpjmeter_worker_heartbeats counter\n")
	fmt.Fprintf(&b, "mcpjmeter_worker_heartbeats{result=\"ok\"} %d\n", s.Heartbeats.Load())
	fmt.Fprintf(&b, "mcpjmeter_worker_heartbeats{result=\"error\"} %d\n", s.HeartbeatErrs.Load())
	b.WriteString("# TYPE mcpjmeter_worker_claim_errors counter\n")
	fmt.Fprintf(&b, "mcpjmeter_worker_claim_errors %d\n", s.ClaimErrors.Load())
	_, _ = io.WriteString(w, b.String())
}

// Executor runs one claimed job. It is where a worker-specific artifact store
// and internal/runner.RunTest are wired; the distributed package stays generic.
type Executor func(context.Context, Job) ([]ArtifactRef, error)

type jobResult struct {
	claim     JobClaim
	artifacts []ArtifactRef
	err       error
}

type claimKey struct {
	jobID      string
	attempt    int
	leaseToken string
}

func keyOf(claim JobClaim) claimKey {
	return claimKey{jobID: claim.JobID, attempt: claim.Attempt, leaseToken: claim.LeaseToken}
}

type activeJob struct {
	claim     JobClaim
	cancel    context.CancelFunc
	ttl       time.Duration
	deadline  time.Time
	cancelled bool
}

// activeSet holds the claims this worker is currently executing, keyed by the
// full claim identity rather than job ID. The same job can be claimed twice by
// this worker (e.g. a lease lapsed and it won the retry); a result from the old
// generation must not remove or cancel the new one. It is shared with the
// heartbeat/watchdog goroutines.
type activeSet struct {
	mu   sync.Mutex
	jobs map[claimKey]activeJob
}

func newActiveSet() *activeSet {
	return &activeSet{jobs: make(map[claimKey]activeJob)}
}

func (s *activeSet) add(claim JobClaim, cancel context.CancelFunc, now time.Time, ttl time.Duration) {
	s.mu.Lock()
	s.jobs[keyOf(claim)] = activeJob{
		claim:    claim,
		cancel:   cancel,
		ttl:      ttl,
		deadline: now.Add(ttl),
	}
	s.mu.Unlock()
}

func (s *activeSet) remove(claim JobClaim) context.CancelFunc {
	s.mu.Lock()
	key := keyOf(claim)
	job, ok := s.jobs[key]
	delete(s.jobs, key)
	s.mu.Unlock()
	if !ok {
		return nil
	}
	return job.cancel
}

func (s *activeSet) len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.jobs)
}

// claims returns only executions that still have a lease worth renewing.
// Locally cancelled claims stay in the set (and still occupy a slot) until
// their goroutine returns, but they must not be heartbeated back to life.
func (s *activeSet) claims() []JobClaim {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]JobClaim, 0, len(s.jobs))
	for _, job := range s.jobs {
		if job.cancelled {
			continue
		}
		out = append(out, job.claim)
	}
	return out
}

// renew extends the local deadline for the exact claims the coordinator just
// acknowledged. started is the instant the heartbeat request began, which is
// never later than the coordinator's lease refresh; using it keeps the local
// deadline inside the server lease. Claims cancelled concurrently by the
// watchdog are not revived.
func (s *activeSet) renew(claims []JobClaim, started time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, claim := range claims {
		key := keyOf(claim)
		job, ok := s.jobs[key]
		if !ok || job.cancelled {
			continue
		}
		job.deadline = started.Add(job.ttl)
		s.jobs[key] = job
	}
}

// cancelClaims stops the exact execution identified by attempt + lease token.
func (s *activeSet) cancelClaims(claims []JobClaim) int {
	s.mu.Lock()
	cancels := make([]context.CancelFunc, 0, len(claims))
	for _, claim := range claims {
		key := keyOf(claim)
		job, ok := s.jobs[key]
		if !ok || job.cancelled {
			continue
		}
		job.cancelled = true
		s.jobs[key] = job
		cancels = append(cancels, job.cancel)
	}
	s.mu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
	return len(cancels)
}

// cancelJobs stops every local execution of the given job IDs. The coordinator
// reports cancellation by job ID, and any stale generation still running under
// that job must also stop.
func (s *activeSet) cancelJobs(ids []string) int {
	if len(ids) == 0 {
		return 0
	}
	wanted := make(map[string]bool, len(ids))
	for _, id := range ids {
		wanted[id] = true
	}
	s.mu.Lock()
	cancels := make([]context.CancelFunc, 0)
	for key, job := range s.jobs {
		if !wanted[job.claim.JobID] || job.cancelled {
			continue
		}
		job.cancelled = true
		s.jobs[key] = job
		cancels = append(cancels, job.cancel)
	}
	s.mu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
	return len(cancels)
}

// expire stops executions whose last successful renewal is too old. The local
// TTL is deliberately shorter than the coordinator lease so this worker stops
// generating load before another worker can be assigned the same job.
func (s *activeSet) expire(now time.Time) int {
	s.mu.Lock()
	cancels := make([]context.CancelFunc, 0)
	for key, job := range s.jobs {
		if job.cancelled || now.Before(job.deadline) {
			continue
		}
		job.cancelled = true
		s.jobs[key] = job
		cancels = append(cancels, job.cancel)
	}
	s.mu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
	return len(cancels)
}

func (s *activeSet) cancelAll() {
	s.mu.Lock()
	cancels := make([]context.CancelFunc, 0, len(s.jobs))
	for key, job := range s.jobs {
		if job.cancelled {
			continue
		}
		job.cancelled = true
		s.jobs[key] = job
		cancels = append(cancels, job.cancel)
	}
	s.mu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
}

// Agent is a polling worker. It uses coordinator leases, so a crashed process
// eventually releases its jobs for another worker. The loop never exits on a
// single RPC failure: conflicts drop the local job handle (the coordinator has
// already moved on), transport errors back off, and only context cancellation
// stops the agent.
type Agent struct {
	Client            *Client
	Registration      RegisterWorkerRequest
	Execute           Executor
	PollInterval      time.Duration
	HeartbeatInterval time.Duration
	// CompleteRetries bounds the backoff retry when reporting a finished job
	// fails for a non-conflict reason (default 3).
	CompleteRetries int
	// RPCTimeout bounds each claim/complete/heartbeat request (default 10s).
	// Heartbeat runs in its own goroutine, so a slow claim can no longer delay
	// lease renewal.
	RPCTimeout time.Duration
	// LeaseDuration is the fallback lease length used for the local watchdog
	// when a claim does not carry leaseExpiresAt (default 30s). The claim's
	// server-provided deadline wins when present.
	LeaseDuration time.Duration
	// Stats collects counters for an optional worker /metrics endpoint; nil
	// disables counting.
	Stats *WorkerStats
	// Logger receives structured worker events; nil disables.
	Logger func(event string, attrs ...any)
}

func (a *Agent) log(event string, attrs ...any) {
	if a.Logger != nil {
		a.Logger(event, attrs...)
	}
}

func (a *Agent) Run(ctx context.Context) error {
	if a.Client == nil {
		return errors.New("worker coordinator client is required")
	}
	if a.Execute == nil {
		return errors.New("worker executor is required")
	}
	// Register with bounded retry: a coordinator that is still starting should
	// not kill a just-booted worker immediately.
	var worker *Worker
	var err error
	for attempt := 0; attempt < 5; attempt++ {
		worker, err = a.Client.Register(ctx, a.Registration)
		if err == nil {
			break
		}
		a.log("worker.register_retry", "attempt", attempt+1, "error", err.Error())
		if !sleepCtx(ctx, backoff(attempt)) {
			return ctx.Err()
		}
	}
	if err != nil {
		return fmt.Errorf("register worker: %w", err)
	}
	a.log("worker.registered", "worker_id", worker.ID,
		"slots", worker.Capabilities.Slots)
	poll := a.PollInterval
	if poll <= 0 {
		poll = time.Second
	}
	heartbeat := a.HeartbeatInterval
	if heartbeat <= 0 {
		heartbeat = poll
	}
	rpcTimeout := a.RPCTimeout
	if rpcTimeout <= 0 {
		rpcTimeout = 10 * time.Second
	}
	results := make(chan jobResult, worker.Capabilities.Slots)
	active := newActiveSet()
	heartbeatCtx, stopHeartbeat := context.WithCancel(ctx)
	heartbeatDone := make(chan struct{})
	go func() {
		defer close(heartbeatDone)
		a.heartbeatLoop(heartbeatCtx, worker.ID, active, heartbeat, rpcTimeout)
	}()
	watchdogInterval := heartbeat / 4
	if watchdogInterval <= 0 {
		watchdogInterval = time.Millisecond
	}
	watchdogCtx, stopWatchdog := context.WithCancel(ctx)
	watchdogDone := make(chan struct{})
	go func() {
		defer close(watchdogDone)
		a.leaseWatchdog(watchdogCtx, active, watchdogInterval)
	}()
	defer func() {
		stopHeartbeat()
		<-heartbeatDone
		stopWatchdog()
		<-watchdogDone
		active.cancelAll()
	}()

	claim := func() {
		for active.len() < worker.Capabilities.Slots {
			// Start the local lease budget at request start, not response
			// receipt. The coordinator created the lease somewhere between
			// these two instants, so using the earlier one guarantees the
			// watchdog fires before the server lease can expire even when the
			// claim response is delayed.
			leaseStarted := time.Now()
			claimCtx, cancel := context.WithTimeout(ctx, rpcTimeout)
			job, err := a.Client.Claim(claimCtx, worker.ID)
			cancel()
			if err != nil {
				// Busy or transient — never fatal; try again next tick.
				a.log("worker.claim_failed", "error", err.Error())
				if a.Stats != nil {
					a.Stats.ClaimErrors.Add(1)
				}
				return
			}
			if job == nil {
				return
			}
			// A response can arrive after the lease that was granted while the
			// request was in flight has already expired. Never start Execute in
			// that case: another worker may already own the next generation, and
			// the watchdog only runs asynchronously. The deadline is anchored at
			// request start for the same reason as renew().
			ttl := a.localLeaseTTL(job, heartbeat)
			if deadline := leaseStarted.Add(ttl); !time.Now().Before(deadline) {
				a.log("worker.claim_expired", "job_id", job.ID, "attempt", job.Attempt,
					"generation", job.Generation)
				return
			}
			jobCtx, cancelJob := context.WithCancel(ctx)
			claim := JobClaim{
				JobID:      job.ID,
				Attempt:    job.Attempt,
				LeaseToken: job.LeaseToken,
			}
			active.add(claim, cancelJob, leaseStarted, ttl)
			if a.Stats != nil {
				a.Stats.JobsClaimed.Add(1)
				a.Stats.ActiveJobs.Add(1)
			}
			a.log("job.claimed", "job_id", job.ID, "attempt", job.Attempt,
				"generation", job.Generation)
			go func(jobCtx context.Context, j Job, claim JobClaim) {
				artifacts, err := a.Execute(jobCtx, j)
				results <- jobResult{claim: claim, artifacts: artifacts, err: err}
			}(jobCtx, *job, claim)
		}
	}
	// completeJob reports a finished job. Conflicts mean the coordinator has
	// already reclaimed/closed it — the local handle is dropped, never fatal.
	// Transport and 5xx errors get a bounded backoff retry, then drop.
	completeJob := func(result jobResult) {
		status := StatusSucceeded
		errText := ""
		if result.err != nil {
			status = StatusFailed
			errText = result.err.Error()
		}
		if a.Stats != nil {
			if status == StatusSucceeded {
				a.Stats.JobsSucceeded.Add(1)
			} else {
				a.Stats.JobsFailed.Add(1)
			}
		}
		retries := a.CompleteRetries
		if retries <= 0 {
			retries = 3
		}
		var lastErr error
		for attempt := 0; attempt <= retries; attempt++ {
			reqCtx, cancel := context.WithTimeout(ctx, rpcTimeout)
			_, err := a.Client.Complete(reqCtx, result.claim.JobID, CompleteJobRequest{
				WorkerID: worker.ID, Attempt: result.claim.Attempt,
				LeaseToken: result.claim.LeaseToken, Status: status, Error: errText,
				Artifacts: result.artifacts,
			})
			cancel()
			if err == nil {
				a.log("job.reported", "job_id", result.claim.JobID, "status", string(status))
				return
			}
			lastErr = err
			if IsConflict(err) {
				a.log("job.complete_conflict", "job_id", result.claim.JobID,
					"error", err.Error())
				return
			}
			if IsAuthError(err) {
				a.log("job.complete_forbidden", "job_id", result.claim.JobID,
					"error", err.Error())
				return
			}
			if !sleepCtx(ctx, backoff(attempt)) {
				return
			}
		}
		a.log("job.complete_dropped", "job_id", result.claim.JobID,
			"error", lastErr.Error())
	}
	pollTicker := time.NewTicker(poll)
	defer pollTicker.Stop()

	claim()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case result := <-results:
			if cancel := active.remove(result.claim); cancel != nil {
				cancel()
			}
			if a.Stats != nil {
				a.Stats.ActiveJobs.Add(-1)
			}
			completeJob(result)
			claim()
		case <-pollTicker.C:
			claim()
		}
	}
}

// heartbeatLoop renews leases independently of the claim/complete loop. A
// stuck claim RPC therefore cannot starve heartbeats and let unrelated running
// jobs expire. Lost claims are cancelled by exact claim identity so a stale
// generation cannot stop the retry that replaced it.
func (a *Agent) heartbeatLoop(ctx context.Context, workerID string, active *activeSet, interval, timeout time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		claims := active.claims()
		heartbeatStarted := time.Now()
		reqCtx, cancel := context.WithTimeout(ctx, timeout)
		response, err := a.Client.Heartbeat(reqCtx, workerID,
			HeartbeatRequest{Claims: claims})
		cancel()
		now := time.Now()
		if err != nil {
			// Transport errors are non-fatal, but the local watchdog stops
			// executions whose lease could no longer be renewed. A missing
			// worker record (coordinator restart with an in-memory store) means
			// every local claim is invalid.
			if HTTPStatus(err) == http.StatusNotFound {
				active.cancelAll()
			}
			a.log("worker.heartbeat_failed", "error", err.Error())
			if a.Stats != nil {
				a.Stats.HeartbeatErrs.Add(1)
			}
			a.cancelExpired(active, now)
			continue
		}
		if response == nil {
			a.cancelExpired(active, now)
			continue
		}
		if a.Stats != nil {
			a.Stats.Heartbeats.Add(1)
		}
		if n := active.cancelJobs(response.CancellingJobIDs); n > 0 {
			a.log("job.cancel_detected",
				"job_ids", strings.Join(response.CancellingJobIDs, ","),
				"executions", n)
			if a.Stats != nil {
				a.Stats.JobsCancelled.Add(int64(n))
			}
		}
		if n := active.cancelClaims(response.LostClaims); n > 0 {
			a.log("worker.lease_lost", "claims", claimLabels(response.LostClaims),
				"executions", n)
			if a.Stats != nil {
				a.Stats.JobsCancelled.Add(int64(n))
			}
		}
		// The coordinator renewed every claim it did not report lost. Reset
		// their local deadlines only after the cancellation pass, so a claim
		// cancelled concurrently by the watchdog is never resurrected. Use the
		// request start as the renewal instant: the coordinator's lease was
		// created after it, so the local deadline cannot outlive the server
		// lease even if the heartbeat response was delayed.
		active.renew(claims, heartbeatStarted)
		a.cancelExpired(active, now)
	}
}

// leaseWatchdog enforces the local lease budget even while a heartbeat RPC is
// hung. Cancelling before the coordinator lease expires is what prevents two
// workers from generating load for the same job when the network partitions.
func (a *Agent) leaseWatchdog(ctx context.Context, active *activeSet, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			a.cancelExpired(active, now)
		}
	}
}

func (a *Agent) cancelExpired(active *activeSet, now time.Time) {
	if n := active.expire(now); n > 0 {
		a.log("worker.lease_watchdog", "executions", n)
		if a.Stats != nil {
			a.Stats.JobsCancelled.Add(int64(n))
		}
	}
}

// localLeaseTTL is the worker-side deadline between successful renewals. It is
// shorter than the coordinator lease by a safety margin (two heartbeat
// intervals, or 25% of the lease for very short leases), so the execution stops
// before the job can be assigned elsewhere. The lease length is derived from
// two server timestamps (updatedAt → leaseExpiresAt), which avoids
// worker/coordinator clock skew. LeaseDuration is only the fallback for
// coordinators that do not return leaseExpiresAt.
func (a *Agent) localLeaseTTL(job *Job, heartbeat time.Duration) time.Duration {
	lease := a.LeaseDuration
	if lease <= 0 {
		lease = 30 * time.Second
	}
	if job != nil && job.LeaseExpiresAt != nil && !job.UpdatedAt.IsZero() {
		if d := job.LeaseExpiresAt.Sub(job.UpdatedAt); d > 0 {
			lease = d
		}
	}
	margin := 2 * heartbeat
	if margin <= 0 || margin*2 >= lease {
		margin = lease / 4
	}
	ttl := lease - margin
	if ttl <= 0 {
		ttl = lease / 2
	}
	if ttl <= 0 {
		ttl = time.Second
	}
	return ttl
}

func claimLabels(claims []JobClaim) string {
	parts := make([]string, 0, len(claims))
	for _, claim := range claims {
		parts = append(parts, fmt.Sprintf("%s#%d", claim.JobID, claim.Attempt))
	}
	return strings.Join(parts, ",")
}

func backoff(attempt int) time.Duration {
	d := time.Duration(1<<attempt) * 500 * time.Millisecond
	if d > 8*time.Second {
		d = 8 * time.Second
	}
	return d
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
