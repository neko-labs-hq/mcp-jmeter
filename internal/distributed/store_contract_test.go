package distributed

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// store_contract_test.go runs an identical contract suite against both
// MemoryStore and SQLiteStore so any state-transition divergence between
// backends is caught by the same tests.

const contractLease = time.Minute

func contractBackends(t *testing.T) map[string]func(t *testing.T) Store {
	t.Helper()
	return map[string]func(t *testing.T) Store{
		"memory": func(t *testing.T) Store {
			return NewMemoryStore(contractLease)
		},
		"sqlite": func(t *testing.T) Store {
			s, err := OpenSQLiteStore(":memory:", contractLease)
			if err != nil {
				t.Fatalf("open sqlite store: %v", err)
			}
			t.Cleanup(func() { s.Close() })
			return s
		},
	}
}

func contractRegister(t *testing.T, s Store, id string, slots int, now time.Time) {
	t.Helper()
	if _, err := s.RegisterWorker(RegisterWorkerRequest{
		ID:           id,
		Capabilities: WorkerCapabilities{Slots: slots},
	}, now); err != nil {
		t.Fatalf("register worker %s: %v", id, err)
	}
}

func contractSubmit(t *testing.T, s Store, key string, now time.Time) *Job {
	t.Helper()
	job, _, err := s.Submit(SubmitJobRequest{
		Spec: JobSpec{JMXArtifact: ArtifactRef{Key: key}},
	}, now)
	if err != nil {
		t.Fatalf("submit %s: %v", key, err)
	}
	return job
}

func contractClaim(t *testing.T, s Store, workerID string, now time.Time) *Job {
	t.Helper()
	job, err := s.ClaimNext(workerID, now)
	if err != nil {
		t.Fatalf("claim by %s: %v", workerID, err)
	}
	if job == nil {
		t.Fatalf("claim by %s: no job", workerID)
	}
	return job
}

func contractGet(t *testing.T, s Store, id string) *Job {
	t.Helper()
	job, err := s.GetJob(id)
	if err != nil {
		t.Fatalf("get job %s: %v", id, err)
	}
	return job
}

// injectJobError writes Error directly onto a non-terminal job — a state not
// reachable via the public API, but possible after partial writes or backend
// migrations. Used to verify that lease expiry clears stale errors.
func injectJobError(t *testing.T, s Store, jobID, msg string) {
	t.Helper()
	switch st := s.(type) {
	case *MemoryStore:
		st.mu.Lock()
		defer st.mu.Unlock()
		if st.jobs[jobID] == nil {
			t.Fatalf("job %s không tồn tại", jobID)
		}
		st.jobs[jobID].Error = msg
	case *SQLiteStore:
		if _, err := st.db.Exec(`UPDATE jobs SET error=? WHERE id=?`, msg, jobID); err != nil {
			t.Fatalf("inject error: %v", err)
		}
	default:
		t.Fatalf("store type %T không hỗ trợ inject", s)
	}
}

func mustExpire(t *testing.T, s Store, now time.Time) int {
	t.Helper()
	n, err := s.ExpireLeases(now)
	if err != nil {
		t.Fatalf("ExpireLeases: %v", err)
	}
	return n
}

func TestStoreContractClaimAssignsIdentityAndLease(t *testing.T) {
	for name, open := range contractBackends(t) {
		t.Run(name, func(t *testing.T) {
			s := open(t)
			now := time.Now()
			contractRegister(t, s, "w1", 1, now)
			submitted := contractSubmit(t, s, "plan.jmx", now)

			claimed := contractClaim(t, s, "w1", now)
			if claimed.Status != StatusAssigned {
				t.Fatalf("status=%s, want assigned", claimed.Status)
			}
			if claimed.Attempt != 1 || claimed.Generation != 1 {
				t.Fatalf("attempt=%d generation=%d, want 1/1",
					claimed.Attempt, claimed.Generation)
			}
			if claimed.LeaseToken == "" {
				t.Fatal("lease token rỗng sau claim")
			}
			if claimed.WorkerID != "w1" {
				t.Fatalf("worker=%q, want w1", claimed.WorkerID)
			}
			wantLease := now.Add(contractLease)
			if claimed.LeaseExpiresAt == nil || !claimed.LeaseExpiresAt.Equal(wantLease) {
				t.Fatalf("leaseExpiresAt=%v, want %v", claimed.LeaseExpiresAt, wantLease)
			}
			if claimed.ID != submitted.ID {
				t.Fatalf("claimed job %s != submitted %s", claimed.ID, submitted.ID)
			}

			// Second claim when the worker has no free slots returns ErrWorkerBusy.
			contractSubmit(t, s, "plan2.jmx", now.Add(time.Second))
			if _, err := s.ClaimNext("w1", now.Add(time.Second)); !errors.Is(err, ErrWorkerBusy) {
				t.Fatalf("claim quá slot: %v, want ErrWorkerBusy", err)
			}
			// Another worker can still claim.
			contractRegister(t, s, "w2", 1, now)
			other := contractClaim(t, s, "w2", now.Add(2*time.Second))
			if other.ID == claimed.ID {
				t.Fatal("hai worker claim cùng một job")
			}
		})
	}
}

