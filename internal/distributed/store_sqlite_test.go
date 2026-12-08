package distributed

import (
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func openStore(t *testing.T, path string, lease time.Duration) *SQLiteStore {
	t.Helper()
	s, err := OpenSQLiteStore(path, lease)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	return s
}

func TestSQLiteStoreLifecycleAndRestart(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "jobs.db")
	now := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)

	s := openStore(t, dbPath, time.Minute)
	job, existed, err := s.Submit(SubmitJobRequest{
		Spec:           JobSpec{JMXArtifact: ArtifactRef{Key: "inputs/plan.jmx"}},
		IdempotencyKey: "idem-1",
	}, now)
	if err != nil || existed {
		t.Fatalf("submit: %v existed=%v", err, existed)
	}
	if _, err := s.RegisterWorker(RegisterWorkerRequest{
		ID: "w1", Capabilities: WorkerCapabilities{OS: "windows", Slots: 1},
	}, now); err != nil {
		t.Fatal(err)
	}
	claimed, err := s.ClaimNext("w1", now)
	if err != nil || claimed == nil || claimed.Status != StatusAssigned {
		t.Fatalf("claim: job=%+v err=%v", claimed, err)
	}
	if claimed.Attempt != 1 || claimed.LeaseExpiresAt == nil {
		t.Fatalf("claim state: %+v", claimed)
	}
	// Simulate coordinator crash: close without graceful work, reopen file.
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	s2 := openStore(t, dbPath, time.Minute)
	defer s2.Close()
	got, err := s2.GetJob(job.ID)
	if err != nil || got.Status != StatusAssigned || got.WorkerID != "w1" {
		t.Fatalf("after restart: job=%+v err=%v", got, err)
	}
	// Idempotency survives restart.
	dup, existed, err := s2.Submit(SubmitJobRequest{
		Spec:           JobSpec{JMXArtifact: ArtifactRef{Key: "inputs/plan.jmx"}},
		IdempotencyKey: "idem-1",
	}, now.Add(time.Second))
	if err != nil || !existed || dup.ID != job.ID {
		t.Fatalf("idempotent resubmit after restart: %+v existed=%v err=%v", dup, existed, err)
	}
	if _, _, err := s2.Submit(SubmitJobRequest{
		Spec:           JobSpec{JMXArtifact: ArtifactRef{Key: "inputs/other.jmx"}},
		IdempotencyKey: "idem-1",
	}, now.Add(time.Second)); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("idempotency key reused with different request: %v", err)
	}
	// Lease expired → requeue.
	n, err := s2.ExpireLeases(now.Add(2 * time.Minute))
	if n != 1 {
		t.Fatalf("expired=%d", n)
	}
	got, _ = s2.GetJob(job.ID)
	if got.Status != StatusQueued || got.WorkerID != "" {
		t.Fatalf("requeued job=%+v", got)
	}
}

func TestMemoryStoreRejectsIdempotencyKeyReuse(t *testing.T) {
	s := NewMemoryStore(time.Minute)
	now := time.Now()
	req := SubmitJobRequest{
		Spec:           JobSpec{JMXArtifact: ArtifactRef{Key: "inputs/a.jmx"}},
		IdempotencyKey: "same-key",
	}
	first, existed, err := s.Submit(req, now)
	if err != nil || existed {
		t.Fatalf("first submit: job=%+v existed=%v err=%v", first, existed, err)
	}
	replay, existed, err := s.Submit(req, now.Add(time.Second))
	if err != nil || !existed || replay.ID != first.ID {
		t.Fatalf("same request replay: job=%+v existed=%v err=%v", replay, existed, err)
	}
	req.Spec.JMXArtifact.Key = "inputs/b.jmx"
	if _, _, err := s.Submit(req, now.Add(2*time.Second)); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("different request replay: %v", err)
	}
}

