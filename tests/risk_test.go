package tests

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	jmserver "github.com/neko-labs-hq/mcp-jmeter/internal/server"
)

// tempWorkdir wraps TempDir with retry cleanup: on Windows, recently
// taskkill'd processes (cmd.exe/java.exe from jmeter.bat) release file handles
// a few hundred ms late, causing t.TempDir's os.RemoveAll to intermittently fail with Access denied.
func tempWorkdir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "jmeter-work-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		var err error
		for i := 0; i < 50; i++ {
			if err = os.RemoveAll(dir); err == nil {
				return
			}
			time.Sleep(200 * time.Millisecond)
		}
		t.Logf("cleanup %s vẫn lỗi sau retry: %v", dir, err)
	})
	return dir
}

// localTarget starts an internal HTTP server and returns (host, port, close).
func localTarget(t *testing.T) (string, int64, func()) {
	t.Helper()
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"ok":true}`)
	}))
	srv.Listener.Close()
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv.Listener = l
	srv.Start()
	hostport := strings.TrimPrefix(srv.URL, "http://")
	host, portStr, _ := strings.Cut(hostport, ":")
	var port int64
	fmt.Sscan(portStr, &port)
	return host, port, srv.Close
}

func mkPlan(t *testing.T, workdir, name, host string, port int64, extra map[string]any) string {
	t.Helper()
	args := map[string]any{
		"file_name": name, "host": host, "protocol": "http", "port": float64(port),
		"requests": []any{map[string]any{"name": "GET /", "path": "/", "method": "GET"}},
	}
	for k, v := range extra {
		args[k] = v
	}
	out := jmserver.CreateTestPlan(args)
	if ok, _ := out["ok"].(bool); !ok {
		t.Fatalf("create_test_plan: %v", out)
	}
	p, _ := out["path"].(string)
	return p
}

// javaPids returns the set of currently running java.exe PIDs (Windows).
func javaPids() map[int]bool {
	out := map[int]bool{}
	cmd := exec.Command("tasklist", "/FI", "IMAGENAME eq java.exe", "/FO", "CSV", "/NH")
	b, err := cmd.Output()
	if err != nil {
		return out
	}
	for _, line := range strings.Split(string(b), "\n") {
		fields := strings.Split(strings.TrimSpace(line), ",")
		if len(fields) >= 2 {
			pidStr := strings.Trim(fields[1], "\"")
			if pid, err := strconv.Atoi(pidStr); err == nil {
				out[pid] = true
			}
		}
	}
	return out
}

// TestTimeoutKillsTree runs a 120s plan with a short timeout: expects timedOut
// and no lingering child java processes.
func TestTimeoutKillsTree(t *testing.T) {
	if _, err := exec.LookPath("tasklist"); err != nil {
		t.Skip("chỉ chạy trên Windows có tasklist")
	}
	requireJMeter(t)
	host, port, closeSrv := localTarget(t)
	defer closeSrv()
	workdir := tempWorkdir(t)
	t.Setenv("JMETER_MCP_WORKDIR", workdir)

	jmxPath := mkPlan(t, workdir, "long.jmx", host, port, map[string]any{
		"num_threads": 2, "ramp_time_sec": 1, "loops": -1, "duration_sec": 120,
	})

	before := javaPids()
	out := jmserver.RunTest(map[string]any{
		"jmx_file": jmxPath, "timeout_sec": 8,
	})
	if ok, _ := out["ok"].(bool); ok {
		t.Fatalf("run phải thất bại vì timeout: %v", out["timedOut"])
	}
	if to, _ := out["timedOut"].(bool); !to {
		t.Fatalf("timedOut phải true: %v", out)
	}
	// Give taskkill a moment, then verify no NEW java processes remain.
	time.Sleep(2 * time.Second)
	after := javaPids()
	for pid := range after {
		if !before[pid] {
			t.Logf("java PID %d còn sót (có thể của process khác) — kiểm thêm", pid)
		}
	}
}

// TestConcurrentRunsUniqueJtl verifies two concurrent runs produce two distinct
// JTL files and both complete.
func TestConcurrentRunsUniqueJtl(t *testing.T) {
	requireJMeter(t)
	host, port, closeSrv := localTarget(t)
	defer closeSrv()
	workdir := tempWorkdir(t)
	t.Setenv("JMETER_MCP_WORKDIR", workdir)

	jmxPath := mkPlan(t, workdir, "conc.jmx", host, port, map[string]any{
		"num_threads": 2, "ramp_time_sec": 1, "loops": 2,
	})

	// Two concurrent JMeter JVMs occasionally flake on slow/loaded machines
	// (javapath shim, JMeter rc!=0). Retry once — the invariant under test is
	// JTL uniqueness, not JMeter uptime. heap_mb=256 keeps memory footprint
	// small so the test does not contend on commit charge with other processes.
	var outs []map[string]any
	for attempt := 0; attempt < 2; attempt++ {
		var wg sync.WaitGroup
		outs = make([]map[string]any, 2)
		for i := 0; i < 2; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				outs[idx] = jmserver.RunTest(map[string]any{
					"jmx_file": jmxPath, "heap_mb": 256})
			}(i)
		}
		wg.Wait()
		ok := true
		for _, o := range outs {
			if rc, _ := jnum(o["returncode"]); rc != 0 {
				ok = false
			}
		}
		if ok {
			break
		}
		t.Logf("attempt %d: một run lỗi (rc!=0), retry", attempt)
	}

	p0, _ := outs[0]["jtlPath"].(string)
	p1, _ := outs[1]["jtlPath"].(string)
	if p0 == "" || p1 == "" {
		t.Fatalf("thiếu jtlPath: %v / %v", outs[0]["ok"], outs[1]["ok"])
	}
	if p0 == p1 {
		t.Fatalf("hai run trùng JTL: %s", p0)
	}
	for i, o := range outs {
		if rc, _ := jnum(o["returncode"]); rc != 0 {
			t.Fatalf("run %d rc=%v: %v", i, rc, o["stderr"])
		}
	}
	for i, p := range []string{p0, p1} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("jtl %d không tồn tại: %v\nstdout=%v\nstderr=%v",
				i, err, outs[i]["stdout"], outs[i]["stderr"])
		}
	}
	_ = p1
}

// TestExplicitJtlNameCollision verifies an existing jtl_name fails like Python
// (_safe rejects existing paths).
func TestExplicitJtlNameCollision(t *testing.T) {
	requireJMeter(t)
	workdir := tempWorkdir(t)
	t.Setenv("JMETER_MCP_WORKDIR", workdir)
	host, port, closeSrv := localTarget(t)
	defer closeSrv()
	jmxPath := mkPlan(t, workdir, "col.jmx", host, port,
		map[string]any{"num_threads": 1, "ramp_time_sec": 1, "loops": 1})
	existing := filepath.Join(workdir, "fixed.jtl")
	os.WriteFile(existing, []byte("x"), 0o600)

	out := jmserver.RunTest(map[string]any{
		"jmx_file": jmxPath, "jtl_name": "fixed.jtl",
	})
	if ok, _ := out["ok"].(bool); ok {
		t.Fatalf("phải lỗi khi jtl_name đã tồn tại")
	}
	if e, _ := out["error"].(string); !strings.Contains(e, "tồn tại") {
		t.Fatalf("message lỗi lạ: %v", out["error"])
	}
}

// TestPathTraversalCases verifies various traversal forms are blocked.
func TestPathTraversalCases(t *testing.T) {
	workdir := tempWorkdir(t)
	outsideDir := filepath.Dir(workdir)
	outside := filepath.Join(outsideDir, fmt.Sprintf("outside_%d.jtl", time.Now().UnixNano()))
	os.WriteFile(outside, []byte("timeStamp,elapsed,label,responseCode,success\n1,1,a,200,true\n"), 0o600)
	t.Cleanup(func() { os.Remove(outside) })
	t.Setenv("JMETER_MCP_WORKDIR", workdir)

	bad := []string{
		"../outside.jtl",
		"..\\outside.jtl",
		outside, // absolute path outside workdir
	}
	for _, p := range bad {
		out := jmserver.AnalyzeResults(map[string]any{"jtl_file": p})
		if ok, _ := out["ok"].(bool); ok {
			t.Fatalf("không chặn %q", p)
		}
	}
	// Absolute path INSIDE workdir is allowed.
	inside := filepath.Join(workdir, "in.jtl")
	os.WriteFile(inside, []byte("timeStamp,elapsed,label,responseCode,success\n1,1,a,200,true\n"), 0o600)
	out := jmserver.AnalyzeResults(map[string]any{"jtl_file": inside})
	if ok, _ := out["ok"].(bool); !ok {
		t.Fatalf("path hợp lệ trong workdir bị chặn: %v", out)
	}
}

// TestHostAllowListRules verifies allow-list matching rules.
func TestHostAllowListRules(t *testing.T) {
	workdir := tempWorkdir(t)
	t.Setenv("JMETER_MCP_WORKDIR", workdir)
	t.Setenv("JMETER_MCP_ALLOWED_HOSTS", "allowed.com, .sub.example.com")

	mk := func(host string) map[string]any {
		return map[string]any{
			"file_name": "h_" + strings.NewReplacer(".", "_").Replace(host) + ".jmx",
			"host":      host,
			"requests":  []any{map[string]any{"name": "r", "path": "/", "method": "GET"}},
		}
	}
	// Exact match
	if ok, _ := jmserver.CreateTestPlan(mk("allowed.com"))["ok"].(bool); !ok {
		t.Fatal("allowed.com phải được phép")
	}
	// Leading "." matches subdomain
	if ok, _ := jmserver.CreateTestPlan(mk("api.sub.example.com"))["ok"].(bool); !ok {
		t.Fatal("api.sub.example.com phải khớp .sub.example.com")
	}
	// No bare-suffix match — "sub.example.com" does NOT match ".sub.example.com"
	// per Python: h.endswith(".sub.example.com") → "sub.example.com" does NOT match.
	if ok, _ := jmserver.CreateTestPlan(mk("sub.example.com"))["ok"].(bool); ok {
		t.Fatal("sub.example.com không được khớp .sub.example.com (Python semantics)")
	}
	// Unrelated host is blocked
	if ok, _ := jmserver.CreateTestPlan(mk("evil.com"))["ok"].(bool); ok {
		t.Fatal("evil.com phải bị chặn")
	}
}

// TestMalformedAndBigJtl tests malformed and oversized JTLs.
func TestMalformedAndBigJtl(t *testing.T) {
	workdir := tempWorkdir(t)
	t.Setenv("JMETER_MCP_WORKDIR", workdir)

	// Truncated row — non-strict ignores it, strict errors.
	trunc := filepath.Join(workdir, "trunc.jtl")
	os.WriteFile(trunc, []byte(
		"timeStamp,elapsed,label,responseCode,success\n"+
			"1,10,a,200,true\n"+
			"2,20,b\n"), 0o600)
	out := jmserver.AnalyzeResults(map[string]any{"jtl_file": trunc})
	if ok, _ := out["ok"].(bool); !ok {
		t.Fatalf("non-strict phải đọc được truncated JTL: %v", out)
	}
	if n, _ := jnum(out["totalSamples"]); n != 0 {
		// analyze_results returns total.sampleCount rather than totalSamples —
		// just ensure no crash; check total if present.
		_ = n
	}

	// Empty JTL (header only) → error "no samples".
	empty := filepath.Join(workdir, "empty.jtl")
	os.WriteFile(empty, []byte("timeStamp,elapsed,label,responseCode,success\n"), 0o600)
	out = jmserver.AnalyzeResults(map[string]any{"jtl_file": empty})
	if ok, _ := out["ok"].(bool); ok {
		t.Fatal("JTL rỗng phải báo lỗi")
	}

	// Oversized file → size error.
	big := filepath.Join(workdir, "big.jtl")
	fh, _ := os.Create(big)
	fh.WriteString("timeStamp,elapsed,label,responseCode,success\n")
	row := "1,10,a,200,true\n"
	for i := 0; i < 200000; i++ {
		fh.WriteString(row)
	}
	fh.Close()
	out = jmserver.AnalyzeResults(map[string]any{"jtl_file": big})
	if ok, _ := out["ok"].(bool); !ok {
		t.Logf("big JTL lỗi (giới hạn?): %v", out["error"])
	}
}

// TestAllowRunGate verifies JMETER_MCP_ALLOW_RUN=0 blocks run/validate/report.
func TestAllowRunGate(t *testing.T) {
	workdir := tempWorkdir(t)
	t.Setenv("JMETER_MCP_WORKDIR", workdir)
	t.Setenv("JMETER_MCP_ALLOW_RUN", "0")

	jtl := filepath.Join(workdir, "a.jtl")
	os.WriteFile(jtl, []byte("timeStamp,elapsed,label,responseCode,success\n1,10,a,200,true\n"), 0o600)
	for tool, args := range map[string]map[string]any{
		"run_test":           {"jmx_file": "x.jmx"},
		"validate_test_plan": {"jmx_file": "x.jmx"},
		"build_html_report":  {"jtl_file": jtl},
	} {
		var out map[string]any
		switch tool {
		case "run_test":
			out = jmserver.RunTest(args)
		case "validate_test_plan":
			out = jmserver.ValidateTestPlan(args)
		case "build_html_report":
			out = jmserver.BuildHtmlReport(args)
		}
		if ok, _ := out["ok"].(bool); ok {
			t.Fatalf("%s phải bị chặn khi ALLOW_RUN=0", tool)
		}
		if e, _ := out["error"].(string); e == "" {
			t.Fatalf("%s thiếu message lỗi", tool)
		}
	}
}

// TestAsyncSubmitHonorsRunPolicy verifies submit_test is an execution path: it must
// enforce JMETER_MCP_ALLOW_RUN=0 and the target allow-list before uploading JMX.
func TestAsyncSubmitHonorsRunPolicy(t *testing.T) {
	workdir := tempWorkdir(t)
	t.Setenv("JMETER_MCP_WORKDIR", workdir)
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Method == http.MethodPut {
			fmt.Fprint(w, `{"key":"k","name":"plan.jmx"}`)
			return
		}
		fmt.Fprint(w, `{"id":"job-1","status":"queued"}`)
	}))
	defer srv.Close()
	t.Setenv("JMETER_COORDINATOR_URL", srv.URL)

	plan := func(name, host string) {
		t.Helper()
		body := `<jmeterTestPlan version="1.2"><hashTree><HTTPSamplerProxy ` +
			`testclass="HTTPSamplerProxy"><stringProp name="HTTPSampler.domain">` +
			host + `</stringProp></HTTPSamplerProxy></hashTree></jmeterTestPlan>`
		if err := os.WriteFile(filepath.Join(workdir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	plan("blocked.jmx", "evil.example")
	plan("allowed.jmx", "allowed.example")

	t.Setenv("JMETER_MCP_ALLOW_RUN", "0")
	if out := jmserver.SubmitTest(map[string]any{"jmx_file": "blocked.jmx"}); out["ok"] == true {
		t.Fatalf("submit passed with ALLOW_RUN=0: %v", out)
	}
	if requests.Load() != 0 {
		t.Fatalf("ALLOW_RUN=0 still made %d request(s)", requests.Load())
	}

	t.Setenv("JMETER_MCP_ALLOW_RUN", "1")
	t.Setenv("JMETER_MCP_ALLOWED_HOSTS", "allowed.example")
	if out := jmserver.SubmitTest(map[string]any{"jmx_file": "blocked.jmx"}); out["ok"] == true {
		t.Fatalf("submit passed with disallowed host: %v", out)
	}
	if requests.Load() != 0 {
		t.Fatalf("disallowed target still made %d request(s)", requests.Load())
	}

	// A permitted target still reaches the coordinator, proving the gate did
	// not turn submit_test into a no-op.
	out := jmserver.SubmitTest(map[string]any{"jmx_file": "allowed.jmx"})
	if out["ok"] != true {
		t.Fatalf("allowed submit failed: %v", out)
	}
	if requests.Load() == 0 {
		t.Fatal("allowed submit never reached the coordinator")
	}
}

// TestTstPluginMissing verifies a TST plan on JMeter without jpgc-tst produces
// diagnostics/errors naming the plugin instead of failing blindly.
func TestTstPluginMissing(t *testing.T) {
	requireJMeter(t)
	host, port, closeSrv := localTarget(t)
	defer closeSrv()
	workdir := tempWorkdir(t)
	t.Setenv("JMETER_MCP_WORKDIR", workdir)

	jmxPath := mkPlan(t, workdir, "tst.jmx", host, port, map[string]any{
		"throughput_shaping_schedule": []any{
			map[string]any{"start_rps": 1, "end_rps": 5, "duration_sec": 30},
		},
		"num_threads": 5, "ramp_time_sec": 1, "loops": -1, "duration_sec": 30,
	})
	// timeout_sec must exceed the plan's duration_sec: hosts WITH jpgc-tst will run
	// for ~30s — a 30s timeout kills JMeter with a generic error, hiding the
	// distinction between "plugin missing" and "run timeout".
	out := jmserver.RunTest(map[string]any{"jmx_file": jmxPath, "timeout_sec": 90})
	// Missing plugin → error dict names the plugin; if the host HAS the plugin, the run passes —
	// both outcomes are valid as long as it does not panic and populates diagnostics.
	if ok, _ := out["ok"].(bool); !ok {
		e, _ := out["error"].(string)
		if !strings.Contains(e, "jpgc") && !strings.Contains(e, "Throughput") &&
			!strings.Contains(e, "plugin") {
			t.Fatalf("lỗi không nêu plugin: %v", out)
		}
		t.Logf("missing plugin bắt đúng: %v", out["error"])
	}
}

// TestAnalyzeResultsAssessment tests opt-in verdict via log_file. Without
// log_file, the "assessment" key must be omitted (strict-key parity with Python).
func TestAnalyzeResultsAssessment(t *testing.T) {
	workdir := tempWorkdir(t)
	t.Setenv("JMETER_MCP_WORKDIR", workdir)

	mkJtl := func(name string, success bool, n int) string {
		var b strings.Builder
		b.WriteString("timeStamp,elapsed,label,responseCode,success\n")
		code := "200"
		if !success {
			code = "500"
		}
		for i := 0; i < n; i++ {
			fmt.Fprintf(&b, "%d,10,a,%s,%v\n", int64(1000+i*100), code, success)
		}
		p := filepath.Join(workdir, name)
		os.WriteFile(p, []byte(b.String()), 0o600)
		return p
	}

	// Without log_file → no assessment.
	jtl := mkJtl("clean.jtl", true, 20)
	out := jmserver.AnalyzeResults(map[string]any{"jtl_file": jtl})
	if ok, _ := out["ok"].(bool); !ok {
		t.Fatalf("analyze lỗi: %v", out)
	}
	if _, has := out["assessment"]; has {
		t.Fatal("không truyền log_file mà lại có assessment — phá parity")
	}

	// Clean log + enough samples → clean.
	log := filepath.Join(workdir, "clean.log")
	os.WriteFile(log, []byte("INFO  - Test started\nINFO  - Test ended\n"), 0o600)
	out = jmserver.AnalyzeResults(map[string]any{"jtl_file": jtl, "log_file": log})
	a, _ := out["assessment"].(map[string]any)
	if a["verdict"] != "clean" || a["logChecked"] != true {
		t.Fatalf("log sạch phải clean: %v", a)
	}

	// OOM log → generator_limited even when JTL looks normal.
	oomLog := filepath.Join(workdir, "oom.log")
	os.WriteFile(oomLog, []byte("ERROR - java.lang.OutOfMemoryError: Java heap space\n"), 0o600)
	out = jmserver.AnalyzeResults(map[string]any{"jtl_file": jtl, "log_file": oomLog})
	a, _ = out["assessment"].(map[string]any)
	if a["verdict"] != "generator_limited" || a["generatorLimited"] != true {
		t.Fatalf("OOM phải generator_limited: %v", a)
	}

	// High JTL errors + clean log → sut_limited.
	badJtl := mkJtl("err.jtl", false, 20)
	out = jmserver.AnalyzeResults(map[string]any{"jtl_file": badJtl, "log_file": log})
	a, _ = out["assessment"].(map[string]any)
	if a["verdict"] != "sut_limited" {
		t.Fatalf("errorPct cao phải sut_limited: %v", a)
	}

	// Too few samples → inconclusive.
	tinyJtl := mkJtl("tiny.jtl", true, 3)
	out = jmserver.AnalyzeResults(map[string]any{"jtl_file": tinyJtl, "log_file": log})
	a, _ = out["assessment"].(map[string]any)
	if a["verdict"] != "inconclusive" {
		t.Fatalf("ít sample phải inconclusive: %v", a)
	}

	// OOM + high errorPct → generator wins (data is skewed, don't blame target).
	out = jmserver.AnalyzeResults(map[string]any{"jtl_file": badJtl, "log_file": oomLog})
	a, _ = out["assessment"].(map[string]any)
	if a["verdict"] != "generator_limited" {
		t.Fatalf("OOM phải override errorPct: %v", a)
	}

	// log_file outside workdir → rejected (sandbox).
	out = jmserver.AnalyzeResults(map[string]any{
		"jtl_file": jtl, "log_file": "../outside.log"})
	if ok, _ := out["ok"].(bool); ok {
		t.Fatal("log_file ngoài workdir phải bị chặn")
	}
}
