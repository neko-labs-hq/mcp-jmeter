package server

// Port of tool-level tests from tests/test_managers_and_controllers.py — dict input
// reaches the JMX file with exact property names.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/neko-labs-hq/mcp-jmeter/internal/xmlutil"
)

func mgrCreated(t *testing.T, wd, name string, extra map[string]any) (map[string]any, *xmlutil.Elem) {
	t.Helper()
	t.Setenv("JMETER_MCP_WORKDIR", wd)
	args := map[string]any{
		"file_name": name, "host": "api.example.com",
		"requests": []any{map[string]any{"name": "G", "path": "/"}},
	}
	for k, v := range extra {
		args[k] = v
	}
	out := CreateTestPlan(args)
	if ok, _ := out["ok"].(bool); !ok {
		t.Fatalf("out = %v", out)
	}
	data, err := os.ReadFile(filepath.Join(wd, name))
	if err != nil {
		t.Fatal(err)
	}
	root, err := xmlutil.Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	return out, root
}

func TestToolOpenModelThreadGroupExposesSeedAndErrorPolicy(t *testing.T) {
	wd := t.TempDir()
	_, root := mgrCreated(t, wd, "open-model.jmx", map[string]any{
		"open_model_schedule":        "rate(5/sec) even_arrivals(1 min)",
		"open_model_random_seed":     42,
		"open_model_on_sample_error": "stopthread",
	})
	tg := root.Find(".//OpenModelThreadGroup")
	if tg == nil {
		t.Fatal("thiếu OpenModelThreadGroup")
	}
	if propOf(tg, "OpenModelThreadGroup.schedule") != "rate(5/sec) even_arrivals(1 min)" {
		t.Fatalf("schedule = %q", propOf(tg, "OpenModelThreadGroup.schedule"))
	}
	if propOf(tg, "OpenModelThreadGroup.random_seed") != "42" {
		t.Fatalf("random_seed = %q", propOf(tg, "OpenModelThreadGroup.random_seed"))
	}
	if propOf(tg, "ThreadGroup.on_sample_error") != "stopthread" {
		t.Fatalf("on_sample_error = %q", propOf(tg, "ThreadGroup.on_sample_error"))
	}
}

func TestToolCacheManager(t *testing.T) {
	wd := t.TempDir()
	_, root := mgrCreated(t, wd, "cm.jmx", map[string]any{
		"cache_manager": map[string]any{
			"clear_each_iteration": true, "max_size": 2000,
		},
	})
	cm := root.Find(".//CacheManager")
	if cm == nil {
		t.Fatal("thiếu CacheManager")
	}
	if boolPropOf(cm, "clearEachIteration") != "true" {
		t.Fatalf("clearEachIteration = %q", boolPropOf(cm, "clearEachIteration"))
	}
	if propOf(cm, "maxSize") != "2000" {
		t.Fatalf("maxSize = %q", propOf(cm, "maxSize"))
	}
}

func TestToolAuthManager(t *testing.T) {
	wd := t.TempDir()
	_, root := mgrCreated(t, wd, "am.jmx", map[string]any{
		"auth_manager": map[string]any{
			"authorizations": []any{map[string]any{
				"url": "https://api/", "username": "${__P(u,)}",
				"password": "${__P(p,)}", "mechanism": "BASIC",
			}},
		},
	})
	am := root.Find(".//AuthManager")
	if am == nil {
		t.Fatal("thiếu AuthManager")
	}
	item := am.Find(".//elementProp[@elementType='Authorization']")
	if item == nil {
		t.Fatal("thiếu Authorization elementProp")
	}
	if propOf(item, "Authorization.mechanism") != "BASIC" {
		t.Fatalf("mechanism = %q", propOf(item, "Authorization.mechanism"))
	}
}

