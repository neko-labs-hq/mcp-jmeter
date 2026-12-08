package distributed

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func authzSetup(t *testing.T) (http.Handler, *MemoryStore) {
	t.Helper()
	credPath := writeCredsFile(t,
		credentialEntry{ID: "sub-a", Role: RoleSubmitter, Secret: "a"},
		credentialEntry{ID: "sub-b", Role: RoleSubmitter, Secret: "b"},
		credentialEntry{ID: "worker-1", Role: RoleWorker, Secret: "w"},
	)
	store := NewMemoryStore(time.Minute)
	c := NewCoordinator(store)
	c.Authenticator = &FileAuthenticator{Path: credPath}
	artifacts, err := NewFileArtifactStore(t.TempDir(), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	c.Artifacts = artifacts
	return c.Handler(), store
}

func artifactRequest(t *testing.T, h http.Handler, method, key, cred string, body string) *httptest.ResponseRecorder {
	t.Helper()
	var r *http.Request
	if body != "" {
		r = httptest.NewRequest(method, "/artifacts/"+url.PathEscape(key), bytes.NewBufferString(body))
	} else {
		r = httptest.NewRequest(method, "/artifacts/"+url.PathEscape(key), nil)
	}
	if cred != "" {
		r.Header.Set("Authorization", "Bearer "+cred)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestSubmitterJobAndArtifactIsolation(t *testing.T) {
	h, _ := authzSetup(t)
	keyA := testInputKey("sub-a", "plan.jmx", "<a/>")
	keyB := testInputKey("sub-b", "plan.jmx", "<b/>")

	if w := artifactRequest(t, h, http.MethodPut, keyA, "sub-a:a", "<a/>"); w.Code != http.StatusCreated {
		t.Fatalf("sub-a upload: code=%d body=%s", w.Code, w.Body.String())
	}
	if w := artifactRequest(t, h, http.MethodPut, keyB, "sub-b:b", "<b/>"); w.Code != http.StatusCreated {
		t.Fatalf("sub-b upload: code=%d body=%s", w.Code, w.Body.String())
	}
	// Different bytes belong under a different content-addressed key; trying
	// to reuse this key is rejected before it can overwrite the JMX a job may
	// already reference.
	if w := artifactRequest(t, h, http.MethodPut, keyA, "sub-a:a", "<tampered/>"); w.Code != http.StatusBadRequest {
		t.Fatalf("content-addressed overwrite: code=%d body=%s", w.Code, w.Body.String())
	}
	// Cross-tenant reads and writes are forbidden.
	if w := artifactRequest(t, h, http.MethodGet, keyA, "sub-b:b", ""); w.Code != http.StatusForbidden {
		t.Fatalf("sub-b read sub-a input: code=%d", w.Code)
	}
	if w := artifactRequest(t, h, http.MethodPut, keyA, "sub-b:b", "<evil/>"); w.Code != http.StatusForbidden {
		t.Fatalf("sub-b overwrite sub-a input: code=%d", w.Code)
	}
	// A job may only reference the caller's own input namespace.
	if w := authReq(t, h, http.MethodPost, "/jobs", "sub-b:b",
		SubmitJobRequest{Spec: JobSpec{JMXArtifact: ArtifactRef{Key: keyA}}}); w.Code != http.StatusForbidden {
		t.Fatalf("sub-b submit sub-a key: code=%d body=%s", w.Code, w.Body.String())
	}

	var job Job
	w := authReq(t, h, http.MethodPost, "/jobs", "sub-a:a",
		SubmitJobRequest{Spec: JobSpec{JMXArtifact: ArtifactRef{Key: keyA}}})
	if w.Code != http.StatusAccepted {
		t.Fatalf("sub-a submit: code=%d body=%s", w.Code, w.Body.String())
	}
	json.NewDecoder(w.Body).Decode(&job)

	// sub-b cannot inspect, cancel, requeue, or list sub-a's job.
	if w := authReq(t, h, http.MethodGet, "/jobs/"+job.ID, "sub-b:b", nil); w.Code != http.StatusForbidden {
		t.Fatalf("sub-b get sub-a job: code=%d", w.Code)
	}
	if w := authReq(t, h, http.MethodPost, "/jobs/"+job.ID+"/cancel", "sub-b:b", map[string]any{}); w.Code != http.StatusForbidden {
		t.Fatalf("sub-b cancel sub-a job: code=%d", w.Code)
	}
	if w := authReq(t, h, http.MethodPost, "/jobs/"+job.ID+"/requeue", "sub-b:b", map[string]any{}); w.Code != http.StatusForbidden {
		t.Fatalf("sub-b requeue sub-a job: code=%d", w.Code)
	}
	if w := authReq(t, h, http.MethodGet, "/jobs/"+job.ID+"/artifacts", "sub-b:b", nil); w.Code != http.StatusForbidden {
		t.Fatalf("sub-b list sub-a artifacts: code=%d", w.Code)
	}
	if w := authReq(t, h, http.MethodGet, "/jobs", "sub-b:b", nil); w.Code != http.StatusOK {
		t.Fatalf("sub-b list: code=%d", w.Code)
	} else {
		var listed struct {
			Jobs []Job `json:"jobs"`
		}
		json.NewDecoder(w.Body).Decode(&listed)
		for _, listedJob := range listed.Jobs {
			if listedJob.ID == job.ID {
				t.Fatalf("sub-b list leaked sub-a job %s", job.ID)
			}
		}
	}
	if w := authReq(t, h, http.MethodGet, "/jobs/"+job.ID, "sub-a:a", nil); w.Code != http.StatusOK {
		t.Fatalf("sub-a get own job: code=%d body=%s", w.Code, w.Body.String())
	}
}

func TestIdempotencyKeysAreTenantScoped(t *testing.T) {
	h, _ := authzSetup(t)
	keyA := testInputKey("sub-a", "plan.jmx", "<plan/>")
	keyB := testInputKey("sub-b", "plan.jmx", "<plan/>")
	for key, cred := range map[string]string{keyA: "sub-a:a", keyB: "sub-b:b"} {
		if w := artifactRequest(t, h, http.MethodPut, key, cred, "<plan/>"); w.Code != http.StatusCreated {
			t.Fatalf("upload %s: code=%d", key, w.Code)
		}
	}
	submit := func(cred, key string) (int, Job) {
		w := authReq(t, h, http.MethodPost, "/jobs", cred, SubmitJobRequest{
			Spec:           JobSpec{JMXArtifact: ArtifactRef{Key: key}},
			IdempotencyKey: "shared-retry-key",
		})
		var job Job
		if w.Code == http.StatusAccepted || w.Code == http.StatusOK {
			_ = json.NewDecoder(w.Body).Decode(&job)
		}
		return w.Code, job
	}
	codeA, jobA := submit("sub-a:a", keyA)
	codeB, jobB := submit("sub-b:b", keyB)
	if codeA != http.StatusAccepted || codeB != http.StatusAccepted {
		t.Fatalf("cross-tenant idempotency collision: a=%d b=%d", codeA, codeB)
	}
	if jobA.ID == "" || jobB.ID == "" || jobA.ID == jobB.ID {
		t.Fatalf("jobs not isolated: a=%q b=%q", jobA.ID, jobB.ID)
	}
	if code, replay := submit("sub-a:a", keyA); code != http.StatusOK || replay.ID != jobA.ID {
		t.Fatalf("same-tenant retry: code=%d id=%q want=%q", code, replay.ID, jobA.ID)
	}
}

func TestStaleWorkerCannotWritePreviousAttempt(t *testing.T) {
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
	json.NewDecoder(w.Body).Decode(&job)
	if w := authReq(t, h, http.MethodPost, "/workers/worker-1/claim", "worker-1:w", map[string]any{}); w.Code != http.StatusOK {
		t.Fatalf("claim: code=%d body=%s", w.Code, w.Body.String())
	}
	// Reclaim after the lease expires: the job is now attempt 2.
	if expired, _ := store.ExpireLeases(time.Now().Add(2 * time.Minute)); expired != 1 {
		t.Fatalf("expired=%d, want 1", expired)
	}
	if w := authReq(t, h, http.MethodPost, "/workers/worker-1/claim", "worker-1:w", map[string]any{}); w.Code != http.StatusOK {
		t.Fatalf("reclaim: code=%d body=%s", w.Code, w.Body.String())
	}
	current, err := store.GetJob(job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if current.Attempt != 2 {
		t.Fatalf("attempt=%d, want 2", current.Attempt)
	}
	if current.Generation != 2 {
		t.Fatalf("generation=%d, want 2", current.Generation)
	}
	if w := artifactRequest(t, h, http.MethodPut,
		"jobs/"+job.ID+"/run-1/run.jtl", "worker-1:w", "stale"); w.Code != http.StatusForbidden {
		t.Fatalf("stale generation write: code=%d body=%s", w.Code, w.Body.String())
	}
	if w := artifactRequest(t, h, http.MethodPut,
		"jobs/"+job.ID+"/run-2/run.jtl", "worker-1:w", "fresh"); w.Code != http.StatusCreated {
		t.Fatalf("current generation write: code=%d body=%s", w.Code, w.Body.String())
	}
}

func TestSubmitRejectsNonContentAddressedInputKey(t *testing.T) {
	h, _ := authzSetup(t)
	for _, key := range []string{
		"inputs/" + InputNamespace("sub-a") + "/plan.jmx",
		"inputs/" + InputNamespace("sub-a") + "/not-a-sha/plan.jmx",
		"inputs/" + InputNamespace("sub-a") + "/" + strings.Repeat("a", 63) + "/plan.jmx",
	} {
		if w := authReq(t, h, http.MethodPost, "/jobs", "sub-a:a",
			SubmitJobRequest{Spec: JobSpec{JMXArtifact: ArtifactRef{Key: key}}}); w.Code != http.StatusBadRequest {
			t.Fatalf("submit %q: code=%d body=%s", key, w.Code, w.Body.String())
		}
	}
}

func TestArtifactTraversalRejectedBeforeAuthorization(t *testing.T) {
	h, _ := authzSetup(t)
	sha := strings.Repeat("a", 64)
	// Lexically this starts in sub-a's input namespace, but cleaning it would
	// land in sub-b's namespace. It must be rejected, not authorized.
	traversal := "inputs/" + InputNamespace("sub-a") + "/" + sha +
		"/../../" + InputNamespace("sub-b") + "/" + sha + "/plan.jmx"
	if w := artifactRequest(t, h, http.MethodPut, traversal, "sub-a:a", "<evil/>"); w.Code != http.StatusBadRequest {
		t.Fatalf("traversal upload: code=%d body=%s", w.Code, w.Body.String())
	}
	if w := authReq(t, h, http.MethodPost, "/jobs", "sub-a:a",
		SubmitJobRequest{Spec: JobSpec{JMXArtifact: ArtifactRef{Key: traversal}}}); w.Code != http.StatusBadRequest {
		t.Fatalf("traversal submit: code=%d body=%s", w.Code, w.Body.String())
	}
}

func TestWorkerArtifactCapabilitiesFollowAssignedJob(t *testing.T) {
	h, _ := authzSetup(t)
	keyA := testInputKey("sub-a", "plan.jmx", "<a/>")
	keyB := testInputKey("sub-b", "plan.jmx", "<b/>")
	if w := artifactRequest(t, h, http.MethodPut, keyA, "sub-a:a", "<a/>"); w.Code != http.StatusCreated {
		t.Fatalf("upload a: code=%d", w.Code)
	}
	if w := artifactRequest(t, h, http.MethodPut, keyB, "sub-b:b", "<b/>"); w.Code != http.StatusCreated {
		t.Fatalf("upload b: code=%d", w.Code)
	}
	if w := authReq(t, h, http.MethodPost, "/workers", "worker-1:w",
		RegisterWorkerRequest{Capabilities: WorkerCapabilities{Slots: 1}}); w.Code != http.StatusCreated {
		t.Fatalf("register worker: code=%d body=%s", w.Code, w.Body.String())
	}
	var job Job
	w := authReq(t, h, http.MethodPost, "/jobs", "sub-a:a",
		SubmitJobRequest{Spec: JobSpec{JMXArtifact: ArtifactRef{Key: keyA}}})
	if w.Code != http.StatusAccepted {
		t.Fatalf("submit: code=%d body=%s", w.Code, w.Body.String())
	}
	json.NewDecoder(w.Body).Decode(&job)
	// Before the claim, the worker has no capability for either input.
	if w := artifactRequest(t, h, http.MethodGet, keyA, "worker-1:w", ""); w.Code != http.StatusForbidden {
		t.Fatalf("unassigned input read: code=%d", w.Code)
	}
	var claim ClaimJobResponse
	w = authReq(t, h, http.MethodPost, "/workers/worker-1/claim", "worker-1:w", map[string]any{})
	if w.Code != http.StatusOK {
		t.Fatalf("claim: code=%d body=%s", w.Code, w.Body.String())
	}
	if err := json.NewDecoder(w.Body).Decode(&claim); err != nil {
		t.Fatal(err)
	}
	if claim.Job == nil || claim.LeaseToken == "" {
		t.Fatalf("claim missing job/token: %+v", claim)
	}
	// After claiming job A the worker may read A's input, but not B's.
	if w := artifactRequest(t, h, http.MethodGet, keyA, "worker-1:w", ""); w.Code != http.StatusOK {
		t.Fatalf("assigned input read: code=%d body=%s", w.Code, w.Body.String())
	}
	if w := artifactRequest(t, h, http.MethodGet, keyB, "worker-1:w", ""); w.Code != http.StatusForbidden {
		t.Fatalf("foreign input read: code=%d", w.Code)
	}
	// Outputs are limited to the assigned job's prefix and current generation.
	ownKey := "jobs/" + job.ID + "/run-1/run.jtl"
	if w := artifactRequest(t, h, http.MethodPut, ownKey, "worker-1:w", "jtl"); w.Code != http.StatusCreated {
		t.Fatalf("own output upload: code=%d body=%s", w.Code, w.Body.String())
	}
	for _, key := range []string{
		"jobs/" + job.ID + "/run-2/run.jtl",
		"jobs/" + job.ID + "/run-999/run.jtl",
		"jobs/" + job.ID + "/run.jtl",
		"jobs/job-other/run-1/run.jtl",
	} {
		if w := artifactRequest(t, h, http.MethodPut, key, "worker-1:w", "jtl"); w.Code != http.StatusForbidden {
			t.Fatalf("foreign/generation output upload %q: code=%d body=%s",
				key, w.Code, w.Body.String())
		}
	}
	// Complete must also reject metadata that points outside this generation.
	if w := authReq(t, h, http.MethodPost, "/jobs/"+job.ID+"/complete", "worker-1:w",
		CompleteJobRequest{WorkerID: "worker-1", Attempt: claim.Job.Attempt,
			LeaseToken: claim.LeaseToken, Status: StatusSucceeded,
			Artifacts: []ArtifactRef{{Key: "jobs/" + job.ID + "/run-2/run.jtl"}}}); w.Code != http.StatusForbidden {
		t.Fatalf("complete wrong generation: code=%d body=%s", w.Code, w.Body.String())
	}
	if w := authReq(t, h, http.MethodPost, "/jobs/"+job.ID+"/complete", "worker-1:w",
		CompleteJobRequest{WorkerID: "worker-1", Attempt: claim.Job.Attempt,
			LeaseToken: claim.LeaseToken, Status: StatusSucceeded,
			Artifacts: []ArtifactRef{{Key: ownKey}}}); w.Code != http.StatusOK {
		t.Fatalf("complete: code=%d body=%s", w.Code, w.Body.String())
	}
	// A completed job is terminal: the worker cannot keep writing its prefix.
	if w := artifactRequest(t, h, http.MethodPut, ownKey, "worker-1:w", "late"); w.Code != http.StatusForbidden {
		t.Fatalf("post-complete output upload: code=%d body=%s", w.Code, w.Body.String())
	}
	// A submitted job output is visible to its submitter, not another tenant.
	if w := artifactRequest(t, h, http.MethodGet, ownKey, "sub-a:a", ""); w.Code != http.StatusOK {
		t.Fatalf("owner read output: code=%d", w.Code)
	}
	if w := artifactRequest(t, h, http.MethodGet, ownKey, "sub-b:b", ""); w.Code != http.StatusForbidden {
		t.Fatalf("foreign output read: code=%d", w.Code)
	}
}
