package distributed

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func testStaleCompletionConflicts(t *testing.T, store Store) {
	t.Helper()
	now := time.Now()
	if _, err := store.RegisterWorker(RegisterWorkerRequest{
		ID: "w1", Capabilities: WorkerCapabilities{Slots: 1},
	}, now); err != nil {
		t.Fatal(err)
	}
	job, _, err := store.Submit(SubmitJobRequest{
		Spec: JobSpec{JMXArtifact: ArtifactRef{Key: "plan.jmx"}},
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	first, err := store.ClaimNext("w1", now)
	if err != nil || first == nil {
		t.Fatalf("first claim: job=%+v err=%v", first, err)
	}
	if first.Attempt != 1 || first.Generation != 1 || first.LeaseToken == "" {
		t.Fatalf("first claim identity: %+v", first)
	}
	if n, _ := store.ExpireLeases(now.Add(2 * time.Minute)); n != 1 {
		t.Fatalf("expired=%d, want 1", n)
	}
	second, err := store.ClaimNext("w1", now.Add(3*time.Minute))
	if err != nil || second == nil {
		t.Fatalf("reclaim: job=%+v err=%v", second, err)
	}
	if second.Attempt != 2 || second.Generation != 2 {
		t.Fatalf("second claim identity: %+v", second)
	}
	if first.LeaseToken == second.LeaseToken {
		t.Fatal("lease token reused across claims")
	}
	// The completion captured from attempt 1 must not finish attempt 2.
	_, err = store.Complete(job.ID, CompleteJobRequest{
		WorkerID: "w1", Attempt: first.Attempt, LeaseToken: first.LeaseToken,
		Status: StatusSucceeded,
	}, now.Add(3*time.Minute))
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("stale completion err=%v, want conflict", err)
	}
	current, err := store.GetJob(job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if current.Status != StatusAssigned || current.Attempt != 2 {
		t.Fatalf("stale completion changed job: %+v", current)
	}
	// The current claim still owns it.
	if _, err := store.Complete(job.ID, CompleteJobRequest{
		WorkerID: "w1", Attempt: second.Attempt, LeaseToken: second.LeaseToken,
		Status: StatusSucceeded,
	}, now.Add(3*time.Minute)); err != nil {
		t.Fatalf("current completion: %v", err)
	}
}

func TestStaleCompletionConflictsMemory(t *testing.T) {
	testStaleCompletionConflicts(t, NewMemoryStore(time.Minute))
}

func TestStaleCompletionConflictsSQLite(t *testing.T) {
	store, err := OpenSQLiteStore(":memory:", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	testStaleCompletionConflicts(t, store)
}

func TestStaleCompletionHTTPConflict(t *testing.T) {
	h, store := authzSetup(t)
	key := testInputKey("sub-a", "plan.jmx", "<plan/>")
	if w := artifactRequest(t, h, http.MethodPut, key, "sub-a:a", "<plan/>"); w.Code != http.StatusCreated {
		t.Fatalf("upload: code=%d body=%s", w.Code, w.Body.String())
	}
	if w := authReq(t, h, http.MethodPost, "/workers", "worker-1:w",
		RegisterWorkerRequest{Capabilities: WorkerCapabilities{Slots: 1}}); w.Code != http.StatusCreated {
		t.Fatalf("register: code=%d body=%s", w.Code, w.Body.String())
	}
	var job Job
	w := authReq(t, h, http.MethodPost, "/jobs", "sub-a:a",
		SubmitJobRequest{Spec: JobSpec{JMXArtifact: ArtifactRef{Key: key}}})
	if w.Code != http.StatusAccepted {
		t.Fatalf("submit: code=%d body=%s", w.Code, w.Body.String())
	}
	if err := json.NewDecoder(w.Body).Decode(&job); err != nil {
		t.Fatal(err)
	}
	var first ClaimJobResponse
	w = authReq(t, h, http.MethodPost, "/workers/worker-1/claim", "worker-1:w", map[string]any{})
	if w.Code != http.StatusOK {
		t.Fatalf("claim: code=%d body=%s", w.Code, w.Body.String())
	}
	if err := json.NewDecoder(w.Body).Decode(&first); err != nil {
		t.Fatal(err)
	}
	if first.Job == nil || first.LeaseToken == "" {
		t.Fatalf("claim missing identity: %+v", first)
	}
	// Lease lapses, same worker reclaims the job as attempt 2.
	if n, _ := store.ExpireLeases(time.Now().Add(2 * time.Minute)); n != 1 {
		t.Fatalf("expired=%d, want 1", n)
	}
	var second ClaimJobResponse
	w = authReq(t, h, http.MethodPost, "/workers/worker-1/claim", "worker-1:w", map[string]any{})
	if w.Code != http.StatusOK {
		t.Fatalf("reclaim: code=%d body=%s", w.Code, w.Body.String())
	}
	if err := json.NewDecoder(w.Body).Decode(&second); err != nil {
		t.Fatal(err)
	}
	// Late completion from attempt 1: 409, job stays assigned to attempt 2.
	w = authReq(t, h, http.MethodPost, "/jobs/"+job.ID+"/complete", "worker-1:w",
		CompleteJobRequest{WorkerID: "worker-1", Attempt: first.Job.Attempt,
			LeaseToken: first.LeaseToken, Status: StatusSucceeded})
	if w.Code != http.StatusConflict {
		t.Fatalf("stale completion: code=%d body=%s", w.Code, w.Body.String())
	}
	current, err := store.GetJob(job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if current.Status != StatusAssigned || current.Attempt != 2 {
		t.Fatalf("stale completion changed job: %+v", current)
	}
}

func testHeartbeatReportsLostClaim(t *testing.T, store Store) {
	t.Helper()
	now := time.Now()
	if _, err := store.RegisterWorker(RegisterWorkerRequest{ID: "w1"}, now); err != nil {
		t.Fatal(err)
	}
	job, _, err := store.Submit(SubmitJobRequest{
		Spec: JobSpec{JMXArtifact: ArtifactRef{Key: "plan.jmx"}},
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	first, err := store.ClaimNext("w1", now)
	if err != nil || first == nil {
		t.Fatalf("first claim: %+v %v", first, err)
	}
	if n, _ := store.ExpireLeases(now.Add(2 * time.Minute)); n != 1 {
		t.Fatalf("expired=%d", n)
	}
	second, err := store.ClaimNext("w1", now.Add(3*time.Minute))
	if err != nil || second == nil {
		t.Fatalf("reclaim: %+v %v", second, err)
	}
	worker, err := store.Heartbeat("w1", HeartbeatRequest{Claims: []JobClaim{{
		JobID: job.ID, Attempt: first.Attempt, LeaseToken: first.LeaseToken,
	}}}, now.Add(3*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	wantLost := JobClaim{JobID: job.ID, Attempt: first.Attempt, LeaseToken: first.LeaseToken}
	if len(worker.LostClaims) != 1 || worker.LostClaims[0] != wantLost {
		t.Fatalf("lost claims=%+v, want [%+v]", worker.LostClaims, wantLost)
	}
	// The stale claim must not refresh the lease for the new claim.
	current, err := store.GetJob(job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if current.LeaseExpiresAt == nil || !current.LeaseExpiresAt.Equal(*second.LeaseExpiresAt) {
		t.Fatalf("stale heartbeat changed lease: %v vs %v",
			current.LeaseExpiresAt, second.LeaseExpiresAt)
	}
	worker, err = store.Heartbeat("w1", HeartbeatRequest{Claims: []JobClaim{{
		JobID: job.ID, Attempt: second.Attempt, LeaseToken: second.LeaseToken,
	}}}, now.Add(3*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if len(worker.LostClaims) != 0 {
		t.Fatalf("current claim reported lost: %+v", worker.LostClaims)
	}
}

func TestHeartbeatReportsLostClaimMemory(t *testing.T) {
	testHeartbeatReportsLostClaim(t, NewMemoryStore(time.Minute))
}

func TestHeartbeatReportsLostClaimSQLite(t *testing.T) {
	store, err := OpenSQLiteStore(":memory:", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	testHeartbeatReportsLostClaim(t, store)
}

func testRequeueGetsFreshGeneration(t *testing.T, store Store) {
	t.Helper()
	now := time.Now()
	if _, err := store.RegisterWorker(RegisterWorkerRequest{ID: "w1"}, now); err != nil {
		t.Fatal(err)
	}
	job, _, err := store.Submit(SubmitJobRequest{
		Spec: JobSpec{JMXArtifact: ArtifactRef{Key: "plan.jmx"}}, MaxAttempts: 1,
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	first, err := store.ClaimNext("w1", now)
	if err != nil || first == nil {
		t.Fatalf("first claim: %+v %v", first, err)
	}
	if n, _ := store.ExpireLeases(now.Add(2 * time.Minute)); n != 1 {
		t.Fatalf("expired=%d", n)
	}
	dead, err := store.GetJob(job.ID)
	if err != nil || dead.Status != StatusExpired {
		t.Fatalf("dead-letter: %+v %v", dead, err)
	}
	requeued, err := store.RequeueJob(job.ID, now.Add(3*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if requeued.Attempt != 0 || requeued.Generation != first.Generation {
		t.Fatalf("requeue reset generation: %+v", requeued)
	}
	second, err := store.ClaimNext("w1", now.Add(4*time.Minute))
	if err != nil || second == nil {
		t.Fatalf("second claim: %+v %v", second, err)
	}
	if second.Attempt != 1 || second.Generation != first.Generation+1 {
		t.Fatalf("second execution identity: %+v", second)
	}
	// The old and new output namespaces differ, so immutable artifacts from
	// the first execution cannot collide with the requeued run.
	oldKey := fmt.Sprintf("jobs/%s/run-%d/run.jtl", job.ID, first.Generation)
	newKey := fmt.Sprintf("jobs/%s/run-%d/run.jtl", job.ID, second.Generation)
	if oldKey == newKey {
		t.Fatalf("artifact namespace reused: %s", oldKey)
	}
}

func TestRequeueGetsFreshGenerationMemory(t *testing.T) {
	testRequeueGetsFreshGeneration(t, NewMemoryStore(time.Minute))
}

func TestRequeueGetsFreshGenerationSQLite(t *testing.T) {
	store, err := OpenSQLiteStore(":memory:", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	testRequeueGetsFreshGeneration(t, store)
}

// TestLeaseLostCancelsExecution proves the worker stops a run when heartbeat
// reports its claim is no longer valid (the coordinator requeued it).
func TestLeaseLostCancelsExecution(t *testing.T) {
	store := NewMemoryStore(time.Minute)
	c := NewCoordinator(store)
	srv := httptest.NewServer(c.Handler())
	defer srv.Close()

	started := make(chan struct{})
	cancelled := make(chan struct{})
	agent := &Agent{
		Client:            &Client{BaseURL: srv.URL},
		Registration:      RegisterWorkerRequest{ID: "lease-w", Capabilities: WorkerCapabilities{Slots: 1}},
		PollInterval:      time.Hour,
		HeartbeatInterval: 10 * time.Millisecond,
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
		t.Fatal("agent did not start the job")
	}
	if n, _ := store.ExpireLeases(time.Now().Add(2 * time.Minute)); n != 1 {
		t.Fatalf("expired=%d", n)
	}
	select {
	case <-cancelled:
	case <-time.After(2 * time.Second):
		t.Fatal("lease loss did not cancel execution")
	}
}