func TestStoreContractClaimOldestFirst(t *testing.T) {
	for name, open := range contractBackends(t) {
		t.Run(name, func(t *testing.T) {
			s := open(t)
			now := time.Now()
			contractRegister(t, s, "w1", 2, now)
			first := contractSubmit(t, s, "a.jmx", now)
			second := contractSubmit(t, s, "b.jmx", now.Add(time.Second))

			if got := contractClaim(t, s, "w1", now.Add(2*time.Second)); got.ID != first.ID {
				t.Fatalf("claim đầu=%s, want job cũ hơn %s", got.ID, first.ID)
			}
			if got := contractClaim(t, s, "w1", now.Add(2*time.Second)); got.ID != second.ID {
				t.Fatalf("claim hai=%s, want %s", got.ID, second.ID)
			}
		})
	}
}

func TestStoreContractHeartbeatStaleAndRefresh(t *testing.T) {
	for name, open := range contractBackends(t) {
		t.Run(name, func(t *testing.T) {
			s := open(t)
			now := time.Now()
			contractRegister(t, s, "w1", 1, now)
			job := contractSubmit(t, s, "plan.jmx", now)
			claimed := contractClaim(t, s, "w1", now)

			// Wrong token marks the claim lost without refreshing the lease.
			hbTime := now.Add(30 * time.Second)
			worker, err := s.Heartbeat("w1", HeartbeatRequest{Claims: []JobClaim{{
				JobID: job.ID, Attempt: claimed.Attempt, LeaseToken: "bogus",
			}}}, hbTime)
			if err != nil {
				t.Fatalf("heartbeat: %v", err)
			}
			if len(worker.LostClaims) != 1 {
				t.Fatalf("lost=%+v, want 1 claim", worker.LostClaims)
			}
			cur := contractGet(t, s, job.ID)
			if cur.LeaseExpiresAt == nil || !cur.LeaseExpiresAt.Equal(*claimed.LeaseExpiresAt) {
				t.Fatal("heartbeat claim sai đã refresh lease")
			}

			// Matching claim refreshes the job: assigned -> running, lease extended to hbTime+lease.
			worker, err = s.Heartbeat("w1", HeartbeatRequest{Claims: []JobClaim{{
				JobID: job.ID, Attempt: claimed.Attempt, LeaseToken: claimed.LeaseToken,
			}}}, hbTime)
			if err != nil {
				t.Fatalf("heartbeat 2: %v", err)
			}
			if len(worker.LostClaims) != 0 {
				t.Fatalf("claim hợp lệ bị báo lost: %+v", worker.LostClaims)
			}
			cur = contractGet(t, s, job.ID)
			if cur.Status != StatusRunning {
				t.Fatalf("status=%s sau heartbeat, want running", cur.Status)
			}
			wantLease := hbTime.Add(contractLease)
			if cur.LeaseExpiresAt == nil || !cur.LeaseExpiresAt.Equal(wantLease) {
				t.Fatalf("lease=%v sau heartbeat, want %v", cur.LeaseExpiresAt, wantLease)
			}
		})
	}
}

