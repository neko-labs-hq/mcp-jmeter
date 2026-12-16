package tests

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/neko-labs-hq/mcp-jmeter/internal/distributed"
	"github.com/neko-labs-hq/mcp-jmeter/internal/runner"
	jmserver "github.com/neko-labs-hq/mcp-jmeter/internal/server"
)

// stdio_e2e_test.go — E2E cases crossing real PROCESS boundaries:
// mcp-jmeter binary over stdio MCP, and forcibly killed mcp-jmeter-worker binary.
// Unlike client_e2e_test.go (direct Go calls), these verify behavior when
// the client disconnects or the worker crashes abruptly.

// ---------- build binary once per test ----------

func repoRoot(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	root, err := filepath.Abs(filepath.Join(wd, ".."))
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func buildBin(t *testing.T, pkg string) string {
	t.Helper()
	dir := t.TempDir()
	out := filepath.Join(dir, "bin.exe")
	cmd := exec.Command("go", "build", "-o", out, pkg)
	cmd.Dir = repoRoot(t)
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build %s: %v\n%s", pkg, err, b)
	}
	return out
}

// ---------- minimal MCP stdio client ----------

type stdioMCP struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	lines  chan string
	stderr *lockedBuffer
	nextID atomic.Int64
	t      *testing.T
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func startStdioMCP(t *testing.T, bin string, env map[string]string) *stdioMCP {
	return startStdioMCPArgs(t, bin, nil, env)
}

func startStdioMCPArgs(t *testing.T, bin string, args []string, env map[string]string) *stdioMCP {
	t.Helper()
	cmd := exec.Command(bin, args...)
	cmd.Env = envSlice(env)
	cmd.Dir = repoRoot(t)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	stderr := &lockedBuffer{}
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	c := &stdioMCP{
		cmd: cmd, stdin: stdin, stderr: stderr, t: t,
		lines: make(chan string, 256),
	}
	go func() {
		sc := bufio.NewScanner(stdout)
		sc.Buffer(make([]byte, 0, 1<<20), 16<<20)
		for sc.Scan() {
			c.lines <- sc.Text()
		}
		close(c.lines)
	}()
	t.Cleanup(func() {
		_ = c.stdin.Close()
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
	})
	return c
}

// envSlice merges os.Environ() with overrides — child processes (and JMeter/java
// they spawn) require full PATH/SYSTEMROOT and must not run with a minimal env.
func envSlice(env map[string]string) []string {
	out := append([]string{}, os.Environ()...)
	for k, v := range env {
		out = append(out, k+"="+v)
	}
	return out
}

// call sends a JSON-RPC request and waits for the matching response id, skipping
// notifications and unrelated messages.
func (c *stdioMCP) call(method string, params any, timeout time.Duration) map[string]any {
	c.t.Helper()
	id := c.nextID.Add(1)
	payload, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": id, "method": method, "params": params,
	})
	if _, err := c.stdin.Write(append(payload, '\n')); err != nil {
		c.t.Fatalf("ghi request %s: %v", method, err)
	}
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		select {
		case line, ok := <-c.lines:
			if !ok {
				c.t.Fatalf("stdout đóng khi chờ %s (id=%d); stderr tail:\n%s",
					method, id, tail(c.stderr.String(), 2000))
			}
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			var msg map[string]any
			if err := json.Unmarshal([]byte(line), &msg); err != nil {
				c.t.Fatalf("stdout không phải JSON-RPC: %q", truncate(line, 200))
			}
			if msg["id"] != float64(id) && msg["id"] != id {
				continue // notification / unrelated response
			}
			if e, has := msg["error"]; has && e != nil {
				c.t.Fatalf("%s lỗi: %v", method, e)
			}
			res, _ := msg["result"].(map[string]any)
			return res
		case <-time.After(100 * time.Millisecond):
		}
	}
	c.t.Fatalf("timeout chờ response %s (id=%d)", method, id)
	return nil
}

func (c *stdioMCP) notify(method string) {
	payload, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "method": method})
	_, _ = c.stdin.Write(append(payload, '\n'))
}

// callAsync sends tools/call without waiting — used for run_test prior to disconnect.
func (c *stdioMCP) callAsync(method string, params any) int64 {
	id := c.nextID.Add(1)
	payload, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	if _, err := c.stdin.Write(append(payload, '\n')); err != nil {
		c.t.Fatalf("ghi async %s: %v", method, err)
	}
	return id
}

