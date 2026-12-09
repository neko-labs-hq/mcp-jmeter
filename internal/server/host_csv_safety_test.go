package server

// Port of tests/test_host_csv_safety.py — host allow-list for existing JMX
// (run_test/validate_test_plan block BEFORE subprocess) and CSV paths inside sandbox.

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/neko-labs-hq/mcp-jmeter/internal/runner"
)

// errText returns the "TypeName: message" string in out["error"].
func errText(out map[string]any) string { return fmt.Sprint(out["error"]) }

func samplerDomainXML(domain, enabled string) string {
	return `<?xml version="1.0" encoding="UTF-8"?>
<jmeterTestPlan version="1.2" properties="5.0" jmeter="5.6.3">
  <hashTree>
    <TestPlan testclass="TestPlan" testname="T" enabled="true"/>
    <hashTree>
      <ThreadGroup testclass="ThreadGroup" testname="TG" enabled="true"/>
      <hashTree>
        <HTTPSamplerProxy guiclass="HttpTestSampleGui" testclass="HTTPSamplerProxy"
                          testname="S" enabled="` + enabled + `">
          <stringProp name="HTTPSampler.domain">` + domain + `</stringProp>
          <stringProp name="HTTPSampler.path">/</stringProp>
        </HTTPSamplerProxy>
        <hashTree/>
      </hashTree>
    </hashTree>
  </hashTree>
</jmeterTestPlan>
`
}

// fakeRunner replaces runner.RunTest: writes an empty JTL and returns success.
// Returns a pointer to the call counter.
func fakeRunner(t *testing.T, calls *int) {
	t.Helper()
	old := runTestFn
	runTestFn = func(o *runner.RunOptions) (*runner.RunResult, error) {
		*calls++
		if o.JtlPath != nil {
			os.WriteFile(*o.JtlPath,
				[]byte("timeStamp,elapsed,label,responseCode,responseMessage,"+
					"threadName,dataType,success,failureMessage,bytes,sentBytes,"+
					"grpThreads,allThreads,URL,Latency,IdleTime,Connect\n"), 0o600)
		}
		return &runner.RunResult{
			Returncode: 0, JtlPath: o.JtlPath,
			Command: []string{"jmeter"}, DurationSec: 0.01,
		}, nil
	}
	t.Cleanup(func() { runTestFn = old })
}

