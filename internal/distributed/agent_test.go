package distributed

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestAgentExecutesAndCompletesJob(t *testing.T) {
	store := NewMemoryStore(time.Minute)
	c := NewCoordinator(store)
	srv := httptest.NewServer(c.Handler())
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var executions atomic.Int32
	agent := &Agent{
		Client:            &Client{BaseURL: srv.URL},
		Registration:      RegisterWorkerRequest{ID: "agent-1", Capabilities: WorkerCapabilities{Slots: 1}},
		PollInterval:      5 * time.Millisecond,
		HeartbeatInterval: 10 * time.Millisecond,
		Execute: func(_ context.Context, job Job) ([]ArtifactRef, error) {
			executions.Add(1)
			return []ArtifactRef{{Name: "run.jtl", Key: "jobs/" + job.ID + "/run.jtl"}}, nil
		},
	}
	jobPtr, _, err := store.Submit(SubmitJobRequest{Spec: JobSpec{JMXArtifact: ArtifactRef{Key: "inputs/plan.jmx"}}}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	job := *jobPtr
	done := make(chan error, 1)
	go func() { done <- agent.Run(ctx) }()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		workers, _ := store.ListWorkers()
		if len(workers) == 1 && executions.Load() == 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if executions.Load() != 1 {
		t.Fatal("agent did not execute the queued job")
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		got, err := store.GetJob(job.ID)
		if err == nil && got.Status == StatusSucceeded && len(got.Artifacts) == 1 {
			cancel()
			select {
			case <-done:
			case <-time.After(time.Second):
				t.Fatal("agent did not stop")
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("job was not completed")
}

// TestAgentSurvivesStaleComplete verifies that when a job is reclaimed and
// completed elsewhere, the agent's Complete gets 409, drops the local entry,
// and stays alive to pick up the next job.
func TestAgentSurvivesStaleComplete(t *testing.T) {
	store := NewMemoryStore(time.Minute)
	c := NewCoordinator(store)
	srv := httptest.NewServer(c.Handler())
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var executions atomic.Int32
	agent := &Agent{
		Client:            &Client{BaseURL: srv.URL},
		Registration:      RegisterWorkerRequest{ID: "stale-w", Capabilities: WorkerCapabilities{Slots: 1}},
		PollInterval:      5 * time.Millisecond,
		HeartbeatInterval: 10 * time.Millisecond,
		CompleteRetries:   1,
		Execute: func(_ context.Context, job Job) ([]ArtifactRef, error) {
			executions.Add(1)
			return nil, nil
		},
	}
	done := make(chan error, 1)
	go func() { done <- agent.Run(ctx) }()

	// Job 1: claim, then close on the coordinator side before the agent completes.
	job1, _, err := store.Submit(SubmitJobRequest{
		Spec: JobSpec{JMXArtifact: ArtifactRef{Key: "a"}},
	}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && executions.Load() < 1 {
		time.Sleep(5 * time.Millisecond)
	}
	if executions.Load() != 1 {
		t.Fatal("job1 chưa được execute")
	}
	// Manually complete the job on the coordinator to simulate reclaim + completion by another worker.
	if _, err := store.Complete(job1.ID,
		completionFor(t, store, job1.ID, "stale-w", StatusSucceeded), time.Now()); err != nil {
		t.Fatal(err)
	}
	// Agent's complete hits a terminal job (OK or conflict) — non-fatal.
	// Job 2 proves the loop is still alive.
	time.Sleep(50 * time.Millisecond)
	job2, _, err := store.Submit(SubmitJobRequest{
		Spec: JobSpec{JMXArtifact: ArtifactRef{Key: "b"}},
	}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && executions.Load() < 2 {
		time.Sleep(5 * time.Millisecond)
	}
	if executions.Load() != 2 {
		t.Fatal("agent không nhận job2 — process đã chết sau complete conflict")
	}
	_ = job2
	select {
	case <-done:
		t.Fatal("agent exited unexpectedly")
	default:
	}
	cancel()
	<-done
}

func TestAgentRequiresClientAndExecutor(t *testing.T) {
	a := &Agent{}
	if err := a.Run(context.Background()); err == nil {
		t.Fatal("expected missing client error")
	}
	a.Client = &Client{BaseURL: "http://invalid"}
	if err := a.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "worker executor is required") {
		t.Fatal("expected missing executor error")
	}
}

func TestAgentCancellationArrivesOnHeartbeat(t *testing.T) {
	store := NewMemoryStore(time.Minute)
	c := NewCoordinator(store)
	srv := httptest.NewServer(c.Handler())
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	started := make(chan struct{})
	cancelled := make(chan struct{})
	agent := &Agent{
		Client:            &Client{BaseURL: srv.URL},
		Registration:      RegisterWorkerRequest{ID: "cancel-w", Capabilities: WorkerCapabilities{Slots: 1}},
		PollInterval:      time.Second,
		HeartbeatInterval: 10 * time.Millisecond,
		Execute: func(ctx context.Context, _ Job) ([]ArtifactRef, error) {
			close(started)
			<-ctx.Done()
			close(cancelled)
			return nil, ctx.Err()
		},
	}
	done := make(chan error, 1)
	go func() { done <- agent.Run(ctx) }()

	job, _, err := store.Submit(SubmitJobRequest{Spec: JobSpec{JMXArtifact: ArtifactRef{Key: "cancel.jmx"}}}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("agent did not start job")
	}
	if _, err := store.CancelJob(job.ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-cancelled:
	case <-time.After(2 * time.Second):
		t.Fatal("agent did not cancel from heartbeat response")
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		got, err := store.GetJob(job.ID)
		if err == nil && got.Status == StatusCancelled {
			cancel()
			<-done
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("cancelled job was not completed as cancelled")
}

// TestStaleResultDoesNotCancelReclaimedGeneration reproduces the two-slot
// case: the worker reclaims the same job as attempt 2 while attempt 1 is still
// winding down. The stale attempt-1 result must remove only attempt 1, not
// cancel the live attempt-2 context.
func TestStaleResultDoesNotCancelReclaimedGeneration(t *testing.T) {
	store := NewMemoryStore(time.Minute)
	c := NewCoordinator(store)
	srv := httptest.NewServer(c.Handler())
	defer srv.Close()

	type startedExec struct {
		attempt int
		ctx     context.Context
	}
	started := make(chan startedExec, 4)
	releaseFirst := make(chan struct{})
	agent := &Agent{
		Client:            &Client{BaseURL: srv.URL},
		Registration:      RegisterWorkerRequest{ID: "reclaim-w", Capabilities: WorkerCapabilities{Slots: 2}},
		PollInterval:      10 * time.Millisecond,
		HeartbeatInterval: 20 * time.Millisecond,
		Execute: func(ctx context.Context, job Job) ([]ArtifactRef, error) {
			started <- startedExec{attempt: job.Attempt, ctx: ctx}
			if job.Attempt == 1 {
				// Ignore cancellation so the result can arrive after attempt 2
				// has been claimed.
				<-releaseFirst
				return nil, nil
			}
			<-ctx.Done()
			return nil, ctx.Err()
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- agent.Run(ctx) }()
	defer func() {
		cancel()
		<-done
	}()

	if _, _, err := store.Submit(SubmitJobRequest{
		Spec: JobSpec{JMXArtifact: ArtifactRef{Key: "plan.jmx"}},
	}, time.Now()); err != nil {
		t.Fatal(err)
	}
	var first startedExec
	select {
	case first = <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("attempt 1 was not started")
	}
	if first.attempt != 1 {
		t.Fatalf("first attempt=%d", first.attempt)
	}

	// Force a requeue; the same worker has a free slot and claims attempt 2.
	if n, _ := store.ExpireLeases(time.Now().Add(2 * time.Minute)); n != 1 {
		t.Fatalf("expired=%d, want 1", n)
	}
	var second startedExec
	for second.attempt != 2 {
		select {
		case second = <-started:
		case <-time.After(2 * time.Second):
			t.Fatal("attempt 2 was not claimed")
		}
	}

	// Let attempt 1 finish. Its result must not remove/cancel attempt 2.
	close(releaseFirst)
	select {
	case <-second.ctx.Done():
		t.Fatal("stale attempt-1 result cancelled attempt 2")
	case <-time.After(300 * time.Millisecond):
	}
}

// TestHeartbeatFailureWatchdogStopsExecution reproduces a partition longer
// than the lease: heartbeat returns 503 forever, so no lostClaims response can
// arrive. The local watchdog must stop the execution before the coordinator
// can hand the job to another worker.
func TestHeartbeatFailureWatchdogStopsExecution(t *testing.T) {
	store := NewMemoryStore(500 * time.Millisecond)
	c := NewCoordinator(store)
	base := c.Handler()
	var failHeartbeats atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failHeartbeats.Load() && strings.HasSuffix(r.URL.Path, "/heartbeat") {
			http.Error(w, "coordinator unreachable", http.StatusServiceUnavailable)
			return
		}
		base.ServeHTTP(w, r)
	}))
	defer srv.Close()

	started := make(chan struct{})
	cancelled := make(chan struct{})
	agent := &Agent{
		Client:            &Client{BaseURL: srv.URL},
		Registration:      RegisterWorkerRequest{ID: "partition-w", Capabilities: WorkerCapabilities{Slots: 1}},
		PollInterval:      20 * time.Millisecond,
		HeartbeatInterval: 20 * time.Millisecond,
		RPCTimeout:        100 * time.Millisecond,
		Execute: func(ctx context.Context, _ Job) ([]ArtifactRef, error) {
			close(started)
			<-ctx.Done()
			close(cancelled)
			return nil, ctx.Err()
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- agent.Run(ctx) }()
	defer func() {
		cancel()
		<-done
	}()

	if _, _, err := store.Submit(SubmitJobRequest{
		Spec: JobSpec{JMXArtifact: ArtifactRef{Key: "plan.jmx"}},
	}, time.Now()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("job was not started")
	}
	failHeartbeats.Store(true)
	select {
	case <-cancelled:
	case <-time.After(3 * time.Second):
		t.Fatal("heartbeat failure did not trigger the local lease watchdog")
	}
}

// TestSlowClaimDoesNotStarveHeartbeats reproduces the failure where a stalled
// claim RPC shared the polling loop with heartbeat: the lease of an unrelated
// running job expired and the job was requeued (duplicate load).
func TestSlowClaimDoesNotStarveHeartbeats(t *testing.T) {
	store := NewMemoryStore(500 * time.Millisecond)
	c := NewCoordinator(store)
	base := c.Handler()
	var stallClaims atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if stallClaims.Load() && strings.HasSuffix(r.URL.Path, "/claim") {
			select {
			case <-time.After(2 * time.Second):
			case <-r.Context().Done():
				return
			}
		}
		base.ServeHTTP(w, r)
	}))
	defer srv.Close()

	started := make(chan string, 2)
	agent := &Agent{
		Client:            &Client{BaseURL: srv.URL},
		Registration:      RegisterWorkerRequest{ID: "slow-w", Capabilities: WorkerCapabilities{Slots: 2}},
		PollInterval:      10 * time.Millisecond,
		HeartbeatInterval: 20 * time.Millisecond,
		RPCTimeout:        1500 * time.Millisecond,
		Execute: func(jobCtx context.Context, job Job) ([]ArtifactRef, error) {
			started <- job.ID
			<-jobCtx.Done()
			return nil, jobCtx.Err()
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- agent.Run(ctx) }()
	defer func() {
		cancel()
		<-done
	}()

	job1, _, err := store.Submit(SubmitJobRequest{
		Spec: JobSpec{JMXArtifact: ArtifactRef{Key: "a"}},
	}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	select {
	case id := <-started:
		if id != job1.ID {
			t.Fatalf("started %s, want %s", id, job1.ID)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("agent did not start the first job")
	}
	stallClaims.Store(true)
	if _, _, err := store.Submit(SubmitJobRequest{
		Spec: JobSpec{JMXArtifact: ArtifactRef{Key: "b"}},
	}, time.Now()); err != nil {
		t.Fatal(err)
	}
	// The second claim is now hanging. Wait past the 500ms lease: independent
	// heartbeats must have refreshed job1, so it is not requeued.
	time.Sleep(800 * time.Millisecond)
	if expired, _ := store.ExpireLeases(time.Now()); expired != 0 {
		t.Fatalf("slow claim starved heartbeat: %d running job(s) expired", expired)
	}
	current, err := store.GetJob(job1.ID)
	if err != nil {
		t.Fatal(err)
	}
	if current.Status != StatusRunning && current.Status != StatusAssigned {
		t.Fatalf("running job was requeued: %+v", current)
	}
}

// TestActiveSetUsesFullClaimIdentity locks the invariant behind the stale
// execution fix: two claims for the same job are independent entries, and
// expiration/removal/cancellation of one must never touch the other.
func TestActiveSetUsesFullClaimIdentity(t *testing.T) {
	set := newActiveSet()
	now := time.Now()
	first := JobClaim{JobID: "job-1", Attempt: 1, LeaseToken: "lease-1"}
	second := JobClaim{JobID: "job-1", Attempt: 2, LeaseToken: "lease-2"}
	var firstCancelled, secondCancelled bool
	// The first claim's lease is already exhausted; the second is live.
	set.add(first, func() { firstCancelled = true }, now.Add(-2*time.Minute), time.Minute)
	set.add(second, func() { secondCancelled = true }, now, time.Minute)

	if n := set.expire(now); n != 1 {
		t.Fatalf("expired=%d, want 1", n)
	}
	if !firstCancelled {
		t.Fatal("expired claim was not cancelled")
	}
	if secondCancelled {
		t.Fatal("expiring the stale claim cancelled the live one")
	}
	if n := set.cancelClaims([]JobClaim{first}); n != 0 {
		t.Fatalf("re-cancelled expired claim: %d", n)
	}
	if n := set.cancelClaims([]JobClaim{second}); n != 1 {
		t.Fatalf("cancel current claim: n=%d, want 1", n)
	}
	if !secondCancelled {
		t.Fatal("current claim was not cancelled")
	}
	if cancel := set.remove(first); cancel == nil {
		t.Fatal("stale claim was already removed")
	}
	if set.len() != 1 {
		t.Fatalf("removing stale claim left %d entries, want 1", set.len())
	}
	if cancel := set.remove(second); cancel == nil {
		t.Fatal("live claim disappeared")
	}
	if set.len() != 0 {
		t.Fatalf("active set not empty: %d", set.len())
	}
}

func TestLocalLeaseTTLReservesSafetyMargin(t *testing.T) {
	base := time.Now()
	expiry := base.Add(30 * time.Second)
	job := &Job{UpdatedAt: base, LeaseExpiresAt: &expiry}
	agent := &Agent{}

	if got := agent.localLeaseTTL(job, 5*time.Second); got != 20*time.Second {
		t.Fatalf("ttl=%v, want 20s", got)
	}
	if got := agent.localLeaseTTL(job, time.Second); got != 28*time.Second {
		t.Fatalf("ttl=%v, want 28s", got)
	}
	// A heartbeat interval this large would consume the whole lease; the
	// fallback margin is 25% instead of 2*heartbeat.
	if got := agent.localLeaseTTL(job, 20*time.Second); got != 22500*time.Millisecond {
		t.Fatalf("ttl=%v, want 22.5s", got)
	}
	// No server timestamps: use LeaseDuration.
	agent = &Agent{LeaseDuration: 40 * time.Second}
	if got := agent.localLeaseTTL(nil, 5*time.Second); got != 30*time.Second {
		t.Fatalf("fallback ttl=%v, want 30s", got)
	}
}

// TestDelayedClaimCannotExtendLocalLease reproduces a claim response that
// arrives after the lease granted while the request was in flight has already
// expired. The worker must reject it without invoking Execute at all; starting
// and relying on the asynchronous watchdog would still let the old generation
// overlap the worker that reclaims the job.
func TestDelayedClaimCannotExtendLocalLease(t *testing.T) {
	const lease = 400 * time.Millisecond
	store := NewMemoryStore(lease)
	c := NewCoordinator(store)
	base := c.Handler()
	var delayClaim atomic.Bool
	claimed := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/heartbeat") {
			http.Error(w, "partition", http.StatusServiceUnavailable)
			return
		}
		if delayClaim.Load() && strings.HasSuffix(r.URL.Path, "/claim") {
			rec := httptest.NewRecorder()
			base.ServeHTTP(rec, r)
			claimed <- struct{}{}
			time.Sleep(500 * time.Millisecond)
			for k, values := range rec.Header() {
				for _, value := range values {
					w.Header().Add(k, value)
				}
			}
			w.WriteHeader(rec.Code)
			_, _ = w.Write(rec.Body.Bytes())
			return
		}
		base.ServeHTTP(w, r)
	}))
	defer srv.Close()

	started := make(chan struct{}, 1)
	agent := &Agent{
		Client:            &Client{BaseURL: srv.URL},
		Registration:      RegisterWorkerRequest{ID: "delayed-w", Capabilities: WorkerCapabilities{Slots: 1}},
		PollInterval:      10 * time.Millisecond,
		HeartbeatInterval: 20 * time.Millisecond,
		RPCTimeout:        time.Second,
		Execute: func(ctx context.Context, _ Job) ([]ArtifactRef, error) {
			started <- struct{}{}
			return nil, ctx.Err()
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- agent.Run(ctx) }()
	defer func() {
		cancel()
		<-done
	}()

	delayClaim.Store(true)
	if _, _, err := store.Submit(SubmitJobRequest{
		Spec: JobSpec{JMXArtifact: ArtifactRef{Key: "plan.jmx"}},
	}, time.Now()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-claimed:
		// The coordinator assigned the job, but the response is still held.
	case <-time.After(2 * time.Second):
		t.Fatal("claim request was not delayed")
	}
	select {
	case <-started:
		t.Fatal("delayed claim started execution after its lease had expired")
	case <-time.After(time.Second):
		// The response arrived after the request-start deadline, so no
		// execution may ever be launched for this claim.
	}
}
