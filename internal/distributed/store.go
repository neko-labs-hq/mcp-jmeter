package distributed

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"
)

var (
	ErrNotFound            = errors.New("not found")
	ErrConflict            = errors.New("conflict")
	ErrInvalidState        = errors.New("invalid state transition")
	ErrWorkerBusy          = errors.New("worker is busy")
	ErrGlobalQuota         = errors.New("global concurrent-run quota exceeded")
	ErrSubmitterQuota      = errors.New("per-submitter concurrent-run quota exceeded")
	ErrRateLimited         = errors.New("submit rate limit exceeded")
	ErrIdempotencyConflict = fmt.Errorf("%w: idempotency key reused with different request", ErrConflict)
)

// MemoryStore is a process-local store for the first coordinator slice. The
// interface boundary makes replacing it with SQLite/Postgres without changing
// the HTTP contract straightforward. It is not intended for HA deployment.
type MemoryStore struct {
	mu             sync.RWMutex
	jobs           map[string]*Job
	idempotency    map[string]string
	idemHashes     map[string]string
	workers        map[string]*Worker
	leaseDuration  time.Duration
	maxAttempts    int
	globalQuota    int
	submitterQuota int
}

// Store is the coordinator persistence boundary. A production implementation
// must make Submit idempotency, ClaimNext lease assignment, and the
// Heartbeat/Complete claim checks (attempt + lease token) transactional.
type Store interface {
	Submit(SubmitJobRequest, time.Time) (*Job, bool, error)
	GetJob(string) (*Job, error)
	CancelJob(string, time.Time) (*Job, error)
	RegisterWorker(RegisterWorkerRequest, time.Time) (*Worker, error)
	Heartbeat(string, HeartbeatRequest, time.Time) (*Worker, error)
	// ListWorkers/ListJobs/Stats surface storage errors explicitly: callers must
	// distinguish a DB failure from a genuinely empty result — never swallow errors as an empty list.
	ListWorkers() ([]*Worker, error)
	ClaimNext(string, time.Time) (*Job, error)
	Complete(string, CompleteJobRequest, time.Time) (*Job, error)
	ExpireLeases(time.Time) (int, error)
	Stats() (StoreStats, error)
	// ListJobs returns jobs filtered by status ("" = all), ordered by
	// submission time. limit <= 0 returns all matching jobs.
	ListJobs(status JobStatus, limit int) ([]*Job, error)
	// RequeueJob moves a terminal dead-letter job (expired or failed) back to
	// queued with a fresh attempt budget.
	RequeueJob(string, time.Time) (*Job, error)
}

func NewMemoryStore(leaseDuration time.Duration) *MemoryStore {
	if leaseDuration <= 0 {
		leaseDuration = 30 * time.Second
	}
	return &MemoryStore{
		jobs:          make(map[string]*Job),
		idempotency:   make(map[string]string),
		idemHashes:    make(map[string]string),
		workers:       make(map[string]*Worker),
		leaseDuration: leaseDuration,
		maxAttempts:   3,
	}
}

// SetMaxAttempts overrides the default retry budget for new jobs.
func (s *MemoryStore) SetMaxAttempts(n int) {
	if n > 0 {
		s.maxAttempts = n
	}
}

// SetGlobalQuota limits active assigned/running/cancelling jobs across all
// workers. A value <= 0 disables the global limit.
func (s *MemoryStore) SetGlobalQuota(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.globalQuota = n
}

// SetSubmitterQuota limits non-terminal (queued + active) jobs per
// authenticated submitter. A value <= 0 disables the per-submitter limit.
func (s *MemoryStore) SetSubmitterQuota(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.submitterQuota = n
}

func newID(prefix string) string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%s-%d", prefix, time.Now().UnixNano())
	}
	return prefix + "-" + hex.EncodeToString(b)
}

func cloneJob(in *Job) *Job {
	if in == nil {
		return nil
	}
	out := *in
	out.Spec.Properties = cloneMap(in.Spec.Properties)
	out.Artifacts = append([]ArtifactRef(nil), in.Artifacts...)
	return &out
}

func cloneMap(in map[string]string) map[string]string {
	if in == nil {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func cloneWorker(in *Worker) *Worker {
	if in == nil {
		return nil
	}
	out := *in
	out.Capabilities.Plugins = append([]string(nil), in.Capabilities.Plugins...)
	out.ActiveJobIDs = append([]string(nil), in.ActiveJobIDs...)
	out.CancellingJobIDs = append([]string(nil), in.CancellingJobIDs...)
	out.LostClaims = append([]JobClaim(nil), in.LostClaims...)
	return &out
}

func normalizeCapabilities(in WorkerCapabilities) WorkerCapabilities {
	in.Plugins = append([]string(nil), in.Plugins...)
	if in.Slots <= 0 {
		in.Slots = 1
	}
	return in
}

func submitFingerprint(spec JobSpec, maxAttempts int) (string, error) {
	payload, err := json.Marshal(struct {
		Spec        JobSpec `json:"spec"`
		MaxAttempts int     `json:"maxAttempts"`
	}{Spec: spec, MaxAttempts: maxAttempts})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:]), nil
}