func TestStoreContractHeartbeatTerminalJob(t *testing.T) {
	for name, open := range contractBackends(t) {
		t.Run(name, func(t *testing.T) {
			s := open(t)
			now := time.Now()
			contractRegister(t, s, "w1", 1, now)
			job := contractSubmit(t, s, "plan.jmx", now)
			claimed := contractClaim(t, s, "w1", now)

			req := CompleteJobRequest{
				WorkerID: "w1", Attempt: claimed.Attempt,
				LeaseToken: claimed.LeaseToken, Status: StatusSucceeded,
			}
			if _, err := s.Complete(job.ID, req, now.Add(time.Second)); err != nil {
				t.Fatalf("complete: %v", err)
			}
			// Heartbeat with the matching attempt/token of an already-terminal job:
			// neither lost nor refreshed.
			worker, err := s.Heartbeat("w1", HeartbeatRequest{Claims: []JobClaim{{
				JobID: job.ID, Attempt: claimed.Attempt, LeaseToken: claimed.LeaseToken,
			}}}, now.Add(2*time.Second))
			if err != nil {
				t.Fatalf("heartbeat: %v", err)
			}
			if len(worker.LostClaims) != 0 {
				t.Fatalf("claim khớp job terminal bị báo lost: %+v", worker.LostClaims)
			}
			// Mismatched token reports lost so the worker stops the stale execution.
			worker, err = s.Heartbeat("w1", HeartbeatRequest{Claims: []JobClaim{{
				JobID: job.ID, Attempt: claimed.Attempt, LeaseToken: "other",
			}}}, now.Add(2*time.Second))
			if err != nil {
				t.Fatalf("heartbeat 2: %v", err)
			}
			if len(worker.LostClaims) != 1 {
				t.Fatalf("claim sai trên job terminal không bị báo lost: %+v",
					worker.LostClaims)
			}
		})
	}
}

func TestStoreContractCompleteRules(t *testing.T) {
	for name, open := range contractBackends(t) {
		t.Run(name, func(t *testing.T) {
			s := open(t)
			now := time.Now()
			contractRegister(t, s, "w1", 1, now)
			contractRegister(t, s, "w2", 1, now)
			job := contractSubmit(t, s, "plan.jmx", now)
			claimed := contractClaim(t, s, "w1", now)

			base := CompleteJobRequest{
				WorkerID: "w1", Attempt: claimed.Attempt,
				LeaseToken: claimed.LeaseToken, Status: StatusSucceeded,
				Artifacts: []ArtifactRef{{Key: "jobs/x/run.jtl", Name: "run.jtl"}},
			}

			// Wrong worker returns conflict.
			bad := base
			bad.WorkerID = "w2"
			if _, err := s.Complete(job.ID, bad, now); !errors.Is(err, ErrConflict) {
				t.Fatalf("complete sai worker: %v", err)
			}
			// Invalid status returns an error.
			bad = base
			bad.Status = StatusQueued
			if _, err := s.Complete(job.ID, bad, now); err == nil {
				t.Fatal("complete status=queued phải lỗi")
			}
			// Empty lease token returns conflict.
			bad = base
			bad.LeaseToken = ""
			if _, err := s.Complete(job.ID, bad, now); !errors.Is(err, ErrConflict) {
				t.Fatalf("complete token rỗng: %v", err)
			}

			done, err := s.Complete(job.ID, base, now.Add(time.Second))
			if err != nil {
				t.Fatalf("complete hợp lệ: %v", err)
			}
			if done.Status != StatusSucceeded || len(done.Artifacts) != 1 {
				t.Fatalf("job sau complete: %+v", done)
			}
			if done.LeaseExpiresAt != nil {
				t.Fatal("lease chưa được dọn sau complete")
			}
			// Repeating the same completion request is idempotent and succeeds.
			again, err := s.Complete(job.ID, base, now.Add(2*time.Second))
			if err != nil || again.Status != StatusSucceeded {
				t.Fatalf("complete lặp: %+v err=%v", again, err)
			}
		})
	}
}

func TestStoreContractCompleteDuringCancelling(t *testing.T) {
	for name, open := range contractBackends(t) {
		t.Run(name, func(t *testing.T) {
			s := open(t)
			now := time.Now()
			contractRegister(t, s, "w1", 1, now)
			job := contractSubmit(t, s, "plan.jmx", now)
			claimed := contractClaim(t, s, "w1", now)

			cancelled, err := s.CancelJob(job.ID, now.Add(time.Second))
			if err != nil || cancelled.Status != StatusCancelling {
				t.Fatalf("cancel job đang chạy: %+v err=%v", cancelled, err)
			}
			// Worker reports succeeded while job is cancelling -> forced to cancelled.
			done, err := s.Complete(job.ID, CompleteJobRequest{
				WorkerID: "w1", Attempt: claimed.Attempt,
				LeaseToken: claimed.LeaseToken, Status: StatusSucceeded,
			}, now.Add(2*time.Second))
			if err != nil {
				t.Fatalf("complete: %v", err)
			}
			if done.Status != StatusCancelled {
				t.Fatalf("status=%s, want cancelled", done.Status)
			}
		})
	}
}

