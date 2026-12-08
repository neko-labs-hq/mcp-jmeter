package distributed

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

const maxArtifactBytes int64 = 512 << 20

// Coordinator exposes the worker protocol. It has no dependency on MCP so it
// can be mounted beside the stdio server or run as a separate service.
type Coordinator struct {
	Store         Store
	Artifacts     ArtifactStore
	Authenticator Authenticator
	Now           func() time.Time
	// Metrics collects request/job counters for /metrics; optional.
	Metrics *Metrics
	// SubmitRateLimiter bounds POST /jobs frequency per authenticated
	// principal; nil disables rate limiting.
	SubmitRateLimiter *RateLimiter
	// Logger receives structured request/job events; nil uses log.Default via
	// the caller. Kept as an interface so tests can capture output.
	Logger func(event string, attrs ...any)
	// IdleTimeout bounds each blocking read/write on an HTTP connection.
	// Artifact uploads/downloads refresh it per chunk instead of imposing a
	// total-duration cap. <= 0 uses 60s.
	IdleTimeout time.Duration
}

func NewCoordinator(store Store) *Coordinator {
	if store == nil {
		store = NewMemoryStore(30 * time.Second)
	}
	return &Coordinator{Store: store, Now: time.Now, Metrics: NewMetrics()}
}

func (c *Coordinator) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c *Coordinator) log(event string, attrs ...any) {
	if c.Logger != nil {
		c.Logger(event, attrs...)
	}
}

// Handler returns the full middleware chain: request-id → auth → router.
func (c *Coordinator) Handler() http.Handler {
	return requestIDMiddleware(c.authMiddleware(http.HandlerFunc(c.serveHTTP)))
}

// requestIDMiddleware attaches a correlation ID: honors inbound
// X-Request-ID (sanitized), else generates one. Log lines and the response
// carry it so MCP submit → worker run traces join up.
func requestIDMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get("X-Request-ID")
		if id == "" || len(id) > 128 || strings.IndexFunc(id, func(c rune) bool {
			return !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' ||
				c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.')
		}) >= 0 {
			b := make([]byte, 8)
			_, _ = rand.Read(b)
			id = "req-" + hex.EncodeToString(b)
		}
		w.Header().Set("X-Request-ID", id)
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(sw, r.WithContext(withRequestID(r.Context(), id)))
		_ = start
	})
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

// Unwrap lets http.ResponseController reach the underlying server writer for
// read/write deadlines; without it SetDeadline silently reports unsupported.
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

type requestIDKey struct{}

func withRequestID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, requestIDKey{}, id)
}

// authMiddleware authenticates every request except public health endpoints.
// A nil Authenticator means development mode: all requests pass as admin.
func (c *Coordinator) authMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" || r.URL.Path == "/readyz" {
			next.ServeHTTP(w, r)
			return
		}
		if c.Authenticator == nil {
			next.ServeHTTP(w, r)
			return
		}
		p, err := c.Authenticator.Authenticate(r)
		if err != nil || p == nil {
			w.Header().Set("WWW-Authenticate", `Bearer realm="mcp-jmeter-coordinator"`)
			writeError(w, http.StatusUnauthorized, ErrUnauthorized)
			return
		}
		next.ServeHTTP(w, r.WithContext(withPrincipal(r.Context(), p)))
	})
}

func (c *Coordinator) idleTimeout() time.Duration {
	if c.IdleTimeout > 0 {
		return c.IdleTimeout
	}
	return 60 * time.Second
}

// setRequestDeadlines bounds non-streaming request bodies/responses so a slow
// client cannot pin a handler forever. Artifact transfers use the per-chunk
// variants below instead.
func (c *Coordinator) setRequestDeadlines(w http.ResponseWriter) {
	rc := http.NewResponseController(w)
	deadline := time.Now().Add(c.idleTimeout())
	_ = rc.SetReadDeadline(deadline)
	_ = rc.SetWriteDeadline(deadline)
}

