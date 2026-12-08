package tests

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/neko-labs-hq/mcp-jmeter/internal/plugins"
	"github.com/neko-labs-hq/mcp-jmeter/internal/runner"
	server "github.com/neko-labs-hq/mcp-jmeter/internal/server"
)

// TestConcurrencyThreadGroup verifies model:"concurrency" emits jpgc-casutg
// with the expected properties (Go-only extension; not in the original contract).
func TestConcurrencyThreadGroup(t *testing.T) {
	host, port, closeSrv := localTarget(t)
	defer closeSrv()
	workdir := tempWorkdir(t)
	t.Setenv("JMETER_MCP_WORKDIR", workdir)

	// scenario_groups cannot be mixed with top-level requests — call directly.
	out := server.CreateTestPlan(map[string]any{
		"file_name": "casutg.jmx", "host": host, "port": float64(port),
		"protocol": "http",
		"scenario_groups": []any{map[string]any{
			"name":         "staged",
			"model":        "concurrency",
			"target_level": 50,
			"ramp_up_sec":  120,
			"steps":        10,
			"hold_sec":     300,
			"requests": []any{map[string]any{
				"name": "GET /", "path": "/", "method": "GET",
			}},
		}},
	})
	if ok, _ := out["ok"].(bool); !ok {
		t.Fatalf("create_test_plan: %v", out)
	}
	p, _ := out["path"].(string)
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	jmxText := string(data)
	for _, want := range []string{
		"com.blazemeter.jmeter.threads.concurrency.ConcurrencyThreadGroup",
		`<stringProp name="TargetLevel">50</stringProp>`,
		`<stringProp name="RampUp">120</stringProp>`,
		`<stringProp name="Steps">10</stringProp>`,
		`<stringProp name="Hold">300</stringProp>`,
		`<stringProp name="Unit">S</stringProp>`,
	} {
		if !strings.Contains(jmxText, want) {
			t.Fatalf("JMX thiếu %q:\n%s", want, jmxText)
		}
	}

	// Checked via RequirementsFromJmx (runner precheck) because plan-level spec
	// does not attach plugin IDs directly.
	reqs, err := plugins.RequirementsFromJmx(p)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, r := range reqs {
		ids = append(ids, r.PluginID)
	}
	if len(ids) != 1 || ids[0] != "jpgc-casutg" {
		t.Fatalf("requirements=%v, muốn [jpgc-casutg]", ids)
	}
}

// TestConcurrencyThreadGroupValidation rejects missing target_level,
// steps > ramp_up, or mixed fields from another model.
func TestConcurrencyThreadGroupValidation(t *testing.T) {
	host, port, closeSrv := localTarget(t)
	defer closeSrv()
	workdir := tempWorkdir(t)
	t.Setenv("JMETER_MCP_WORKDIR", workdir)

	base := func() map[string]any {
		return map[string]any{
			"name":         "g",
			"model":        "concurrency",
			"target_level": 10,
			"ramp_up_sec":  60,
			"steps":        5,
			"hold_sec":     30,
			"requests": []any{map[string]any{
				"name": "GET /", "path": "/", "method": "GET",
			}},
		}
	}

	// Missing target_level.
	g := base()
	delete(g, "target_level")
	out := server.CreateTestPlan(map[string]any{
		"file_name": "a.jmx", "host": host, "port": float64(port),
		"scenario_groups": []any{g},
	})
	if ok, _ := out["ok"].(bool); ok {
		t.Fatal("thiếu target_level vẫn pass")
	}

	// steps > ramp_up.
	g = base()
	g["steps"] = 120
	out = server.CreateTestPlan(map[string]any{
		"file_name": "a.jmx", "host": host, "port": float64(port),
		"scenario_groups": []any{g},
	})
	if ok, _ := out["ok"].(bool); ok {
		t.Fatal("steps > ramp_up vẫn pass")
	}

	// Mixed closed-model field.
	g = base()
	g["num_threads"] = 5
	out = server.CreateTestPlan(map[string]any{
		"file_name": "a.jmx", "host": host, "port": float64(port),
		"scenario_groups": []any{g},
	})
	if ok, _ := out["ok"].(bool); ok {
		t.Fatal("num_threads trong concurrency model vẫn pass")
	}
}