func TestStoreContractCancelTransitions(t *testing.T) {
	for name, open := range contractBackends(t) {
		t.Run(name, func(t *testing.T) {
			s := open(t)
			now := time.Now()
			contractRegister(t, s, "w1", 2, now)

			// Queued job transitions to cancelled immediately.
			queued := contractSubmit(t, s, "q.jmx", now)
			c1, err := s.CancelJob(queued.ID, now.Add(time.Second))
			if err != nil || c1.Status != StatusCancelled {
				t.Fatalf("cancel queued: %+v err=%v", c1, err)
			}
			// Cancelling a terminal job again is a no-op without error.
			c1b, err := s.CancelJob(queued.ID, now.Add(2*time.Second))
			if err != nil || c1b.Status != StatusCancelled {
				t.Fatalf("cancel lại job terminal: %+v err=%v", c1b, err)
			}

			// Assigned job transitions to cancelling.
			running := contractSubmit(t, s, "r.jmx", now)
			contractClaim(t, s, "w1", now.Add(time.Second))
			c2, err := s.CancelJob(running.ID, now.Add(2*time.Second))
			if err != nil || c2.Status != StatusCancelling {
				t.Fatalf("cancel assigned: %+v err=%v", c2, err)
			}

			// Non-existent job returns ErrNotFound.
			if _, err := s.CancelJob("job-khong-co", now); !errors.Is(err, ErrNotFound) {
				t.Fatalf("cancel job lạ: %v", err)
			}
		})
	}
}

func TestStoreContractLeaseExpiryRequeue(t *testing.T) {
	for name, open := range contractBackends(t) {
		t.Run(name, func(t *testing.T) {
			s := open(t)
			now := time.Now()
			contractRegister(t, s, "w1", 1, now)
			job := contractSubmit(t, s, "plan.jmx", now)
			contractClaim(t, s, "w1", now)

			if n := mustExpire(t, s, now.Add(2*contractLease)); n != 1 {
				t.Fatalf("expired=%d, want 1", n)
			}
			got := contractGet(t, s, job.ID)
			if got.Status != StatusQueued {
				t.Fatalf("status=%s, want queued", got.Status)
			}
			if got.WorkerID != "" || got.LeaseToken != "" || got.LeaseExpiresAt != nil {
				t.Fatalf("lease/worker chưa dọn: %+v", got)
			}
			if got.Error != "" {
				t.Fatalf("error cũ sót lại sau requeue: %q", got.Error)
			}
			// Can be reclaimed immediately with an incremented attempt.
			re := contractClaim(t, s, "w1", now.Add(3*contractLease))
			if re.Attempt != 2 || re.Generation != 2 {
				t.Fatalf("reclaim identity: attempt=%d generation=%d",
					re.Attempt, re.Generation)
			}
		})
	}
}

func TestStoreContractLeaseExpiryDeadLetters(t *testing.T) {
	for name, open := range contractBackends(t) {
		t.Run(name, func(t *testing.T) {
			s := open(t)
			if ms, ok := s.(*MemoryStore); ok {
				ms.SetMaxAttempts(1)
			} else if ss, ok := s.(*SQLiteStore); ok {
				ss.SetMaxAttempts(1)
			}
			now := time.Now()
			contractRegister(t, s, "w1", 1, now)
			job := contractSubmit(t, s, "plan.jmx", now)
			contractClaim(t, s, "w1", now)

			if n := mustExpire(t, s, now.Add(2*contractLease)); n != 1 {
				t.Fatalf("expired=%d, want 1", n)
			}
			got := contractGet(t, s, job.ID)
			if got.Status != StatusExpired {
				t.Fatalf("status=%s, want expired", got.Status)
			}
			if !strings.Contains(got.Error, "worker lease expired") {
				t.Fatalf("error=%q, want thông điệp lease expired", got.Error)
			}
			// Expired jobs can never be claimed again.
			j, err := s.ClaimNext("w1", now.Add(3*contractLease))
			if err != nil {
				t.Fatalf("claim sau expire: %v", err)
			}
			if j != nil {
				t.Fatal("job expired vẫn được claim")
			}
		})
	}
}

