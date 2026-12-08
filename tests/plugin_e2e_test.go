package tests

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neko-labs-hq/mcp-jmeter/internal/jtl"
	"github.com/neko-labs-hq/mcp-jmeter/internal/plugins"
	"github.com/neko-labs-hq/mcp-jmeter/internal/runner"
	server "github.com/neko-labs-hq/mcp-jmeter/internal/server"
)

// plugin_e2e_test.go — opt-in E2E harness for third-party JMeter plugins:
//
//	$env:MCP_JMETER_PLUGIN_E2E = "1"
//	go test ./tests -run TestPluginE2E -count=1 -v
//
// This is a release gate and does NOT run under default `go test ./...` because it
// requires JMeter + specific plugin JARs. On clean machines/CI, also set
// MCP_JMETER_PLUGIN_E2E_STRICT=1 to turn SKIPs (missing JMeter/plugin) into FAILs.
//
// Unlike structural JMX tests, this harness verifies real runtime SEMANTICS:
// achieved concurrency, RPS tracking the shaping curve, overlapping child requests,
// and JTL output matching the sampler configuration.

func pluginE2EEnabled(t *testing.T) {
	t.Helper()
	if os.Getenv("MCP_JMETER_PLUGIN_E2E") != "1" {
		t.Skip("plugin E2E là opt-in: đặt MCP_JMETER_PLUGIN_E2E=1")
	}
}

// pluginE2ESkip converts environment skips into failures in strict mode.
func pluginE2ESkip(t *testing.T, format string, args ...any) {
	t.Helper()
	if os.Getenv("MCP_JMETER_PLUGIN_E2E_STRICT") == "1" {
		t.Fatalf("PLUGIN_E2E strict: "+format, args...)
	}
	t.Skipf(format, args...)
}

// ---- SUT: HTTP server recording each request and server-side concurrency ----

type sutHit struct {
	path  string
	start time.Time
	end   time.Time
}

type pluginSUT struct {
	mu     sync.Mutex
	active int
	peak   int
	hits   []sutHit
	srv    *httptest.Server
}

func newPluginSUT(t *testing.T) *pluginSUT {
	t.Helper()
	s := &pluginSUT{}
	s.srv = httptest.NewServer(http.HandlerFunc(s.handle))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *pluginSUT) handle(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	ms := 0
	if v := r.URL.Query().Get("ms"); v != "" {
		fmt.Sscan(v, &ms)
	}
	s.mu.Lock()
	s.active++
	if s.active > s.peak {
		s.peak = s.active
	}
	s.mu.Unlock()
	if ms > 0 {
		time.Sleep(time.Duration(ms) * time.Millisecond)
	}
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprint(w, `{"ok":true}`)
	end := time.Now()
	s.mu.Lock()
	s.active--
	s.hits = append(s.hits, sutHit{path: r.URL.Path, start: start, end: end})
	s.mu.Unlock()
}

func (s *pluginSUT) stats() (hits int, peak int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.hits), s.peak
}

// hostPort splits the httptest URL into (host, port) for create_test_plan.
func (s *pluginSUT) hostPort(t *testing.T) (string, int64) {
	t.Helper()
	hostport := strings.TrimPrefix(s.srv.URL, "http://")
	host, portStr, err := net.SplitHostPort(hostport)
	if err != nil {
		t.Fatalf("SUT URL %q: %v", s.srv.URL, err)
	}
	var port int64
	if _, err := fmt.Sscan(portStr, &port); err != nil {
		t.Fatalf("SUT port %q: %v", portStr, err)
	}
	return host, port
}

// pluginE2ERun runs create_test_plan → run_test and returns (jmxPath, jtlPath). Fails
// if any step errors; every case asserts requiredPlugins contains pluginID.
func pluginE2ERun(t *testing.T, sut *pluginSUT, pluginID, fileName string, args map[string]any) (string, string) {
	t.Helper()
	host, port := sut.hostPort(t)
	base := map[string]any{
		"file_name": fileName, "host": host, "port": port, "protocol": "http",
	}
	for k, v := range args {
		base[k] = v
	}
	out := server.CreateTestPlan(base)
	if ok, _ := out["ok"].(bool); !ok {
		t.Fatalf("create_test_plan: %v", out)
	}
	rp, _ := out["requiredPlugins"].([]string)
	found := false
	for _, id := range rp {
		if id == pluginID {
			found = true
		}
	}
	if !found {
		t.Fatalf("requiredPlugins=%v thiếu %s", rp, pluginID)
	}
	r := server.RunTest(map[string]any{
		"jmx_file":    out["path"],
		"timeout_sec": 300,
	})
	if ok, _ := r["ok"].(bool); !ok {
		t.Fatalf("run_test: %v", r["error"])
	}
	if to, _ := r["timedOut"].(bool); to {
		t.Fatalf("run_test timed out — plugin không kết thúc đúng semantics")
	}
	jtlPath, _ := r["jtlPath"].(string)
	if jtlPath == "" {
		jtlPath, _ = r["jtl"].(string)
	}
	if jtlPath == "" {
		t.Fatalf("run_test không trả jtl path: %v", r)
	}
	return out["path"].(string), jtlPath
}