// TestParallelController verifies kind:"parallel" emits bzm-parallel ParallelSampler.
func TestParallelController(t *testing.T) {
	host, port, closeSrv := localTarget(t)
	defer closeSrv()
	workdir := tempWorkdir(t)
	t.Setenv("JMETER_MCP_WORKDIR", workdir)

	p := mkPlan(t, workdir, "par.jmx", host, port, map[string]any{
		"logic_controllers": []any{map[string]any{
			"kind":        "parallel",
			"count_limit": 4,
			"requests": []any{
				map[string]any{"name": "a", "path": "/a", "method": "GET"},
				map[string]any{"name": "b", "path": "/b", "method": "GET"},
			},
		}},
	})
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	jmxText := string(data)
	for _, want := range []string{
		"com.blazemeter.jmeter.controller.ParallelSampler",
		`<intProp name="MAX_THREAD_NUMBER">4</intProp>`,
		`<boolProp name="LIMIT_MAX_THREAD_NUMBER">true</boolProp>`,
		`<boolProp name="PARENT_SAMPLE">false</boolProp>`,
	} {
		if !strings.Contains(jmxText, want) {
			t.Fatalf("JMX thiếu %q:\n%s", want, jmxText)
		}
	}

	reqs, err := plugins.RequirementsFromJmx(p)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, r := range reqs {
		ids = append(ids, r.PluginID)
	}
	if len(ids) != 1 || ids[0] != "bzm-parallel" {
		t.Fatalf("requirements=%v, muốn [bzm-parallel]", ids)
	}
}

// TestParallelControllerProps verifies canonical mapping of count_limit /
// generate_parent_sample to bzm-parallel's actual properties.
func TestParallelControllerProps(t *testing.T) {
	host, port, closeSrv := localTarget(t)
	defer closeSrv()

	cases := []struct {
		name   string
		ctrl   map[string]any
		want   []string
		absent []string
	}{
		{
			name: "mac_dinh_khong_gioi_han",
			ctrl: map[string]any{
				"kind": "parallel",
				"requests": []any{
					map[string]any{"name": "a", "path": "/a", "method": "GET"},
				},
			},
			want: []string{
				`<intProp name="MAX_THREAD_NUMBER">6</intProp>`,
				`<boolProp name="LIMIT_MAX_THREAD_NUMBER">false</boolProp>`,
				`<boolProp name="PARENT_SAMPLE">false</boolProp>`,
			},
		},
		{
			name: "count_limit_va_parent",
			ctrl: map[string]any{
				"kind":                   "parallel",
				"count_limit":            3,
				"generate_parent_sample": true,
				"requests": []any{
					map[string]any{"name": "a", "path": "/a", "method": "GET"},
				},
			},
			want: []string{
				`<intProp name="MAX_THREAD_NUMBER">3</intProp>`,
				`<boolProp name="LIMIT_MAX_THREAD_NUMBER">true</boolProp>`,
				`<boolProp name="PARENT_SAMPLE">true</boolProp>`,
			},
		},
		{
			name: "count_limit_khong_parent",
			ctrl: map[string]any{
				"kind":        "parallel",
				"count_limit": 0,
				"requests": []any{
					map[string]any{"name": "a", "path": "/a", "method": "GET"},
				},
			},
			want: []string{
				`<intProp name="MAX_THREAD_NUMBER">6</intProp>`,
				`<boolProp name="LIMIT_MAX_THREAD_NUMBER">false</boolProp>`,
				`<boolProp name="PARENT_SAMPLE">false</boolProp>`,
			},
		},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			workdir := tempWorkdir(t)
			t.Setenv("JMETER_MCP_WORKDIR", workdir)
			p := mkPlan(t, workdir, fmt.Sprintf("par_%d.jmx", i), host, port, map[string]any{
				"logic_controllers": []any{tc.ctrl},
			})
			data, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			jmxText := string(data)
			for _, want := range tc.want {
				if !strings.Contains(jmxText, want) {
					t.Fatalf("JMX thiếu %q:\n%s", want, jmxText)
				}
			}
			for _, bad := range tc.absent {
				if strings.Contains(jmxText, bad) {
					t.Fatalf("JMX không được chứa %q:\n%s", bad, jmxText)
				}
			}
		})
	}
}

// TestParallelMissingPluginMessage ensures missing-plugin messages reference
// bzm-parallel rather than the old jpgc-parallel name.
func TestParallelMissingPluginMessage(t *testing.T) {
	st := &plugins.Status{Requirement: plugins.BZM_PARALLEL, Status: "missing"}
	msg := plugins.MissingPluginMessage(st)
	for _, want := range []string{"bzm-parallel", "ParallelSampler", "PluginsManagerCMD install bzm-parallel"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("missing-plugin message thiếu %q: %s", want, msg)
		}
	}
	if strings.Contains(msg, "jpgc-parallel") {
		t.Fatalf("message còn tên plugin cũ: %s", msg)
	}
}