// drain reads stdout until EOF (server exit) and returns trailing messages.
func (c *stdioMCP) drain(timeout time.Duration) []map[string]any {
	var out []map[string]any
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		select {
		case line, ok := <-c.lines:
			if !ok {
				return out
			}
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			var msg map[string]any
			if err := json.Unmarshal([]byte(line), &msg); err == nil {
				out = append(out, msg)
			}
		case <-time.After(200 * time.Millisecond):
		}
	}
	return out
}

func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[len(s)-n:]
}

// toolResultJSON extracts the JSON tool result from CallToolResult.content[0].text.
func toolResultJSON(t *testing.T, result map[string]any) map[string]any {
	t.Helper()
	content, _ := result["content"].([]any)
	if len(content) == 0 {
		t.Fatalf("tool result thiếu content: %v", result)
	}
	first, _ := content[0].(map[string]any)
	text, _ := first["text"].(string)
	var out map[string]any
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatalf("tool result text không phải JSON: %q", truncate(text, 300))
	}
	return out
}

func waitExit(t *testing.T, cmd *exec.Cmd, timeout time.Duration) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		return err
	case <-time.After(timeout):
		return fmt.Errorf("process không exit sau %s", timeout)
	}
}

// ---------- P1-2b: mid-run stdio MCP disconnect ----------

// Expected: closing stdin of mcp-jmeter while run_test is generating load →
// eofCancelReader cancels Listen ctx → tool call ctx is cancelled → runner
// kills process tree → JVM stops EARLY (hits plateau within seconds instead of
// running until timeout), server exits promptly, no lingering java.
func TestClientE2EMCPStdioDisconnect(t *testing.T) {
	bin := buildBin(t, "./cmd/mcp-jmeter")
	sut := newSUTServer(t, 200, 0)
	workdir := tempWorkdir(t)

	exe, err := runner.FindJmeter("")
	if err != nil {
		t.Skipf("không có JMeter: %v", err)
	}

	// Create plan through MCP tool (not direct file) to exercise the real boundary
	// via the client.
	c := startStdioMCP(t, bin, map[string]string{
		"JMETER_MCP_WORKDIR":       workdir,
		"JMETER_MCP_ALLOWED_HOSTS": sut.host,
		"JMETER_BIN":               exe,
		"NO_COLOR":                 "1",
	})
	init := c.call("initialize", map[string]any{
		"protocolVersion": "2024-11-05",
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "e2e-stdio", "version": "1"},
	}, 60*time.Second)
	if srv, _ := init["serverInfo"].(map[string]any); srv == nil {
		t.Fatalf("initialize thiếu serverInfo: %v", init)
	}
	c.notify("notifications/initialized")

	create := c.call("tools/call", map[string]any{
		"name": "create_test_plan",
		"arguments": map[string]any{
			"file_name": "stdio.jmx", "host": sut.host,
			"protocol": "http", "port": float64(sut.port),
			"num_threads": 2, "ramp_time_sec": 1, "loops": -1, "duration_sec": 60,
			"requests": []any{map[string]any{
				"name": "GET /", "path": "/", "method": "GET"}},
		},
	}, 60*time.Second)
	plan := toolResultJSON(t, create)
	if ok, _ := plan["ok"].(bool); !ok {
		t.Fatalf("create_test_plan: %v", plan)
	}
	jmxPath, _ := plan["path"].(string)
	if jmxPath == "" {
		t.Fatalf("create_test_plan thiếu path: %v", plan)
	}

	// Fire run_test async with timeout_sec=120 without waiting for response. Plan
	// duration is 60s: if disconnect does not cancel, the run drags to timeout
	// → test fails clearly instead of a false "clean exit".
	javaBefore := javaPids()
	hitsBefore := sut.hits.Load()
	runID := c.callAsync("tools/call", map[string]any{
		"name": "run_test",
		"arguments": map[string]any{
			"jmx_file": jmxPath, "timeout_sec": 120},
	})

	// Wait for new JVM and rising hits, then CLOSE stdin (client disconnect).
	// Keep draining stdout while waiting: if run_test errors early (e.g. java not
	// found), fail immediately with its message instead of waiting until deadline.
	var newJava []int
	var earlyResp string
	hasTasklist := execLookPathTasklist()
	deadline := time.Now().Add(90 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case line, ok := <-c.lines:
			if ok {
				var msg map[string]any
				if json.Unmarshal([]byte(strings.TrimSpace(line)), &msg) == nil &&
					fmt.Sprint(msg["id"]) == fmt.Sprint(runID) {
					b, _ := json.Marshal(msg)
					earlyResp = string(b)
				}
			}
		default:
		}
		for pid := range javaPids() {
			if !javaBefore[pid] {
				newJava = append(newJava, pid)
			}
		}
		if (!hasTasklist || len(newJava) > 0) && sut.hits.Load() >= hitsBefore+3 {
			break
		}
		if earlyResp != "" {
			t.Fatalf("run_test trả response sớm (lỗi?): %s", truncate(earlyResp, 600))
		}
		time.Sleep(200 * time.Millisecond)
	}
	if (hasTasklist && len(newJava) == 0) || sut.hits.Load() < hitsBefore+3 {
		t.Fatalf("run_test qua stdio không phát tải: java=%v hits %d→%d early=%s",
			newJava, hitsBefore, sut.hits.Load(), truncate(earlyResp, 600))
	}
	hitsAtDisconnect := sut.hits.Load()
	t.Logf("disconnect tại hits=%d java=%v", hitsAtDisconnect, newJava)

	// DISCONNECT: close stdin — MCP client disappears. Expect: run_test ctx
	// cancelled IMMEDIATELY → JVM dies within seconds, NOT waiting for 120s timeout.
	if err := c.stdin.Close(); err != nil {
		t.Fatal(err)
	}

	// Server must exit FAST after disconnect (cancel → killTree → tool
	// returns → Listen exits). If disconnect merely drained, the run would hit
	// the 120s timeout → 45s waitExit fails clearly.
	disconnectAt := time.Now()
	if err := waitExit(t, c.cmd, 45*time.Second); err != nil {
		t.Fatalf("mcp-jmeter process không exit sau disconnect: %v\nstderr:\n%s",
			err, tail(c.stderr.String(), 2000))
	}
	t.Logf("server exit sau disconnect: %s", time.Since(disconnectAt).Round(time.Millisecond))
	msgs := c.drain(5 * time.Second)
	t.Logf("stdout frames sau disconnect: %d", len(msgs))

	// JVM must die immediately after disconnect — not wait for plan/timeout.
	assertNoLingeringJava(t, javaBefore)

	// SUT hits must plateau EARLY: wait for JVM exit, then compare two samples 3s apart.
	time.Sleep(2 * time.Second)
	h1 := sut.hits.Load()
	time.Sleep(3 * time.Second)
	h2 := sut.hits.Load()
	if h2 != h1 {
		t.Fatalf("SUT vẫn nhận request sau disconnect+exit: hits %d→%d "+
			"(disconnect=%d) — run không bị hủy?", h1, h2, hitsAtDisconnect)
	}
	t.Logf("hits plateau tại %d (disconnect=%d) — tải dừng sớm đúng kỳ vọng",
		h2, hitsAtDisconnect)
}

