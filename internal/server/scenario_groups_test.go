package server

// Port of tests/test_scenario_groups.py — server-level tests for scenario_groups.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/neko-labs-hq/mcp-jmeter/internal/xmlutil"
)

func parseJmxFile(t *testing.T, path string) *xmlutil.Elem {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	root, err := xmlutil.Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	return root
}

// groupTree finds the hashTree containing elements of the group with the given testname.
func groupTree(t *testing.T, root *xmlutil.Elem, name string) *xmlutil.Elem {
	t.Helper()
	planTree := root.Find("./hashTree/hashTree")
	if planTree == nil {
		t.Fatal("thiếu plan hashTree")
	}
	for i, el := range planTree.Children {
		if el.Get("testname") == name {
			if i+1 >= len(planTree.Children) || planTree.Children[i+1].Tag != "hashTree" {
				t.Fatalf("group %q thiếu hashtree", name)
			}
			return planTree.Children[i+1]
		}
	}
	t.Fatalf("group not found: %s", name)
	return nil
}

func scenarioCreate(t *testing.T, wd, name string, extra map[string]any) (map[string]any, string) {
	t.Helper()
	t.Setenv("JMETER_MCP_WORKDIR", wd)
	args := map[string]any{"file_name": name, "host": "example.test"}
	for k, v := range extra {
		args[k] = v
	}
	out := CreateTestPlan(args)
	return out, filepath.Join(wd, name)
}

func TestServerBuildsMixedGroupsWithMetadataAndScopedWarnings(t *testing.T) {
	wd := t.TempDir()
	out, path := scenarioCreate(t, wd, "mixed.jmx", map[string]any{
		"scenario_groups": []any{
			map[string]any{
				"name": "Closed buyers", "model": "closed",
				"num_threads": 2, "ramp_time_sec": 1, "loops": 2,
				"requests":   []any{map[string]any{"name": "BUY", "path": "/buy"}},
				"assertions": []any{map[string]any{"kind": "duration", "duration_ms": 1000}},
				"headers":    map[string]any{"X-Flow": "buyers"},
			},
			map[string]any{
				"name": "Open browsers", "model": "open",
				"open_model_profile": []any{
					map[string]any{
						"start_rps": 1, "end_rps": 1, "duration_sec": 2,
						"distribution": "even",
					},
				},
				"requests": []any{map[string]any{"name": "BROWSE", "path": "/browse"}},
				"headers":  map[string]any{"X-Flow": "browsers"},
			},
		},
	})
	if ok, _ := out["ok"].(bool); !ok {
		t.Fatalf("out = %v", out)
	}
	if rp := strList(out["requiredPlugins"]); len(rp) != 0 {
		t.Fatalf("requiredPlugins = %v", out["requiredPlugins"])
	}
	d := derivedOf(out)
	if d["model"] != "mixed" || !numEq(d["scenarioGroupCount"], 2) ||
		!numEq(d["configuredSamplerCount"], 2) || !numEq(d["closedPeakThreads"], 2) {
		t.Fatalf("derived = %v", d)
	}
	if d["openConcurrencyIsDynamic"] != true {
		t.Fatalf("openConcurrencyIsDynamic = %v", d["openConcurrencyIsDynamic"])
	}
	groups := derivedGroupList(t, out)
	if len(groups) != 2 {
		t.Fatalf("scenarioGroups = %v", d["scenarioGroups"])
	}
	closed := groups[0]
	opened := groups[1]
	if !numEq(closed["totalSamples"], 4) || !numEq(opened["durationSec"], 2) ||
		!numEq(opened["peakRps"], 1) {
		t.Fatalf("closed=%v opened=%v", closed, opened)
	}
	warns := warnText(out)
	if strings.Contains(warns, "Closed buyers") && strings.Contains(warns, "KHÔNG CÓ ASSERTION") {
		t.Fatalf("closed group có assertion mà vẫn warning: %s", warns)
	}
	if !(strings.Contains(warns, "Open browsers") && strings.Contains(warns, "KHÔNG CÓ ASSERTION")) {
		t.Fatalf("open group phải warning: %s", warns)
	}
	root := parseJmxFile(t, path)
	closedTree := groupTree(t, root, "Closed buyers")
	openTree := groupTree(t, root, "Open browsers")
	if len(closedTree.FindAll(".//HTTPSamplerProxy")) != 1 {
		t.Fatal("closed tree samplers")
	}
	if len(openTree.FindAll(".//HTTPSamplerProxy")) != 1 {
		t.Fatal("open tree samplers")
	}
}