func writePlan(t *testing.T, workdir, name, xml string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(workdir, name), []byte(xml), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestRunTestBlocksExistingJMXOutsideAllowList(t *testing.T) {
	wd := t.TempDir()
	t.Setenv("JMETER_MCP_WORKDIR", wd)
	t.Setenv("JMETER_MCP_ALLOW_RUN", "1")
	t.Setenv("JMETER_MCP_ALLOWED_HOSTS", "ok.example")
	writePlan(t, wd, "foreign.jmx", samplerDomainXML("evil.example", "true"))
	calls := 0
	fakeRunner(t, &calls)

	out := RunTest(map[string]any{"jmx_file": "foreign.jmx"})
	if ok, _ := out["ok"].(bool); ok {
		t.Fatalf("phải bị chặn: %v", out)
	}
	if !strings.Contains(errText(out), "evil.example") {
		t.Fatalf("error = %v", out["error"])
	}
	if calls != 0 {
		t.Fatalf("runner bị gọi %d lần — host check phải chạy trước subprocess", calls)
	}
}

func TestRunTestAllowsExistingJMXInsideAllowList(t *testing.T) {
	wd := t.TempDir()
	t.Setenv("JMETER_MCP_WORKDIR", wd)
	t.Setenv("JMETER_MCP_ALLOW_RUN", "1")
	t.Setenv("JMETER_MCP_ALLOWED_HOSTS", "ok.example,.corp.test")
	writePlan(t, wd, "ok.jmx", samplerDomainXML("sub.corp.test", "true"))
	calls := 0
	fakeRunner(t, &calls)

	out := RunTest(map[string]any{"jmx_file": "ok.jmx"})
	if ok, _ := out["ok"].(bool); !ok {
		t.Fatalf("phải chạy: %v", out)
	}
	if calls != 1 {
		t.Fatalf("calls = %d", calls)
	}
}

func TestRunTestBlocksUnprovableVariableDomain(t *testing.T) {
	wd := t.TempDir()
	t.Setenv("JMETER_MCP_WORKDIR", wd)
	t.Setenv("JMETER_MCP_ALLOW_RUN", "1")
	t.Setenv("JMETER_MCP_ALLOWED_HOSTS", "ok.example")
	writePlan(t, wd, "dynamic.jmx", samplerDomainXML("${__P(target,)}", "true"))
	calls := 0
	fakeRunner(t, &calls)

	out := RunTest(map[string]any{"jmx_file": "dynamic.jmx"})
	if ok, _ := out["ok"].(bool); ok {
		t.Fatalf("phải bị chặn: %v", out)
	}
	if !strings.Contains(errText(out), "không chứng minh được") {
		t.Fatalf("error = %v", out["error"])
	}
	if calls != 0 {
		t.Fatalf("calls = %d", calls)
	}
}

func TestValidateTestPlanBlocksForeignHost(t *testing.T) {
	wd := t.TempDir()
	t.Setenv("JMETER_MCP_WORKDIR", wd)
	t.Setenv("JMETER_MCP_ALLOW_RUN", "1")
	t.Setenv("JMETER_MCP_ALLOWED_HOSTS", "ok.example")
	writePlan(t, wd, "foreign.jmx", samplerDomainXML("evil.example", "true"))
	calls := 0
	fakeRunner(t, &calls)

	out := ValidateTestPlan(map[string]any{"jmx_file": "foreign.jmx"})
	if ok, _ := out["ok"].(bool); ok {
		t.Fatalf("phải bị chặn: %v", out)
	}
	if !strings.Contains(errText(out), "evil.example") {
		t.Fatalf("error = %v", out["error"])
	}
	if calls != 0 {
		t.Fatalf("calls = %d", calls)
	}
}

func TestNoAllowListKeepsLegacyBehavior(t *testing.T) {
	wd := t.TempDir()
	t.Setenv("JMETER_MCP_WORKDIR", wd)
	t.Setenv("JMETER_MCP_ALLOW_RUN", "1")
	t.Setenv("JMETER_MCP_ALLOWED_HOSTS", "")
	writePlan(t, wd, "any.jmx", samplerDomainXML("anywhere.example", "true"))
	calls := 0
	fakeRunner(t, &calls)

	out := RunTest(map[string]any{"jmx_file": "any.jmx"})
	if ok, _ := out["ok"].(bool); !ok {
		t.Fatalf("phải chạy: %v", out)
	}
	if calls != 1 {
		t.Fatalf("calls = %d", calls)
	}
}

// --- CSV paths inside sandbox --------------------------------------------------

func createPlanCSV(t *testing.T, wd string, csvArgs map[string]any) map[string]any {
	t.Helper()
	t.Setenv("JMETER_MCP_WORKDIR", wd)
	args := map[string]any{
		"file_name": "csv.jmx", "host": "example.test",
		"requests": []any{
			map[string]any{"name": "A", "path": "/"},
		},
	}
	for k, v := range csvArgs {
		args[k] = v
	}
	return CreateTestPlan(args)
}

func TestCreatePlanRejectsCSVPathOutsideSandbox(t *testing.T) {
	wd := t.TempDir()
	outside := filepath.Join(filepath.Dir(wd), "secrets.csv")
	if err := os.WriteFile(outside, []byte("user,password\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(outside)

	out := createPlanCSV(t, wd, map[string]any{
		"csv_data_sets": []any{
			map[string]any{"filename": outside},
		},
	})
	if ok, _ := out["ok"].(bool); ok {
		t.Fatalf("phải bị chặn: %v", out)
	}
	if !strings.Contains(errText(out), "thư mục làm việc") {
		t.Fatalf("error = %v", out["error"])
	}
}

func TestCreatePlanResolvesRelativeCSVInsideSandbox(t *testing.T) {
	wd := t.TempDir()
	data := filepath.Join(wd, "data")
	if err := os.MkdirAll(data, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(data, "users.csv"), []byte("u,p\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out := createPlanCSV(t, wd, map[string]any{
		"csv_data_sets": []any{
			map[string]any{"filename": "data/users.csv"},
		},
	})
	if ok, _ := out["ok"].(bool); !ok {
		t.Fatalf("out = %v", out)
	}
	xmlBytes, err := os.ReadFile(filepath.Join(wd, "csv.jmx"))
	if err != nil {
		t.Fatal(err)
	}
	abs, _ := filepath.Abs(filepath.Join(data, "users.csv"))
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		abs = resolved
	}
	if !strings.Contains(string(xmlBytes), abs) {
		t.Fatalf("JMX không chứa abs path %s", abs)
	}
}

func TestCreatePlanAllowsParameterizedCSVPath(t *testing.T) {
	wd := t.TempDir()
	out := createPlanCSV(t, wd, map[string]any{
		"file_name": "param-csv.jmx",
		"csv_data_sets": []any{
			map[string]any{"filename": "${__P(users_csv,)}"},
		},
	})
	if ok, _ := out["ok"].(bool); !ok {
		t.Fatalf("out = %v", out)
	}
	xmlBytes, _ := os.ReadFile(filepath.Join(wd, "param-csv.jmx"))
	if !strings.Contains(string(xmlBytes), "${__P(users_csv,)}") {
		t.Fatal("JMX thiếu ${__P(users_csv,)}")
	}
}

func TestCreatePlanRejectsScriptFunctionInCSVFilename(t *testing.T) {
	for _, filename := range []string{
		`${__groovy("C:/Windows/System32/config/SAM",)}`,
		`${__BeanShell(bsh.read,"x")}`,
		`${__javaScript(java.lang.Runtime.exec("calc"),)}`,
		`${__jexl3(1+1,)}`,
	} {
		wd := t.TempDir()
		out := createPlanCSV(t, wd, map[string]any{
			"file_name": "evil.jmx",
			"csv_data_sets": []any{
				map[string]any{"filename": filename},
			},
		})
		if ok, _ := out["ok"].(bool); ok {
			t.Fatalf("filename %s phải bị chặn", filename)
		}
		e := errText(out)
		if !strings.Contains(e, "__P") || !strings.Contains(e, "sandbox") {
			t.Fatalf("filename %s: error = %v", filename, out["error"])
		}
	}
}

func TestCreatePlanAllowsMultiplePReferencesInCSVPath(t *testing.T) {
	wd := t.TempDir()
	out := createPlanCSV(t, wd, map[string]any{
		"file_name": "multi-p.jmx",
		"csv_data_sets": []any{
			map[string]any{"filename": "${__P(dir,)}/${__P(file,)}.csv"},
		},
	})
	if ok, _ := out["ok"].(bool); !ok {
		t.Fatalf("out = %v", out)
	}
	xmlBytes, _ := os.ReadFile(filepath.Join(wd, "multi-p.jmx"))
	xml := string(xmlBytes)
	if !strings.Contains(xml, "${__P(dir,)}") || !strings.Contains(xml, "${__P(file,)}") {
		t.Fatal("JMX thiếu __P refs")
	}
}