func (c *Coordinator) artifactIdleReader(w http.ResponseWriter, r *http.Request) io.Reader {
	body := http.MaxBytesReader(w, r.Body, maxArtifactBytes+1)
	rc := http.NewResponseController(w)
	d := c.idleTimeout()
	touch := func() {
		deadline := time.Now().Add(d)
		_ = rc.SetReadDeadline(deadline)
		// The upload response is tiny, but a client that stops reading must
		// not pin the handler after the body has been consumed.
		_ = rc.SetWriteDeadline(deadline)
	}
	touch()
	return &deadlineReader{r: body, touch: touch}
}

func (c *Coordinator) artifactIdleWriter(w http.ResponseWriter) io.Writer {
	rc := http.NewResponseController(w)
	d := c.idleTimeout()
	touch := func() { _ = rc.SetWriteDeadline(time.Now().Add(d)) }
	touch()
	return &deadlineWriter{w: w, touch: touch}
}

type deadlineReader struct {
	r     io.Reader
	touch func()
}

func (d *deadlineReader) Read(p []byte) (int, error) {
	d.touch()
	n, err := d.r.Read(p)
	d.touch()
	return n, err
}

type deadlineWriter struct {
	w     io.Writer
	touch func()
}

func (d *deadlineWriter) Write(p []byte) (int, error) {
	d.touch()
	n, err := d.w.Write(p)
	d.touch()
	return n, err
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeError(w http.ResponseWriter, status int, err error) {
	writeJSON(w, status, ErrorResponse{OK: false, Error: err.Error()})
}

func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	const maxBody = 1 << 20
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	var extra struct{}
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return errors.New("request body must contain one JSON value")
		}
		return err
	}
	return nil
}

// require checks role authorization; on failure writes the error and returns
// false so handlers can early-return.
func require(w http.ResponseWriter, r *http.Request, allowed ...Role) bool {
	if !hasRole(principalOf(r.Context()), allowed...) {
		writeError(w, http.StatusForbidden, ErrForbidden)
		return false
	}
	return true
}

