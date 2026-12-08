package distributed

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

func testInputKey(principal, name, body string) string {
	sum := sha256.Sum256([]byte(body))
	return InputArtifactKey(principal, name, hex.EncodeToString(sum[:]))
}

type deadlineRecorder struct {
	httptest.ResponseRecorder
	readDeadline  time.Time
	writeDeadline time.Time
}

func (d *deadlineRecorder) SetReadDeadline(t time.Time) error {
	d.readDeadline = t
	return nil
}

func (d *deadlineRecorder) SetWriteDeadline(t time.Time) error {
	d.writeDeadline = t
	return nil
}

func TestRequestDeadlinesReachUnderlyingWriter(t *testing.T) {
	rec := &deadlineRecorder{}
	c := NewCoordinator(nil)
	c.IdleTimeout = time.Second
	c.setRequestDeadlines(&statusWriter{ResponseWriter: rec, status: http.StatusOK})
	if rec.readDeadline.IsZero() || rec.writeDeadline.IsZero() {
		t.Fatalf("deadlines not propagated: read=%v write=%v",
			rec.readDeadline, rec.writeDeadline)
	}
}

func TestCoordinatorArtifactHTTPRoundTrip(t *testing.T) {
	store, err := NewFileArtifactStore(t.TempDir(), 1024)
	if err != nil {
		t.Fatal(err)
	}
	c := NewCoordinator(NewMemoryStore(time.Second))
	c.Artifacts = store
	h := c.Handler()
	key := testInputKey("anonymous", "plan.jmx", "<test/>")
	artifactPath := "/artifacts/" + url.PathEscape(key)
	r := httptest.NewRequest(http.MethodPut, artifactPath, bytes.NewBufferString("<test/>"))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusCreated {
		t.Fatalf("put status=%d body=%s", w.Code, w.Body.String())
	}
	r = httptest.NewRequest(http.MethodGet, artifactPath, nil)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusOK || w.Body.String() != "<test/>" || w.Header().Get("X-Artifact-SHA256") == "" {
		t.Fatalf("get status=%d body=%q headers=%v", w.Code, w.Body.String(), w.Header())
	}
	// A key whose digest does not match the bytes must never be committed.
	badKey := InputArtifactKey("anonymous", "plan.jmx", strings.Repeat("f", 64))
	r = httptest.NewRequest(http.MethodPut, "/artifacts/"+url.PathEscape(badKey),
		bytes.NewBufferString("<test/>"))
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("digest mismatch status=%d body=%s", w.Code, w.Body.String())
	}
	if _, _, err := store.Open(r.Context(), badKey); !os.IsNotExist(err) {
		t.Fatalf("mismatched object was committed: %v", err)
	}
}

func postJSON(t *testing.T, h http.Handler, path string, in any, out any) *httptest.ResponseRecorder {
	t.Helper()
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(b))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if out != nil && w.Code < 300 {
		if err := json.NewDecoder(w.Body).Decode(out); err != nil {
			t.Fatal(err)
		}
	}
	return w
}

