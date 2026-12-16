package tests

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/neko-labs-hq/mcp-jmeter/internal/distributed"
	"github.com/neko-labs-hq/mcp-jmeter/internal/jtl"
	"github.com/neko-labs-hq/mcp-jmeter/internal/runner"
	jmserver "github.com/neko-labs-hq/mcp-jmeter/internal/server"
)

// client_e2e_test.go — E2E harness simulating an MCP client invoking tools
// against real JMeter + a localhost SUT. Each case documents its expected outcome
// BEFORE running; verifiers check artifacts/processes/state independently of tool
// output — "intentional failure" cases (SUT 500, timeout, dead worker) PASS when
// handled properly. Call log records every tool call: duration and ok/error.

// ---------- harness ----------

type clientCall struct {
	Tool   string
	Detail string
	Dur    time.Duration
	OK     bool
	Err    string
}

// clientSession records the call log of "client" tool invocations during a test.
type clientSession struct {
	t     *testing.T
	mu    sync.Mutex
	calls []clientCall
	start time.Time
}

func newClientSession(t *testing.T) *clientSession {
	t.Helper()
	return &clientSession{t: t, start: time.Now()}
}

// call executes a tool call, measures duration, and appends to the call log.
func (s *clientSession) call(tool, detail string, fn func() map[string]any) map[string]any {
	s.t.Helper()
	t0 := time.Now()
	out := fn()
	dur := time.Since(t0)
	okv, _ := out["ok"].(bool)
	entry := clientCall{Tool: tool, Detail: detail, Dur: dur, OK: okv}
	if e, _ := out["error"].(string); e != "" {
		entry.Err = e
	}
	s.mu.Lock()
	s.calls = append(s.calls, entry)
	s.mu.Unlock()
	return out
}

// done prints the call log to the test log: each tool call plus total duration.
func (s *clientSession) done() {
	s.t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	total := time.Since(s.start)
	var b strings.Builder
	fmt.Fprintf(&b, "\n=== client call log (%s, %d calls) ===\n", s.t.Name(), len(s.calls))
	for _, c := range s.calls {
		status := "ok"
		if !c.OK {
			status = "ERR"
		}
		fmt.Fprintf(&b, "  %-22s %-6s %8s  %s", c.Tool, status, c.Dur.Round(time.Millisecond), c.Detail)
		if c.Err != "" {
			fmt.Fprintf(&b, "  err=%s", truncate(c.Err, 120))
		}
		b.WriteByte('\n')
	}
	fmt.Fprintf(&b, "=== total %s ===", total.Round(time.Millisecond))
	s.t.Log(b.String())
}

// asCheckMaps normalizes []map[string]any (direct Go) and []any (wire JSON).
func asCheckMaps(v any) []map[string]any {
	switch t := v.(type) {
	case []map[string]any:
		return t
	case []any:
		out := make([]map[string]any, 0, len(t))
		for _, e := range t {
			if m, ok := e.(map[string]any); ok {
				out = append(out, m)
			}
		}
		return out
	}
	return nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// sutServer is a programmable localhost SUT: status code, delay, hit counter.
// Returns JSON {"ok":true,"id":"e2e-<n>"} so json_path/extractor assertions work.
type sutServer struct {
	status atomic.Int64
	delay  atomic.Int64 // milliseconds
	hits   atomic.Int64
	srv    *httptest.Server
	host   string
	port   int64
}

func newSUTServer(t *testing.T, status int, delay time.Duration) *sutServer {
	t.Helper()
	s := &sutServer{}
	s.status.Store(int64(status))
	s.delay.Store(delay.Milliseconds())
	s.srv = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.hits.Add(1)
		if d := s.delay.Load(); d > 0 {
			time.Sleep(time.Duration(d) * time.Millisecond)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(int(s.status.Load()))
		fmt.Fprintf(w, `{"ok":%v,"id":"e2e-%d","path":%q}`,
			s.status.Load() < 400, s.hits.Load(), r.URL.Path)
	}))
	s.srv.Listener.Close()
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s.srv.Listener = l
	s.srv.Start()
	hostport := strings.TrimPrefix(s.srv.URL, "http://")
	host, portStr, _ := strings.Cut(hostport, ":")
	fmt.Sscan(portStr, &s.port)
	s.host = host
	t.Cleanup(s.srv.Close)
	return s
}

func (s *sutServer) set(status int, delay time.Duration) {
	s.status.Store(int64(status))
	s.delay.Store(delay.Milliseconds())
}

// loadJTLSamples reads JTL independently of the analyze_results tool.
func loadJTLSamples(t *testing.T, path string) []*jtl.Sample {
	t.Helper()
	samples, err := jtl.LoadSamples(path, jtl.MaxBytesDefault, false)
	if err != nil {
		t.Fatalf("verifier không đọc được JTL %s: %v", path, err)
	}
	return samples
}