// ---------- P1-3c: forcibly killed worker binary ----------

// Expected: worker process receives abrupt TerminateProcess (no cleanup) →
// Job Object (KILL_ON_JOB_CLOSE) kills entire process tree IMMEDIATELY — child
// JVM stops sending load; heartbeat stops → lease expires → job requeues →
// another worker reclaims and completes. Old generation load must stop BEFORE
// the new generation starts — without waiting for the plan duration to expire.
func TestClientE2EWorkerProcessKill(t *testing.T) {
	workerBin := buildBin(t, "./cmd/mcp-jmeter-worker")
	sut := newSUTServer(t, 200, 30*time.Millisecond)
	workdir := tempWorkdir(t)
	t.Setenv("JMETER_MCP_WORKDIR", workdir)
	t.Setenv("JMETER_MCP_ALLOWED_HOSTS", sut.host)

	exe, err := runner.FindJmeter("")
	if err != nil {
		t.Skipf("không có JMeter: %v", err)
	}

	// Plan duration 12s — long enough to kill mid-run, short enough that an
	// orphaned JVM would still finish within bounds.
	create := jmserver.CreateTestPlan(map[string]any{
		"file_name": "kill.jmx", "host": sut.host,
		"protocol": "http", "port": float64(sut.port),
		"num_threads": 2, "ramp_time_sec": 1, "loops": -1, "duration_sec": 12,
		"requests": []any{map[string]any{
			"name": "GET /", "path": "/", "method": "GET"}},
	})
	if ok, _ := create["ok"].(bool); !ok {
		t.Fatalf("create_test_plan: %v", create)
	}
	jmxPath, _ := create["path"].(string)

	// Lease 10s: worker binary's default heartbeat is 5s — a 3s lease would burn
	// an attempt on missed heartbeats before running (flaked once: job expired
	// instead of requeuing). Heartbeat env is in SECONDS, so set to 1s.
	store := distributed.NewMemoryStore(10 * time.Second)
	f := newDistFixture(t, store)
	jmxData, err := os.ReadFile(jmxPath)
	if err != nil {
		t.Fatal(err)
	}
	ref := uploadJMX(t, f, jmxPath, contentKey("kill.jmx", jmxData))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	expireTicker(ctx, store, 200*time.Millisecond)

	job, _, err := f.client.Submit(ctx, distributed.SubmitJobRequest{
		Spec: distributed.JobSpec{JMXArtifact: ref, TimeoutSec: 120},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Spawn the real worker BINARY — separate process, not in-process Agent.
	javaBefore := javaPids()
	wcmd := exec.Command(workerBin)
	wcmd.Env = envSlice(map[string]string{
		"JMETER_COORDINATOR_URL":      f.srv.URL,
		"JMETER_WORKER_ID":            "w-binary",
		"JMETER_WORKER_SLOTS":         "1",
		"JMETER_WORKER_WORKDIR":       filepath.Join(workdir, "wworker"),
		"JMETER_WORKER_HEARTBEAT_SEC": "1",
		"JMETER_BIN":                  exe,
		"NO_COLOR":                    "1",
	})
	wcmd.Stdout = io.Discard
	wcmd.Stderr = io.Discard
	if err := wcmd.Start(); err != nil {
		t.Fatal(err)
	}
	workerExited := make(chan error, 1)
	go func() { workerExited <- wcmd.Wait() }()

	// Wait for worker registration + claim + JMeter actually sending load.
	deadline := time.Now().Add(90 * time.Second)
	hitsStart := sut.hits.Load()
	var claimed *distributed.Job
	for time.Now().Before(deadline) {
		j, err := store.GetJob(job.ID)
		if err == nil && j.WorkerID == "w-binary" && j.LeaseToken != "" {
			claimed = j
		}
		if claimed != nil && sut.hits.Load() >= hitsStart+5 {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if claimed == nil || sut.hits.Load() < hitsStart+5 {
		t.Fatalf("worker binary không claim/phát tải: job=%+v hits %d→%d",
			claimed, hitsStart, sut.hits.Load())
	}

	// PID of the JVM spawned by this worker (new java compared to javaBefore).
	var jvmPids []int
	for pid := range javaPids() {
		if !javaBefore[pid] {
			jvmPids = append(jvmPids, pid)
		}
	}
	if len(jvmPids) == 0 && execLookPathTasklist() {
		t.Fatal("không thấy JVM java nào của worker — không kiểm chứng được orphan")
	}
	hitsAtKill := sut.hits.Load()
	t.Logf("kill worker tại hits=%d jvmPids=%v attempt=%d", hitsAtKill, jvmPids, claimed.Attempt)

	// FORCE KILL — TerminateProcess, no cleanup, no defer.
	if err := wcmd.Process.Kill(); err != nil {
		t.Fatalf("kill worker: %v", err)
	}
	select {
	case err := <-workerExited:
		t.Logf("worker exit sau kill: %v", err)
	case <-time.After(15 * time.Second):
		t.Fatal("worker process không chết sau Kill()")
	}

	// Job Object must kill JVM IMMEDIATELY: old run PIDs vanish within seconds
	// and hits must STOP INCREASING — must not wait for the 12s plan duration.
	// If the mechanism fails, the orphaned JVM keeps sending requests → hits rise.
	assertJavaPidsGone(t, jvmPids, 15*time.Second)
	time.Sleep(1500 * time.Millisecond)
	h1 := sut.hits.Load()
	time.Sleep(3 * time.Second)
	h2 := sut.hits.Load()
	if h2 != h1 {
		t.Fatalf("JVM của worker bị kill vẫn phát tải: hits %d→%d sau kill "+
			"(tại kill=%d) — Job Object không bảo vệ?", h1, h2, hitsAtKill)
	}
	t.Logf("tải generation cũ dừng tại hits=%d (kill=%d) — JVM chết cùng worker",
		h2, hitsAtKill)

	// Lease expires → requeue (200ms expireTicker + 3s lease).
	requeued := waitJobStatus(t, store, job.ID, distributed.StatusQueued, 30*time.Second)
	if requeued.Attempt != claimed.Attempt {
		t.Fatalf("attempt sau requeue=%d, want %d", requeued.Attempt, claimed.Attempt)
	}

	// Reclaim with an in-process agent (real JMeterExecutor) — job must re-run
	// and succeed on the new attempt under the new generation artifact namespace.
	reclaimDone := make(chan error, 1)
	go func() {
		reclaimDone <- (&distributed.Agent{
			Client: f.client,
			Registration: distributed.RegisterWorkerRequest{
				ID: "w-reclaim", Capabilities: distributed.WorkerCapabilities{Slots: 1}},
			Execute:           realExecutor(t, f, filepath.Join(workdir, "wre")),
			PollInterval:      100 * time.Millisecond,
			HeartbeatInterval: 100 * time.Millisecond,
		}).Run(ctx)
	}()

	done := waitJobStatus(t, store, job.ID, distributed.StatusSucceeded, 120*time.Second)
	if done.Attempt != claimed.Attempt+1 {
		t.Fatalf("attempt cuối=%d, want %d", done.Attempt, claimed.Attempt+1)
	}
	if done.Generation < 2 {
		t.Fatalf("generation=%d, want >=2", done.Generation)
	}
	cancel()
	<-reclaimDone

	// (Old generation JVM was already asserted dead right after kill above.)

	// SUT hits must plateau: no one is sending load after reclaim completes — note
	// the reclaim agent is also stopped (cancelled), so hits must stay flat.
	time.Sleep(2 * time.Second)
	g1 := sut.hits.Load()
	time.Sleep(3 * time.Second)
	if g2 := sut.hits.Load(); g2 != g1 {
		t.Fatalf("SUT vẫn nhận request sau khi mọi job xong: hits %d→%d", g1, g2)
	}
}

func execLookPathTasklist() bool {
	_, err := exec.LookPath("tasklist")
	return err == nil
}

func (c *stdioMCP) callWithNotifications(method string, params any, timeout time.Duration) (map[string]any, []map[string]any) {
	c.t.Helper()
	id := c.nextID.Add(1)
	payload, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": id, "method": method, "params": params,
	})
	if _, err := c.stdin.Write(append(payload, '\n')); err != nil {
		c.t.Fatalf("write request %s: %v", method, err)
	}
	var notifications []map[string]any
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		select {
		case line, ok := <-c.lines:
			if !ok {
				c.t.Fatalf("stdout closed waiting for %s (id=%d); stderr tail:\n%s",
					method, id, tail(c.stderr.String(), 2000))
			}
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			var msg map[string]any
			if err := json.Unmarshal([]byte(line), &msg); err != nil {
				c.t.Fatalf("stdout not JSON-RPC: %q", truncate(line, 200))
			}
			if msg["id"] != float64(id) && msg["id"] != id {
				if _, hasMethod := msg["method"]; hasMethod {
					notifications = append(notifications, msg)
				}
				continue
			}
			if e, has := msg["error"]; has && e != nil {
				c.t.Fatalf("%s error: %v", method, e)
			}
			res, _ := msg["result"].(map[string]any)
			// mcp-go's handleNotifications flushes notifications asynchronously relative
			// to the tool response; drain briefly if no notifications arrived yet.
			if len(notifications) == 0 {
				drainUntil := time.Now().Add(500 * time.Millisecond)
				for time.Now().Before(drainUntil) {
					select {
					case nline, nok := <-c.lines:
						if !nok {
							return res, notifications
						}
						nline = strings.TrimSpace(nline)
						if nline == "" {
							continue
						}
						var nmsg map[string]any
						if json.Unmarshal([]byte(nline), &nmsg) == nil {
							if _, hasMethod := nmsg["method"]; hasMethod {
								notifications = append(notifications, nmsg)
								if nmsg["method"] == "notifications/progress" {
									return res, notifications
								}
							}
						}
					case <-time.After(25 * time.Millisecond):
					}
				}
			}
			return res, notifications
		case <-time.After(100 * time.Millisecond):
		}
	}
	c.t.Fatalf("timeout waiting for %s (id=%d)", method, id)
	return nil, nil
}

func TestStdioToolsetMinimal(t *testing.T) {
	bin := buildBin(t, "./cmd/mcp-jmeter")
	workdir := tempWorkdir(t)
	c := startStdioMCPArgs(t, bin, []string{"--toolset=minimal"}, map[string]string{
		"JMETER_MCP_WORKDIR": workdir,
	})
	_ = c.call("initialize", map[string]any{
		"protocolVersion": "2024-11-05",
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "toolset-test", "version": "1.0"},
	}, 10*time.Second)
	notif, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "method": "notifications/initialized",
	})
	if _, err := c.stdin.Write(append(notif, '\n')); err != nil {
		t.Fatal(err)
	}
	res := c.call("tools/list", map[string]any{}, 10*time.Second)
	tools, _ := res["tools"].([]any)
	if len(tools) != 3 {
		t.Fatalf("minimal toolset returned %d tools, want 3: %v", len(tools), tools)
	}
	got := map[string]bool{}
	for _, raw := range tools {
		tm, _ := raw.(map[string]any)
		got[fmt.Sprint(tm["name"])] = true
	}
	for _, want := range []string{"jmeter_info", "prepare_test_plan", "run_test_suite"} {
		if !got[want] {
			t.Fatalf("minimal toolset missing %q: %v", want, got)
		}
	}
}