func loadJTL(t *testing.T, path string) []*jtl.Sample {
	t.Helper()
	samples, err := jtl.LoadSamples(path, jtl.MaxBytesDefault, true)
	if err != nil {
		t.Fatalf("LoadSamples %s: %v", path, err)
	}
	return samples
}

// javaPidsBefore/After checks for lingering JVMs after a run (Windows only; skipped elsewhere).
func assertNoNewJavaPids(t *testing.T, before map[int]bool) {
	t.Helper()
	if runtime.GOOS != "windows" {
		return
	}
	for pid := range javaPids() {
		if !before[pid] {
			t.Errorf("java.exe pid %d còn sót sau khi run kết thúc", pid)
		}
	}
}

func javaPidsSnapshot() map[int]bool {
	if runtime.GOOS != "windows" {
		return map[int]bool{}
	}
	return javaPids()
}

// ---- jpgc-casutg: staged concurrency ramp → hold → completion ----

func TestPluginE2ECasutg(t *testing.T) {
	pluginE2EEnabled(t)
	exe, err := runner.FindJmeter("")
	if err != nil {
		pluginE2ESkip(t, "không có JMeter: %v", err)
	}
	if st := plugins.ProbePlugin(exe, plugins.JPGC_CASUTG, nil, ""); st.Status != "available" {
		pluginE2ESkip(t, "jpgc-casutg không cài: %s", st.Status)
	}

	sut := newPluginSUT(t)
	workdir := tempWorkdir(t)
	t.Setenv("JMETER_MCP_WORKDIR", workdir)
	before := javaPidsSnapshot()

	_, jtlPath := pluginE2ERun(t, sut, "jpgc-casutg", "casutg_e2e.jmx", map[string]any{
		"scenario_groups": []any{map[string]any{
			"name":          "staged",
			"model":         "concurrency",
			"target_level":  4,
			"ramp_up_sec":   4,
			"steps":         4,
			"hold_sec":      6,
			"iterations":    40,
			"think_time_ms": 50,
			"requests": []any{map[string]any{
				"name": "GET /delay", "path": "/delay", "method": "GET",
				"params": map[string]any{"ms": "200"},
			}},
		}},
	})

	samples := loadJTL(t, jtlPath)
	if len(samples) == 0 {
		t.Fatal("JTL rỗng — casutg không sinh sample")
	}
	hits, peak := sut.stats()
	// target_level=4 threads, 200ms response + 50ms think → server-side concurrency
	// should approach 4 during hold. Allow slack of 1 for ramp/measurement.
	if peak < 3 {
		t.Fatalf("peak concurrency=%d, muốn >=3 (target_level=4)", peak)
	}
	if hits <= 0 {
		t.Fatal("SUT không nhận request nào")
	}
	assertNoNewJavaPids(t, before)
}