// assertNoLingeringJava verifies no NEW java.exe processes remain after a grace
// period (JMeter JVM must be killed with its process tree). Skips when tasklist
// is unavailable (non-Windows).
func assertNoLingeringJava(t *testing.T, before map[int]bool) {
	t.Helper()
	if _, err := exec.LookPath("tasklist"); err != nil {
		t.Log("không có tasklist — bỏ qua kiểm tra java process")
		return
	}
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if len(newJavaPids(before)) == 0 {
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
	if lingering := newJavaPids(before); len(lingering) > 0 {
		t.Fatalf("JVM JMeter còn sót sau khi run kết thúc: pids=%v", lingering)
	}
}

func newJavaPids(before map[int]bool) []int {
	var out []int
	for pid := range javaPids() {
		if !before[pid] {
			out = append(out, pid)
		}
	}
	return out
}

// assertJavaPidsGone verifies every listed PID has exited (that run's JVM is
// completely gone, not merely "no new PIDs").
func assertJavaPidsGone(t *testing.T, pids []int, timeout time.Duration) {
	t.Helper()
	if _, err := exec.LookPath("tasklist"); err != nil {
		t.Log("không có tasklist — bỏ qua kiểm tra java process")
		return
	}
	if len(pids) == 0 {
		t.Fatal("assertJavaPidsGone được gọi với danh sách rỗng — verifier vô nghĩa")
	}
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		alive := javaPids()
		var left []int
		for _, pid := range pids {
			if alive[pid] {
				left = append(left, pid)
			}
		}
		if len(left) == 0 {
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Fatalf("java pids %v vẫn sống sau %s — JVM chưa bị kill", pids, timeout)
}

// waitJobStatus polls GetJob until the desired status is reached or deadline expires.
func waitJobStatus(t *testing.T, store distributed.Store, jobID string,
	want distributed.JobStatus, timeout time.Duration) *distributed.Job {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		j, err := store.GetJob(jobID)
		if err == nil && j != nil && j.Status == want {
			return j
		}
		time.Sleep(200 * time.Millisecond)
	}
	j, _ := store.GetJob(jobID)
	if j == nil {
		t.Fatalf("job %s không đọc được sau %s", jobID, timeout)
	}
	t.Fatalf("job %s không đạt status %s trong %s (hiện %s)", jobID, want, timeout, j.Status)
	return nil
}

// expireTicker simulates the coordinator's lease-expiry loop (in production
// this lives in main.go; Coordinator does not run it in the background).
func expireTicker(ctx context.Context, store distributed.Store, interval time.Duration) {
	go func() {
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-t.C:
				_, _ = store.ExpireLeases(now)
			}
		}
	}()
}

// ---------- P1-1: unhealthy SUT → client must report FAIL honestly ----------

// Expected: SUT returns 500 / slow responses → analyze_results reports errors,
// check_slo returns passed=false with thresholds INTACT (not relaxed), and the
// JTL verifier confirms samples actually failed/slowed.
func TestClientE2ESUTFailureHonest(t *testing.T) {
	requireJMeter(t)
	sut := newSUTServer(t, 500, 0)
	workdir := tempWorkdir(t)
	t.Setenv("JMETER_MCP_WORKDIR", workdir)
	t.Setenv("JMETER_MCP_ALLOWED_HOSTS", sut.host)
	sess := newClientSession(t)
	defer sess.done()

	create := sess.call("create_test_plan", "fail500.jmx 2t×2loops", func() map[string]any {
		return jmserver.CreateTestPlan(map[string]any{
			"file_name": "fail500.jmx", "host": sut.host,
			"protocol": "http", "port": float64(sut.port),
			"num_threads": 2, "ramp_time_sec": 1, "loops": 2,
			"requests": []any{map[string]any{
				"name": "GET /", "path": "/", "method": "GET"}},
		})
	})
	if ok, _ := create["ok"].(bool); !ok {
		t.Fatalf("create_test_plan: %v", create)
	}
	jmxPath, _ := create["path"].(string)

	run := sess.call("run_test", "fail500.jmx", func() map[string]any {
		return jmserver.RunTest(map[string]any{
			"jmx_file": jmxPath, "timeout_sec": 120})
	})
	// JMeter exits 0 even when samples fail — ok reflects process exit, not SLO.
	if ok, _ := run["ok"].(bool); !ok {
		t.Fatalf("run_test: %v", run)
	}
	jtlPath, _ := run["jtlPath"].(string)
	if jtlPath == "" {
		t.Fatal("không có jtlPath")
	}

	res := sess.call("analyze_results", "fail500.jtl", func() map[string]any {
		return jmserver.AnalyzeResults(map[string]any{"jtl_file": jtlPath})
	})
	if ok, _ := res["ok"].(bool); !ok {
		t.Fatalf("analyze_results: %v", res)
	}
	total, _ := res["total"].(map[string]any)
	if n, _ := jnum(total["sampleCount"]); n != 4 {
		t.Fatalf("sampleCount=%v, want 4", n)
	}
	if e, _ := jnum(total["errorCount"]); e != 4 {
		t.Fatalf("errorCount=%v, want 4 (SUT 500)", e)
	}

	// Independent verifier: JTL actually has all failed samples.
	samples := loadJTLSamples(t, jtlPath)
	if len(samples) != 4 {
		t.Fatalf("verifier: %d samples, want 4", len(samples))
	}
	for i, s := range samples {
		if s.Success {
			t.Fatalf("verifier: sample %d success=true dù SUT 500", i)
		}
	}

	// SLO: errorPct=0 → must FAIL, returned threshold must stay 0 (unmodified).
	slo := sess.call("check_slo", "max_error_pct=0", func() map[string]any {
		return jmserver.CheckSlo(map[string]any{
			"jtl_file": jtlPath, "max_error_pct": float64(0)})
	})
	if ok, _ := slo["ok"].(bool); !ok {
		t.Fatalf("check_slo: %v", slo)
	}
	if passed, _ := slo["passed"].(bool); passed {
		t.Fatalf("check_slo passed=true dù errorPct=100%%: %v", slo)
	}
	// Direct Go check_slo returns []map[string]any (not []any as over wire JSON) —
	// normalize both forms.
	checks := asCheckMaps(slo["checks"])
	if len(checks) == 0 {
		t.Fatalf("check_slo không trả checks: %v", slo)
	}
	for _, m := range checks {
		if th, _ := jnum(m["threshold"]); th != 0 {
			t.Fatalf("threshold bị thay đổi: %v (client không được nới ngưỡng)", m)
		}
		if m["passed"] == true {
			t.Fatalf("check errorPct passed=true: %v", m)
		}
	}

	// --- variant: slow SUT → p95 exceeds threshold → FAIL ---
	sut.set(200, 400*time.Millisecond)
	create2 := sess.call("create_test_plan", "slow.jmx 1t×3loops", func() map[string]any {
		return jmserver.CreateTestPlan(map[string]any{
			"file_name": "slow.jmx", "host": sut.host,
			"protocol": "http", "port": float64(sut.port),
			"num_threads": 1, "ramp_time_sec": 1, "loops": 3,
			"requests": []any{map[string]any{
				"name": "GET /slow", "path": "/slow", "method": "GET"}},
		})
	})
	if ok, _ := create2["ok"].(bool); !ok {
		t.Fatalf("create_test_plan slow: %v", create2)
	}
	run2 := sess.call("run_test", "slow.jmx", func() map[string]any {
		return jmserver.RunTest(map[string]any{
			"jmx_file": create2["path"], "timeout_sec": 120})
	})
	jtl2, _ := run2["jtlPath"].(string)
	if jtl2 == "" {
		t.Fatalf("run2 thiếu jtlPath: %v", run2)
	}
	slo2 := sess.call("check_slo", "max_p95_ms=50", func() map[string]any {
		return jmserver.CheckSlo(map[string]any{
			"jtl_file": jtl2, "max_p95_ms": float64(50)})
	})
	if passed, _ := slo2["passed"].(bool); passed {
		t.Fatalf("check_slo passed=true dù p95~400ms > 50ms: %v", slo2)
	}
	// Verifier: samples are actually slow (>300ms elapsed).
	slowSamples := loadJTLSamples(t, jtl2)
	for _, s := range slowSamples {
		if s.ElapsedMs < 300 {
			t.Fatalf("verifier: sample elapsed=%dms < 300 — SUT delay không ăn?", s.ElapsedMs)
		}
	}
}