func TestServerScenarioSupportsControllerOnlyFlowAndTimeoutInheritance(t *testing.T) {
	wd := t.TempDir()
	out, path := scenarioCreate(t, wd, "controller.jmx", map[string]any{
		"connect_timeout_ms": 123, "response_timeout_ms": 456,
		"scenario_groups": []any{
			map[string]any{
				"name": "Controller flow", "model": "closed",
				"requests": []any{},
				"logic_controllers": []any{
					map[string]any{
						"kind":     "once",
						"requests": []any{map[string]any{"name": "LOGIN", "path": "/login"}},
					},
				},
			},
		},
	})
	if ok, _ := out["ok"].(bool); !ok {
		t.Fatalf("out = %v", out)
	}
	groups := derivedGroupList(t, out)
	g := groups[0]
	if !numEq(g["configuredSamplerCount"], 1) || g["samplersPerIterationIsUpperBound"] != true {
		t.Fatalf("group = %v", g)
	}
	root := parseJmxFile(t, path)
	sampler := root.Find(".//HTTPSamplerProxy[@testname='LOGIN']")
	if sampler == nil {
		t.Fatal("thiếu sampler LOGIN")
	}
	if propOf(sampler, "HTTPSampler.connect_timeout") != "123" ||
		propOf(sampler, "HTTPSampler.response_timeout") != "456" {
		t.Fatalf("timeouts = %q %q", propOf(sampler, "HTTPSampler.connect_timeout"),
			propOf(sampler, "HTTPSampler.response_timeout"))
	}
}

func TestServerScenarioRejectsAmbiguousLegacyInputs(t *testing.T) {
	cases := []struct {
		name  string
		extra map[string]any
		want  string
	}{
		{"requests", map[string]any{
			"requests": []any{map[string]any{"name": "LEGACY", "path": "/"}}}, "legacy fields"},
		{"stages", map[string]any{"stages": []any{}}, "legacy fields"},
		{"parameterize", map[string]any{"parameterize": true}, "legacy fields"},
		{"num_threads", map[string]any{"num_threads": 11}, "legacy fields"},
	}
	for _, tc := range cases {
		wd := t.TempDir()
		extra := map[string]any{
			"scenario_groups": []any{
				map[string]any{
					"name": "Only", "model": "closed",
					"requests": []any{map[string]any{"name": "FLOW", "path": "/"}},
				},
			},
		}
		for k, v := range tc.extra {
			extra[k] = v
		}
		out, _ := scenarioCreate(t, wd, "bad.jmx", extra)
		if ok, _ := out["ok"].(bool); ok {
			t.Fatalf("%s: phải lỗi: %v", tc.name, out)
		}
		if !strings.Contains(errText(out), tc.want) {
			t.Fatalf("%s: error = %v, muốn chứa %q", tc.name, out["error"], tc.want)
		}
	}
}

func TestServerScenarioValidatesGroupShape(t *testing.T) {
	cases := []struct {
		groups any
		want   string
	}{
		{[]any{}, "không rỗng"},
		{[]any{map[string]any{
			"name": "X", "model": "closed", "requests": []any{}}},
			"HTTP request"},
		{[]any{
			map[string]any{"name": "X", "model": "closed",
				"requests": []any{map[string]any{"name": "A", "path": "/"}}},
			map[string]any{"name": "X", "model": "closed",
				"requests": []any{map[string]any{"name": "B", "path": "/"}}},
		}, "bị trùng"},
		{[]any{map[string]any{
			"name": "X", "model": "open",
			"requests": []any{map[string]any{"name": "A", "path": "/"}}}}, "cần open_model_schedule"},
		{[]any{map[string]any{
			"name": "X", "model": "open", "num_threads": 1,
			"open_model_schedule": "rate(1/sec) even_arrivals(1 sec)",
			"requests":            []any{map[string]any{"name": "A", "path": "/"}}}}, "closed-only"},
	}
	for i, tc := range cases {
		wd := t.TempDir()
		out, _ := scenarioCreate(t, wd, "bad-group.jmx", map[string]any{
			"scenario_groups": tc.groups,
		})
		if ok, _ := out["ok"].(bool); ok {
			t.Fatalf("case %d: phải lỗi: %v", i, out)
		}
		if !strings.Contains(errText(out), tc.want) {
			t.Fatalf("case %d: error = %v, muốn chứa %q", i, out["error"], tc.want)
		}
	}
}

func TestServerScenarioUnionsShapingPluginRequirement(t *testing.T) {
	wd := t.TempDir()
	out, _ := scenarioCreate(t, wd, "plugin.jmx", map[string]any{
		"scenario_groups": []any{
			map[string]any{
				"name": "Shaped", "model": "closed",
				"requests": []any{map[string]any{"name": "FLOW", "path": "/"}},
				"throughput_shaping_schedule": []any{
					map[string]any{"start_rps": 1, "end_rps": 1, "duration_sec": 1},
				},
			},
			map[string]any{
				"name": "Plain", "model": "closed",
				"requests": []any{map[string]any{"name": "PLAIN", "path": "/"}},
			},
		},
	})
	if ok, _ := out["ok"].(bool); !ok {
		t.Fatalf("out = %v", out)
	}
	rp := strList(out["requiredPlugins"])
	if len(rp) != 1 || rp[0] != "jpgc-tst" {
		t.Fatalf("requiredPlugins = %v", out["requiredPlugins"])
	}
	groups := derivedGroupList(t, out)
	if _, ok := groups[0]["throughputShaping"]; !ok {
		t.Fatalf("group0 = %v", groups[0])
	}
}

