package distributed

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Client is a small HTTP client for the coordinator protocol. Token auth is
// sent as a Bearer credential when configured.
type Client struct {
	BaseURL    string
	HTTPClient *http.Client
	Token      string
	// Timeout bounds each coordinator RPC (default 30s). Artifact transfers
	// use their own per-transfer timeout in HTTPArtifactStore instead.
	Timeout time.Duration
	// Principal overrides the identity used to build tenant-scoped artifact
	// keys. It is only needed for mTLS, where the token carries no ID.
	Principal string
}

// PrincipalID returns the identity this client authenticates as. Per-worker
// bearer credentials are "<id>:<secret>"; the legacy shared token is treated
// as the coordinator's "shared" admin principal.
func (c *Client) PrincipalID() string {
	if c == nil {
		return "anonymous"
	}
	if c.Principal != "" {
		return c.Principal
	}
	if id, _, ok := strings.Cut(c.Token, ":"); ok && id != "" {
		return id
	}
	if c.Token != "" {
		return "shared"
	}
	return "anonymous"
}

// HTTPError is a non-2xx coordinator response carrying the status code so
// callers can distinguish conflicts (409, drop job) from transport failures
// (retry with backoff) and auth errors (401/403, fix credentials).
type HTTPError struct {
	Status  int
	Message string
}

func (e *HTTPError) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("coordinator HTTP %d: %s", e.Status, e.Message)
	}
	return fmt.Sprintf("coordinator HTTP %d", e.Status)
}

// HTTPStatus extracts the status code of a coordinator HTTP error, or 0 for
// transport-level failures.
func HTTPStatus(err error) int {
	var he *HTTPError
	if errors.As(err, &he) {
		return he.Status
	}
	return 0
}

// IsConflict reports whether err is a 409 response — the job moved on without
// this worker (lease reclaimed, cancelled, or completed elsewhere).
func IsConflict(err error) bool { return HTTPStatus(err) == http.StatusConflict }

// IsAuthError reports whether err is a 401/403 — credential problem, not
// transient. Retrying will not help.
func IsAuthError(err error) bool {
	s := HTTPStatus(err)
	return s == http.StatusUnauthorized || s == http.StatusForbidden
}

// HTTPArtifactStore adapts the coordinator artifact endpoints to the worker
// ArtifactStore contract. It keeps downloads streaming and verifies checksums
// in JMeterExecutor before writing into its isolated workspace.
// Timeout bounds each individual transfer (default 5m); the JMeter run itself
// is bounded separately by JobSpec.TimeoutSec.
type HTTPArtifactStore struct {
	Client  *Client
	Timeout time.Duration
}

func (s *HTTPArtifactStore) opCtx(parent context.Context) (context.Context, context.CancelFunc) {
	to := s.Timeout
	if to <= 0 {
		to = 5 * time.Minute
	}
	if parent == nil {
		parent = context.Background()
	}
	return context.WithTimeout(parent, to)
}

func (s *HTTPArtifactStore) Put(ctx context.Context, key string, r io.Reader) (ArtifactRef, error) {
	if s == nil || s.Client == nil {
		return ArtifactRef{}, fmt.Errorf("artifact client is required")
	}
	opCtx, cancel := s.opCtx(ctx)
	defer cancel()
	return s.Client.PutArtifact(opCtx, key, r)
}

func (s *HTTPArtifactStore) Open(ctx context.Context, key string) (io.ReadCloser, ArtifactRef, error) {
	if s == nil || s.Client == nil {
		return nil, ArtifactRef{}, fmt.Errorf("artifact client is required")
	}
	opCtx, cancel := s.opCtx(ctx)
	body, ref, err := s.Client.OpenArtifact(opCtx, key)
	if err != nil {
		cancel()
		return nil, ref, err
	}
	return &cancelOnClose{ReadCloser: body, cancel: cancel}, ref, nil
}

// cancelOnClose releases the per-transfer deadline when the body is closed so
// a long stream does not outlive its budget.
type cancelOnClose struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (c *cancelOnClose) Close() error {
	err := c.ReadCloser.Close()
	c.cancel()
	return err
}

func (c *Client) endpoint(path string) (string, error) {
	base := strings.TrimRight(c.BaseURL, "/")
	if base == "" {
		return "", fmt.Errorf("coordinator base URL is required")
	}
	if _, err := url.ParseRequestURI(base); err != nil {
		return "", fmt.Errorf("invalid coordinator base URL: %w", err)
	}
	return base + "/" + strings.TrimLeft(path, "/"), nil
}

// rpcContext gives every non-streaming coordinator call a total deadline.
// Without one, a stuck claim can pin a worker loop indefinitely; callers with
// a tighter deadline keep theirs because WithTimeout picks the earlier one.
func (c *Client) rpcContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	timeout := c.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	return context.WithTimeout(ctx, timeout)
}

func (c *Client) do(ctx context.Context, method, path string, input, output any) error {
	endpoint, err := c.endpoint(path)
	if err != nil {
		return err
	}
	ctx, cancel := c.rpcContext(ctx)
	defer cancel()
	var body io.Reader
	if input != nil {
		payload, err := json.Marshal(input)
		if err != nil {
			return err
		}
		body = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return err
	}
	if input != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	hc := c.HTTPClient
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return decodeHTTPError(resp)
	}
	if output == nil {
		return nil
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(output); err != nil {
		return fmt.Errorf("decode coordinator response: %w", err)
	}
	return nil
}

