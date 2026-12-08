package distributed

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func specWithKey(key string) SubmitJobRequest {
	return SubmitJobRequest{Spec: JobSpec{JMXArtifact: ArtifactRef{Key: key}}}
}

func testSubmitterQuota(t *testing.T, store Store) {
	t.Helper()
	now := time.Now()
	setQuota := func(n int) {
		switch s := store.(type) {
		case *MemoryStore:
			s.SetSubmitterQuota(n)
		case *SQLiteStore:
			s.SetSubmitterQuota(n)
		default:
			t.Fatalf("store type %T has no submitter quota", store)
		}
	}
	setQuota(1)

	first := specWithKey("s1-a")
	first.Submitter = "s1"
	if _, _, err := store.Submit(first, now); err != nil {
		t.Fatalf("first submit: %v", err)
	}
	second := specWithKey("s1-b")
	second.Submitter = "s1"
	if _, _, err := store.Submit(second, now.Add(time.Second)); !errors.Is(err, ErrSubmitterQuota) {
		t.Fatalf("second submit err=%v, want ErrSubmitterQuota", err)
	}
	other := specWithKey("s2-a")
	other.Submitter = "s2"
	if _, _, err := store.Submit(other, now.Add(2*time.Second)); err != nil {
		t.Fatalf("other submitter: %v", err)
	}
	// Terminal jobs release the submitter's quota.
	list, _ := store.ListJobs(StatusQueued, 0)
	if len(list) != 2 {
		t.Fatalf("queued=%d, want 2", len(list))
	}
	var s1Job *Job
	for _, j := range list {
		if j.Submitter == "s1" {
			s1Job = j
		}
	}
	if s1Job == nil {
		t.Fatal("s1 job missing submitter")
	}
	if _, err := store.CancelJob(s1Job.ID, now.Add(3*time.Second)); err != nil {
		t.Fatal(err)
	}
	third := specWithKey("s1-c")
	third.Submitter = "s1"
	if _, _, err := store.Submit(third, now.Add(4*time.Second)); err != nil {
		t.Fatalf("submit after terminal release: %v", err)
	}
	// Anonymous submissions are not tracked per-submitter.
	for _, key := range []string{"anon-1", "anon-2"} {
		if _, _, err := store.Submit(specWithKey(key), now); err != nil {
			t.Fatalf("anonymous submit %s: %v", key, err)
		}
	}
}

func TestSubmitterQuotaMemoryStore(t *testing.T) {
	testSubmitterQuota(t, NewMemoryStore(time.Minute))
}

