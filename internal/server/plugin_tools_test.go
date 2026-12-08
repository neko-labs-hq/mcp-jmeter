package server

// Port of tool-level tests from tests/test_plugin_preflight.py and
// tests/test_throughput_profile.py (MCP tool portion).

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/neko-labs-hq/mcp-jmeter/internal/jmx"
)

func writeServerFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// fakeJmeterV creates a mock launcher returning a version banner for `jmeter -v`.
func fakeJmeterV(t *testing.T) string {
	t.Helper()
	home := filepath.Join(t.TempDir(), "apache-jmeter-5.6.3")
	bin := filepath.Join(home, "bin")
	if err := os.MkdirAll(filepath.Join(home, "lib", "ext"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	var launcher, body string
	if runtime.GOOS == "windows" {
		launcher = filepath.Join(bin, "jmeter.bat")
		body = "@echo off\r\necho Apache JMeter 5.6.3\r\n"
	} else {
		launcher = filepath.Join(bin, "jmeter")
		body = "#!/bin/sh\necho 'Apache JMeter 5.6.3'\n"
	}
	writeServerFile(t, launcher, body)
	if runtime.GOOS != "windows" {
		os.Chmod(launcher, 0o700)
	}
	return launcher
}

func TestJmeterInfoReportsOptionalPluginMissingWithoutFailing(t *testing.T) {
	workdir := t.TempDir()
	t.Setenv("JMETER_MCP_WORKDIR", workdir)
	t.Setenv("JMETER_BIN", fakeJmeterV(t))

	out := JmeterInfo()
	if out["ok"] != true {
		t.Fatalf("out=%v", out)
	}
	if out["jmeterVersion"] != "5.6.3" {
		t.Fatalf("jmeterVersion=%v", out["jmeterVersion"])
	}
	plugins, _ := out["plugins"].(map[string]any)
	plugin, _ := plugins["jpgc-tst"].(map[string]any)
	if plugin["status"] != "missing" {
		t.Fatalf("plugin=%v", plugin)
	}
	if plugin["installCommand"] != "PluginsManagerCMD install jpgc-tst" {
		t.Fatalf("installCommand=%v", plugin["installCommand"])
	}
}

func TestLogAnalysisAddsTstPluginDiagnostic(t *testing.T) {
	workdir := t.TempDir()
	t.Setenv("JMETER_MCP_WORKDIR", workdir)
	log := filepath.Join(workdir, "jmeter.log")
	writeServerFile(t, log,
		"2026-07-31 ERROR x CannotResolveClassException: "+
			"kg.apc.jmeter.timers.VariableThroughputTimer\n")

	out := AnalyzeJmeterLog(map[string]any{"log_file": log})
	if out["ok"] != true {
		t.Fatalf("out=%v", out)
	}
	if out["usableResults"] != false {
		t.Fatalf("usableResults=%v", out["usableResults"])
	}
	diags, _ := out["pluginDiagnostics"].([]map[string]any)
	if len(diags) == 0 || diags[0]["pluginId"] != "jpgc-tst" {
		t.Fatalf("pluginDiagnostics=%v", out["pluginDiagnostics"])
	}
	if !strings.Contains(diags[0]["message"].(string), "PluginsManagerCMD install jpgc-tst") {
		t.Fatalf("message=%v", diags[0]["message"])
	}
}

// --- check_throughput_profile MCP tool (test_throughput_profile.py tool portion) ---

// tstProfilePlanJMX builds a real plan via jmx.BuildTestPlan (plan-scoped TST,
// matching the structure required by ProfileContextFromRoot).
func tstProfilePlanJMX(t *testing.T, dir string) string {
	t.Helper()
	xml, err := jmx.BuildTestPlan(&jmx.BuildTestPlanOptions{
		PlanName: "T", Host: "example.test", Protocol: "http",
		ThreadGroups: []*jmx.ThreadGroupSpec{{NumThreads: 1, RampTimeSec: 1}},
		Requests:     []*jmx.HttpRequest{{Name: "GET /", Path: "/", Method: "GET"}},
		Timers: []*jmx.TimerSpec{{
			Kind: "throughput_shaping",
			ThroughputShapingSteps: []*jmx.ThroughputShapingStep{
				{StartRps: 1, EndRps: 1, DurationSec: 10},
			},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "plan.jmx")
	writeServerFile(t, path, xml)
	return path
}

func TestCheckThroughputProfileToolSandboxesBothPaths(t *testing.T) {
	workdir := t.TempDir()
	t.Setenv("JMETER_MCP_WORKDIR", workdir)

	outside := filepath.Join(filepath.Dir(workdir), "outside-tst.jmx")
	writeServerFile(t, outside, "<jmeterTestPlan/>")
	jtl := filepath.Join(workdir, "s.jtl")
	writeServerFile(t, jtl, "timeStamp,elapsed,label\n1,1,GET /\n")

	out := CheckThroughputProfile(map[string]any{
		"jmx_file": outside, "jtl_file": "s.jtl"})
	if out["ok"] != false {
		t.Fatalf("out=%v", out)
	}
	if !strings.Contains(out["error"].(string), "ngoài thư mục") {
		t.Fatalf("error=%v", out["error"])
	}

	jmxPath := tstProfilePlanJMX(t, workdir)
	outsideJtl := filepath.Join(filepath.Dir(workdir), "outside.jtl")
	writeServerFile(t, outsideJtl, "timeStamp,elapsed\n1,1\n")
	out = CheckThroughputProfile(map[string]any{
		"jmx_file": jmxPath, "jtl_file": outsideJtl})
	if out["ok"] != false {
		t.Fatalf("out=%v", out)
	}
	if !strings.Contains(out["error"].(string), "ngoài thư mục") {
		t.Fatalf("error=%v", out["error"])
	}
}

func TestCheckThroughputProfileToolSeparatesOKFromPassed(t *testing.T) {
	workdir := t.TempDir()
	t.Setenv("JMETER_MCP_WORKDIR", workdir)

	jmxPath := tstProfilePlanJMX(t, workdir)
	// JTL has only 1 sample while profile requires 10 -> analysis ok but failed.
	jtl := filepath.Join(workdir, "r.jtl")
	writeServerFile(t, jtl,
		"timeStamp,elapsed,label,responseCode,responseMessage,threadName,dataType,success,failureMessage,bytes,sentBytes,grpThreads,allThreads,URL,Latency,IdleTime,Connect\n"+
			"1700000000000,10,GET /,200,OK,TG,text,true,,100,50,1,1,http://x/,10,0,2\n")

	out := CheckThroughputProfile(map[string]any{
		"jmx_file": jmxPath, "jtl_file": "r.jtl",
		"bucket_sec": 10, "tolerance_pct": 50})
	if out["ok"] != true {
		t.Fatalf("out=%v", out)
	}
	if out["passed"] != false {
		t.Fatalf("passed=%v, muốn false", out["passed"])
	}
	if out["originSource"] != "first matched HTTP sampler start" {
		t.Fatalf("originSource=%v", out["originSource"])
	}
}

// test_mcp_tool_forwards_open_model_arrival_marker — ported from
// tests/test_throughput_profile.py: tool must forward arrival_marker_label
// to the open-model evaluator.
func TestCheckThroughputProfileToolForwardsOpenModelArrivalMarker(t *testing.T) {
	workdir := t.TempDir()
	t.Setenv("JMETER_MCP_WORKDIR", workdir)

	xml, err := jmx.BuildTestPlan(&jmx.BuildTestPlanOptions{
		PlanName: "Open", Host: "example.test", Protocol: "http",
		OpenModelGroups: []*jmx.OpenModelThreadGroupSpec{{
			Schedule: "rate(2/sec) even_arrivals(3 sec) rate(2/sec)",
		}},
		Requests: []*jmx.HttpRequest{
			{Name: "ARRIVAL", Path: "/", Method: "GET"},
			{Name: "STEP 2", Path: "/", Method: "GET"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	writeServerFile(t, filepath.Join(workdir, "open-plan.jmx"), xml)

	// _spread(BASE_MS, 3000, 6): 6 arrivals spaced 500ms apart.
	const base = 1800000000000
	jtl := csvHeader
	for i := 0; i < 6; i++ {
		jtl += fmt.Sprintf("%d,10,ARRIVAL,200,OK,TG,text,true,,100,50,10,10,http://x/,8,2,1\n",
			base+i*500)
	}
	writeServerFile(t, filepath.Join(workdir, "result.jtl"), jtl)

	out := CheckThroughputProfile(map[string]any{
		"jmx_file": "open-plan.jmx", "jtl_file": "result.jtl",
		"bucket_sec": 1, "tolerance_pct": 0,
		"arrival_marker_label": "ARRIVAL",
	})
	if out["ok"] != true {
		t.Fatalf("out = %v", out)
	}
	if out["passed"] != true {
		t.Fatalf("passed = %v: %v", out["passed"], out)
	}
	switch v := out["arrivalMarkerLabel"].(type) {
	case string:
		if v != "ARRIVAL" {
			t.Fatalf("arrivalMarkerLabel = %q", v)
		}
	case *string:
		if v == nil || *v != "ARRIVAL" {
			t.Fatalf("arrivalMarkerLabel = %v", v)
		}
	default:
		t.Fatalf("arrivalMarkerLabel kiểu lạ: %T %v", v, out["arrivalMarkerLabel"])
	}
}