func (c *Coordinator) serveHTTP(w http.ResponseWriter, r *http.Request) {
	path := strings.Trim(r.URL.Path, "/")
	if path != "artifacts" && !strings.HasPrefix(path, "artifacts/") {
		c.setRequestDeadlines(w)
	}
	switch path {
	case "healthz":
		if r.Method != http.MethodGet {
			writeError(w, http.StatusMethodNotAllowed, errors.New("method not allowed"))
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		return
	case "readyz":
		if r.Method != http.MethodGet {
			writeError(w, http.StatusMethodNotAllowed, errors.New("method not allowed"))
			return
		}
		c.serveReadyz(w, r)
		return
	case "metrics":
		if r.Method != http.MethodGet {
			writeError(w, http.StatusMethodNotAllowed, errors.New("method not allowed"))
			return
		}
		if !require(w, r, RoleSubmitter, RoleAdmin) {
			return
		}
		c.serveMetrics(w, r)
		return
	}
	parts := strings.Split(path, "/")
	if path == "jobs" {
		if r.Method == http.MethodGet {
			if !require(w, r, RoleSubmitter) {
				return
			}
			limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
			jobs, err := c.Store.ListJobs(JobStatus(r.URL.Query().Get("status")), 0)
			if err != nil {
				writeError(w, http.StatusServiceUnavailable, err)
				return
			}
			p := principalOf(r.Context())
			if p != nil && p.Role != RoleAdmin {
				// Filter before applying limit: a submitter must see its own
				// newest jobs, not a prefix of the global queue.
				visible := jobs[:0]
				for _, job := range jobs {
					if job.Submitter == p.ID {
						visible = append(visible, job)
					}
				}
				jobs = visible
			}
			if limit > 0 && len(jobs) > limit {
				jobs = jobs[:limit]
			}
			writeJSON(w, http.StatusOK, map[string]any{"jobs": jobs})
			return
		}
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, errors.New("method not allowed"))
			return
		}
		if !require(w, r, RoleSubmitter) {
			return
		}
		if p := principalOf(r.Context()); c.SubmitRateLimiter != nil && p != nil &&
			!c.SubmitRateLimiter.Allow(p.ID) {
			writeMappedError(w, ErrRateLimited)
			return
		}
		var req SubmitJobRequest
		if err := decodeJSON(w, r, &req); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		p := principalOf(r.Context())
		if p != nil {
			req.Submitter = p.ID
			// Scope idempotency keys to the authenticated principal. Without
			// this, one tenant could occupy another tenant's key and turn a
			// legitimate retry into a 409.
			if req.IdempotencyKey != "" {
				req.IdempotencyKey = p.ID + "\x00" + req.IdempotencyKey
			}
		}
		if key := req.Spec.JMXArtifact.Key; key != "" {
			if _, err := canonicalArtifactKey(key); err != nil {
				writeError(w, http.StatusBadRequest, errors.New("invalid artifact key"))
				return
			}
			// Inputs are content-addressed: the digest in the key must have
			// the canonical inputs/<tenant>/<sha256>/<name> shape. A submitter
			// cannot point a job at an unverified legacy key.
			if strings.HasPrefix(key, "inputs/") {
				if _, ok := inputArtifactDigest(key); !ok {
					writeError(w, http.StatusBadRequest,
						errors.New("input artifact key must be content-addressed"))
					return
				}
			}
			// Check the same key the store will read, so a traversal key
			// cannot borrow another tenant's "inputs/" prefix.
			if !authorizeInputUpload(p, key) {
				writeError(w, http.StatusForbidden, ErrForbidden)
				return
			}
		}
		job, existed, err := c.Store.Submit(req, c.now())
		if err != nil {
			writeMappedError(w, err)
			return
		}
		c.Metrics.JobSubmitted()
		c.log("job.submitted", "job_id", job.ID)
		status := http.StatusAccepted
		if existed {
			status = http.StatusOK
		}
		writeJSON(w, status, job)
		return
	}
	if path == "workers" {
		switch r.Method {
		case http.MethodGet:
			if !require(w, r, RoleSubmitter) {
				return
			}
			workers, err := c.Store.ListWorkers()
			if err != nil {
				writeError(w, http.StatusServiceUnavailable, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"workers": workers})
		case http.MethodPost:
			if !require(w, r, RoleWorker) {
				return
			}
			var req RegisterWorkerRequest
			if err := decodeJSON(w, r, &req); err != nil {
				writeError(w, http.StatusBadRequest, err)
				return
			}
			p := principalOf(r.Context())
			if p != nil && p.Role == RoleWorker {
				// A worker may only register its own identity; an empty ID in
				// the request adopts the authenticated identity.
				if req.ID == "" {
					req.ID = p.ID
				} else if req.ID != p.ID {
					writeError(w, http.StatusForbidden, ErrForbidden)
					return
				}
			}
			worker, err := c.Store.RegisterWorker(req, c.now())
			if err != nil {
				writeError(w, http.StatusBadRequest, err)
				return
			}
			c.log("worker.registered", "worker_id", worker.ID)
			writeJSON(w, http.StatusCreated, worker)
		default:
			writeError(w, http.StatusMethodNotAllowed, errors.New("method not allowed"))
		}
		return
	}
	if parts[0] == "artifacts" {
		c.serveArtifact(w, r)
		return
	}
	if len(parts) < 2 {
		writeError(w, http.StatusNotFound, errors.New("not found"))
		return
	}
	resource, id := parts[0], parts[1]
	switch resource {
	case "jobs":
		c.serveJob(w, r, id, parts[2:])
	case "workers":
		c.serveWorker(w, r, id, parts[2:])
	default:
		writeError(w, http.StatusNotFound, errors.New("not found"))
	}
}