func (s *MemoryStore) Submit(req SubmitJobRequest, now time.Time) (*Job, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	maxAttempts := req.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = s.maxAttempts
	}
	fingerprint, err := submitFingerprint(req.Spec, maxAttempts)
	if err != nil {
		return nil, false, err
	}
	if req.IdempotencyKey != "" {
		if id := s.idempotency[req.IdempotencyKey]; id != "" {
			if s.idemHashes[req.IdempotencyKey] != fingerprint {
				return nil, false, ErrIdempotencyConflict
			}
			return cloneJob(s.jobs[id]), true, nil
		}
	}
	if s.submitterQuota > 0 && req.Submitter != "" {
		count := 0
		for _, job := range s.jobs {
			if job.Submitter == req.Submitter && !job.Status.terminal() {
				count++
			}
		}
		if count >= s.submitterQuota {
			return nil, false, ErrSubmitterQuota
		}
	}
	if req.Spec.JMXArtifact.Key == "" {
		return nil, false, errors.New("spec.jmxArtifact.key is required")
	}
	spec := req.Spec
	spec.Properties = cloneMap(req.Spec.Properties)
	job := &Job{
		ID:          newID("job"),
		Status:      StatusQueued,
		Spec:        spec,
		Submitter:   req.Submitter,
		SubmittedAt: now,
		UpdatedAt:   now,
		Artifacts:   []ArtifactRef{},
		MaxAttempts: maxAttempts,
	}
	s.jobs[job.ID] = job
	if req.IdempotencyKey != "" {
		s.idempotency[req.IdempotencyKey] = job.ID
		s.idemHashes[req.IdempotencyKey] = fingerprint
	}
	return cloneJob(job), false, nil
}

func (s *MemoryStore) GetJob(id string) (*Job, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	job, ok := s.jobs[id]
	if !ok {
		return nil, ErrNotFound
	}
	return cloneJob(job), nil
}

func (s *MemoryStore) CancelJob(id string, now time.Time) (*Job, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	job, ok := s.jobs[id]
	if !ok {
		return nil, ErrNotFound
	}
	applyCancel(job, now)
	return cloneJob(job), nil
}

func (s *MemoryStore) RegisterWorker(req RegisterWorkerRequest, now time.Time) (*Worker, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := req.ID
	if id == "" {
		id = newID("worker")
	}
	if old := s.workers[id]; old != nil {
		old.Capabilities = normalizeCapabilities(req.Capabilities)
		old.LastSeenAt = now
		return cloneWorker(old), nil
	}
	w := &Worker{
		ID:           id,
		Capabilities: normalizeCapabilities(req.Capabilities),
		ActiveJobIDs: []string{},
		LastSeenAt:   now,
	}
	s.workers[id] = w
	return cloneWorker(w), nil
}

func (s *MemoryStore) Heartbeat(id string, req HeartbeatRequest, now time.Time) (*Worker, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	w, ok := s.workers[id]
	if !ok {
		return nil, ErrNotFound
	}
	if req.Capabilities != nil {
		w.Capabilities = normalizeCapabilities(*req.Capabilities)
	}
	lease := now.Add(s.leaseDuration)
	lost := make([]JobClaim, 0)
	for _, claim := range req.Claims {
		job, exists := s.jobs[claim.JobID]
		if !exists || job.WorkerID != id {
			lost = append(lost, claim)
			continue
		}
		switch {
		case heartbeatClaimLost(job, claim, contains(w.ActiveJobIDs, claim.JobID)):
			lost = append(lost, claim)
		case job.Status.terminal():
			// A heartbeat can race with a successful completion. A terminal
			// job needs no lease refresh; only a stale claim is reported lost.
		default:
			refreshClaimedJob(job, now, lease)
		}
	}
	w.CancellingJobIDs = w.CancellingJobIDs[:0]
	for _, jobID := range w.ActiveJobIDs {
		if job := s.jobs[jobID]; job != nil && job.Status == StatusCancelling {
			w.CancellingJobIDs = append(w.CancellingJobIDs, jobID)
		}
	}
	w.LostClaims = append([]JobClaim{}, lost...)
	w.LastSeenAt = now
	return cloneWorker(w), nil
}