func TestToolAuthLiteralCredentialsWarn(t *testing.T) {
	wd := t.TempDir()
	t.Setenv("JMETER_MCP_WORKDIR", wd)
	out := CreateTestPlan(map[string]any{
		"file_name": "am2.jmx", "host": "api.example.com",
		"requests": []any{map[string]any{"name": "G", "path": "/"}},
		"auth_manager": map[string]any{
			"authorizations": []any{map[string]any{
				"url": "https://api/", "username": "admin", "password": "hunter2",
			}},
		},
	})
	if ok, _ := out["ok"].(bool); !ok {
		t.Fatalf("out = %v", out)
	}
	w := warnText(out)
	if !strings.Contains(w, "literal") || !strings.Contains(w, "username") ||
		!strings.Contains(w, "password") {
		t.Fatalf("warnings = %s", w)
	}
}

func TestToolAuthParameterizedCredentialsNoWarn(t *testing.T) {
	wd := t.TempDir()
	t.Setenv("JMETER_MCP_WORKDIR", wd)
	out := CreateTestPlan(map[string]any{
		"file_name": "am3.jmx", "host": "api.example.com",
		"requests": []any{map[string]any{"name": "G", "path": "/"}},
		"auth_manager": map[string]any{
			"authorizations": []any{map[string]any{
				"url": "https://api/", "username": "${__P(u,)}",
				"password": "${__P(p,)}",
			}},
		},
	})
	if strings.Contains(warnText(out), "literal") {
		t.Fatalf("warnings = %s", warnText(out))
	}
}

func TestToolDnsCacheManager(t *testing.T) {
	wd := t.TempDir()
	_, root := mgrCreated(t, wd, "dns.jmx", map[string]any{
		"dns_cache_manager": map[string]any{
			"static_hosts": []any{map[string]any{
				"name": "api.local", "address": "10.0.0.9",
			}},
		},
	})
	dns := root.Find(".//DNSCacheManager")
	if dns == nil {
		t.Fatal("thiếu DNSCacheManager")
	}
	if boolPropOf(dns, "DNSCacheManager.isCustomResolver") != "true" {
		t.Fatalf("isCustomResolver = %q", boolPropOf(dns, "DNSCacheManager.isCustomResolver"))
	}
	item := dns.Find(".//elementProp[@elementType='StaticHost']")
	if item == nil {
		t.Fatal("thiếu StaticHost elementProp")
	}
	if propOf(item, "StaticHost.Address") != "10.0.0.9" {
		t.Fatalf("Address = %q", propOf(item, "StaticHost.Address"))
	}
}

func TestToolLogicControllers(t *testing.T) {
	wd := t.TempDir()
	_, root := mgrCreated(t, wd, "lc.jmx", map[string]any{
		"logic_controllers": []any{
			map[string]any{
				"kind": "if", "condition": "${__jexl3(true)}",
				"requests": []any{map[string]any{"name": "IfReq", "path": "/if"}},
			},
			map[string]any{
				"kind": "throughput", "style": "percent", "throughput": 25.0,
				"requests": []any{map[string]any{"name": "TpReq", "path": "/tp"}},
			},
		},
	})
	if root.Find(".//IfController") == nil {
		t.Fatal("thiếu IfController")
	}
	tc := root.Find(".//ThroughputController")
	if tc == nil {
		t.Fatal("thiếu ThroughputController")
	}
	if propOf(tc, "ThroughputController.style") != "1" {
		t.Fatalf("style = %q", propOf(tc, "ThroughputController.style"))
	}
	names := map[string]bool{}
	for _, s := range root.FindAll(".//HTTPSamplerProxy") {
		names[s.Get("testname")] = true
	}
	if !names["IfReq"] || !names["TpReq"] {
		t.Fatalf("names = %v", names)
	}
}