func (c *Coordinator) serveReadyz(w http.ResponseWriter, r *http.Request) {
	if c.Store == nil {
		writeError(w, http.StatusServiceUnavailable, errors.New("store not configured"))
		return
	}
	// A cheap probe proves the store is alive; artifact store probed only when
	// configured as an AdminArtifactStore (Delete support). If Stats errors,
	// treat the store as unready instead of reporting ready with bogus empty counts.
	stats, err := c.Store.Stats()
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, err)
		return
	}
	out := map[string]any{"ok": true, "store": stats}
	if admin, ok := c.Artifacts.(AdminArtifactStore); ok {
		if err := admin.Ping(r.Context()); err != nil {
			writeError(w, http.StatusServiceUnavailable,
				fmt.Errorf("artifact store: %w", err))
			return
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func (c *Coordinator) serveMetrics(w http.ResponseWriter, r *http.Request) {
	st, err := c.Store.Stats()
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, err)
		return
	}
	var b strings.Builder
	b.WriteString("# HELP mcpjmeter_jobs Queue/jobs by state.\n")
	b.WriteString("# TYPE mcpjmeter_jobs gauge\n")
	fmt.Fprintf(&b, "mcpjmeter_jobs{state=\"queued\"} %d\n", st.QueueDepth)
	fmt.Fprintf(&b, "mcpjmeter_jobs{state=\"active\"} %d\n", st.ActiveJobs)
	fmt.Fprintf(&b, "mcpjmeter_jobs{state=\"terminal\"} %d\n", st.TerminalJobs)
	fmt.Fprintf(&b, "mcpjmeter_jobs{state=\"total\"} %d\n", st.TotalJobs)
	b.WriteString("# TYPE mcpjmeter_global_quota gauge\n")
	fmt.Fprintf(&b, "mcpjmeter_global_quota %d\n", st.GlobalQuota)
	available := -1
	if st.GlobalQuota > 0 {
		available = st.GlobalQuota - st.ActiveJobs
		if available < 0 {
			available = 0
		}
	}
	fmt.Fprintf(&b, "mcpjmeter_global_quota_available %d\n", available)
	b.WriteString("# TYPE mcpjmeter_workers gauge\n")
	fmt.Fprintf(&b, "mcpjmeter_workers %d\n", st.Workers)
	if c.Metrics != nil {
		c.Metrics.writePrometheus(&b)
	}
	w.Header().Set("Content-Type", "text/plain; version=0.0.4")
	_, _ = w.Write([]byte(b.String()))
}

// authorizeArtifact enforces per-job/per-tenant capabilities on artifact
// keys. Keys are not global capabilities: a submitter only sees its own input
// namespace and the outputs of jobs it submitted; a worker only reads the
// input referenced by a job it currently owns and writes outputs under that
// job's prefix.
func (c *Coordinator) authorizeArtifact(r *http.Request, key string, write bool) bool {
	p := principalOf(r.Context())
	if p == nil || p.Role == RoleAdmin {
		return true
	}
	jobID, hasJobID := jobIDFromArtifactKey(key)
	switch p.Role {
	case RoleSubmitter:
		if write {
			return isInputKeyFor(key, p.ID)
		}
		if isInputKeyFor(key, p.ID) {
			return true
		}
		if hasJobID {
			job, err := c.Store.GetJob(jobID)
			return err == nil && job.Submitter == p.ID
		}
		return false
	case RoleWorker:
		if hasJobID {
			job, err := c.Store.GetJob(jobID)
			if err != nil || job.WorkerID != p.ID || job.Status.terminal() {
				return false
			}
			// Outputs are scoped to the execution generation this worker was
			// assigned. Without this check a stale worker could overwrite an
			// earlier run's artifacts, or invent run-999.
			keyJobID, generation, ok := generationFromArtifactKey(key)
			return ok && keyJobID == jobID && generation == job.Generation
		}
		if write {
			return false
		}
		return c.workerOwnsInput(p.ID, key)
	default:
		return false
	}
}

// workerOwnsInput reports whether key is the JMX artifact of a job currently
// assigned to workerID. It reads the worker's short ActiveJobIDs list instead
// of scanning the global job table.
func (c *Coordinator) workerOwnsInput(workerID, key string) bool {
	// Fail-closed: if the worker list cannot be read, ownership cannot be proven, so deny access.
	workers, err := c.Store.ListWorkers()
	if err != nil {
		return false
	}
	for _, worker := range workers {
		if worker.ID != workerID {
			continue
		}
		for _, jobID := range worker.ActiveJobIDs {
			job, err := c.Store.GetJob(jobID)
			if err == nil && job.WorkerID == workerID && job.Spec.JMXArtifact.Key == key {
				return true
			}
		}
		return false
	}
	return false
}