func TestSubmitterQuotaSQLiteStore(t *testing.T) {
	store, err := OpenSQLiteStore(":memory:", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	testSubmitterQuota(t, store)
}

func TestSubmitRateLimitReturns429(t *testing.T) {
	c := NewCoordinator(NewMemoryStore(time.Minute))
	c.Authenticator = NoAuth{}
	c.SubmitRateLimiter = NewRateLimiter(2)
	c.SubmitRateLimiter.now = func() time.Time {
		return time.Date(2026, time.January, 2, 0, 0, 0, 0, time.UTC)
	}
	h := c.Handler()
	post := func() *httptest.ResponseRecorder {
		b, _ := json.Marshal(specWithKey("k"))
		r := httptest.NewRequest(http.MethodPost, "/jobs", bytes.NewReader(b))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	for i, want := range []int{http.StatusAccepted, http.StatusAccepted, http.StatusTooManyRequests} {
		if w := post(); w.Code != want {
			t.Fatalf("submit %d: code=%d body=%s, want %d", i, w.Code, w.Body.String(), want)
		}
	}
}

func TestListJobsAndRequeueHTTP(t *testing.T) {
	now := time.Date(2026, time.January, 2, 3, 4, 5, 0, time.UTC)
	store := NewMemoryStore(time.Second)
	c := NewCoordinator(store)
	c.Now = func() time.Time { return now }
	h := c.Handler()

	postJSON(t, h, "/workers", RegisterWorkerRequest{ID: "w1"}, nil)
	var job Job
	postJSON(t, h, "/jobs", SubmitJobRequest{
		Spec:        JobSpec{JMXArtifact: ArtifactRef{Key: "x"}},
		MaxAttempts: 1,
	}, &job)
	var claimed ClaimJobResponse
	postJSON(t, h, "/workers/w1/claim", map[string]any{}, &claimed)
	if got, _ := store.ExpireLeases(now.Add(5 * time.Second)); got != 1 {
		t.Fatalf("expired=%d, want 1", got)
	}

	// Dead-letter listing: only expired jobs show up.
	r := httptest.NewRequest(http.MethodGet, "/jobs?status=expired", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("list status=%d body=%s", w.Code, w.Body.String())
	}
	var listed struct {
		Jobs []Job `json:"jobs"`
	}
	if err := json.NewDecoder(w.Body).Decode(&listed); err != nil {
		t.Fatal(err)
	}
	if len(listed.Jobs) != 1 || listed.Jobs[0].ID != job.ID {
		t.Fatalf("expired list=%+v", listed.Jobs)
	}
	r = httptest.NewRequest(http.MethodGet, "/jobs?status=queued", nil)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if err := json.NewDecoder(w.Body).Decode(&listed); err != nil {
		t.Fatal(err)
	}
	if len(listed.Jobs) != 0 {
		t.Fatalf("queued list should be empty, got %+v", listed.Jobs)
	}

	// Requeue the dead-letter job; it must be claimable again.
	var requeued Job
	w = postJSON(t, h, "/jobs/"+job.ID+"/requeue", map[string]any{}, &requeued)
	if w.Code != http.StatusOK || requeued.Status != StatusQueued ||
		requeued.Attempt != 0 || requeued.WorkerID != "" {
		t.Fatalf("requeue: code=%d job=%+v", w.Code, requeued)
	}
	postJSON(t, h, "/workers/w1/claim", map[string]any{}, &claimed)
	if claimed.Job == nil || claimed.Job.ID != job.ID {
		t.Fatalf("requeued job not claimable: %+v", claimed.Job)
	}
	// Requeue on a non-terminal job is a conflict.
	w = postJSON(t, h, "/jobs/"+job.ID+"/requeue", map[string]any{}, nil)
	if w.Code != http.StatusConflict {
		t.Fatalf("requeue active job: code=%d, want 409", w.Code)
	}
}

func TestWorkerStatsPrometheus(t *testing.T) {
	stats := &WorkerStats{}
	stats.JobsClaimed.Add(3)
	stats.JobsSucceeded.Add(2)
	stats.JobsFailed.Add(1)
	stats.ActiveJobs.Add(1)
	stats.Heartbeats.Add(10)
	stats.HeartbeatErrs.Add(1)
	var b strings.Builder
	stats.WritePrometheus(&b)
	out := b.String()
	for _, want := range []string{
		`mcpjmeter_worker_jobs{result="claimed"} 3`,
		`mcpjmeter_worker_jobs{result="succeeded"} 2`,
		`mcpjmeter_worker_jobs{result="failed"} 1`,
		"mcpjmeter_worker_active_jobs 1",
		`mcpjmeter_worker_heartbeats{result="ok"} 10`,
		`mcpjmeter_worker_heartbeats{result="error"} 1`,
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("metrics output missing %q:\n%s", want, out)
		}
	}
}

func TestRequeueJobStoreSemantics(t *testing.T) {
	store, err := OpenSQLiteStore(":memory:", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	now := time.Now()
	job, _, err := store.Submit(specWithKey("x"), now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.RequeueJob(job.ID, now); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("requeue queued job err=%v, want invalid state", err)
	}
	if _, err := store.RequeueJob("missing", now); !errors.Is(err, ErrNotFound) {
		t.Fatalf("requeue missing err=%v, want not found", err)
	}
}