// ---------- P1-2: timeout / mid-run cancel / disconnect ----------

// Expected: run exceeds timeout → timedOut + JVM killed (no lingering java, slot
// released); ctx cancel (client disconnect) → run stops early, JVM dies,
// semaphore does not leak → subsequent runs still succeed.
func TestClientE2ETimeoutAndCancel(t *testing.T) {
	requireJMeter(t)
	sut := newSUTServer(t, 200, 50*time.Millisecond)
	workdir := tempWorkdir(t)
	t.Setenv("JMETER_MCP_WORKDIR", workdir)
	t.Setenv("JMETER_MCP_ALLOWED_HOSTS", sut.host)
	sess := newClientSession(t)
	defer sess.done()

	create := sess.call("create_test_plan", "long.jmx duration=120", func() map[string]any {
		return jmserver.CreateTestPlan(map[string]any{
			"file_name": "long.jmx", "host": sut.host,
			"protocol": "http", "port": float64(sut.port),
			"num_threads": 2, "ramp_time_sec": 1, "loops": -1, "duration_sec": 120,
			"requests": []any{map[string]any{
				"name": "GET /", "path": "/", "method": "GET"}},
		})
	})
	if ok, _ := create["ok"].(bool); !ok {
		t.Fatalf("create_test_plan: %v", create)
	}
	jmxPath, _ := create["path"].(string)

	// --- timeout_sec=8 on a 120s plan ---
	before := javaPids()
	goroutinesBefore := runtime.NumGoroutine()
	timeoutOut := sess.call("run_test", "timeout_sec=8", func() map[string]any {
		return jmserver.RunTest(map[string]any{
			"jmx_file": jmxPath, "timeout_sec": 8})
	})
	if ok, _ := timeoutOut["ok"].(bool); ok {
		t.Fatalf("run phải fail vì timeout: %v", timeoutOut)
	}
	if to, _ := timeoutOut["timedOut"].(bool); !to {
		t.Fatalf("timedOut phải true: %v", timeoutOut)
	}
	assertNoLingeringJava(t, before)

	// --- mid-run ctx cancel (MCP client disconnect) ---
	// Snapshot counters BEFORE the new run: the prior timeout run already sent hits,
	// so wait for hits to INCREASE and a new JVM to appear before cancelling — never
	// cancel before the JVM actually generates load.
	hitsBeforeCancel := sut.hits.Load()
	javaBeforeCancel := javaPids()
	ctx, cancel := context.WithCancel(context.Background())
	type runResult struct{ out map[string]any }
	done := make(chan runResult, 1)
	go func() {
		done <- runResult{out: jmserver.RunTestContext(ctx, map[string]any{
			"jmx_file": jmxPath, "timeout_sec": 120})}
	}()
	deadline := time.Now().Add(60 * time.Second)
	var newJava []int
	hasTasklist := execLookPathTasklist()
	for time.Now().Before(deadline) {
		// This run's JVM must have started (new java pid on Windows) AND hits must have
		// increased relative to the pre-cancel baseline.
		for pid := range javaPids() {
			if !javaBeforeCancel[pid] {
				newJava = append(newJava, pid)
			}
		}
		if (!hasTasklist || len(newJava) > 0) && sut.hits.Load() >= hitsBeforeCancel+3 {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if (hasTasklist && len(newJava) == 0) || sut.hits.Load() < hitsBeforeCancel+3 {
		t.Fatalf("JVM lượt cancel không chạy/phát tải: java=%v hits %d→%d",
			newJava, hitsBeforeCancel, sut.hits.Load())
	}
	cancel()
	var cancelOut map[string]any
	select {
	case r := <-done:
		cancelOut = r.out
	case <-time.After(90 * time.Second):
		t.Fatal("RunTestContext không trả về sau khi ctx cancel")
	}
	// Record in call log manually (call runs in a goroutine).
	sess.mu.Lock()
	sess.calls = append(sess.calls, clientCall{
		Tool: "run_test(ctx-cancel)", Detail: "client disconnect giữa chừng",
		Dur: 0, OK: cancelOut["ok"] == true})
	sess.mu.Unlock()
	if ok, _ := cancelOut["ok"].(bool); ok {
		t.Fatalf("run sau cancel phải fail: %v", cancelOut)
	}
	assertNoLingeringJava(t, before)

	// Slot must be released: a quick follow-up run must succeed.
	quick := sess.call("create_test_plan", "quick.jmx 1t×1loop", func() map[string]any {
		return jmserver.CreateTestPlan(map[string]any{
			"file_name": "quick.jmx", "host": sut.host,
			"protocol": "http", "port": float64(sut.port),
			"num_threads": 1, "ramp_time_sec": 1, "loops": 1,
			"requests": []any{map[string]any{
				"name": "GET /", "path": "/", "method": "GET"}},
		})
	})
	if ok, _ := quick["ok"].(bool); !ok {
		t.Fatalf("create quick: %v", quick)
	}
	quickRun := sess.call("run_test", "quick.jmx (slot reuse)", func() map[string]any {
		return jmserver.RunTest(map[string]any{
			"jmx_file": quick["path"], "timeout_sec": 120})
	})
	if ok, _ := quickRun["ok"].(bool); !ok {
		t.Fatalf("run sau timeout/cancel phải chiếm được slot: %v", quickRun)
	}

	// Goroutines must not accumulate unboundedly (generous slack for httptest/JVM shim).
	goroutinesAfter := runtime.NumGoroutine()
	if goroutinesAfter > goroutinesBefore+30 {
		t.Fatalf("goroutines tăng %d → %d sau timeout/cancel — rò rỉ?",
			goroutinesBefore, goroutinesAfter)
	}
}

// ---------- P1-3: distributed failure modes ----------

// distFixture bundles coordinator + artifact store + client for distributed scenarios.
type distFixture struct {
	store     distributed.Store
	artifacts *distributed.FileArtifactStore
	coord     *distributed.Coordinator
	srv       *httptest.Server
	client    *distributed.Client
}

func newDistFixture(t *testing.T, store distributed.Store) *distFixture {
	t.Helper()
	artRoot := tempWorkdir(t)
	artifacts, err := distributed.NewFileArtifactStore(
		filepath.Join(artRoot, "art"), 1<<30)
	if err != nil {
		t.Fatal(err)
	}
	coord := distributed.NewCoordinator(store)
	coord.Artifacts = artifacts
	srv := httptest.NewServer(coord.Handler())
	t.Cleanup(srv.Close)
	return &distFixture{
		store: store, artifacts: artifacts, coord: coord, srv: srv,
		client: &distributed.Client{BaseURL: srv.URL, Timeout: 30 * time.Second},
	}
}

// contentKey builds inputs/<tenant>/<sha256>/<name> as expected by coordinator
// (submit rejects non-content-addressed "inputs/" keys). Tenant is "anonymous"
// because the fixture disables auth (nil principal = admin dev mode).
func contentKey(name string, data []byte) string {
	sum := sha256.Sum256(data)
	return distributed.InputArtifactKey("anonymous", name, hex.EncodeToString(sum[:]))
}

// uploadJMX puts a real JMeter plan into the artifact store and returns its ArtifactRef.
func uploadJMX(t *testing.T, f *distFixture, jmxPath, key string) distributed.ArtifactRef {
	t.Helper()
	data, err := os.ReadFile(jmxPath)
	if err != nil {
		t.Fatal(err)
	}
	ref, err := f.artifacts.Put(context.Background(), key, bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	return ref
}

func requireJMeter(t *testing.T) string {
	t.Helper()
	exe, err := runner.FindJmeter("")
	if err != nil {
		t.Skipf("JMeter not available: %v", err)
	}
	return exe
}

// realExecutor creates a real JMeterExecutor (JMeter subprocess) like the worker binary.
func realExecutor(t *testing.T, f *distFixture, workRoot string) distributed.Executor {
	t.Helper()
	exe := requireJMeter(t)
	hc := &http.Client{Timeout: 60 * time.Second}
	artClient := &distributed.Client{
		BaseURL: f.srv.URL, Timeout: 30 * time.Second, HTTPClient: hc,
	}
	return (&distributed.JMeterExecutor{
		Artifacts: &distributed.HTTPArtifactStore{
			Client: artClient, Timeout: 60 * time.Second},
		WorkRoot:  workRoot,
		JMeterBin: exe,
		MaxBytes:  1 << 30,
	}).Execute
}

// Expected: worker "dies" mid-run (agent ctx cancel) → heartbeat stops →
// lease expires → job requeues; old attempt's completion is rejected; a new
// worker claims attempt 2 and writes artifacts to run-<new gen> without
// overwriting the dead run.
func TestClientE2EWorkerDeathRequeue(t *testing.T) {
	requireJMeter(t)
	sut := newSUTServer(t, 200, 80*time.Millisecond)
	workdir := tempWorkdir(t)
	t.Setenv("JMETER_MCP_WORKDIR", workdir)
	t.Setenv("JMETER_MCP_ALLOWED_HOSTS", sut.host)

	// Plan runs ~25s — long enough to kill the worker mid-run.
	create := jmserver.CreateTestPlan(map[string]any{
		"file_name": "death.jmx", "host": sut.host,
		"protocol": "http", "port": float64(sut.port),
		"num_threads": 1, "ramp_time_sec": 1, "loops": -1, "duration_sec": 25,
		"requests": []any{map[string]any{
			"name": "GET /", "path": "/", "method": "GET"}},
	})
	if ok, _ := create["ok"].(bool); !ok {
		t.Fatalf("create_test_plan: %v", create)
	}
	jmxPath, _ := create["path"].(string)

	store := distributed.NewMemoryStore(3 * time.Second)
	f := newDistFixture(t, store)
	jmxData, err := os.ReadFile(jmxPath)
	if err != nil {
		t.Fatal(err)
	}
	ref := uploadJMX(t, f, jmxPath, contentKey("death.jmx", jmxData))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	expireTicker(ctx, store, 200*time.Millisecond)

	job, _, err := f.client.Submit(ctx, distributed.SubmitJobRequest{
		Spec: distributed.JobSpec{
			JMXArtifact: ref, TimeoutSec: 120,
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Worker 1: real JMeterExecutor, slots=1. Snapshot baseline java PIDs BEFORE
	// so we only count JVMs spawned by this run (avoiding unrelated java processes).
	javaBefore := javaPids()
	agentCtx1, stopAgent1 := context.WithCancel(ctx)
	agentDone1 := make(chan error, 1)
	go func() {
		agentDone1 <- (&distributed.Agent{
			Client: f.client,
			Registration: distributed.RegisterWorkerRequest{
				ID: "w-dead", Capabilities: distributed.WorkerCapabilities{Slots: 1}},
			Execute:           realExecutor(t, f, filepath.Join(workdir, "w1")),
			PollInterval:      100 * time.Millisecond,
			HeartbeatInterval: 100 * time.Millisecond,
		}).Run(agentCtx1)
	}()

	// Wait for the job to be claimed and JMeter to start sending requests.
	var claimed *distributed.Job
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		j, err := store.GetJob(job.ID)
		if err == nil && j.WorkerID == "w-dead" && j.LeaseToken != "" {
			claimed = j
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if claimed == nil {
		t.Fatal("job không được worker claim")
	}
	staleToken, staleAttempt := claimed.LeaseToken, claimed.Attempt
	for time.Now().Before(deadline) && sut.hits.Load() < 3 {
		time.Sleep(200 * time.Millisecond)
	}
	if sut.hits.Load() < 3 {
		t.Fatal("JMeter không chạy — không test được worker death")
	}

	// "Worker dead": stop agent → heartbeat stops → JVM killed via ctx.
	// runPids = java PIDs appearing after javaBefore — this run's JVM.
	var runPids []int
	for pid := range javaPids() {
		if !javaBefore[pid] {
			runPids = append(runPids, pid)
		}
	}
	stopAgent1()
	<-agentDone1
	assertJavaPidsGone(t, runPids, 30*time.Second)

	// Lease expires → job must return to queued (requeue), not terminal.
	requeued := waitJobStatus(t, store, job.ID, distributed.StatusQueued, 30*time.Second)
	if requeued.Attempt != staleAttempt {
		t.Fatalf("attempt sau requeue=%d, want %d", requeued.Attempt, staleAttempt)
	}

	// Old attempt's completion must be rejected (409 conflict).
	_, err = f.client.Complete(ctx, job.ID, distributed.CompleteJobRequest{
		WorkerID: "w-dead", Attempt: staleAttempt,
		LeaseToken: staleToken, Status: distributed.StatusSucceeded,
	})
	if err == nil {
		t.Fatal("stale completion không bị từ chối — claim cũ vẫn hoàn tất được job")
	}
	if code := distributed.HTTPStatus(err); code != http.StatusConflict {
		t.Fatalf("stale completion status=%d, want 409 (err=%v)", code, err)
	}
	// Job must not be marked succeeded by the stale completion.
	cur, _ := store.GetJob(job.ID)
	if cur.Status == distributed.StatusSucceeded {
		t.Fatal("stale completion đã đánh dấu job succeeded")
	}

	// Worker 2 reclaims → runs to completion → succeeded, generation incremented.
	agentCtx2, stopAgent2 := context.WithCancel(ctx)
	defer stopAgent2()
	agentDone2 := make(chan error, 1)
	go func() {
		agentDone2 <- (&distributed.Agent{
			Client: f.client,
			Registration: distributed.RegisterWorkerRequest{
				ID: "w-alive", Capabilities: distributed.WorkerCapabilities{Slots: 1}},
			Execute:           realExecutor(t, f, filepath.Join(workdir, "w2")),
			PollInterval:      100 * time.Millisecond,
			HeartbeatInterval: 100 * time.Millisecond,
		}).Run(agentCtx2)
	}()

	done := waitJobStatus(t, store, job.ID, distributed.StatusSucceeded, 120*time.Second)
	if done.Attempt != staleAttempt+1 {
		t.Fatalf("attempt cuối=%d, want %d", done.Attempt, staleAttempt+1)
	}
	if done.Generation < 2 {
		t.Fatalf("generation=%d, want >=2 sau requeue", done.Generation)
	}
	// Artifact namespace: successful execution output must reside under the new
	// run-<generation> — must not overwrite the dead run's keys.
	if len(done.Artifacts) == 0 {
		t.Fatal("job succeeded nhưng không có artifact")
	}
	wantPrefix := fmt.Sprintf("jobs/%s/run-%d/", job.ID, done.Generation)
	for _, a := range done.Artifacts {
		if !strings.HasPrefix(a.Key, wantPrefix) {
			t.Fatalf("artifact key %q không thuộc namespace %q — ghi đè run cũ?",
				a.Key, wantPrefix)
		}
	}
	// No two artifacts may share the same key (immutable store).
	seen := map[string]bool{}
	for _, a := range done.Artifacts {
		if seen[a.Key] {
			t.Fatalf("artifact key trùng: %s", a.Key)
		}
		seen[a.Key] = true
	}
	stopAgent2()
	<-agentDone2
}

// Expected: /claim response delayed past lease → job already requeued before
// worker receives claim → heartbeat reports lost → execution cancelled, completion
// rejected; next (fast) claim runs normally and job succeeds on the new
// attempt — an expired claim MUST NOT complete the job.
func TestClientE2EExpiredClaimNotExecuted(t *testing.T) {
	store := distributed.NewMemoryStore(1200 * time.Millisecond)
	f := newDistFixture(t, store)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	expireTicker(ctx, store, 100*time.Millisecond)

	dummyJMX := []byte(`<jmeterTestPlan version="1.2"/>`)
	job, _, err := f.client.Submit(ctx, distributed.SubmitJobRequest{
		Spec: distributed.JobSpec{
			JMXArtifact: distributed.ArtifactRef{
				Key:    contentKey("x.jmx", dummyJMX),
				Name:   "x.jmx",
				SHA256: fmt.Sprintf("%x", sha256.Sum256(dummyJMX)),
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Mock executor: records every execution. An expired claim must NOT execute —
	// the agent must log worker.claim_expired and skip it; only the next claim runs.
	var execMu sync.Mutex
	type execRecord struct {
		jobID string
		att   int
		gen   int
	}
	var execs []execRecord
	execute := func(jobCtx context.Context, j distributed.Job) ([]distributed.ArtifactRef, error) {
		execMu.Lock()
		execs = append(execs, execRecord{jobID: j.ID, att: j.Attempt, gen: j.Generation})
		execMu.Unlock()
		select {
		case <-jobCtx.Done():
			return nil, jobCtx.Err()
		case <-time.After(300 * time.Millisecond):
			return []distributed.ArtifactRef{{
				Key:  fmt.Sprintf("jobs/%s/run-%d/run.jtl", j.ID, j.Generation),
				Name: "run.jtl",
			}}, nil
		}
	}
	// Agent logger: must observe worker.claim_expired — proof that the first
	// claim actually expired (without delay taking effect, the test would pass vacuously).
	var logMu sync.Mutex
	var agentEvents []string
	agentLogger := func(event string, attrs ...any) {
		logMu.Lock()
		agentEvents = append(agentEvents, event)
		logMu.Unlock()
	}

	// Transport delays the first /claim RESPONSE: server assigns the job upon
	// handling the request (lease starts then) while client receives claim after 2s —
	// past the 1.2s lease, so the job has already requeued before worker executes.
	var slowOnce atomic.Bool
	slowTransport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		resp, err := http.DefaultTransport.RoundTrip(req)
		if strings.Contains(req.URL.Path, "/claim") && slowOnce.CompareAndSwap(false, true) {
			time.Sleep(2 * time.Second)
		}
		return resp, err
	})
	slowClient := &distributed.Client{
		BaseURL: f.srv.URL, Timeout: 30 * time.Second,
		HTTPClient: &http.Client{Transport: slowTransport},
	}

	agentCtx, stopAgent := context.WithCancel(ctx)
	defer stopAgent()
	agentDone := make(chan error, 1)
	go func() {
		agentDone <- (&distributed.Agent{
			Client: slowClient,
			Registration: distributed.RegisterWorkerRequest{
				ID: "w-slow", Capabilities: distributed.WorkerCapabilities{Slots: 1}},
			Execute:           execute,
			PollInterval:      100 * time.Millisecond,
			HeartbeatInterval: 100 * time.Millisecond,
			Logger:            agentLogger,
		}).Run(agentCtx)
	}()

	done := waitJobStatus(t, store, job.ID, distributed.StatusSucceeded, 60*time.Second)
	execMu.Lock()
	t.Logf("execs=%+v finalJob attempt=%d gen=%d", execs, done.Attempt, done.Generation)
	execMu.Unlock()
	if done.Attempt < 2 {
		t.Fatalf("job succeeded ở attempt=%d — claim hết hạn đã hoàn tất job?", done.Attempt)
	}
	// First claim expired → worker.claim_expired must appear in logs.
	logMu.Lock()
	var sawExpired bool
	for _, e := range agentEvents {
		if e == "worker.claim_expired" {
			sawExpired = true
		}
	}
	logMu.Unlock()
	if !sawExpired {
		t.Fatalf("không thấy worker.claim_expired — claim hết hạn không bị phát hiện? events=%v",
			agentEvents)
	}
	// Expired claim must NOT Execute: exactly 1 execution (retry attempt 2).
	execMu.Lock()
	defer execMu.Unlock()
	if len(execs) != 1 {
		t.Fatalf("execs=%d — claim hết hạn đã chạy Execute?", len(execs))
	}
	if execs[0].att < 2 || execs[0].gen < 2 {
		t.Fatalf("execution chạy ở attempt=%d gen=%d — phải là retry mới",
			execs[0].att, execs[0].gen)
	}
	stopAgent()
	<-agentDone
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// Expected: coordinator "restart" (SQLite store closed/reopened, new server) →
// previously queued job persists and is completed by a new worker —
// state is durable across restarts.
func TestClientE2ECoordinatorRestart(t *testing.T) {
	dbPath := filepath.Join(tempWorkdir(t), "coord.db")
	lease := time.Minute

	store1, err := distributed.OpenSQLiteStore(dbPath, lease)
	if err != nil {
		t.Fatal(err)
	}
	artRoot := tempWorkdir(t)
	artifacts1, err := distributed.NewFileArtifactStore(
		filepath.Join(artRoot, "art"), 1<<30)
	if err != nil {
		t.Fatal(err)
	}
	coord1 := distributed.NewCoordinator(store1)
	coord1.Artifacts = artifacts1
	srv1 := httptest.NewServer(coord1.Handler())
	client1 := &distributed.Client{BaseURL: srv1.URL, Timeout: 30 * time.Second}
	// Safe cleanup if the test fails fatally before the manual "restart".
	var closed1 sync.Once
	t.Cleanup(func() { closed1.Do(func() { srv1.Close(); store1.Close() }) })

	dummyJMX := []byte(`<jmeterTestPlan version="1.2"/>`)
	job, _, err := client1.Submit(context.Background(), distributed.SubmitJobRequest{
		Spec: distributed.JobSpec{
			JMXArtifact: distributed.ArtifactRef{
				Key:    contentKey("p.jmx", dummyJMX),
				Name:   "p.jmx",
				SHA256: fmt.Sprintf("%x", sha256.Sum256(dummyJMX)),
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	// "Restart": close server + store, reopen on the same DB file.
	closed1.Do(func() { srv1.Close(); _ = store1.Close() })

	store2, err := distributed.OpenSQLiteStore(dbPath, lease)
	if err != nil {
		t.Fatal(err)
	}
	defer store2.Close()
	artifacts2, err := distributed.NewFileArtifactStore(
		filepath.Join(artRoot, "art"), 1<<30)
	if err != nil {
		t.Fatal(err)
	}
	coord2 := distributed.NewCoordinator(store2)
	coord2.Artifacts = artifacts2
	srv2 := httptest.NewServer(coord2.Handler())
	defer srv2.Close()
	client2 := &distributed.Client{BaseURL: srv2.URL, Timeout: 30 * time.Second}

	// Job must remain intact after restart.
	got, err := store2.GetJob(job.ID)
	if err != nil || got.Status != distributed.StatusQueued {
		t.Fatalf("job sau restart: %+v err=%v", got, err)
	}

	// New worker (fast mock executor) claims and completes the existing job.
	artClient := &distributed.Client{BaseURL: srv2.URL, Timeout: 30 * time.Second}
	artStore := &distributed.HTTPArtifactStore{Client: artClient, Timeout: 10 * time.Second}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	agentDone := make(chan error, 1)
	go func() {
		agentDone <- (&distributed.Agent{
			Client: client2,
			Registration: distributed.RegisterWorkerRequest{
				ID:           "w-after-restart",
				Capabilities: distributed.WorkerCapabilities{Slots: 1}},
			Execute: func(ctx context.Context, j distributed.Job) ([]distributed.ArtifactRef, error) {
				ref, err := artStore.Put(ctx,
					fmt.Sprintf("jobs/%s/run-%d/run.jtl", j.ID, j.Generation),
					strings.NewReader("timeStamp,elapsed,label\n1,10,x\n"))
				if err != nil {
					return nil, err
				}
				return []distributed.ArtifactRef{ref}, nil
			},
			PollInterval:      50 * time.Millisecond,
			HeartbeatInterval: 50 * time.Millisecond,
		}).Run(ctx)
	}()

	done := waitJobStatus(t, store2, job.ID, distributed.StatusSucceeded, 30*time.Second)
	if done.ID != job.ID {
		t.Fatalf("job khác được xử lý: %s", done.ID)
	}
	cancel()
	<-agentDone
}

// ---------- P2-4: complex plan + policy still enforced ----------

// Expected: multi-group scenario_groups (closed model), POST + body, jsonpath
// assertion + extractor → exact sample count, 0 errors; meanwhile policy cap
// (JMETER_MCP_MAX_THREADS) still blocks create_test_plan above the limit.
func TestClientE2EComplexPlanAndPolicy(t *testing.T) {
	requireJMeter(t)
	sut := newSUTServer(t, 200, 0)
	workdir := tempWorkdir(t)
	t.Setenv("JMETER_MCP_WORKDIR", workdir)
	t.Setenv("JMETER_MCP_ALLOWED_HOSTS", sut.host)
	sess := newClientSession(t)
	defer sess.done()

	planArgs := func(fileName string) map[string]any {
		return map[string]any{
			"file_name": fileName, "host": sut.host,
			"protocol": "http", "port": float64(sut.port),
			"scenario_groups": []any{
				map[string]any{
					"name": "readers", "model": "closed",
					"num_threads": 2, "ramp_time_sec": 1, "loops": 2,
					"requests": []any{map[string]any{
						"name": "GET /data", "path": "/data", "method": "GET",
						"assertions": []any{map[string]any{
							"kind": "jsonpath", "json_path": "$.ok",
							"expected_value": "true"}},
						"extractors": []any{map[string]any{
							"kind": "json", "json_path": "$.id",
							"ref_name": "RID"}},
					}},
				},
				map[string]any{
					"name": "writers", "model": "closed",
					"num_threads": 1, "ramp_time_sec": 1, "loops": 2,
					"requests": []any{map[string]any{
						"name": "POST /api", "path": "/api", "method": "POST",
						"body": `{"x":1}`,
						"assertions": []any{map[string]any{
							"kind": "response", "field": "code",
							"match": "equals", "patterns": []any{"200"}}},
					}},
				},
			},
		}
	}

	// Policy: peak = 2+1 = 3 threads; cap=2 → create must be blocked.
	t.Setenv("JMETER_MCP_MAX_THREADS", "2")
	blocked := sess.call("create_test_plan", "cap=2 peak=3", func() map[string]any {
		return jmserver.CreateTestPlan(planArgs("capped.jmx"))
	})
	if ok, _ := blocked["ok"].(bool); ok {
		t.Fatalf("create_test_plan vượt MAX_THREADS=2 vẫn qua: %v", blocked)
	}
	// Remove cap → create succeeds.
	t.Setenv("JMETER_MCP_MAX_THREADS", "")
	create := sess.call("create_test_plan", "complex.jmx 2 groups", func() map[string]any {
		return jmserver.CreateTestPlan(planArgs("complex.jmx"))
	})
	if ok, _ := create["ok"].(bool); !ok {
		t.Fatalf("create_test_plan: %v", create)
	}
	jmxPath, _ := create["path"].(string)

	run := sess.call("run_test", "complex.jmx", func() map[string]any {
		return jmserver.RunTest(map[string]any{
			"jmx_file": jmxPath, "timeout_sec": 180})
	})
	if ok, _ := run["ok"].(bool); !ok {
		t.Fatalf("run_test: %v", run)
	}
	jtlPath, _ := run["jtlPath"].(string)

	res := sess.call("analyze_results", "complex.jtl", func() map[string]any {
		return jmserver.AnalyzeResults(map[string]any{"jtl_file": jtlPath})
	})
	if ok, _ := res["ok"].(bool); !ok {
		t.Fatalf("analyze_results: %v", res)
	}
	total, _ := res["total"].(map[string]any)
	// readers 2t×2loops=4 + writers 1t×2loops=2 → 6 samples.
	if n, _ := jnum(total["sampleCount"]); n != 6 {
		t.Fatalf("sampleCount=%v, want 6 (4 readers + 2 writers)", n)
	}
	if e, _ := jnum(total["errorCount"]); e != 0 {
		t.Fatalf("errorCount=%v — assertion/extractor làm fail?", e)
	}
	// Verifier: JTL contains both distinct labels (GET /data, POST /api).
	samples := loadJTLSamples(t, jtlPath)
	labels := map[string]int{}
	for _, s := range samples {
		labels[s.Label]++
		if !s.Success {
			t.Fatalf("verifier: sample %q fail", s.Label)
		}
	}
	if labels["GET /data"] != 4 || labels["POST /api"] != 2 {
		t.Fatalf("verifier labels=%v, want GET /data=4 POST /api=2", labels)
	}
}

// ---------- P2-5: jobs exceeding slots — proper queuing, no resource leaks ----------

// Expected: 3 jobs submitted together for a slots=1 worker (real JMeterExecutor,
// minimal plan) → run sequentially, all 3 succeed; unique artifact keys;
// no lingering goroutines/java processes afterward.
func TestClientE2EQueueOverflow(t *testing.T) {
	requireJMeter(t)
	sut := newSUTServer(t, 200, 0)
	workdir := tempWorkdir(t)
	t.Setenv("JMETER_MCP_WORKDIR", workdir)
	t.Setenv("JMETER_MCP_ALLOWED_HOSTS", sut.host)

	create := jmserver.CreateTestPlan(map[string]any{
		"file_name": "tiny.jmx", "host": sut.host,
		"protocol": "http", "port": float64(sut.port),
		"num_threads": 1, "ramp_time_sec": 1, "loops": 1,
		"requests": []any{map[string]any{
			"name": "GET /", "path": "/", "method": "GET"}},
	})
	if ok, _ := create["ok"].(bool); !ok {
		t.Fatalf("create_test_plan: %v", create)
	}
	jmxPath, _ := create["path"].(string)

	store := distributed.NewMemoryStore(time.Minute)
	f := newDistFixture(t, store)
	jmxData, err := os.ReadFile(jmxPath)
	if err != nil {
		t.Fatal(err)
	}
	ref := uploadJMX(t, f, jmxPath, contentKey("tiny.jmx", jmxData))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	goroutinesBefore := runtime.NumGoroutine()
	javaBefore := javaPids()

	const nJobs = 3
	jobs := make([]*distributed.Job, 0, nJobs)
	for i := 0; i < nJobs; i++ {
		job, _, err := f.client.Submit(ctx, distributed.SubmitJobRequest{
			Spec: distributed.JobSpec{
				JMXArtifact: ref, TimeoutSec: 120,
			},
			IdempotencyKey: fmt.Sprintf("queue-%d", i),
		})
		if err != nil {
			t.Fatal(err)
		}
		jobs = append(jobs, job)
	}

	agentDone := make(chan error, 1)
	go func() {
		agentDone <- (&distributed.Agent{
			Client: f.client,
			Registration: distributed.RegisterWorkerRequest{
				ID:           "w-queue",
				Capabilities: distributed.WorkerCapabilities{Slots: 1}},
			Execute:           realExecutor(t, f, filepath.Join(workdir, "wq")),
			PollInterval:      100 * time.Millisecond,
			HeartbeatInterval: 100 * time.Millisecond,
		}).Run(ctx)
	}()

	for i, job := range jobs {
		done := waitJobStatus(t, store, job.ID, distributed.StatusSucceeded, 180*time.Second)
		if done.Attempt != 1 {
			t.Fatalf("job %d attempt=%d — đáng lẽ chạy sạch lần đầu", i, done.Attempt)
		}
	}
	// Queue must drain completely: no job stuck in queued/active.
	for _, job := range jobs {
		cur, _ := store.GetJob(job.ID)
		if cur.Status != distributed.StatusSucceeded {
			t.Fatalf("job %s status=%s sau drain", job.ID, cur.Status)
		}
	}
	cancel()
	<-agentDone

	// Verifier: artifact keys across the 3 jobs are independent and non-overlapping.
	allKeys := map[string]string{}
	for _, job := range jobs {
		cur, _ := store.GetJob(job.ID)
		for _, a := range cur.Artifacts {
			if prev, dup := allKeys[a.Key]; dup {
				t.Fatalf("artifact key %s bị job %s và %s dùng chung", a.Key, prev, job.ID)
			}
			allKeys[a.Key] = job.ID
		}
	}
	if len(allKeys) == 0 {
		t.Fatal("không job nào có artifact")
	}

	// Resource: java clean, goroutines do not accumulate (generous slack).
	assertNoLingeringJava(t, javaBefore)
	if after := runtime.NumGoroutine(); after > goroutinesBefore+30 {
		t.Fatalf("goroutines %d → %d sau %d job — rò rỉ process/goroutine?",
			goroutinesBefore, after, nJobs)
	}
}
