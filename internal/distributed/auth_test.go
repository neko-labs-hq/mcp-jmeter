package distributed

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeCredsFile(t *testing.T, entries ...credentialEntry) string {
	t.Helper()
	doc := map[string]any{"principals": entries}
	data, _ := json.Marshal(doc)
	path := filepath.Join(t.TempDir(), "credentials.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func authReq(t *testing.T, h http.Handler, method, path, cred string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var r *http.Request
	if body != nil {
		b, _ := json.Marshal(body)
		r = httptest.NewRequest(method, path, bytes.NewReader(b))
		r.Header.Set("Content-Type", "application/json")
	} else {
		r = httptest.NewRequest(method, path, nil)
	}
	if cred != "" {
		r.Header.Set("Authorization", "Bearer "+cred)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestFileAuthenticatorRolesAndIsolation(t *testing.T) {
	credPath := writeCredsFile(t,
		credentialEntry{ID: "w1", Role: RoleWorker, Secret: "s1"},
		credentialEntry{ID: "w2", Role: RoleWorker, Secret: "s2"},
		credentialEntry{ID: "mcp", Role: RoleSubmitter, Secret: "sub"},
	)
	c := NewCoordinator(nil)
	c.Authenticator = &FileAuthenticator{Path: credPath}
	h := c.Handler()

	// No credential → 401 on protected routes.
	if w := authReq(t, h, http.MethodGet, "/jobs/x", "", nil); w.Code != http.StatusUnauthorized {
		t.Fatalf("no cred status=%d", w.Code)
	}
	// Malformed credential (missing id:secret) → 401.
	if w := authReq(t, h, http.MethodGet, "/jobs/x", "nocolon", nil); w.Code != http.StatusUnauthorized {
		t.Fatalf("malformed cred status=%d", w.Code)
	}
	// Wrong secret → 401.
	if w := authReq(t, h, http.MethodPost, "/workers", "w1:wrong", RegisterWorkerRequest{}); w.Code != http.StatusUnauthorized {
		t.Fatalf("wrong secret status=%d", w.Code)
	}
	// Worker registers itself.
	if w := authReq(t, h, http.MethodPost, "/workers", "w1:s1",
		RegisterWorkerRequest{Capabilities: WorkerCapabilities{Slots: 1}}); w.Code != http.StatusCreated {
		t.Fatalf("w1 register status=%d body=%s", w.Code, w.Body.String())
	}
	// Worker cannot register another identity.
	if w := authReq(t, h, http.MethodPost, "/workers", "w1:s1",
		RegisterWorkerRequest{ID: "w2"}); w.Code != http.StatusForbidden {
		t.Fatalf("w1 register as w2 status=%d", w.Code)
	}
	// Worker cannot submit jobs.
	if w := authReq(t, h, http.MethodPost, "/jobs", "w1:s1",
		SubmitJobRequest{Spec: JobSpec{JMXArtifact: ArtifactRef{Key: "x"}}}); w.Code != http.StatusForbidden {
		t.Fatalf("worker submit status=%d", w.Code)
	}
	// Submitter submits a job.
	var job Job
	w := authReq(t, h, http.MethodPost, "/jobs", "mcp:sub",
		SubmitJobRequest{Spec: JobSpec{JMXArtifact: ArtifactRef{Key: InputArtifactKey("mcp", "plan.jmx", strings.Repeat("a", 64))}}})
	if w.Code != http.StatusAccepted {
		t.Fatalf("submit status=%d body=%s", w.Code, w.Body.String())
	}
	json.NewDecoder(w.Body).Decode(&job)
	// w2 cannot claim as w1's identity — wrong-worker claim is rejected.
	if w := authReq(t, h, http.MethodPost, "/workers/w1/claim", "w2:s2", map[string]any{}); w.Code != http.StatusForbidden {
		t.Fatalf("w2 claim as w1 status=%d", w.Code)
	}
	// w1 claims, then w2 cannot complete it.
	var claim ClaimJobResponse
	w = authReq(t, h, http.MethodPost, "/workers/w1/claim", "w1:s1", map[string]any{})
	if w.Code != http.StatusOK {
		t.Fatalf("w1 claim status=%d body=%s", w.Code, w.Body.String())
	}
	if err := json.NewDecoder(w.Body).Decode(&claim); err != nil {
		t.Fatal(err)
	}
	if claim.Job == nil || claim.LeaseToken == "" {
		t.Fatalf("claim missing job/token: %+v", claim)
	}
	if w := authReq(t, h, http.MethodPost, "/jobs/"+job.ID+"/complete", "w2:s2",
		CompleteJobRequest{WorkerID: "w2", Status: StatusSucceeded}); w.Code == http.StatusOK {
		t.Fatalf("w2 completed w1's job: %s", w.Body.String())
	}
	// w1 heartbeats + completes its own job.
	if w := authReq(t, h, http.MethodPost, "/workers/w1/heartbeat", "w1:s1",
		HeartbeatRequest{Claims: []JobClaim{{
			JobID: job.ID, Attempt: claim.Job.Attempt, LeaseToken: claim.LeaseToken,
		}}}); w.Code != http.StatusOK {
		t.Fatalf("w1 heartbeat status=%d body=%s", w.Code, w.Body.String())
	}
	if w := authReq(t, h, http.MethodPost, "/jobs/"+job.ID+"/complete", "w1:s1",
		CompleteJobRequest{WorkerID: "w1", Attempt: claim.Job.Attempt,
			LeaseToken: claim.LeaseToken, Status: StatusSucceeded}); w.Code != http.StatusOK {
		t.Fatalf("w1 complete status=%d body=%s", w.Code, w.Body.String())
	}
	// Submitter can read job state; worker cannot.
	if w := authReq(t, h, http.MethodGet, "/jobs/"+job.ID, "w1:s1", nil); w.Code != http.StatusForbidden {
		t.Fatalf("worker get job status=%d", w.Code)
	}
	if w := authReq(t, h, http.MethodGet, "/jobs/"+job.ID, "mcp:sub", nil); w.Code != http.StatusOK {
		t.Fatalf("submitter get job status=%d", w.Code)
	}
	// healthz stays public.
	if w := authReq(t, h, http.MethodGet, "/healthz", "", nil); w.Code != http.StatusOK {
		t.Fatalf("healthz status=%d", w.Code)
	}
}

func TestFileAuthenticatorWildcardWorkerPool(t *testing.T) {
	credPath := writeCredsFile(t,
		credentialEntry{ID: "worker-*", Role: RoleWorker, Secret: "pool-secret"},
		credentialEntry{ID: "mcp", Role: RoleSubmitter, Secret: "submit-secret"},
	)
	a := &FileAuthenticator{Path: credPath}
	for _, id := range []string{"worker-a", "worker-b-7f9c"} {
		r := httptest.NewRequest(http.MethodGet, "/healthz", nil)
		r.Header.Set("Authorization", "Bearer "+id+":pool-secret")
		p, err := a.Authenticate(r)
		if err != nil || p == nil || p.ID != id || p.Role != RoleWorker {
			t.Fatalf("wildcard auth id=%s principal=%+v err=%v", id, p, err)
		}
	}
	r := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	r.Header.Set("Authorization", "Bearer worker-a:wrong")
	if _, err := a.Authenticate(r); err == nil {
		t.Fatal("wildcard accepted wrong secret")
	}
}

// Docker-style dynamic replicas: every container presents its own
// worker-<hostname> ID under one pool credential. Membership is
// authenticated, but each principal still only operates on its own routes.
func TestWorkerPoolPerIDIsolation(t *testing.T) {
	credPath := writeCredsFile(t,
		credentialEntry{ID: "worker-*", Role: RoleWorker, Secret: "pool"},
		credentialEntry{ID: "mcp", Role: RoleSubmitter, Secret: "sub"},
	)
	c := NewCoordinator(NewMemoryStore(time.Minute))
	c.Authenticator = &FileAuthenticator{Path: credPath}
	h := c.Handler()

	w := authReq(t, h, http.MethodPost, "/workers", "worker-mcp-jmeter-worker-1:pool",
		RegisterWorkerRequest{Capabilities: WorkerCapabilities{Slots: 1}})
	if w.Code != http.StatusCreated {
		t.Fatalf("pool register status=%d body=%s", w.Code, w.Body.String())
	}
	var w1 Worker
	if err := json.NewDecoder(w.Body).Decode(&w1); err != nil {
		t.Fatal(err)
	}
	if w1.ID != "worker-mcp-jmeter-worker-1" {
		t.Fatalf("adopted id=%q", w1.ID)
	}
	// A different pool member cannot touch w1's routes.
	if w := authReq(t, h, http.MethodPost, "/workers/worker-mcp-jmeter-worker-1/heartbeat",
		"worker-mcp-jmeter-worker-2:pool", HeartbeatRequest{}); w.Code != http.StatusForbidden {
		t.Fatalf("foreign worker heartbeat status=%d, want 403", w.Code)
	}
	if w := authReq(t, h, http.MethodPost, "/workers/worker-mcp-jmeter-worker-2/heartbeat",
		"worker-mcp-jmeter-worker-2:pool", HeartbeatRequest{}); w.Code != http.StatusNotFound {
		t.Fatalf("own-but-unregistered heartbeat status=%d, want 404", w.Code)
	}
}

func TestFileAuthenticatorRevocation(t *testing.T) {
	dir := t.TempDir()
	credPath := filepath.Join(dir, "credentials.json")
	seq := 0
	write := func(entries ...credentialEntry) {
		doc := map[string]any{"principals": entries}
		data, _ := json.Marshal(doc)
		if err := os.WriteFile(credPath, data, 0o600); err != nil {
			t.Fatal(err)
		}
		// mtime-based reload — avoid identical mtimes across consecutive writes.
		seq++
		future := time.Now().Add(time.Duration(seq) * time.Hour)
		os.Chtimes(credPath, future, future)
	}
	write(credentialEntry{ID: "w1", Role: RoleWorker, Secret: "s1"})

	c := NewCoordinator(nil)
	c.Authenticator = &FileAuthenticator{Path: credPath}
	h := c.Handler()

	if w := authReq(t, h, http.MethodPost, "/workers", "w1:s1",
		RegisterWorkerRequest{}); w.Code != http.StatusCreated {
		t.Fatalf("register status=%d body=%s", w.Code, w.Body.String())
	}
	// Revoke w1 → subsequent calls rejected.
	write() // empty principals
	if w := authReq(t, h, http.MethodPost, "/workers/w1/claim", "w1:s1", map[string]any{}); w.Code != http.StatusUnauthorized {
		t.Fatalf("revoked worker status=%d", w.Code)
	}
	// Rotate secret → old secret dead, new works.
	write(credentialEntry{ID: "w1", Role: RoleWorker, Secret: "s1-rotated"})
	if w := authReq(t, h, http.MethodPost, "/workers/w1/claim", "w1:s1", map[string]any{}); w.Code != http.StatusUnauthorized {
		t.Fatalf("old secret after rotation status=%d", w.Code)
	}
	if w := authReq(t, h, http.MethodPost, "/workers/w1/claim", "w1:s1-rotated", map[string]any{}); w.Code != http.StatusOK {
		t.Fatalf("rotated secret status=%d body=%s", w.Code, w.Body.String())
	}
}

func TestFileAuthenticatorReloadsSameMtimeAndRejectsInvalidConfig(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "credentials.json")
	write := func(entries any) time.Time {
		data, err := json.Marshal(entries)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		stamp := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		if err := os.Chtimes(path, stamp, stamp); err != nil {
			t.Fatal(err)
		}
		return stamp
	}
	stamp := write(map[string]any{"principals": []credentialEntry{{ID: "w1", Role: RoleWorker, Secret: "one"}}})
	a := &FileAuthenticator{Path: path}
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	req.Header.Set("Authorization", "Bearer w1:one")
	if _, err := a.Authenticate(req); err != nil {
		t.Fatal(err)
	}
	write(map[string]any{"principals": []credentialEntry{{ID: "w1", Role: RoleWorker, Secret: "two"}}})
	_ = os.Chtimes(path, stamp, stamp)
	req.Header.Set("Authorization", "Bearer w1:two")
	if _, err := a.Authenticate(req); err != nil {
		t.Fatalf("same-mtime rotation was not observed: %v", err)
	}
	write(map[string]any{"principals": []credentialEntry{{ID: "w1", Role: "unknown", Secret: "two"}}})
	if _, err := a.Authenticate(req); err == nil {
		t.Fatal("invalid role was accepted")
	}
}

func TestTokenAuthenticatorLegacyAdmin(t *testing.T) {
	c := NewCoordinator(nil)
	c.Authenticator = TokenAuthenticator{Token: "shared-tok"}
	h := c.Handler()
	// Legacy token = admin: can submit AND act as any worker.
	if w := authReq(t, h, http.MethodPost, "/jobs", "shared-tok",
		SubmitJobRequest{Spec: JobSpec{JMXArtifact: ArtifactRef{Key: "x"}}}); w.Code != http.StatusAccepted {
		t.Fatalf("admin submit status=%d", w.Code)
	}
	if w := authReq(t, h, http.MethodPost, "/workers", "shared-tok",
		RegisterWorkerRequest{ID: "any"}); w.Code != http.StatusCreated {
		t.Fatalf("admin register status=%d body=%s", w.Code, w.Body.String())
	}
}