func TestStdioProgressNotifications(t *testing.T) {
	bin := buildBin(t, "./cmd/mcp-jmeter")
	workdir := tempWorkdir(t)
	c := startStdioMCPArgs(t, bin, []string{"--toolset=minimal"}, map[string]string{
		"JMETER_MCP_WORKDIR":   workdir,
		"JMETER_MCP_ALLOW_RUN": "0",
	})
	_ = c.call("initialize", map[string]any{
		"protocolVersion": "2024-11-05",
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "progress-test", "version": "1.0"},
	}, 10*time.Second)
	notif, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "method": "notifications/initialized",
	})
	if _, err := c.stdin.Write(append(notif, '\n')); err != nil {
		t.Fatal(err)
	}

	prep := c.call("tools/call", map[string]any{
		"name": "prepare_test_plan",
		"arguments": map[string]any{
			"name": "prog-smoke",
			"target": map[string]any{
				"base_url": "http://127.0.0.1:8080",
				"requests": []any{
					map[string]any{"name": "health", "method": "GET", "path": "/health"},
				},
			},
			"workload": map[string]any{"mode": "smoke"},
		},
	}, 10*time.Second)
	if prep == nil {
		t.Fatal("prepare_test_plan returned nil")
	}

	_, notifs := c.callWithNotifications("tools/call", map[string]any{
		"name": "run_test_suite",
		"arguments": map[string]any{
			"jmx_file": "prog-smoke.jmx",
		},
		"_meta": map[string]any{
			"progressToken": "prog-1",
		},
	}, 15*time.Second)

	found := false
	for _, n := range notifs {
		if n["method"] != "notifications/progress" {
			continue
		}
		p, _ := n["params"].(map[string]any)
		if p["progressToken"] == "prog-1" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected notifications/progress for progressToken=prog-1, got: %v", notifs)
	}
}

