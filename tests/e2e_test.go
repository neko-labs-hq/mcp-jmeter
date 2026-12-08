package tests

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/neko-labs-hq/mcp-jmeter/internal/runner"
	jmserver "github.com/neko-labs-hq/mcp-jmeter/internal/server"
)

// TestE2ERealJMeter runs the real pipeline: create_test_plan → validate_test_plan →
// run_test → analyze_results using a local JMeter 5.6.3 installation. Skips when
// JMeter is not found.
func TestE2ERealJMeter(t *testing.T) {
	if _, err := runner.FindJmeter(""); err != nil {
		t.Skipf("không có JMeter: %v", err)
	}

	// Local HTTP server as the load target.
	var hits int
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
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
	defer srv.Close()

	hostport := strings.TrimPrefix(srv.URL, "http://")
	host, portStr, _ := strings.Cut(hostport, ":")
	var port int64
	fmt.Sscan(portStr, &port)

	workdir := tempWorkdir(t)
	t.Setenv("JMETER_MCP_WORKDIR", workdir)
	// Restrict allowed hosts to exercise the host guard as well.
	t.Setenv("JMETER_MCP_ALLOWED_HOSTS", host)

	// 1. create_test_plan
	createOut := jmserver.CreateTestPlan(map[string]any{
		"file_name": "e2e.jmx", "host": host,
		"protocol": "http", "port": float64(port),
		"requests": []any{
			map[string]any{"name": "GET /", "path": "/", "method": "GET",
				"assertions": []any{
					map[string]any{"kind": "response", "field": "code",
						"match": "equals", "patterns": []any{"200"}},
					map[string]any{"kind": "jsonpath", "json_path": "$.ok",
						"expected_value": "true"},
				}},
		},
		"num_threads": 3, "ramp_time_sec": 1, "loops": 3,
	})
	if ok, _ := createOut["ok"].(bool); !ok {
		t.Fatalf("create_test_plan: %v", createOut)
	}
	jmxPath, _ := createOut["path"].(string)
	if _, err := os.Stat(jmxPath); err != nil {
		t.Fatalf("JMX không tồn tại: %v", err)
	}

	// 2. analyze_test_plan on the generated file
	analysis := jmserver.AnalyzeTestPlan(map[string]any{"jmx_file": jmxPath})
	if ok, _ := analysis["ok"].(bool); !ok {
		t.Fatalf("analyze_test_plan: %v", analysis)
	}
	summary, _ := analysis["summary"].(map[string]any)
	if n, ok := jnum(summary["httpSamplerCount"]); !ok || n != 1 {
		t.Fatalf("httpSamplerCount = %v: %v", summary["httpSamplerCount"], summary)
	}
	if e, ok := jnum(analysis["errorCount"]); !ok || e != 0 {
		t.Fatalf("analyze_test_plan báo lỗi trên plan hợp lệ: %v", analysis["problems"])
	}

	// 3. validate_test_plan (smoke run: 1 thread, 1 loop)
	valOut := jmserver.ValidateTestPlan(map[string]any{"jmx_file": jmxPath})
	if ok, _ := valOut["ok"].(bool); !ok {
		t.Fatalf("validate_test_plan: %v", valOut)
	}
	if rc, _ := valOut["returncode"].(float64); rc != 0 {
		t.Fatalf("validate rc != 0: %v", valOut)
	}

	// 4. run_test
	runOut := jmserver.RunTest(map[string]any{"jmx_file": jmxPath})
	if ok, _ := runOut["ok"].(bool); !ok {
		t.Fatalf("run_test: %v", runOut)
	}
	if rc, _ := runOut["returncode"].(float64); rc != 0 {
		t.Fatalf("run rc != 0: %v\nstdout: %v\nstderr: %v",
			runOut, runOut["stdout"], runOut["stderr"])
	}
	jtlPath, _ := runOut["jtlPath"].(string)
	if jtlPath == "" {
		t.Fatal("không có jtlPath")
	}

	// 5. analyze_results
	res := jmserver.AnalyzeResults(map[string]any{"jtl_file": jtlPath})
	if ok, _ := res["ok"].(bool); !ok {
		t.Fatalf("analyze_results: %v", res)
	}
	total, _ := res["total"].(map[string]any)
	if n, _ := jnum(total["sampleCount"]); n != 9 {
		stdout, _ := runOut["stdout"].(string)
		stderr, _ := runOut["stderr"].(string)
		t.Fatalf("sampleCount = %v, muốn 9\nSTDOUT: %s\nSTDERR: %s\nrunOut: %v",
			n, stdout, stderr, runOut)
	}
	if e, _ := jnum(total["errorCount"]); e != 0 {
		t.Fatalf("errorCount = %v: %v", e, res)
	}

	// 6. list_failed_samples — expect 0 errors
	failed := jmserver.ListFailedSamples(map[string]any{"jtl_file": jtlPath})
	if ok, _ := failed["ok"].(bool); !ok {
		t.Fatalf("list_failed_samples: %v", failed)
	}
	if n, _ := jnum(failed["failedSamples"]); n != 0 {
		t.Fatalf("failedSamples = %v", n)
	}

	// 7. build_html_report
	report := jmserver.BuildHtmlReport(map[string]any{"jtl_file": jtlPath})
	if ok, _ := report["ok"].(bool); !ok {
		t.Fatalf("build_html_report: %v", report)
	}
	reportDir, _ := report["reportDir"].(string)
	idx := filepath.Join(reportDir, "index.html")
	if _, err := os.Stat(idx); err != nil {
		t.Fatalf("report index.html không tồn tại: %v", err)
	}

	// 8. analyze_jmeter_log on the run log
	logPath, _ := runOut["logPath"].(string)
	if logPath != "" {
		la := jmserver.AnalyzeJmeterLog(map[string]any{"log_file": logPath})
		if ok, _ := la["ok"].(bool); !ok {
			t.Fatalf("analyze_jmeter_log: %v", la)
		}
	}

	t.Logf("hits=%d samples=9 report=%s", hits, reportDir)
}