// derivedGroupList reads derived.scenarioGroups ([]map[string]any).
func derivedGroupList(t *testing.T, out map[string]any) []map[string]any {
	t.Helper()
	d := derivedOf(out)
	switch v := d["scenarioGroups"].(type) {
	case []map[string]any:
		return v
	case []any:
		var out2 []map[string]any
		for _, item := range v {
			if m, ok := item.(map[string]any); ok {
				out2 = append(out2, m)
			}
		}
		return out2
	}
	t.Fatalf("scenarioGroups kiểu lạ: %T", d["scenarioGroups"])
	return nil
}

func TestServerLegacyModeStillRequiresRequests(t *testing.T) {
	wd := t.TempDir()
	out, _ := scenarioCreate(t, wd, "legacy.jmx", nil)
	if ok, _ := out["ok"].(bool); ok {
		t.Fatalf("phải lỗi: %v", out)
	}
	if !strings.Contains(errText(out), "requests là bắt buộc") {
		t.Fatalf("error = %v", out["error"])
	}
}

func TestServerScenarioRejectsPlanLevelThinkTime(t *testing.T) {
	wd := t.TempDir()
	out, _ := scenarioCreate(t, wd, "leak.jmx", map[string]any{
		"think_time_ms": 5000,
		"scenario_groups": []any{
			map[string]any{
				"name": "Open", "model": "open",
				"open_model_schedule": "rate(1/sec) even_arrivals(1 sec)",
				"requests":            []any{map[string]any{"name": "X", "path": "/"}},
			},
		},
	})
	if ok, _ := out["ok"].(bool); ok {
		t.Fatalf("phải lỗi: %v", out)
	}
	if !strings.Contains(errText(out), "think_time_ms") ||
		!strings.Contains(errText(out), "TestPlan-scope") {
		t.Fatalf("error = %v", out["error"])
	}
}

func TestServerScenarioPerGroupThinkTimeIsScoped(t *testing.T) {
	wd := t.TempDir()
	out, path := scenarioCreate(t, wd, "grouped.jmx", map[string]any{
		"scenario_groups": []any{
			map[string]any{
				"name": "Closed", "model": "closed", "think_time_ms": 100,
				"requests": []any{map[string]any{"name": "A", "path": "/"}},
			},
			map[string]any{
				"name": "Open", "model": "open",
				"open_model_schedule": "rate(1/sec) even_arrivals(1 sec)",
				"requests":            []any{map[string]any{"name": "B", "path": "/"}},
			},
		},
	})
	if ok, _ := out["ok"].(bool); !ok {
		t.Fatalf("out = %v", out)
	}
	root := parseJmxFile(t, path)
	if groupTree(t, root, "Closed").Find(".//ConstantTimer") == nil {
		t.Fatal("closed thiếu ConstantTimer")
	}
	if groupTree(t, root, "Open").Find(".//ConstantTimer") != nil {
		t.Fatal("open không được có ConstantTimer")
	}
}

func TestServerScenarioRejectsPlanScopeSyncWithOpenGroup(t *testing.T) {
	wd := t.TempDir()
	out, _ := scenarioCreate(t, wd, "leak.jmx", map[string]any{
		"sync_group_size": 5,
		"scenario_groups": []any{
			map[string]any{
				"name": "Open", "model": "open",
				"open_model_schedule": "rate(1/sec) even_arrivals(1 sec)",
				"requests":            []any{map[string]any{"name": "X", "path": "/"}},
			},
		},
	})
	if ok, _ := out["ok"].(bool); ok {
		t.Fatalf("phải lỗi: %v", out)
	}
	if !strings.Contains(errText(out), "sync") ||
		!strings.Contains(errText(out), "arrival cadence") {
		t.Fatalf("error = %v", out["error"])
	}
}

func TestServerScenarioRejectsPerGroupSyncOnOpenGroup(t *testing.T) {
	wd := t.TempDir()
	out, _ := scenarioCreate(t, wd, "leak2.jmx", map[string]any{
		"scenario_groups": []any{
			map[string]any{
				"name": "Open", "model": "open",
				"open_model_schedule": "rate(1/sec) even_arrivals(1 sec)",
				"sync_group_size":     5,
				"requests":            []any{map[string]any{"name": "X", "path": "/"}},
			},
		},
	})
	if ok, _ := out["ok"].(bool); ok {
		t.Fatalf("phải lỗi: %v", out)
	}
	if !strings.Contains(errText(out), "sync") {
		t.Fatalf("error = %v", out["error"])
	}
}

func TestServerScenarioAllowsSyncOnClosedGroup(t *testing.T) {
	wd := t.TempDir()
	out, path := scenarioCreate(t, wd, "spike.jmx", map[string]any{
		"sync_group_size": 5,
		"scenario_groups": []any{
			map[string]any{
				"name": "Closed", "model": "closed",
				"num_threads": 5, "loops": 1,
				"requests": []any{map[string]any{"name": "X", "path": "/"}},
			},
		},
	})
	if ok, _ := out["ok"].(bool); !ok {
		t.Fatalf("out = %v", out)
	}
	if parseJmxFile(t, path).Find(".//SyncTimer") == nil {
		t.Fatal("thiếu SyncTimer")
	}
}