func (c *Coordinator) serveArtifact(w http.ResponseWriter, r *http.Request) {
	if c.Artifacts == nil {
		writeError(w, http.StatusServiceUnavailable, errors.New("artifact store is not configured"))
		return
	}
	if !require(w, r, RoleSubmitter, RoleWorker) {
		return
	}
	escaped := strings.TrimPrefix(r.URL.EscapedPath(), "/artifacts/")
	if escaped == "" || escaped == r.URL.EscapedPath() {
		writeError(w, http.StatusBadRequest, errors.New("artifact key is required"))
		return
	}
	key, err := url.PathUnescape(escaped)
	if err != nil {
		writeError(w, http.StatusBadRequest, errors.New("invalid artifact key"))
		return
	}
	// Validate before authorization: cleaning "jobs/a/../b" later would let a
	// worker pass the job check for "a" and write under "b".
	key, err = canonicalArtifactKey(key)
	if err != nil {
		writeError(w, http.StatusBadRequest, errors.New("invalid artifact key"))
		return
	}
	// Inputs must be canonical content-addressed keys. Validate before
	// authorization so a malformed key cannot become an authorization bypass.
	inputSHA := ""
	if strings.HasPrefix(key, "inputs/") {
		sha, ok := inputArtifactDigest(key)
		if !ok {
			writeError(w, http.StatusBadRequest,
				errors.New("input artifact key must be content-addressed"))
			return
		}
		inputSHA = sha
	}
	switch r.Method {
	case http.MethodPut:
		if !c.authorizeArtifact(r, key, true) {
			writeError(w, http.StatusForbidden, ErrForbidden)
			return
		}
		body := c.artifactIdleReader(w, r)
		ref, err := c.putArtifact(r.Context(), key, inputSHA, body)
		if err != nil {
			writeMappedError(w, err)
			return
		}
		c.Metrics.ArtifactUploaded(ref.Size)
		writeJSON(w, http.StatusCreated, ref)
	case http.MethodGet:
		if !c.authorizeArtifact(r, key, false) {
			writeError(w, http.StatusForbidden, ErrForbidden)
			return
		}
		body, ref, err := c.Artifacts.Open(r.Context(), key)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				writeMappedError(w, ErrNotFound)
			} else {
				writeMappedError(w, err)
			}
			return
		}
		if inputSHA != "" && ref.SHA256 != "" && !strings.EqualFold(ref.SHA256, inputSHA) {
			body.Close()
			writeMappedError(w, fmt.Errorf("%w: %s", ErrArtifactDigestMismatch, key))
			return
		}
		defer body.Close()
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("X-Artifact-Key", ref.Key)
		w.Header().Set("X-Artifact-Name", ref.Name)
		w.Header().Set("X-Artifact-SHA256", ref.SHA256)
		w.Header().Set("Content-Length", strconv.FormatInt(ref.Size, 10))
		_, _ = io.Copy(c.artifactIdleWriter(w), body)
	case http.MethodDelete:
		admin, ok := c.Artifacts.(AdminArtifactStore)
		if !ok {
			writeError(w, http.StatusNotImplemented,
				errors.New("artifact delete not supported by backend"))
			return
		}
		if !require(w, r, RoleSubmitter) {
			return
		}
		if !c.authorizeArtifact(r, key, false) {
			writeError(w, http.StatusForbidden, ErrForbidden)
			return
		}
		if err := admin.Delete(r.Context(), key); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				writeMappedError(w, ErrNotFound)
			} else {
				writeMappedError(w, err)
			}
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	default:
		writeError(w, http.StatusMethodNotAllowed, errors.New("method not allowed"))
	}
}