func TestHTTPArtifactStoreHonorsCancelledContext(t *testing.T) {
	store, err := NewFileArtifactStore(t.TempDir(), 1024)
	if err != nil {
		t.Fatal(err)
	}
	key := testInputKey("anonymous", "plan.jmx", "<test/>")
	if _, err := store.Put(context.Background(), key, strings.NewReader("<test/>")); err != nil {
		t.Fatal(err)
	}
	c := NewCoordinator(nil)
	c.Artifacts = store
	srv := httptest.NewServer(c.Handler())
	defer srv.Close()

	artifacts := &HTTPArtifactStore{
		Client:  &Client{BaseURL: srv.URL},
		Timeout: time.Minute,
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := artifacts.Open(ctx, key); !errors.Is(err, context.Canceled) {
		t.Fatalf("Open with cancelled context: %v", err)
	}
	if _, err := artifacts.Put(ctx, "jobs/j1/run-1/out.jtl",
		strings.NewReader("x")); !errors.Is(err, context.Canceled) {
		t.Fatalf("Put with cancelled context: %v", err)
	}
}

func TestCoordinatorJobWorkerLifecycle(t *testing.T) {
	now := time.Date(2026, time.January, 2, 3, 4, 5, 0, time.UTC)
	store := NewMemoryStore(time.Minute)
	c := NewCoordinator(store)
	c.Now = func() time.Time { return now }
	h := c.Handler()

	var worker Worker
	w := postJSON(t, h, "/workers", RegisterWorkerRequest{ID: "w1", Capabilities: WorkerCapabilities{Slots: 1}}, &worker)
	if w.Code != http.StatusCreated || worker.ID != "w1" {
		t.Fatalf("register: code=%d worker=%+v", w.Code, worker)
	}

	spec := JobSpec{JMXArtifact: ArtifactRef{Name: "plan.jmx",
		Key: testInputKey("anonymous", "plan.jmx", "<plan/>")}, TimeoutSec: 10}
	var job Job
	w = postJSON(t, h, "/jobs", SubmitJobRequest{Spec: spec, IdempotencyKey: "k1"}, &job)
	if w.Code != http.StatusAccepted || job.Status != StatusQueued {
		t.Fatalf("submit: code=%d job=%+v", w.Code, job)
	}
	var duplicate Job
	w = postJSON(t, h, "/jobs", SubmitJobRequest{Spec: spec, IdempotencyKey: "k1"}, &duplicate)
	if w.Code != http.StatusOK || duplicate.ID != job.ID {
		t.Fatalf("idempotency: code=%d duplicate=%+v", w.Code, duplicate)
	}
	w = postJSON(t, h, "/jobs", SubmitJobRequest{
		Spec: JobSpec{JMXArtifact: ArtifactRef{Name: "other.jmx",
			Key: testInputKey("anonymous", "other.jmx", "<other/>")}},
		IdempotencyKey: "k1",
	}, nil)
	if w.Code != http.StatusConflict {
		t.Fatalf("idempotency conflict: code=%d body=%s", w.Code, w.Body.String())
	}

	var claimed ClaimJobResponse
	w = postJSON(t, h, "/workers/w1/claim", map[string]any{}, &claimed)
	if w.Code != http.StatusOK || claimed.Job == nil || claimed.Job.Status != StatusAssigned {
		t.Fatalf("claim: code=%d response=%+v", w.Code, claimed)
	}
	if claimed.LeaseToken == "" {
		t.Fatal("claim missing lease token")
	}
	claim := JobClaim{JobID: job.ID, Attempt: claimed.Job.Attempt,
		LeaseToken: claimed.LeaseToken}
	var hb Worker
	w = postJSON(t, h, "/workers/w1/heartbeat", HeartbeatRequest{Claims: []JobClaim{claim}}, &hb)
	if w.Code != http.StatusOK || len(hb.ActiveJobIDs) != 1 || hb.ActiveJobIDs[0] != job.ID {
		t.Fatalf("heartbeat: code=%d worker=%+v", w.Code, hb)
	}
	var completed Job
	w = postJSON(t, h, "/jobs/"+job.ID+"/complete", CompleteJobRequest{
		WorkerID: "w1", Attempt: claimed.Job.Attempt, LeaseToken: claimed.LeaseToken,
		Status: StatusSucceeded,
		Artifacts: []ArtifactRef{{Name: "run.jtl",
			Key: "jobs/" + job.ID + "/run-1/run.jtl", Size: 42}},
	}, &completed)
	if w.Code != http.StatusOK || completed.Status != StatusSucceeded || len(completed.Artifacts) != 1 {
		t.Fatalf("complete: code=%d job=%+v", w.Code, completed)
	}
	// A heartbeat captured before completion may arrive after it; this must be
	// harmless so a worker does not exit because of a stale in-flight request.
	w = postJSON(t, h, "/workers/w1/heartbeat", HeartbeatRequest{Claims: []JobClaim{claim}}, &hb)
	if w.Code != http.StatusOK {
		t.Fatalf("stale heartbeat after completion: code=%d body=%s", w.Code, w.Body.String())
	}
}

func TestCoordinatorGlobalQuotaReturns429(t *testing.T) {
	store := NewMemoryStore(time.Minute)
	store.SetGlobalQuota(1)
	c := NewCoordinator(store)
	h := c.Handler()
	now := time.Now()
	for _, id := range []string{"w1", "w2"} {
		if w := postJSON(t, h, "/workers", RegisterWorkerRequest{ID: id}, nil); w.Code != http.StatusCreated {
			t.Fatalf("register %s: code=%d body=%s", id, w.Code, w.Body.String())
		}
	}
	job, _, err := store.Submit(SubmitJobRequest{Spec: JobSpec{JMXArtifact: ArtifactRef{Key: "quota-a"}}}, now)
	if err != nil {
		t.Fatal(err)
	}
	if w := postJSON(t, h, "/workers/w1/claim", map[string]any{}, nil); w.Code != http.StatusOK {
		t.Fatalf("first claim: code=%d body=%s", w.Code, w.Body.String())
	}
	if _, _, err := store.Submit(SubmitJobRequest{Spec: JobSpec{JMXArtifact: ArtifactRef{Key: "quota-b"}}}, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if w := postJSON(t, h, "/workers/w2/claim", map[string]any{}, nil); w.Code != http.StatusTooManyRequests {
		t.Fatalf("quota claim: code=%d body=%s", w.Code, w.Body.String())
	}
	_ = job
}

func TestCoordinatorCancelAndExpiry(t *testing.T) {
	now := time.Date(2026, time.January, 2, 3, 4, 5, 0, time.UTC)
	store := NewMemoryStore(time.Second)
	c := NewCoordinator(store)
	c.Now = func() time.Time { return now }
	h := c.Handler()

	var worker Worker
	postJSON(t, h, "/workers", RegisterWorkerRequest{ID: "w1"}, &worker)
	var job Job
	postJSON(t, h, "/jobs", SubmitJobRequest{Spec: JobSpec{JMXArtifact: ArtifactRef{Key: "x"}}}, &job)
	var cancelled Job
	w := postJSON(t, h, "/jobs/"+job.ID+"/cancel", map[string]any{}, &cancelled)
	if w.Code != http.StatusOK || cancelled.Status != StatusCancelled {
		t.Fatalf("cancel queued: code=%d job=%+v", w.Code, cancelled)
	}

	var job2 Job
	postJSON(t, h, "/jobs", SubmitJobRequest{Spec: JobSpec{JMXArtifact: ArtifactRef{Key: "y"}}}, &job2)
	var claimed ClaimJobResponse
	postJSON(t, h, "/workers/w1/claim", map[string]any{}, &claimed)
	if claimed.Job == nil {
		t.Fatal("expected second job to be claimed")
	}
	if got, _ := store.ExpireLeases(now.Add(2 * time.Second)); got != 1 {
		t.Fatalf("expired=%d, want 1", got)
	}
	got, err := store.GetJob(job2.ID)
	if err != nil || got.Status != StatusQueued || got.WorkerID != "" {
		t.Fatalf("requeued job=%+v err=%v", got, err)
	}
}

func TestCoordinatorRejectsUnknownFieldsAndMissingArtifact(t *testing.T) {
	c := NewCoordinator(nil)
	h := c.Handler()
	w := postJSON(t, h, "/jobs", map[string]any{"spec": map[string]any{"jmxArtifact": map[string]any{"key": "x"}}, "extra": true}, nil)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("unknown field status=%d body=%s", w.Code, w.Body.String())
	}
	w = postJSON(t, h, "/jobs", SubmitJobRequest{Spec: JobSpec{}}, nil)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("missing artifact status=%d body=%s", w.Code, w.Body.String())
	}
}