func (c *stdioMCP) callRaw(method string, params any, timeout time.Duration) map[string]any {
	c.t.Helper()
	id := c.nextID.Add(1)
	payload, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": id, "method": method, "params": params,
	})
	if _, err := c.stdin.Write(append(payload, '\n')); err != nil {
		c.t.Fatalf("write request %s: %v", method, err)
	}
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		select {
		case line, ok := <-c.lines:
			if !ok {
				c.t.Fatalf("stdout closed waiting for %s (id=%d)", method, id)
			}
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			var msg map[string]any
			if err := json.Unmarshal([]byte(line), &msg); err != nil {
				c.t.Fatalf("stdout not JSON-RPC: %q", truncate(line, 200))
			}
			if msg["id"] != float64(id) && msg["id"] != id {
				continue
			}
			return msg
		case <-time.After(100 * time.Millisecond):
		}
	}
	c.t.Fatalf("timeout waiting for %s (id=%d)", method, id)
	return nil
}

func TestStdioToolsetEnvAndInvalidFlag(t *testing.T) {
	bin := buildBin(t, "./cmd/mcp-jmeter")
	workdir := tempWorkdir(t)

	// 1. JMETER_MCP_TOOLSET=analysis exposes the 9 read-only tools.
	c := startStdioMCP(t, bin, map[string]string{
		"JMETER_MCP_WORKDIR": workdir,
		"JMETER_MCP_TOOLSET": "analysis",
	})
	_ = c.call("initialize", map[string]any{
		"protocolVersion": "2024-11-05",
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "toolset-env", "version": "1.0"},
	}, 10*time.Second)
	c.notify("notifications/initialized")
	res := c.call("tools/list", map[string]any{}, 10*time.Second)
	tools, _ := res["tools"].([]any)
	if len(tools) != 9 {
		t.Fatalf("analysis toolset returned %d tools, want 9", len(tools))
	}

	// Calling a tool excluded from analysis (e.g. create_test_plan) returns a JSON-RPC error.
	rawResp := c.callRaw("tools/call", map[string]any{
		"name":      "create_test_plan",
		"arguments": map[string]any{},
	}, 10*time.Second)
	if rawResp["error"] == nil {
		t.Fatalf("expected JSON-RPC error for excluded tool, got: %v", rawResp)
	}

	// 2. Invalid --toolset flag must exit code 2 with empty stdout and stderr message.
	var stdout, stderr bytes.Buffer
	cmd := exec.Command(bin, "--toolset=bogus")
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 2 {
		t.Fatalf("expected exit code 2 for --toolset=bogus, got err=%v", err)
	}
	if stdout.Len() != 0 {
		t.Fatalf("expected empty stdout on invalid toolset, got: %q", stdout.String())
	}
	if !strings.Contains(stderr.String(), "unknown toolset") {
		t.Fatalf("expected unknown toolset error on stderr, got: %q", stderr.String())
	}
}