// Exercise the public planner defaults, not just a hand-built plugin payload.
// A bounded hold must terminate even when iterations was not supplied.
func TestPluginE2EPrepareConcurrencyLifecycle(t *testing.T) {
	pluginE2EEnabled(t)
	exe, err := runner.FindJmeter("")
	if err != nil {
		pluginE2ESkip(t, "JMeter unavailable: %v", err)
	}
	if status := plugins.ProbePlugin(exe, plugins.JPGC_CASUTG, nil, ""); status.Status != "available" {
		pluginE2ESkip(t, "jpgc-casutg unavailable: %s", status.Status)
	}
	sut := newPluginSUT(t)
	t.Setenv("JMETER_MCP_WORKDIR", tempWorkdir(t))
	before := javaPidsSnapshot()
	defer assertNoNewJavaPids(t, before)
	prepared := server.PrepareTestPlan(map[string]any{
		"name": "prepared-concurrency",
		"target": map[string]any{
			"base_url": sut.srv.URL,
			"requests": []any{map[string]any{
				"name": "delay", "method": "GET", "path": "/delay",
				"params": map[string]any{"ms": "100"}, "expected_status": 200,
			}},
		},
		"workload": map[string]any{
			"mode": "concurrency", "users": 2, "ramp_sec": 1, "steps": 1, "hold_sec": 2,
		},
	})
	if prepared["ok"] != true || prepared["ready"] != true {
		t.Fatalf("prepare: %v", prepared)
	}
	run := server.RunTest(map[string]any{
		"jmx_file": prepared["jmx_file"], "timeout_sec": 20, "heap_mb": 256,
	})
	if run["ok"] != true || run["timedOut"] == true {
		t.Fatalf("prepared concurrency plan did not terminate: %v", run)
	}
	samples := loadJTL(t, run["jtlPath"].(string))
	if len(samples) == 0 {
		t.Fatal("prepared plan produced no samples")
	}
	for _, sample := range samples {
		if !sample.Success || sample.ResponseCode != "200" {
			t.Fatalf("unexpected sample: %+v", sample)
		}
	}
}

// ---- jpgc-tst: JTL follows shaping curve per bucket ----

func TestPluginE2ETst(t *testing.T) {
	pluginE2EEnabled(t)
	exe, err := runner.FindJmeter("")
	if err != nil {
		pluginE2ESkip(t, "không có JMeter: %v", err)
	}
	if st := plugins.ProbePlugin(exe, plugins.JPGC_TST, nil, ""); st.Status != "available" {
		pluginE2ESkip(t, "jpgc-tst không cài: %s", st.Status)
	}

	sut := newPluginSUT(t)
	workdir := tempWorkdir(t)
	t.Setenv("JMETER_MCP_WORKDIR", workdir)
	before := javaPidsSnapshot()

	jmxPath, jtlPath := pluginE2ERun(t, sut, "jpgc-tst", "tst_e2e.jmx", map[string]any{
		"num_threads": 5,
		"ramp_up_sec": 0,
		"loops":       -1,
		// duration 19s < profile 20s: JMeter scheduler overshoots by ~0.5-1s, so
		// duration=20 yields samplesAfterProfile > 0 → postProfile fails. Clipping ~1s
		// off the profile tail still stays within the 30% tolerance.
		"duration_sec": 19,
		"throughput_shaping_schedule": []any{
			map[string]any{"start_rps": 4, "end_rps": 4, "duration_sec": 10},
			map[string]any{"start_rps": 10, "end_rps": 10, "duration_sec": 10},
		},
		"requests": []any{map[string]any{
			"name": "GET /delay", "path": "/delay", "method": "GET",
			"params": map[string]any{"ms": "50"},
		}},
	})

	// Evaluate JTL against the profile using check_throughput_profile's evaluator.
	prof := server.CheckThroughputProfile(map[string]any{
		"jmx_file":      jmxPath,
		"jtl_file":      jtlPath,
		"bucket_sec":    5,
		"tolerance_pct": 30,
	})
	if ok, _ := prof["ok"].(bool); !ok {
		t.Fatalf("check_throughput_profile lỗi: %v", prof["error"])
	}
	if passed, _ := prof["passed"].(bool); !passed {
		t.Fatalf("RPS không bám profile: %v", prof)
	}
	assertNoNewJavaPids(t, before)
}

// ---- bzm-parallel: real overlapping children + count_limit + parent ----