func TestToolControllerOnlyMetadataAndWarningsIncludeWrappedRequests(t *testing.T) {
	wd := t.TempDir()
	t.Setenv("JMETER_MCP_WORKDIR", wd)
	out := CreateTestPlan(map[string]any{
		"file_name": "controller-only.jmx", "host": "api.example.com",
		"requests": []any{}, "num_threads": 2, "loops": 3,
		"logic_controllers": []any{
			map[string]any{
				"kind": "if", "condition": "true",
				"requests": []any{map[string]any{
					"name": "Wrapped", "path": "/wrapped",
					"headers":    map[string]any{"Authorization": "Bearer literal-token"},
					"assertions": []any{map[string]any{"patterns": []any{"ok"}}},
				}},
			},
		},
	})
	if ok, _ := out["ok"].(bool); !ok {
		t.Fatalf("out = %v", out)
	}
	d := derivedOf(out)
	if !numEq(d["configuredSamplerCount"], 1) || !numEq(d["samplersPerIteration"], 1) ||
		d["samplersPerIterationIsUpperBound"] != true || !numEq(d["totalSamplesUpperBound"], 6) {
		t.Fatalf("derived = %v", d)
	}
	if _, has := d["totalSamplesExpected"]; has {
		t.Fatalf("totalSamplesExpected không được có: %v", d)
	}
	w := warnText(out)
	if strings.Contains(w, "KHÔNG CÓ ASSERTION NÀO") {
		t.Fatalf("wrapped request có assertion: %s", w)
	}
	if !strings.Contains(w, "Authorization") || !strings.Contains(w, "plaintext") {
		t.Fatalf("warnings thiếu secret-header: %s", w)
	}
}

func TestToolWhileControllerDoesNotClaimAFiniteSampleUpperBound(t *testing.T) {
	wd := t.TempDir()
	t.Setenv("JMETER_MCP_WORKDIR", wd)
	out := CreateTestPlan(map[string]any{
		"file_name": "while-metadata.jmx", "host": "api.example.com",
		"requests": []any{}, "num_threads": 2, "loops": 3,
		"logic_controllers": []any{
			map[string]any{
				"kind": "while", "condition": "${keepGoing}",
				"requests": []any{map[string]any{"name": "Wrapped", "path": "/wrapped"}},
			},
		},
	})
	if ok, _ := out["ok"].(bool); !ok {
		t.Fatalf("out = %v", out)
	}
	d := derivedOf(out)
	if !numEq(d["configuredSamplerCount"], 1) {
		t.Fatalf("derived = %v", d)
	}
	if _, has := d["samplersPerIteration"]; has {
		t.Fatalf("samplersPerIteration không được có: %v", d)
	}
	if d["samplersPerIterationIsDynamic"] != true || d["totalSamplesIsDynamic"] != true {
		t.Fatalf("derived = %v", d)
	}
	if _, has := d["totalSamplesUpperBound"]; has {
		t.Fatalf("totalSamplesUpperBound không được có: %v", d)
	}
	if _, has := d["totalSamplesExpected"]; has {
		t.Fatalf("totalSamplesExpected không được có: %v", d)
	}
}

func TestToolLogicControllerRequestInheritsPlanTimeout(t *testing.T) {
	// Request inside a controller must inherit plan-level timeout like flat requests.
	wd := t.TempDir()
	_, root := mgrCreated(t, wd, "lct.jmx", map[string]any{
		"response_timeout_ms": 45000,
		"logic_controllers": []any{
			map[string]any{
				"kind":     "once",
				"requests": []any{map[string]any{"name": "OnceReq", "path": "/o"}},
			},
		},
	})
	var once *xmlutil.Elem
	for _, s := range root.FindAll(".//HTTPSamplerProxy") {
		if s.Get("testname") == "OnceReq" {
			once = s
		}
	}
	if once == nil {
		t.Fatal("thiếu OnceReq")
	}
	if propOf(once, "HTTPSampler.response_timeout") != "45000" {
		t.Fatalf("response_timeout = %q", propOf(once, "HTTPSampler.response_timeout"))
	}
}

func TestToolLogicControllerBadKindReportsError(t *testing.T) {
	wd := t.TempDir()
	t.Setenv("JMETER_MCP_WORKDIR", wd)
	out := CreateTestPlan(map[string]any{
		"file_name": "lcbad.jmx", "host": "api.example.com",
		"requests": []any{map[string]any{"name": "G", "path": "/"}},
		"logic_controllers": []any{
			map[string]any{
				"kind":     "switch",
				"requests": []any{map[string]any{"name": "G", "path": "/"}},
			},
		},
	})
	if ok, _ := out["ok"].(bool); ok {
		t.Fatalf("phải lỗi: %v", out)
	}
	if !strings.Contains(errText(out), "kind") {
		t.Fatalf("error = %v", out["error"])
	}
}