func TestSQLiteListWorkersWithActiveJobsDoesNotBlock(t *testing.T) {
	s := openStore(t, filepath.Join(t.TempDir(), "j.db"), time.Minute)
	defer s.Close()
	now := time.Now()
	if _, err := s.RegisterWorker(RegisterWorkerRequest{
		ID: "w1", Capabilities: WorkerCapabilities{Slots: 1},
	}, now); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Submit(SubmitJobRequest{
		Spec: JobSpec{JMXArtifact: ArtifactRef{Key: "x"}},
	}, now); err != nil {
		t.Fatal(err)
	}
	claimed, err := s.ClaimNext("w1", now)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan []*Worker, 1)
	go func() { w, _ := s.ListWorkers(); done <- w }()
	select {
	case workers := <-done:
		if len(workers) != 1 || len(workers[0].ActiveJobIDs) != 1 || workers[0].ActiveJobIDs[0] != claimed.ID {
			t.Fatalf("workers=%+v", workers)
		}
	case <-time.After(time.Second):
		t.Fatal("ListWorkers blocked while deriving active jobs")
	}
}

func TestSQLiteConcurrentClaimOnlyOneWins(t *testing.T) {
	s := openStore(t, filepath.Join(t.TempDir(), "j.db"), time.Minute)
	defer s.Close()
	now := time.Now()
	for i, id := range []string{"w1", "w2", "w3"} {
		_ = i
		if _, err := s.RegisterWorker(RegisterWorkerRequest{
			ID: id, Capabilities: WorkerCapabilities{Slots: 1},
		}, now); err != nil {
			t.Fatal(err)
		}
	}
	job, _, err := s.Submit(SubmitJobRequest{
		Spec: JobSpec{JMXArtifact: ArtifactRef{Key: "x"}},
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	results := make([]*Job, 3)
	errs := make([]error, 3)
	for i, id := range []string{"w1", "w2", "w3"} {
		wg.Add(1)
		go func(i int, wid string) {
			defer wg.Done()
			results[i], errs[i] = s.ClaimNext(wid, now)
		}(i, id)
	}
	wg.Wait()
	claimed := 0
	for i, j := range results {
		if errs[i] != nil && !errors.Is(errs[i], ErrWorkerBusy) {
			t.Fatalf("claim err[%d]: %v", i, errs[i])
		}
		if j != nil {
			claimed++
			if j.ID != job.ID {
				t.Fatalf("claimed wrong job: %s", j.ID)
			}
		}
	}
	if claimed != 1 {
		t.Fatalf("expected exactly 1 claim, got %d", claimed)
	}
}

func TestSQLiteBoundedRetryExpires(t *testing.T) {
	s := openStore(t, filepath.Join(t.TempDir(), "j.db"), time.Second)
	defer s.Close()
	s.SetMaxAttempts(2)
	now := time.Now()
	if _, err := s.RegisterWorker(RegisterWorkerRequest{
		ID: "w1", Capabilities: WorkerCapabilities{Slots: 1},
	}, now); err != nil {
		t.Fatal(err)
	}
	job, _, _ := s.Submit(SubmitJobRequest{
		Spec: JobSpec{JMXArtifact: ArtifactRef{Key: "x"}},
	}, now)
	// Attempt 1: claim, lease expires, requeue.
	j1, err := s.ClaimNext("w1", now)
	if err != nil || j1.Attempt != 1 {
		t.Fatalf("claim1: %+v %v", j1, err)
	}
	_, _ = s.ExpireLeases(now.Add(2 * time.Second))
	// Attempt 2: claim, lease expires, reaches maxAttempts → expired.
	j2, err := s.ClaimNext("w1", now.Add(3*time.Second))
	if err != nil || j2.Attempt != 2 {
		t.Fatalf("claim2: %+v %v", j2, err)
	}
	_, _ = s.ExpireLeases(now.Add(5 * time.Second))
	got, _ := s.GetJob(job.ID)
	if got.Status != StatusExpired || got.Error == "" {
		t.Fatalf("job=%+v, want expired with error", got)
	}
	// Expired job must never be claimed again.
	j3, err := s.ClaimNext("w1", now.Add(6*time.Second))
	if j3 != nil || err != nil {
		t.Fatalf("claimed expired job: %+v %v", j3, err)
	}
}

func completionFor(t *testing.T, s Store, jobID, workerID string, status JobStatus) CompleteJobRequest {
	t.Helper()
	job, err := s.GetJob(jobID)
	if err != nil {
		t.Fatalf("get job %s: %v", jobID, err)
	}
	return CompleteJobRequest{
		WorkerID:   workerID,
		Attempt:    job.Attempt,
		LeaseToken: job.LeaseToken,
		Status:     status,
	}
}

func TestSQLiteCancelAndCompleteRace(t *testing.T) {
	s := openStore(t, filepath.Join(t.TempDir(), "j.db"), time.Minute)
	defer s.Close()
	now := time.Now()
	s.RegisterWorker(RegisterWorkerRequest{ID: "w1"}, now)
	job, _, _ := s.Submit(SubmitJobRequest{
		Spec: JobSpec{JMXArtifact: ArtifactRef{Key: "x"}},
	}, now)
	if _, err := s.ClaimNext("w1", now); err != nil {
		t.Fatal(err)
	}
	// Cancel while running → cancelling.
	cancelled, err := s.CancelJob(job.ID, now.Add(time.Second))
	if err != nil || cancelled.Status != StatusCancelling {
		t.Fatalf("cancel: %+v %v", cancelled, err)
	}
	// Worker finishes → forced cancelled regardless of reported status.
	req := completionFor(t, s, job.ID, "w1", StatusSucceeded)
	req.Artifacts = []ArtifactRef{{Key: "jobs/" + job.ID + "/run-1/run.jtl", Name: "run.jtl"}}
	done, err := s.Complete(job.ID, req, now.Add(2*time.Second))
	if err != nil || done.Status != StatusCancelled {
		t.Fatalf("complete after cancel: %+v %v", done, err)
	}
	// Another worker cannot complete someone else's job.
	s.RegisterWorker(RegisterWorkerRequest{ID: "w2"}, now)
	job2, _, _ := s.Submit(SubmitJobRequest{
		Spec: JobSpec{JMXArtifact: ArtifactRef{Key: "y"}},
	}, now)
	if _, err := s.ClaimNext("w2", now); err != nil {
		t.Fatal(err)
	}
	req = completionFor(t, s, job2.ID, "w1", StatusSucceeded)
	if _, err := s.Complete(job2.ID, req, now); !errors.Is(err, ErrConflict) {
		t.Fatalf("wrong-worker complete: %v", err)
	}
}

func TestSQLiteStats(t *testing.T) {
	s := openStore(t, filepath.Join(t.TempDir(), "j.db"), time.Minute)
	defer s.Close()
	now := time.Now()
	s.RegisterWorker(RegisterWorkerRequest{ID: "w1", Capabilities: WorkerCapabilities{Slots: 1}}, now)
	j, _, _ := s.Submit(SubmitJobRequest{
		Spec: JobSpec{JMXArtifact: ArtifactRef{Key: "a"}},
	}, now)
	if st, _ := s.Stats(); st.QueueDepth != 1 || st.Workers != 1 {
		t.Fatalf("stats before claim: %+v", st)
	}
	if _, err := s.ClaimNext("w1", now); err != nil {
		t.Fatal(err)
	}
	if st, _ := s.Stats(); st.ActiveJobs != 1 || st.QueueDepth != 0 {
		t.Fatalf("stats after claim: %+v", st)
	}
	if _, err := s.Complete(j.ID, completionFor(t, s, j.ID, "w1", StatusSucceeded), now); err != nil {
		t.Fatal(err)
	}
	if st, _ := s.Stats(); st.TerminalJobs != 1 || st.ActiveJobs != 0 {
		t.Fatalf("stats after complete: %+v", st)
	}
}

func TestMemoryGlobalQuotaReleasesAfterCompletion(t *testing.T) {
	s := NewMemoryStore(time.Minute)
	s.SetGlobalQuota(1)
	now := time.Now()
	for _, id := range []string{"w1", "w2"} {
		if _, err := s.RegisterWorker(RegisterWorkerRequest{ID: id}, now); err != nil {
			t.Fatal(err)
		}
	}
	job1, _, err := s.Submit(SubmitJobRequest{Spec: JobSpec{JMXArtifact: ArtifactRef{Key: "a"}}}, now)
	if err != nil {
		t.Fatal(err)
	}
	job2, _, err := s.Submit(SubmitJobRequest{Spec: JobSpec{JMXArtifact: ArtifactRef{Key: "b"}}}, now.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ClaimNext("w1", now); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ClaimNext("w2", now); !errors.Is(err, ErrGlobalQuota) {
		t.Fatalf("claim over global quota: %v", err)
	}
	if _, err := s.Complete(job1.ID, completionFor(t, s, job1.ID, "w1", StatusSucceeded), now); err != nil {
		t.Fatal(err)
	}
	claimed, err := s.ClaimNext("w2", now)
	if err != nil || claimed == nil || claimed.ID != job2.ID {
		t.Fatalf("claim after quota release: job=%+v err=%v", claimed, err)
	}
}

func TestSQLiteGlobalQuota(t *testing.T) {
	s := openStore(t, filepath.Join(t.TempDir(), "quota.db"), time.Minute)
	defer s.Close()
	s.SetGlobalQuota(1)
	now := time.Now()
	for _, id := range []string{"w1", "w2"} {
		if _, err := s.RegisterWorker(RegisterWorkerRequest{ID: id}, now); err != nil {
			t.Fatal(err)
		}
	}
	job1, _, err := s.Submit(SubmitJobRequest{Spec: JobSpec{JMXArtifact: ArtifactRef{Key: "a"}}}, now)
	if err != nil {
		t.Fatal(err)
	}
	job2, _, err := s.Submit(SubmitJobRequest{Spec: JobSpec{JMXArtifact: ArtifactRef{Key: "b"}}}, now.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ClaimNext("w1", now); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ClaimNext("w2", now); !errors.Is(err, ErrGlobalQuota) {
		t.Fatalf("claim over global quota: %v", err)
	}
	if _, err := s.Complete(job1.ID, completionFor(t, s, job1.ID, "w1", StatusSucceeded), now); err != nil {
		t.Fatal(err)
	}
	claimed, err := s.ClaimNext("w2", now)
	if err != nil || claimed == nil || claimed.ID != job2.ID {
		t.Fatalf("claim after quota release: job=%+v err=%v", claimed, err)
	}
}

func testHeartbeatReturnsCancellingJobIDs(t *testing.T, s Store) {
	t.Helper()
	now := time.Now()
	if _, err := s.RegisterWorker(RegisterWorkerRequest{ID: "w1"}, now); err != nil {
		t.Fatal(err)
	}
	job, _, err := s.Submit(SubmitJobRequest{Spec: JobSpec{JMXArtifact: ArtifactRef{Key: "a"}}}, now)
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := s.ClaimNext("w1", now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CancelJob(job.ID, now); err != nil {
		t.Fatal(err)
	}
	claim := JobClaim{JobID: job.ID, Attempt: claimed.Attempt, LeaseToken: claimed.LeaseToken}
	worker, err := s.Heartbeat("w1", HeartbeatRequest{Claims: []JobClaim{claim}}, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(worker.CancellingJobIDs) != 1 || worker.CancellingJobIDs[0] != job.ID {
		t.Fatalf("cancelling ids=%v", worker.CancellingJobIDs)
	}
	// A follow-up heartbeat must keep working (regression: SQLite queried the
	// committed transaction and returned 500 on every heartbeat).
	worker, err = s.Heartbeat("w1", HeartbeatRequest{Claims: []JobClaim{claim}},
		now.Add(time.Second))
	if err != nil {
		t.Fatalf("second heartbeat: %v", err)
	}
	if len(worker.CancellingJobIDs) != 1 {
		t.Fatalf("second heartbeat cancelling ids=%v", worker.CancellingJobIDs)
	}
}

func TestHeartbeatReturnsCancellingJobIDs(t *testing.T) {
	testHeartbeatReturnsCancellingJobIDs(t, NewMemoryStore(time.Minute))
}

func TestHeartbeatReturnsCancellingJobIDsSQLite(t *testing.T) {
	s, err := OpenSQLiteStore(":memory:", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	testHeartbeatReturnsCancellingJobIDs(t, s)
}