func TestPluginE2EParallel(t *testing.T) {
	pluginE2EEnabled(t)
	exe, err := runner.FindJmeter("")
	if err != nil {
		pluginE2ESkip(t, "không có JMeter: %v", err)
	}
	if st := plugins.ProbePlugin(exe, plugins.BZM_PARALLEL, nil, ""); st.Status != "available" {
		pluginE2ESkip(t, "bzm-parallel không cài: %s", st.Status)
	}

	sut := newPluginSUT(t)
	workdir := tempWorkdir(t)
	t.Setenv("JMETER_MCP_WORKDIR", workdir)
	before := javaPidsSnapshot()

	// 1 thread × 1 loop: parallel controller fires 3 children (400ms delay),
	// count_limit=2 → peak SUT concurrency must be exactly 2 (proving both parallelism and limit).
	_, jtlPath := pluginE2ERun(t, sut, "bzm-parallel", "parallel_e2e.jmx", map[string]any{
		"num_threads": 1,
		"ramp_up_sec": 1,
		"loops":       1,
		"requests":    []any{},
		"logic_controllers": []any{map[string]any{
			"kind":                   "parallel",
			"name":                   "par-ctrl",
			"count_limit":            2,
			"generate_parent_sample": true,
			"requests": []any{
				map[string]any{"name": "a", "path": "/delay", "method": "GET",
					"params": map[string]any{"ms": "400"}},
				map[string]any{"name": "b", "path": "/delay", "method": "GET",
					"params": map[string]any{"ms": "400"}},
				map[string]any{"name": "c", "path": "/delay", "method": "GET",
					"params": map[string]any{"ms": "400"}},
			},
		}},
	})

	hits, peak := sut.stats()
	if hits != 3 {
		t.Fatalf("SUT hits=%d, muốn đúng 3 child requests", hits)
	}
	if peak != 2 {
		t.Fatalf("peak concurrency=%d, muốn đúng 2 (3 children, count_limit=2)", peak)
	}

	// Parent sample must appear in JTL alongside the 3 child labels.
	labels := map[string]bool{}
	for _, s := range loadJTL(t, jtlPath) {
		labels[s.Label] = true
	}
	for _, want := range []string{"par-ctrl", "a", "b", "c"} {
		if !labels[want] {
			t.Fatalf("JTL thiếu label %q — labels=%v", want, labels)
		}
	}
	assertNoNewJavaPids(t, before)
}

// ---- jpgc-dummy: JTL reflects sampler configuration ----

func TestPluginE2EDummy(t *testing.T) {
	pluginE2EEnabled(t)
	exe, err := runner.FindJmeter("")
	if err != nil {
		pluginE2ESkip(t, "không có JMeter: %v", err)
	}
	if st := plugins.ProbePlugin(exe, plugins.JPGC_DUMMY, nil, ""); st.Status != "available" {
		pluginE2ESkip(t, "jpgc-dummy không cài: %s", st.Status)
	}

	sut := newPluginSUT(t) // dummy makes no HTTP calls — SUT is only for host/port
	workdir := tempWorkdir(t)
	t.Setenv("JMETER_MCP_WORKDIR", workdir)
	before := javaPidsSnapshot()

	_, jtlPath := pluginE2ERun(t, sut, "jpgc-dummy", "dummy_e2e.jmx", map[string]any{
		"num_threads": 1,
		"loops":       5,
		"requests": []any{
			map[string]any{
				"name": "dummy-ok", "type": "dummy",
				"response_code": "201", "response_message": "Created",
				"response_time_ms": 120, "latency_ms": 40, "connect_ms": 10,
				"success": true, "request_data": "req-payload", "response_data": "resp-payload",
			},
			map[string]any{
				"name": "dummy-fail", "type": "dummy",
				"response_code": "500", "response_message": "ERR",
				"response_time_ms": 80, "latency_ms": 30, "connect_ms": 5,
				"success": false,
			},
		},
	})

	byLabel := map[string][]*jtl.Sample{}
	for _, s := range loadJTL(t, jtlPath) {
		byLabel[s.Label] = append(byLabel[s.Label], s)
	}
	okSamples := byLabel["dummy-ok"]
	failSamples := byLabel["dummy-fail"]
	if len(okSamples) != 5 || len(failSamples) != 5 {
		t.Fatalf("sample counts: dummy-ok=%d dummy-fail=%d, muốn 5/5", len(okSamples), len(failSamples))
	}
	for _, s := range okSamples {
		if s.ResponseCode != "201" || !s.Success {
			t.Fatalf("dummy-ok sample sai: code=%q success=%v", s.ResponseCode, s.Success)
		}
		// isWaiting → elapsed ≈ response_time_ms (allowing JVM jitter).
		if s.ElapsedMs < 80 || s.ElapsedMs > 300 {
			t.Fatalf("dummy-ok elapsed=%dms, muốn ~120ms", s.ElapsedMs)
		}
	}
	for _, s := range failSamples {
		if s.ResponseCode != "500" || s.Success {
			t.Fatalf("dummy-fail sample sai: code=%q success=%v", s.ResponseCode, s.Success)
		}
	}
	if hits, _ := sut.stats(); hits != 0 {
		t.Fatalf("dummy sampler không được gọi HTTP, SUT hits=%d", hits)
	}
	assertNoNewJavaPids(t, before)
}