// TestParallelMissingPluginPrecheck verifies that when bzm-parallel is not installed,
// run_test blocks before the JVM with an install hint. Skips if already installed.
func TestParallelMissingPluginPrecheck(t *testing.T) {
	exe, err := runner.FindJmeter("")
	if err != nil {
		t.Skipf("không có JMeter: %v", err)
	}
	if st := plugins.ProbePlugin(exe, plugins.BZM_PARALLEL, nil, ""); st.Status == "available" {
		t.Skip("bzm-parallel đã cài — case missing không áp dụng")
	}
	host, port, closeSrv := localTarget(t)
	defer closeSrv()
	workdir := tempWorkdir(t)
	t.Setenv("JMETER_MCP_WORKDIR", workdir)

	out := server.CreateTestPlan(map[string]any{
		"file_name": "par_missing.jmx", "host": host, "port": float64(port),
		"protocol": "http",
		"requests": []any{map[string]any{
			"name": "GET /", "path": "/", "method": "GET",
		}},
		"logic_controllers": []any{map[string]any{
			"kind": "parallel",
			"requests": []any{
				map[string]any{"name": "a", "path": "/a", "method": "GET"},
			},
		}},
	})
	if ok, _ := out["ok"].(bool); !ok {
		t.Fatalf("create_test_plan: %v", out)
	}
	r := server.RunTest(map[string]any{"jmx_file": out["path"], "timeout_sec": 30})
	if ok, _ := r["ok"].(bool); ok {
		t.Fatal("run phải bị chặn khi thiếu bzm-parallel")
	}
	e, _ := r["error"].(string)
	if !strings.Contains(e, "bzm-parallel") || strings.Contains(e, "jpgc-parallel") {
		t.Fatalf("error thiếu/sai plugin id: %v", e)
	}
}

// TestParallelDetectionClasses verifies JMX containing either ParallelSampler or
// ParallelHTTPSampler is detected as requiring bzm-parallel.
func TestParallelDetectionClasses(t *testing.T) {
	for _, className := range []string{
		"com.blazemeter.jmeter.controller.ParallelSampler",
		"com.blazemeter.jmeter.http.ParallelHTTPSampler",
	} {
		doc := `<?xml version="1.0"?><jmeterTestPlan version="1.2"><hashTree>` +
			`<` + className + ` testclass="` + className + `"/>` +
			`</hashTree></jmeterTestPlan>`
		f, err := os.CreateTemp(t.TempDir(), "det_*.jmx")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteString(doc); err != nil {
			t.Fatal(err)
		}
		f.Close()
		reqs, err := plugins.RequirementsFromJmx(f.Name())
		if err != nil {
			t.Fatal(err)
		}
		if len(reqs) != 1 || reqs[0].PluginID != "bzm-parallel" {
			t.Fatalf("%s → requirements=%v, muốn [bzm-parallel]", className, reqs)
		}
	}
}