// putArtifact streams directly into the backend unless the key is
// content-addressed. In that case it spools and hashes first, so bytes that
// do not match the advertised digest never become visible under the key.
func (c *Coordinator) putArtifact(ctx context.Context, key, expectedSHA string, body io.Reader) (ArtifactRef, error) {
	if expectedSHA == "" {
		return c.Artifacts.Put(ctx, key, body)
	}
	tmp, err := os.CreateTemp("", ".upload-*")
	if err != nil {
		return ArtifactRef{}, err
	}
	defer os.Remove(tmp.Name())
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, h),
		io.LimitReader(contextReader{ctx: ctx, r: body}, maxArtifactBytes+1))
	if err != nil {
		tmp.Close()
		return ArtifactRef{}, err
	}
	if n > maxArtifactBytes {
		tmp.Close()
		return ArtifactRef{}, fmt.Errorf("%w: %d bytes", ErrArtifactTooLarge, maxArtifactBytes)
	}
	sum := hex.EncodeToString(h.Sum(nil))
	if !strings.EqualFold(sum, expectedSHA) {
		tmp.Close()
		return ArtifactRef{}, fmt.Errorf("%w: got %s, want %s",
			ErrArtifactDigestMismatch, sum, expectedSHA)
	}
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		tmp.Close()
		return ArtifactRef{}, err
	}
	ref, err := c.Artifacts.Put(ctx, key, tmp)
	tmp.Close()
	return ref, err
}

func (c *Coordinator) serveJob(w http.ResponseWriter, r *http.Request, id string, suffix []string) {
	if len(suffix) == 0 && r.Method == http.MethodGet {
		if !require(w, r, RoleSubmitter) {
			return
		}
		job, err := c.Store.GetJob(id)
		if err != nil {
			writeMappedError(w, err)
			return
		}
		if !authorizeJob(principalOf(r.Context()), job) {
			writeError(w, http.StatusForbidden, ErrForbidden)
			return
		}
		writeJSON(w, http.StatusOK, job)
		return
	}
	if len(suffix) != 1 {
		writeError(w, http.StatusNotFound, errors.New("not found"))
		return
	}
	switch suffix[0] {
	case "cancel":
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, errors.New("method not allowed"))
			return
		}
		if !require(w, r, RoleSubmitter) {
			return
		}
		current, err := c.Store.GetJob(id)
		if err != nil {
			writeMappedError(w, err)
			return
		}
		if !authorizeJob(principalOf(r.Context()), current) {
			writeError(w, http.StatusForbidden, ErrForbidden)
			return
		}
		job, err := c.Store.CancelJob(id, c.now())
		if err != nil {
			writeMappedError(w, err)
			return
		}
		c.log("job.cancel_requested", "job_id", job.ID, "status", string(job.Status))
		writeJSON(w, http.StatusOK, job)
	case "complete":
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, errors.New("method not allowed"))
			return
		}
		if !require(w, r, RoleWorker) {
			return
		}
		var req CompleteJobRequest
		if err := decodeJSON(w, r, &req); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		p := principalOf(r.Context())
		if p != nil && p.Role == RoleWorker && req.WorkerID != p.ID {
			writeError(w, http.StatusForbidden, ErrForbidden)
			return
		}
		if p != nil && p.Role == RoleWorker {
			current, err := c.Store.GetJob(id)
			if err != nil {
				writeMappedError(w, err)
				return
			}
			if current.WorkerID != p.ID {
				writeError(w, http.StatusForbidden, ErrForbidden)
				return
			}
			// Reject a completion from an earlier claim before inspecting its
			// artifact refs. The store repeats this check atomically.
			if req.Attempt != current.Attempt || req.LeaseToken == "" ||
				req.LeaseToken != current.LeaseToken {
				writeMappedError(w, ErrConflict)
				return
			}
			for _, ref := range req.Artifacts {
				if _, err := canonicalArtifactKey(ref.Key); err != nil {
					writeError(w, http.StatusBadRequest, errors.New("invalid artifact key"))
					return
				}
				keyJobID, generation, ok := generationFromArtifactKey(ref.Key)
				if !ok || keyJobID != id || generation != current.Generation {
					writeError(w, http.StatusForbidden, ErrForbidden)
					return
				}
			}
		}
		job, err := c.Store.Complete(id, req, c.now())
		if err != nil {
			writeMappedError(w, err)
			return
		}
		c.Metrics.JobCompleted(string(job.Status))
		c.log("job.completed", "job_id", job.ID, "status", string(job.Status),
			"worker_id", job.WorkerID)
		writeJSON(w, http.StatusOK, job)
	case "requeue":
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, errors.New("method not allowed"))
			return
		}
		if !require(w, r, RoleSubmitter) {
			return
		}
		current, err := c.Store.GetJob(id)
		if err != nil {
			writeMappedError(w, err)
			return
		}
		if !authorizeJob(principalOf(r.Context()), current) {
			writeError(w, http.StatusForbidden, ErrForbidden)
			return
		}
		job, err := c.Store.RequeueJob(id, c.now())
		if err != nil {
			writeMappedError(w, err)
			return
		}
		c.log("job.requeued", "job_id", job.ID)
		writeJSON(w, http.StatusOK, job)
	case "artifacts":
		if r.Method != http.MethodGet {
			writeError(w, http.StatusMethodNotAllowed, errors.New("method not allowed"))
			return
		}
		if !require(w, r, RoleSubmitter) {
			return
		}
		job, err := c.Store.GetJob(id)
		if err != nil {
			writeMappedError(w, err)
			return
		}
		if !authorizeJob(principalOf(r.Context()), job) {
			writeError(w, http.StatusForbidden, ErrForbidden)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"jobId": id, "artifacts": job.Artifacts})
	default:
		writeError(w, http.StatusNotFound, errors.New("not found"))
	}
}

