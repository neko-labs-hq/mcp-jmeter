package tests

import (
	"strings"
	"testing"

	"github.com/neko-labs-hq/mcp-jmeter/internal/plugins"
	"github.com/neko-labs-hq/mcp-jmeter/internal/runner"
	server "github.com/neko-labs-hq/mcp-jmeter/internal/server"
)

// TestCasutgRealRun runs a real E2E casutg plan → JMeter staged ramp → JTL.
// Skips when JMeter or jpgc-casutg is unavailable.
func TestCasutgRealRun(t *testing.T) {
	exe, err := runner.FindJmeter("")
	if err != nil {
		t.Skipf("không có JMeter: %v", err)
	}
	if st := plugins.ProbePlugin(exe, plugins.JPGC_CASUTG, nil, ""); st.Status != "available" {
		t.Skipf("jpgc-casutg không cài: %s", st.Status)
	}

	host, port, closeSrv := localTarget(t)
	defer closeSrv()
	workdir := tempWorkdir(t)
	t.Setenv("JMETER_MCP_WORKDIR", workdir)

	// think_time_ms keeps throughput low — high socket churn (sample ≈ port)
	// can exhaust Windows ephemeral ports and make subsequent tests flaky.
	out := server.CreateTestPlan(map[string]any{
		"file_name": "casutg_e2e.jmx", "host": host, "port": float64(port),
		"protocol": "http",
		"scenario_groups": []any{map[string]any{
			"name":          "staged",
			"model":         "concurrency",
			"target_level":  3,
			"ramp_up_sec":   5,
			"steps":         5,
			"hold_sec":      8,
			"iterations":    100,
			"think_time_ms": 100,
			"requests": []any{map[string]any{
				"name": "GET /", "path": "/", "method": "GET",
			}},
		}},
	})
	if ok, _ := out["ok"].(bool); !ok {
		t.Fatalf("create_test_plan: %v", out)
	}
	rp, _ := out["requiredPlugins"].([]string)
	if len(rp) != 1 || rp[0] != "jpgc-casutg" {
		t.Fatalf("requiredPlugins=%v", rp)
	}

	r := server.RunTest(map[string]any{
		"jmx_file":    out["path"],
		"timeout_sec": 120,
	})
	if ok, _ := r["ok"].(bool); !ok {
		t.Fatalf("run_test: %v", r["error"])
	}
	if to, _ := r["timedOut"].(bool); to {
		t.Fatal("casutg run timed out — threads không kết thúc sau hold (loops/Iterations emit sai)")
	}
	jtl, _ := r["jtlPath"].(string)
	if jtl == "" {
		jtl, _ = r["jtl"].(string)
	}
	res := server.AnalyzeResults(map[string]any{"jtl_file": jtl})
	if ok, _ := res["ok"].(bool); !ok {
		t.Fatalf("analyze_results: %v", res["error"])
	}
	// With bounded iterations per thread, threads exit after N samples and the TG respawns
	// to maintain target during hold — total samples churn, so > 0 and completion within
	// timeout verify casutg semantics.
	total, _ := res["total"].(map[string]any)
	sc, _ := jnum(total["sampleCount"])
	if sc <= 0 {
		t.Fatalf("sampleCount=%v, casutg không sinh sample nào", res)
	}
}

// TestCasutgMissingPluginPrecheck verifies that when casutg is not installed, run_test
// blocks before launching the JVM with an install hint (same Requirement path as TST).
func TestCasutgMissingPluginPrecheck(t *testing.T) {
	exe, err := runner.FindJmeter("")
	if err != nil {
		t.Skipf("không có JMeter: %v", err)
	}
	st := plugins.ProbePlugin(exe, plugins.JPGC_CASUTG, nil, "")
	if st.Status == "available" {
		t.Skip("jpgc-casutg đã cài — case missing không áp dụng")
	}
	host, port, closeSrv := localTarget(t)
	defer closeSrv()
	workdir := tempWorkdir(t)
	t.Setenv("JMETER_MCP_WORKDIR", workdir)

	out := server.CreateTestPlan(map[string]any{
		"file_name": "casutg_missing.jmx", "host": host, "port": float64(port),
		"protocol": "http",
		"scenario_groups": []any{map[string]any{
			"name": "g", "model": "concurrency", "target_level": 2,
			"ramp_up_sec": 5, "steps": 5, "hold_sec": 5,
			"requests": []any{map[string]any{
				"name": "GET /", "path": "/", "method": "GET",
			}},
		}},
	})
	if ok, _ := out["ok"].(bool); !ok {
		t.Fatalf("create_test_plan: %v", out)
	}
	r := server.RunTest(map[string]any{"jmx_file": out["path"], "timeout_sec": 30})
	if ok, _ := r["ok"].(bool); ok {
		t.Fatal("run phải bị chặn khi thiếu jpgc-casutg")
	}
	e, _ := r["error"].(string)
	if !strings.Contains(e, "jpgc-casutg") && !strings.Contains(e, "PluginsManagerCMD") {
		t.Fatalf("error thiếu plugin hint: %v", e)
	}
}