func TestStdioRealJMeterImportAndLiveProgress(t *testing.T) {
	requireJMeter(t)

	var orderHits, slowHits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "POST" && r.URL.Path == "/orders":
			if r.Header.Get("Authorization") != "Bearer live-tok" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			orderHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"id":1}`)
		case r.Method == "GET" && r.URL.Path == "/slow":
			time.Sleep(150 * time.Millisecond)
			slowHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"ok":true}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	host, _ := hostPort(t, srv)

	bin := buildBin(t, "./cmd/mcp-jmeter")
	workdir := tempWorkdir(t)
	exe := requireJMeter(t)
	c := startStdioMCPArgs(t, bin, []string{"--toolset=core"}, map[string]string{
		"JMETER_MCP_WORKDIR":       workdir,
		"JMETER_MCP_ALLOWED_HOSTS": host,
		"JMETER_BIN":               exe,
		"NO_COLOR":                 "1",
	})
	_ = c.call("initialize", map[string]any{
		"protocolVersion": "2024-11-05",
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "import-live-e2e", "version": "1.0"},
	}, 15*time.Second)
	c.notify("notifications/initialized")

	curlSnippet := fmt.Sprintf(
		"curl -X POST %s/orders -H \"Authorization: Bearer secret-in-curl\" -H \"Content-Type: application/json\" -d '{\"sku\":\"A\"}'\n"+
			"curl %s/slow",
		srv.URL, srv.URL,
	)
	impRes := c.call("tools/call", map[string]any{
		"name": "import_test_plan",
		"arguments": map[string]any{
			"name":   "curl-live",
			"source": curlSnippet,
			"workload": map[string]any{
				"mode":         "closed",
				"users":        2,
				"ramp_sec":     1,
				"duration_sec": 6,
			},
			"acceptance": map[string]any{
				"max_error_pct": 0,
			},
		},
	}, 20*time.Second)
	imp := toolResultJSON(t, impRes)
	if ok, _ := imp["ok"].(bool); !ok || imp["ready"] != true {
		t.Fatalf("import_test_plan failed: %v", imp)
	}
	jmxPath, _ := imp["jmx_file"].(string)
	jmxBytes, err := os.ReadFile(jmxPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(jmxBytes), "secret-in-curl") {
		t.Fatal("raw secret leaked into generated JMX")
	}

	suiteRes, notifs := c.callWithNotifications("tools/call", map[string]any{
		"name": "run_test_suite",
		"arguments": map[string]any{
			"jmx_file":                      jmxPath,
			"allow_state_changing_requests": true,
			"properties": map[string]any{
				"auth_token": "live-tok",
			},
			"max_error_pct": 0,
		},
		"_meta": map[string]any{
			"progressToken": "live-prog",
		},
	}, 90*time.Second)
	suite := toolResultJSON(t, suiteRes)
	if suite["verdict"] != "PASS" {
		t.Fatalf("verdict = %v (full=%v)", suite["verdict"], suite)
	}
	if orderHits.Load() < 2 || slowHits.Load() < 2 {
		t.Fatalf("expected real hits on both endpoints, got orders=%d slow=%d", orderHits.Load(), slowHits.Load())
	}

	var sawStage, sawLive bool
	for _, n := range notifs {
		if n["method"] != "notifications/progress" {
			continue
		}
		p, _ := n["params"].(map[string]any)
		if p["progressToken"] != "live-prog" {
			continue
		}
		msg, _ := p["message"].(string)
		if strings.HasPrefix(msg, "Stage ") {
			sawStage = true
		}
		if strings.Contains(msg, "JMeter running (") {
			sawLive = true
		}
	}
	if !sawStage || !sawLive {
		t.Fatalf("expected both stage and live JMeter progress notifications, sawStage=%v sawLive=%v notifs=%v", sawStage, sawLive, notifs)
	}
}

func TestRealJMeterImportOpenAPIAndHAR(t *testing.T) {
	requireJMeter(t)

	var itemHits, orderHits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "GET" && r.URL.Path == "/api/v1/items/42":
			itemHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"id":42}`)
		case r.Method == "POST" && r.URL.Path == "/api/v1/orders":
			orderHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"created":true}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	host, _ := hostPort(t, srv)

	workdir := tempWorkdir(t)
	t.Setenv("JMETER_MCP_WORKDIR", workdir)
	t.Setenv("JMETER_MCP_ALLOWED_HOSTS", host)

	// 1. OpenAPI 3 YAML file -> import_test_plan -> run_test_suite
	openapiPath := filepath.Join(workdir, "api.yaml")
	openapiSpec := fmt.Sprintf(`openapi: "3.0.3"
servers:
  - url: %s/api/v1
paths:
  /items/{itemId}:
    get:
      operationId: getItem
      parameters:
        - name: itemId
          in: path
          required: true
          schema:
            type: integer
            example: 42
      responses:
        "200":
          description: ok
`, srv.URL)
	if err := os.WriteFile(openapiPath, []byte(openapiSpec), 0o600); err != nil {
		t.Fatal(err)
	}
	impOpenAPI := jmserver.ImportTestPlan(map[string]any{
		"name":        "openapi-e2e",
		"source_file": "api.yaml",
		"acceptance":  map[string]any{"max_error_pct": 0},
	})
	if ok, _ := impOpenAPI["ok"].(bool); !ok || impOpenAPI["ready"] != true {
		t.Fatalf("ImportTestPlan(openapi) = %v", impOpenAPI)
	}
	nextOpenAPI := impOpenAPI["next"].(map[string]any)["arguments"].(map[string]any)
	suiteOpenAPI := jmserver.RunTestSuite(nextOpenAPI)
	if suiteOpenAPI["verdict"] != "PASS" {
		t.Fatalf("OpenAPI RunTestSuite verdict=%v (%v)", suiteOpenAPI["verdict"], suiteOpenAPI)
	}
	if itemHits.Load() == 0 {
		t.Fatal("OpenAPI plan never hit /api/v1/items/42")
	}

	// 2. HAR 1.2 JSON file -> import_test_plan -> run_test_suite
	harPath := filepath.Join(workdir, "flow.har")
	harJSON := fmt.Sprintf(`{
  "log": {
    "version": "1.2",
    "entries": [
      {
        "request": {"method": "GET", "url": "%s/static/bundle.js", "headers": []},
        "response": {"status": 200, "content": {"mimeType": "application/javascript"}}
      },
      {
        "request": {
          "method": "POST",
          "url": "%s/api/v1/orders",
          "headers": [{"name": "Content-Type", "value": "application/json"}],
          "postData": {"mimeType": "application/json", "text": "{\"qty\":1}"}
        },
        "response": {"status": 201, "content": {"mimeType": "application/json"}}
      }
    ]
  }
}`, srv.URL, srv.URL)
	if err := os.WriteFile(harPath, []byte(harJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	impHAR := jmserver.ImportTestPlan(map[string]any{
		"name":        "har-e2e",
		"source_file": "flow.har",
		"acceptance":  map[string]any{"max_error_pct": 0},
	})
	if ok, _ := impHAR["ok"].(bool); !ok || impHAR["ready"] != true {
		t.Fatalf("ImportTestPlan(har) = %v", impHAR)
	}
	nextHAR := impHAR["next"].(map[string]any)["arguments"].(map[string]any)
	nextHAR["allow_state_changing_requests"] = true
	suiteHAR := jmserver.RunTestSuite(nextHAR)
	if suiteHAR["verdict"] != "PASS" {
		t.Fatalf("HAR RunTestSuite verdict=%v (%v)", suiteHAR["verdict"], suiteHAR)
	}
	if orderHits.Load() == 0 {
		t.Fatal("HAR plan never hit /api/v1/orders")
	}
}