func TestStoreContractLeaseExpiryCancelling(t *testing.T) {
	for name, open := range contractBackends(t) {
		t.Run(name, func(t *testing.T) {
			s := open(t)
			now := time.Now()
			contractRegister(t, s, "w1", 1, now)
			job := contractSubmit(t, s, "plan.jmx", now)
			contractClaim(t, s, "w1", now)
			if _, err := s.CancelJob(job.ID, now.Add(time.Second)); err != nil {
				t.Fatalf("cancel: %v", err)
			}

			if n := mustExpire(t, s, now.Add(2*contractLease)); n != 1 {
				t.Fatalf("expired=%d, want 1", n)
			}
			got := contractGet(t, s, job.ID)
			if got.Status != StatusCancelled {
				t.Fatalf("status=%s, want cancelled", got.Status)
			}
			if got.LeaseExpiresAt != nil || got.LeaseToken != "" {
				t.Fatal("lease chưa dọn sau expire-cancel")
			}
		})
	}
}

func TestStoreContractLeaseExpiryClearsError(t *testing.T) {
	for name, open := range contractBackends(t) {
		t.Run(name, func(t *testing.T) {
			s := open(t)
			now := time.Now()
			contractRegister(t, s, "w1", 1, now)
			job := contractSubmit(t, s, "plan.jmx", now)
			contractClaim(t, s, "w1", now)
			injectJobError(t, s, job.ID, "lỗi cũ từ lần ghi dở")

			if n := mustExpire(t, s, now.Add(2*contractLease)); n != 1 {
				t.Fatalf("expired=%d, want 1", n)
			}
			got := contractGet(t, s, job.ID)
			if got.Status != StatusQueued {
				t.Fatalf("status=%s, want queued", got.Status)
			}
			if got.Error != "" {
				t.Fatalf("Error=%q sót lại sau lease expiry — hai backend phải "+
					"cùng clear", got.Error)
			}
		})
	}
}

func TestStoreContractRequeue(t *testing.T) {
	for name, open := range contractBackends(t) {
		t.Run(name, func(t *testing.T) {
			s := open(t)
			now := time.Now()
			contractRegister(t, s, "w1", 1, now)

			// Requeueing a failed job resets it to queued with attempt=0 and preserves generation.
			failed := contractSubmit(t, s, "f.jmx", now)
			fc := contractClaim(t, s, "w1", now)
			if _, err := s.Complete(failed.ID, CompleteJobRequest{
				WorkerID: "w1", Attempt: fc.Attempt,
				LeaseToken: fc.LeaseToken, Status: StatusFailed, Error: "boom",
			}, now.Add(time.Second)); err != nil {
				t.Fatalf("complete failed: %v", err)
			}
			rq, err := s.RequeueJob(failed.ID, now.Add(2*time.Second))
			if err != nil {
				t.Fatalf("requeue failed: %v", err)
			}
			if rq.Status != StatusQueued || rq.Attempt != 0 || rq.Error != "" {
				t.Fatalf("requeue state: %+v", rq)
			}
			if rq.Generation != fc.Generation {
				t.Fatalf("requeue reset generation: %d -> %d",
					fc.Generation, rq.Generation)
			}
			// Re-claiming increments generation so it does not collide with the old namespace.
			re := contractClaim(t, s, "w1", now.Add(3*time.Second))
			if re.ID != failed.ID || re.Generation != fc.Generation+1 {
				t.Fatalf("re-claim identity: %+v", re)
			}

			// Requeueing a non-terminal or succeeded job returns ErrInvalidState.
			// ok.jmx is submitted before q.jmx so w2 claims ok first (FIFO queue).
			ok := contractSubmit(t, s, "ok.jmx", now.Add(4*time.Second))
			queued := contractSubmit(t, s, "q.jmx", now.Add(5*time.Second))
			if _, err := s.RequeueJob(queued.ID, now); !errors.Is(err, ErrInvalidState) {
				t.Fatalf("requeue job queued: %v", err)
			}
			contractRegister(t, s, "w2", 1, now)
			oc := contractClaim(t, s, "w2", now.Add(5*time.Second))
			if oc.ID != ok.ID {
				t.Fatalf("claim w2=%s, want %s", oc.ID, ok.ID)
			}
			if _, err := s.Complete(ok.ID, CompleteJobRequest{
				WorkerID: "w2", Attempt: oc.Attempt,
				LeaseToken: oc.LeaseToken, Status: StatusSucceeded,
			}, now.Add(6*time.Second)); err != nil {
				t.Fatalf("complete ok: %v", err)
			}
			if _, err := s.RequeueJob(ok.ID, now.Add(7*time.Second)); !errors.Is(err, ErrInvalidState) {
				t.Fatalf("requeue job succeeded: %v", err)
			}
		})
	}
}