func (s *MemoryStore) ListWorkers() ([]*Worker, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]*Worker, 0, len(s.workers))
	for _, w := range s.workers {
		out = append(out, cloneWorker(w))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (s *MemoryStore) ClaimNext(workerID string, now time.Time) (*Job, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	w, ok := s.workers[workerID]
	if !ok {
		return nil, ErrNotFound
	}
	if len(w.ActiveJobIDs) >= w.Capabilities.Slots {
		return nil, ErrWorkerBusy
	}
	if s.globalQuota > 0 && s.activeJobCountLocked() >= s.globalQuota {
		return nil, ErrGlobalQuota
	}
	var candidate *Job
	for _, job := range s.jobs {
		if job.Status == StatusQueued && (candidate == nil ||
			job.SubmittedAt.Before(candidate.SubmittedAt) ||
			(job.SubmittedAt.Equal(candidate.SubmittedAt) && job.ID < candidate.ID)) {
			candidate = job
		}
	}
	if candidate == nil {
		return nil, nil
	}
	assignJob(candidate, workerID, newID("lease"), now, now.Add(s.leaseDuration))
	w.ActiveJobIDs = append(w.ActiveJobIDs, candidate.ID)
	return cloneJob(candidate), nil
}

func (s *MemoryStore) activeJobCountLocked() int {
	count := 0
	for _, job := range s.jobs {
		if job.Status == StatusAssigned || job.Status == StatusRunning || job.Status == StatusCancelling {
			count++
		}
	}
	return count
}

func (s *MemoryStore) Complete(id string, req CompleteJobRequest, now time.Time) (*Job, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	job, ok := s.jobs[id]
	if !ok {
		return nil, ErrNotFound
	}
	if err := validateCompleteRequest(job, req); err != nil {
		return nil, err
	}
	if job.Status.terminal() {
		return cloneJob(job), nil
	}
	applyComplete(job, req, now)
	if w := s.workers[job.WorkerID]; w != nil {
		w.ActiveJobIDs = remove(w.ActiveJobIDs, job.ID)
		w.LastSeenAt = now
	}
	return cloneJob(job), nil
}

// ExpireLeases releases jobs whose worker stopped heartbeating. It returns
// the number of jobs requeued. A cancelling job becomes cancelled instead.
func (s *MemoryStore) ExpireLeases(now time.Time) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var expired []*Job
	for _, job := range s.jobs {
		if job.LeaseExpiresAt == nil || now.Before(*job.LeaseExpiresAt) || job.Status.terminal() {
			continue
		}
		expired = append(expired, job)
	}
	// Deterministic order matching SQLiteStore (ORDER BY submitted_at, id) and
	// ListJobs — iterating a raw map would be random.
	sort.Slice(expired, func(i, j int) bool {
		if !expired[i].SubmittedAt.Equal(expired[j].SubmittedAt) {
			return expired[i].SubmittedAt.Before(expired[j].SubmittedAt)
		}
		return expired[i].ID < expired[j].ID
	})
	count := 0
	for _, job := range expired {
		if w := s.workers[job.WorkerID]; w != nil {
			w.ActiveJobIDs = remove(w.ActiveJobIDs, job.ID)
		}
		applyLeaseExpiry(job, now)
		count++
	}
	return count, nil
}

// ListJobs returns jobs filtered by status ("" = all), ordered by
// submission time.
func (s *MemoryStore) ListJobs(status JobStatus, limit int) ([]*Job, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]*Job, 0)
	for _, job := range s.jobs {
		if status != "" && job.Status != status {
			continue
		}
		out = append(out, cloneJob(job))
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].SubmittedAt.Equal(out[j].SubmittedAt) {
			return out[i].SubmittedAt.Before(out[j].SubmittedAt)
		}
		return out[i].ID < out[j].ID
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// RequeueJob returns an expired or failed job to the queue with a fresh
// attempt budget. Only terminal dead-letter states are eligible. Generation is
// deliberately retained: the next claim increments it, so new output
// artifacts never collide with the previous execution's immutable keys.
func (s *MemoryStore) RequeueJob(id string, now time.Time) (*Job, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	job, ok := s.jobs[id]
	if !ok {
		return nil, ErrNotFound
	}
	if job.Status != StatusExpired && job.Status != StatusFailed {
		return nil, ErrInvalidState
	}
	resetJobForRequeue(job, now)
	return cloneJob(job), nil
}

// Stats reports queue depth and worker counts for /metrics and /readyz.
func (s *MemoryStore) Stats() (StoreStats, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var st StoreStats
	st.Workers = len(s.workers)
	st.GlobalQuota = s.globalQuota
	st.TotalJobs = len(s.jobs)
	for _, job := range s.jobs {
		switch {
		case job.Status == StatusQueued:
			st.QueueDepth++
		case job.Status.terminal():
			st.TerminalJobs++
		default:
			st.ActiveJobs++
		}
	}
	return st, nil
}

func contains(items []string, target string) bool {
	for _, item := range items {
		if item == target {
			return true
		}
	}
	return false
}

func remove(items []string, target string) []string {
	out := items[:0]
	for _, item := range items {
		if item != target {
			out = append(out, item)
		}
	}
	return out
}