func TestBearerAuthProtectsRoutesButNotHealth(t *testing.T) {
	base := NewCoordinator(nil)
	base.Authenticator = TokenAuthenticator{Token: "secret"}
	h := base.Handler()
	r := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("health status=%d", w.Code)
	}
	r = httptest.NewRequest(http.MethodPost, "/workers", bytes.NewReader([]byte(`{}`)))
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status=%d", w.Code)
	}
	r.Header.Set("Authorization", "Bearer secret")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusCreated {
		t.Fatalf("authenticated status=%d body=%s", w.Code, w.Body.String())
	}
}

func TestWorkerSlotsAllowMultipleClaimsWithoutDuplicateJobs(t *testing.T) {
	store := NewMemoryStore(time.Minute)
	now := time.Now()
	worker, err := store.RegisterWorker(RegisterWorkerRequest{
		ID: "w-slots", Capabilities: WorkerCapabilities{Slots: 2},
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	if worker.Capabilities.Slots != 2 {
		t.Fatalf("slots=%d, want 2", worker.Capabilities.Slots)
	}
	for _, key := range []string{"a", "b", "c"} {
		if _, _, err := store.Submit(SubmitJobRequest{Spec: JobSpec{
			JMXArtifact: ArtifactRef{Key: key},
		}}, now); err != nil {
			t.Fatal(err)
		}
	}
	first, err := store.ClaimNext("w-slots", now)
	if err != nil || first == nil {
		t.Fatalf("first claim: job=%+v err=%v", first, err)
	}
	second, err := store.ClaimNext("w-slots", now)
	if err != nil || second == nil || second.ID == first.ID {
		t.Fatalf("second claim: job=%+v err=%v", second, err)
	}
	if _, err := store.ClaimNext("w-slots", now); !errors.Is(err, ErrWorkerBusy) {
		t.Fatalf("third claim error=%v, want worker busy", err)
	}
}

func TestLeaseExpiryDeadLettersAfterMaxAttempts(t *testing.T) {
	store := NewMemoryStore(time.Second)
	now := time.Now()
	if _, err := store.RegisterWorker(RegisterWorkerRequest{ID: "w"}, now); err != nil {
		t.Fatal(err)
	}
	job, _, err := store.Submit(SubmitJobRequest{Spec: JobSpec{JMXArtifact: ArtifactRef{Key: "x"}}, MaxAttempts: 1}, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.ClaimNext("w", now); err != nil {
		t.Fatal(err)
	}
	if got, _ := store.ExpireLeases(now.Add(2 * time.Second)); got != 1 {
		t.Fatalf("expired=%d", got)
	}
	final, err := store.GetJob(job.ID)
	if err != nil || final.Status != StatusExpired || final.Attempt != 1 {
		t.Fatalf("dead letter job=%+v err=%v", final, err)
	}
}