func (c *Client) Register(ctx context.Context, req RegisterWorkerRequest) (*Worker, error) {
	var out Worker
	if err := c.do(ctx, http.MethodPost, "/workers", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) Submit(ctx context.Context, req SubmitJobRequest) (*Job, bool, error) {
	var out Job
	endpoint, err := c.endpoint("/jobs")
	if err != nil {
		return nil, false, err
	}
	ctx, cancel := c.rpcContext(ctx)
	defer cancel()
	payload, err := json.Marshal(req)
	if err != nil {
		return nil, false, err
	}
	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, false, err
	}
	hreq.Header.Set("Content-Type", "application/json")
	if c.Token != "" {
		hreq.Header.Set("Authorization", "Bearer "+c.Token)
	}
	hc := c.HTTPClient
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(hreq)
	if err != nil {
		return nil, false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, false, decodeHTTPError(resp)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out); err != nil {
		return nil, false, fmt.Errorf("decode coordinator response: %w", err)
	}
	return &out, resp.StatusCode == http.StatusOK, nil
}

func (c *Client) Claim(ctx context.Context, workerID string) (*Job, error) {
	var out ClaimJobResponse
	path := "/workers/" + url.PathEscape(workerID) + "/claim"
	if err := c.do(ctx, http.MethodPost, path, map[string]any{}, &out); err != nil {
		return nil, err
	}
	if out.Job != nil {
		out.Job.LeaseToken = out.LeaseToken
	}
	return out.Job, nil
}

func (c *Client) Heartbeat(ctx context.Context, workerID string, req HeartbeatRequest) (*Worker, error) {
	var out Worker
	path := "/workers/" + url.PathEscape(workerID) + "/heartbeat"
	if err := c.do(ctx, http.MethodPost, path, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) GetJob(ctx context.Context, jobID string) (*Job, error) {
	var out Job
	path := "/jobs/" + url.PathEscape(jobID)
	if err := c.do(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) Complete(ctx context.Context, jobID string, req CompleteJobRequest) (*Job, error) {
	var out Job
	path := "/jobs/" + url.PathEscape(jobID) + "/complete"
	if err := c.do(ctx, http.MethodPost, path, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) Cancel(ctx context.Context, jobID string) (*Job, error) {
	var out Job
	path := "/jobs/" + url.PathEscape(jobID) + "/cancel"
	if err := c.do(ctx, http.MethodPost, path, map[string]any{}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ListJobs returns jobs filtered by status ("" = all). limit <= 0 lists all.
func (c *Client) ListJobs(ctx context.Context, status JobStatus, limit int) ([]*Job, error) {
	path := "/jobs?limit=" + strconv.Itoa(limit)
	if status != "" {
		path += "&status=" + url.QueryEscape(string(status))
	}
	var out struct {
		Jobs []*Job `json:"jobs"`
	}
	if err := c.do(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return out.Jobs, nil
}

// RequeueJob moves an expired or failed job back to the queue.
func (c *Client) RequeueJob(ctx context.Context, jobID string) (*Job, error) {
	var out Job
	path := "/jobs/" + url.PathEscape(jobID) + "/requeue"
	if err := c.do(ctx, http.MethodPost, path, map[string]any{}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) PutArtifact(ctx context.Context, key string, r io.Reader) (ArtifactRef, error) {
	endpoint, err := c.endpoint("/artifacts/" + url.PathEscape(key))
	if err != nil {
		return ArtifactRef{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, endpoint, r)
	if err != nil {
		return ArtifactRef{}, err
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	hc := c.HTTPClient
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		return ArtifactRef{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return ArtifactRef{}, decodeHTTPError(resp)
	}
	var ref ArtifactRef
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&ref); err != nil {
		return ArtifactRef{}, fmt.Errorf("decode artifact response: %w", err)
	}
	return ref, nil
}

func (c *Client) OpenArtifact(ctx context.Context, key string) (io.ReadCloser, ArtifactRef, error) {
	endpoint, err := c.endpoint("/artifacts/" + url.PathEscape(key))
	if err != nil {
		return nil, ArtifactRef{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, ArtifactRef{}, err
	}
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	hc := c.HTTPClient
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, ArtifactRef{}, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		defer resp.Body.Close()
		return nil, ArtifactRef{}, decodeHTTPError(resp)
	}
	ref := ArtifactRef{Key: resp.Header.Get("X-Artifact-Key"), Name: resp.Header.Get("X-Artifact-Name"), SHA256: resp.Header.Get("X-Artifact-SHA256")}
	if n := resp.Header.Get("Content-Length"); n != "" {
		_, _ = fmt.Sscan(n, &ref.Size)
	}
	return resp.Body, ref, nil
}

// DeleteArtifact removes an object (submitter/admin role).
func (c *Client) DeleteArtifact(ctx context.Context, key string) error {
	endpoint, err := c.endpoint("/artifacts/" + url.PathEscape(key))
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, endpoint, nil)
	if err != nil {
		return err
	}
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	hc := c.HTTPClient
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return decodeHTTPError(resp)
	}
	return nil
}

func decodeHTTPError(resp *http.Response) error {
	var apiErr ErrorResponse
	err := &HTTPError{Status: resp.StatusCode}
	if decErr := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&apiErr); decErr == nil {
		err.Message = apiErr.Error
	}
	return err
}