func (c *Coordinator) serveWorker(w http.ResponseWriter, r *http.Request, id string, suffix []string) {
	if len(suffix) != 1 {
		writeError(w, http.StatusNotFound, errors.New("not found"))
		return
	}
	if !canActAsWorker(principalOf(r.Context()), id) {
		writeError(w, http.StatusForbidden, ErrForbidden)
		return
	}
	switch suffix[0] {
	case "heartbeat":
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, errors.New("method not allowed"))
			return
		}
		var req HeartbeatRequest
		if err := decodeJSON(w, r, &req); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		worker, err := c.Store.Heartbeat(id, req, c.now())
		if err != nil {
			writeMappedError(w, err)
			return
		}
		c.Metrics.Heartbeat()
		writeJSON(w, http.StatusOK, worker)
	case "claim":
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, errors.New("method not allowed"))
			return
		}
		job, err := c.Store.ClaimNext(id, c.now())
		if err != nil {
			writeMappedError(w, err)
			return
		}
		if job != nil {
			c.Metrics.JobClaimed()
			c.log("job.claimed", "job_id", job.ID, "worker_id", id,
				"attempt", job.Attempt, "generation", job.Generation)
		}
		response := ClaimJobResponse{Job: job}
		if job != nil {
			response.LeaseToken = job.LeaseToken
		}
		writeJSON(w, http.StatusOK, response)
	default:
		writeError(w, http.StatusNotFound, errors.New("not found"))
	}
}

func writeMappedError(w http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	var maxBytesErr *http.MaxBytesError
	switch {
	case errors.Is(err, ErrNotFound):
		status = http.StatusNotFound
	case errors.Is(err, ErrArtifactDigestMismatch):
		status = http.StatusBadRequest
	case errors.Is(err, ErrArtifactTooLarge), errors.As(err, &maxBytesErr):
		status = http.StatusRequestEntityTooLarge
	case errors.Is(err, ErrConflict), errors.Is(err, ErrWorkerBusy),
		errors.Is(err, ErrArtifactImmutable):
		status = http.StatusConflict
	case errors.Is(err, ErrGlobalQuota), errors.Is(err, ErrSubmitterQuota),
		errors.Is(err, ErrRateLimited):
		status = http.StatusTooManyRequests
	case errors.Is(err, ErrInvalidState):
		status = http.StatusConflict
	case errors.Is(err, ErrForbidden):
		status = http.StatusForbidden
	case errors.Is(err, ErrUnauthorized):
		status = http.StatusUnauthorized
	default:
		if strings.Contains(err.Error(), "required") || strings.Contains(err.Error(), "must be") {
			status = http.StatusBadRequest
		}
	}
	writeError(w, status, err)
}