// TestParallelControllerRealRun runs a real E2E plan with kind:"parallel" → JMeter
// deserializes ParallelSampler (bzm-parallel) → JTL contains samples.
// Skips when JMeter or the plugin is not installed.
func TestParallelControllerRealRun(t *testing.T) {
	exe, err := runner.FindJmeter("")
	if err != nil {
		t.Skipf("không có JMeter: %v", err)
	}
	if st := plugins.ProbePlugin(exe, plugins.BZM_PARALLEL, nil, ""); st.Status != "available" {
		t.Skipf("bzm-parallel không cài: %s", st.Status)
	}

	host, port, closeSrv := localTarget(t)
	defer closeSrv()
	workdir := tempWorkdir(t)
	t.Setenv("JMETER_MCP_WORKDIR", workdir)

	out := server.CreateTestPlan(map[string]any{
		"file_name": "parallel_e2e.jmx", "host": host, "port": float64(port),
		"protocol": "http",
		"requests": []any{map[string]any{
			"name": "GET /", "path": "/", "method": "GET",
		}},
		"logic_controllers": []any{map[string]any{
			"kind":                   "parallel",
			"count_limit":            2,
			"generate_parent_sample": true,
			"requests": []any{
				map[string]any{"name": "a", "path": "/a", "method": "GET"},
				map[string]any{"name": "b", "path": "/b", "method": "GET"},
			},
		}},
	})
	if ok, _ := out["ok"].(bool); !ok {
		t.Fatalf("create_test_plan: %v", out)
	}
	rp, _ := out["requiredPlugins"].([]string)
	found := false
	for _, id := range rp {
		if id == "bzm-parallel" {
			found = true
		}
	}
	if !found {
		t.Fatalf("requiredPlugins=%v thiếu bzm-parallel", rp)
	}

	r := server.RunTest(map[string]any{
		"jmx_file":    out["path"],
		"timeout_sec": 120,
	})
	if ok, _ := r["ok"].(bool); !ok {
		t.Fatalf("run_test: %v", r["error"])
	}
	if to, _ := r["timedOut"].(bool); to {
		t.Fatal("parallel run timed out")
	}
	jtl, _ := r["jtlPath"].(string)
	if jtl == "" {
		jtl, _ = r["jtl"].(string)
	}
	res := server.AnalyzeResults(map[string]any{"jtl_file": jtl})
	if ok, _ := res["ok"].(bool); !ok {
		t.Fatalf("analyze_results: %v", res["error"])
	}
	total, _ := res["total"].(map[string]any)
	if sc, _ := jnum(total["sampleCount"]); sc <= 0 {
		t.Fatalf("sampleCount=%v — JMeter không chạy được ParallelSampler", res)
	}
}

// TestDummySampler verifies request type:"dummy" emits jpgc-dummy DummySampler
// with DummyElement property keys (SUCCESFULL — the plugin's three-s typo)
// and reports jpgc-dummy in requiredPlugins.
func TestDummySampler(t *testing.T) {
	host, port, closeSrv := localTarget(t)
	defer closeSrv()
	workdir := tempWorkdir(t)
	t.Setenv("JMETER_MCP_WORKDIR", workdir)

	out := server.CreateTestPlan(map[string]any{
		"file_name": "dummy.jmx", "host": host, "port": float64(port),
		"protocol": "http",
		"requests": []any{map[string]any{
			"type":             "dummy",
			"name":             "fake-ok",
			"response_code":    "200",
			"response_time_ms": 42,
			"response_data":    `{"ok":true}`,
			"assertions": []any{map[string]any{
				"kind": "response", "patterns": []any{"ok"},
			}},
		}},
	})
	if ok, _ := out["ok"].(bool); !ok {
		t.Fatalf("create_test_plan: %v", out)
	}
	plugins, _ := out["requiredPlugins"].([]string)
	var ids []string
	for _, p := range plugins {
		ids = append(ids, p)
	}
	if len(ids) != 1 || ids[0] != "jpgc-dummy" {
		t.Fatalf("requiredPlugins=%v, muốn [jpgc-dummy]", ids)
	}
	p, _ := out["path"].(string)
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	jmxText := string(data)
	for _, want := range []string{
		"kg.apc.jmeter.samplers.DummySampler",
		`<boolProp name="SUCCESFULL">true</boolProp>`,
		`<stringProp name="RESPONSE_CODE">200</stringProp>`,
		`<stringProp name="RESPONSE_TIME">42</stringProp>`,
		`<stringProp name="RESPONSE_DATA">{"ok":true}</stringProp>`,
	} {
		if !strings.Contains(jmxText, want) {
			t.Fatalf("JMX thiếu %q:\n%s", want, jmxText)
		}
	}
}

// TestListPlugins verifies list_plugins returns entries for the full registry.
func TestListPlugins(t *testing.T) {
	if _, err := runner.FindJmeter(""); err != nil {
		t.Skipf("không có JMeter: %v", err)
	}
	out := server.ListPlugins()
	if ok, _ := out["ok"].(bool); !ok {
		t.Fatalf("list_plugins: %v", out)
	}
	rows, ok := out["plugins"].([]map[string]any)
	if !ok {
		t.Fatalf("plugins không phải list: %T", out["plugins"])
	}
	ids := map[string]bool{}
	for _, r := range rows {
		id, _ := r["pluginId"].(string)
		ids[id] = true
	}
	for _, want := range []string{"jpgc-tst", "jpgc-casutg", "bzm-parallel", "jpgc-dummy"} {
		if !ids[want] {
			t.Fatalf("list_plugins thiếu %s: %v", want, rows)
		}
	}
}
