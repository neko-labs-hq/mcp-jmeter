package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/neko-labs-hq/mcp-jmeter/internal/distributed"
	"github.com/neko-labs-hq/mcp-jmeter/internal/policy"
)

func coordinatorClient() (*distributed.Client, error) {
	base := os.Getenv("JMETER_COORDINATOR_URL")
	if base == "" {
		return nil, fmt.Errorf("JMETER_COORDINATOR_URL chưa được đặt")
	}
	c := &distributed.Client{
		BaseURL:   base,
		Token:     os.Getenv("JMETER_COORDINATOR_TOKEN"),
		Principal: strings.TrimSpace(os.Getenv("JMETER_COORDINATOR_PRINCIPAL_ID")),
	}
	caFile := strings.TrimSpace(os.Getenv("JMETER_MCP_TLS_CA"))
	certFile := strings.TrimSpace(os.Getenv("JMETER_MCP_TLS_CERT"))
	keyFile := strings.TrimSpace(os.Getenv("JMETER_MCP_TLS_KEY"))
	if caFile != "" || certFile != "" || keyFile != "" {
		hc, err := distributed.NewMTLSHTTPClient(certFile, keyFile, caFile)
		if err != nil {
			return nil, fmt.Errorf("coordinator TLS: %w", err)
		}
		c.HTTPClient = hc
		if c.Principal == "" && certFile != "" {
			id, err := distributed.ClientCertIdentity(certFile)
			if err != nil {
				return nil, fmt.Errorf("coordinator TLS identity: %w", err)
			}
			if id != "" {
				c.Principal = id
			}
		}
	}
	return c, nil
}

func asyncTimeout() time.Duration {
	seconds, err := strconv.Atoi(os.Getenv("JMETER_MCP_COORDINATOR_TIMEOUT_SEC"))
	if err != nil || seconds <= 0 {
		seconds = 30
	}
	return time.Duration(seconds) * time.Second
}

// SubmitTest uploads a sandboxed JMX and returns immediately with a job id.
func SubmitTest(args map[string]any) map[string]any {
	return SubmitTestContext(context.Background(), args)
}

// SubmitTestContext is the MCP-facing variant: a client disconnect cancels
// the upload/submit instead of waiting for the full coordinator timeout.
func SubmitTestContext(ctx context.Context, args map[string]any) map[string]any {
	if err := checkRunGate(); err != nil {
		return errDict(err)
	}
	client, err := coordinatorClient()
	if err != nil {
		return errDict(err)
	}
	path, err := policy.Safe(pyStr(mustKeyOr(args, "jmx_file")), true)
	if err != nil {
		return errDict(err)
	}
	// Async submission is still a run: enforce JMETER_MCP_ALLOW_RUN and the
	// same fail-closed target allow-list as run_test before any bytes leave
	// this machine. The worker cannot fix a policy the submitter ignored.
	data, err := authorizeRun(path)
	if err != nil {
		return errDict(err)
	}
	// Content-addressed key: identical bytes re-use an immutable object, and
	// the submitter namespace prevents another tenant from replacing it.
	sum := sha256.Sum256(data)
	digest := hex.EncodeToString(sum[:])
	key := distributed.InputArtifactKey(client.PrincipalID(), filepath.Base(path), digest)
	if ctx == nil {
		ctx = context.Background()
	}
	uploadCtx, cancel := context.WithTimeout(ctx, asyncTimeout())
	defer cancel()
	ref, err := client.PutArtifact(uploadCtx, key, bytes.NewReader(data))
	if err != nil {
		return errDict(err)
	}
	if ref.SHA256 != "" && !strings.EqualFold(ref.SHA256, digest) {
		return errDict(fmt.Errorf("JMX đã thay đổi trong lúc upload: sha256 %s, mong đợi %s",
			ref.SHA256, digest))
	}
	jobSpec := distributed.JobSpec{
		JMXArtifact:        ref,
		JTLName:            pyStr(args["jtl_name"]),
		GenerateHTMLReport: pyBool(args["generate_html_report"]),
		Properties:         stringMap(args["properties"]),
		TimeoutSec:         intValue(args["timeout_sec"]),
	}
	if v := int64Value(args["heap_mb"]); v > 0 {
		jobSpec.HeapMB = &v
	}
	job, existed, err := client.Submit(uploadCtx, distributed.SubmitJobRequest{
		Spec:           jobSpec,
		IdempotencyKey: pyStr(args["idempotency_key"]),
		MaxAttempts:    intValue(args["max_attempts"]),
	})
	if err != nil {
		return errDict(err)
	}
	return map[string]any{"ok": true, "job_id": job.ID, "status": job.Status, "idempotent": existed, "artifact": ref}
}

func GetStatus(args map[string]any) map[string]any {
	return GetStatusContext(context.Background(), args)
}

func GetStatusContext(ctx context.Context, args map[string]any) map[string]any {
	client, err := coordinatorClient()
	if err != nil {
		return errDict(err)
	}
	jobID := pyStr(mustKeyOr(args, "job_id"))
	if ctx == nil {
		ctx = context.Background()
	}
	reqCtx, cancel := context.WithTimeout(ctx, asyncTimeout())
	defer cancel()
	job, err := client.GetJob(reqCtx, jobID)
	if err != nil {
		return errDict(err)
	}
	// Duplicate artifacts at top-level so agents do not have to dig into job:
	// each entry has key/name/size/sha256/url.
	return map[string]any{"ok": true, "job": job, "status": job.Status,
		"artifacts": job.Artifacts, "attempt": job.Attempt,
		"generation": job.Generation}
}

func CancelTest(args map[string]any) map[string]any {
	return CancelTestContext(context.Background(), args)
}

func CancelTestContext(ctx context.Context, args map[string]any) map[string]any {
	client, err := coordinatorClient()
	if err != nil {
		return errDict(err)
	}
	jobID := pyStr(mustKeyOr(args, "job_id"))
	if ctx == nil {
		ctx = context.Background()
	}
	reqCtx, cancel := context.WithTimeout(ctx, asyncTimeout())
	defer cancel()
	job, err := client.Cancel(reqCtx, jobID)
	if err != nil {
		return errDict(err)
	}
	return map[string]any{"ok": true, "job": job}
}

func intValue(v any) int {
	if v == nil {
		return 0
	}
	n, _ := strictInt(v, "value")
	return int(n)
}

func int64Value(v any) int64 {
	if v == nil {
		return 0
	}
	n, _ := strictInt(v, "value")
	return int64(n)
}

func stringMap(v any) map[string]string {
	if v == nil {
		return nil
	}
	result := map[string]string{}
	if values, ok := v.(map[string]any); ok {
		for key, value := range values {
			result[key] = pyStr(value)
		}
	}
	if values, ok := v.(map[string]string); ok {
		return values
	}
	return result
}
