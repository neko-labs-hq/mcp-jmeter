package tests

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/neko-labs-hq/mcp-jmeter/internal/distributed"
	jmserver "github.com/neko-labs-hq/mcp-jmeter/internal/server"
)

// TestAsyncSubmitEndToEnd verifies MCP submit_test → coordinator (httptest) → agent
// with a mock executor uploading real artifacts over HTTP → get_status returns succeeded
// with artifacts → cancel_test is idempotent on terminal jobs.
func TestAsyncSubmitEndToEnd(t *testing.T) {
	workdir := tempWorkdir(t)
	jmx := filepath.Join(workdir, "plan.jmx")
	os.WriteFile(jmx, []byte(`<jmeterTestPlan version="1.2"/>`), 0o600)

	artifactRoot := tempWorkdir(t)
	artifacts, err := distributed.NewFileArtifactStore(
		filepath.Join(artifactRoot, "art"), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	coord := distributed.NewCoordinator(distributed.NewMemoryStore(time.Second))
	coord.Artifacts = artifacts
	coord.Authenticator = distributed.TokenAuthenticator{Token: "tok"}
	srv := httptest.NewServer(coord.Handler())
	defer srv.Close()

	t.Setenv("JMETER_COORDINATOR_URL", srv.URL)
	t.Setenv("JMETER_COORDINATOR_TOKEN", "tok")
	t.Setenv("JMETER_MCP_WORKDIR", workdir)

	// Worker: mock executor — uploads a JTL artifact and reports success.
	workerClient := &distributed.Client{BaseURL: srv.URL, Token: "tok"}
	artStore := &distributed.HTTPArtifactStore{Client: workerClient, Timeout: 10 * time.Second}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	agentDone := make(chan error, 1)
	go func() {
		agentDone <- (&distributed.Agent{
			Client: workerClient,
			Registration: distributed.RegisterWorkerRequest{
				ID:           "w-e2e",
				Capabilities: distributed.WorkerCapabilities{Slots: 1},
			},
			Execute: func(ctx context.Context, job distributed.Job) ([]distributed.ArtifactRef, error) {
				ref, err := artStore.Put(ctx,
					fmt.Sprintf("jobs/%s/run-%d/run.jtl", job.ID, job.Generation),
					strings.NewReader("timeStamp,elapsed,label\n1,10,x\n"))
				if err != nil {
					return nil, err
				}
				return []distributed.ArtifactRef{ref}, nil
			},
			PollInterval:      30 * time.Millisecond,
			HeartbeatInterval: 30 * time.Millisecond,
		}).Run(ctx)
	}()

	submit := jmserver.SubmitTest(map[string]any{
		"jmx_file":        "plan.jmx",
		"idempotency_key": "e2e-key-1",
	})
	if ok, _ := submit["ok"].(bool); !ok {
		t.Fatalf("submit: %v", submit)
	}
	jobID, _ := submit["job_id"].(string)
	if jobID == "" {
		t.Fatalf("no job_id: %v", submit)
	}
	if fmt.Sprint(submit["status"]) != "queued" {
		t.Fatalf("status=%v", submit["status"])
	}
	// Idempotent resubmit → same job.
	again := jmserver.SubmitTest(map[string]any{
		"jmx_file":        "plan.jmx",
		"idempotency_key": "e2e-key-1",
	})
	if again["job_id"] != jobID || again["idempotent"] != true {
		t.Fatalf("idempotent resubmit: %v", again)
	}

	// Poll get_status until terminal.
	deadline := time.Now().Add(10 * time.Second)
	var last map[string]any
	for time.Now().Before(deadline) {
		last = jmserver.GetStatus(map[string]any{"job_id": jobID})
		if ok, _ := last["ok"].(bool); !ok {
			t.Fatalf("get_status: %v", last)
		}
		if st := fmt.Sprint(last["status"]); st == "succeeded" || st == "failed" {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if fmt.Sprint(last["status"]) != "succeeded" {
		t.Fatalf("job không succeeded: %v", last)
	}
	// artifacts is []distributed.ArtifactRef when called directly from Go —
	// marshal through JSON to inspect wire-format metadata.
	rawArts, _ := json.Marshal(last["artifacts"])
	var arts []map[string]any
	json.Unmarshal(rawArts, &arts)
	if len(arts) == 0 {
		t.Fatalf("không có artifact: %v", last)
	}
	if arts[0]["sha256"] == "" || arts[0]["key"] == "" || arts[0]["name"] == "" {
		t.Fatalf("artifact thiếu metadata: %v", arts[0])
	}

	// cancel_test on a terminal job is an idempotent no-op.
	out := jmserver.CancelTest(map[string]any{"job_id": jobID})
	if ok, _ := out["ok"].(bool); !ok {
		t.Fatalf("cancel terminal job: %v", out)
	}
	cancel()
	<-agentDone
}

// TestAsyncCancelMidRun cancels a running job: the worker detects it via polling,
// the executor ctx is cancelled, the job ends cancelled, and the agent stays alive to accept new jobs.
func TestAsyncCancelMidRun(t *testing.T) {
	coord := distributed.NewCoordinator(distributed.NewMemoryStore(500 * time.Millisecond))
	srv := httptest.NewServer(coord.Handler())
	defer srv.Close()
	client := &distributed.Client{BaseURL: srv.URL}

	started := make(chan string, 4)
	release := make(chan string, 4)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	agentDone := make(chan error, 1)
	go func() {
		agentDone <- (&distributed.Agent{
			Client: client,
			Registration: distributed.RegisterWorkerRequest{
				ID:           "w-cancel",
				Capabilities: distributed.WorkerCapabilities{Slots: 1},
			},
			Execute: func(jobCtx context.Context, job distributed.Job) ([]distributed.ArtifactRef, error) {
				started <- job.ID
				select {
				case <-jobCtx.Done():
					return nil, jobCtx.Err()
				case <-release:
					return nil, nil
				}
			},
			PollInterval:      30 * time.Millisecond,
			HeartbeatInterval: 30 * time.Millisecond,
		}).Run(ctx)
	}()

	job, _, err := client.Submit(ctx, distributed.SubmitJobRequest{
		Spec: distributed.JobSpec{JMXArtifact: distributed.ArtifactRef{Key: "p.jmx"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var running string
	select {
	case running = <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("job không được claim")
	}
	if running != job.ID {
		t.Fatalf("claimed %s want %s", running, job.ID)
	}
	if _, err := client.Cancel(ctx, job.ID); err != nil {
		t.Fatal(err)
	}
	// Job must become cancelled and the agent must stay alive.
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		j, err := client.GetJob(ctx, job.ID)
		if err == nil && j.Status == distributed.StatusCancelled {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	j, _ := client.GetJob(ctx, job.ID)
	if j.Status != distributed.StatusCancelled {
		t.Fatalf("job status=%s want cancelled", j.Status)
	}
	// New job is still processed → agent does not exit after cancel.
	job2, _, err := client.Submit(ctx, distributed.SubmitJobRequest{
		Spec: distributed.JobSpec{JMXArtifact: distributed.ArtifactRef{Key: "p2.jmx"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case id := <-started:
		release <- id
	case <-time.After(5 * time.Second):
		t.Fatal("agent không nhận job thứ hai — process chết sau cancel?")
	}
	deadline = time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		j, err := client.GetJob(ctx, job2.ID)
		if err == nil && j.Status == distributed.StatusSucceeded {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	j, _ = client.GetJob(ctx, job2.ID)
	if j.Status != distributed.StatusSucceeded {
		t.Fatalf("job2 status=%s want succeeded", j.Status)
	}
	cancel()
	<-agentDone
}
