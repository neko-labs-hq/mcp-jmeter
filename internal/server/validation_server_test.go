package server

// Port of server-level tests from tests/test_validation_plan.py — validate_test_plan
// must execute a bounded transformed JMX copy, not the original load plan.

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/neko-labs-hq/mcp-jmeter/internal/jmx"
	"github.com/neko-labs-hq/mcp-jmeter/internal/runner"
	"github.com/neko-labs-hq/mcp-jmeter/internal/xmlutil"
)

func i64p(v int64) *int64 { return &v }

func successRow(success, message string) string {
	return fmt.Sprintf("1700000000000,10,request,200,OK,TG 1-1,text,%s,%s,1,1,1,1,http://127.0.0.1/,10,0,1\n",
		success, message)
}

func withFakeRunner(t *testing.T, fn func(*runner.RunOptions) (*runner.RunResult, error)) {
	t.Helper()
	old := runTestFn
	runTestFn = fn
	t.Cleanup(func() { runTestFn = old })
}

func TestServerRunsTemporaryTransformedPlanAndPreservesSource(t *testing.T) {
	wd := t.TempDir()
	t.Setenv("JMETER_MCP_WORKDIR", wd)
	t.Setenv("JMETER_MCP_ALLOW_RUN", "1")
	source := filepath.Join(wd, "source.jmx")
	sourceXML, err := jmx.BuildTestPlan(&jmx.BuildTestPlanOptions{
		PlanName: "Validation", Host: "127.0.0.1", Protocol: "http",
		ThreadGroups: []*jmx.ThreadGroupSpec{{
			Name: "Load", NumThreads: 25, RampTimeSec: 60, Loops: -1,
			DurationSec: i64p(600), StartupDelaySec: 30,
		}},
		Requests: []*jmx.HttpRequest{{Name: "request", Path: "/", Method: "GET"}},
		Timers:   []*jmx.TimerSpec{{Kind: "constant", DelayMs: 9000}},
	})
	if err != nil {
		t.Fatalf("BuildTestPlan: %v", err)
	}
	if err := os.WriteFile(source, []byte(sourceXML), 0o600); err != nil {
		t.Fatal(err)
	}
	oldJtl := filepath.Join(wd, "source_validate.jtl")
	if err := os.WriteFile(oldJtl, []byte("do not delete"), 0o600); err != nil {
		t.Fatal(err)
	}

	captured := map[string]any{}
	var tmpPath string
	withFakeRunner(t, func(opts *runner.RunOptions) (*runner.RunResult, error) {
		tmpPath = opts.TestFile
		captured["testFile"] = opts.TestFile
		captured["properties"] = opts.Properties
		if opts.JtlPath != nil {
			captured["jtlPath"] = *opts.JtlPath
			if err := os.WriteFile(*opts.JtlPath,
				[]byte(csvHeader+successRow("true", "")), 0o600); err != nil {
				return nil, err
			}
		}
		// Temp copy must be a separate transformed file: 1 thread, timer disabled.
		if opts.TestFile == source {
			t.Error("runner chạy trên source.jmx thay vì bản tạm")
		}
		data, err := os.ReadFile(opts.TestFile)
		if err != nil {
			t.Errorf("temp không đọc được: %v", err)
			return nil, err
		}
		root, perr := xmlutil.Parse(data)
		if perr != nil {
			t.Errorf("temp JMX không parse được: %v", perr)
			return nil, perr
		}
		tg := root.Find(".//ThreadGroup")
		if tg == nil {
			t.Error("temp thiếu ThreadGroup")
		} else if propOf(tg, "ThreadGroup.num_threads") != "1" {
			t.Errorf("num_threads = %q", propOf(tg, "ThreadGroup.num_threads"))
		}
		if tm := root.Find(".//ConstantTimer"); tm == nil || tm.Get("enabled") != "false" {
			t.Error("ConstantTimer phải tồn tại và enabled=false")
		}
		return &runner.RunResult{Returncode: 0, JtlPath: opts.JtlPath, DurationSec: 0.01}, nil
	})

	out := ValidateTestPlan(map[string]any{"jmx_file": "source.jmx"})
	if ok, _ := out["ok"].(bool); !ok {
		t.Fatalf("out = %v", out)
	}
	if !numEq(out["sampleCount"], 1) {
		t.Fatalf("sampleCount = %v", out["sampleCount"])
	}
	if _, err := os.Stat(tmpPath); !os.IsNotExist(err) {
		t.Error("file tạm không bị xóa sau validate")
	}
	// Python omits the properties kwarg; Go equivalent is nil or empty.
	if props, ok := captured["properties"].(map[string]string); ok && len(props) > 0 {
		t.Errorf("properties phải rỗng: %v", captured["properties"])
	}
	after, _ := os.ReadFile(source)
	if string(after) != sourceXML {
		t.Error("source.jmx bị sửa")
	}
	old, _ := os.ReadFile(oldJtl)
	if string(old) != "do not delete" {
		t.Error("JTL cũ bị ghi đè")
	}
	jtlPath, _ := out["jtlPath"].(string)
	if filepath.Base(jtlPath) == filepath.Base(oldJtl) {
		t.Error("validate ghi đè JTL cũ")
	}
}

func TestServerForwardsStateChangingOptIn(t *testing.T) {
	wd := t.TempDir()
	t.Setenv("JMETER_MCP_WORKDIR", wd)
	t.Setenv("JMETER_MCP_ALLOW_RUN", "1")
	source := filepath.Join(wd, "post.jmx")
	sourceXML, err := jmx.BuildTestPlan(&jmx.BuildTestPlanOptions{
		PlanName: "Validation", Host: "127.0.0.1", Protocol: "http",
		ThreadGroups: []*jmx.ThreadGroupSpec{{
			Name: "Load", NumThreads: 1, RampTimeSec: 1, Loops: 1,
		}},
		Requests: []*jmx.HttpRequest{{Name: "request", Path: "/", Method: "POST"}},
	})
	if err != nil {
		t.Fatalf("BuildTestPlan: %v", err)
	}
	if err := os.WriteFile(source, []byte(sourceXML), 0o600); err != nil {
		t.Fatal(err)
	}

	calls := 0
	withFakeRunner(t, func(opts *runner.RunOptions) (*runner.RunResult, error) {
		calls++
		if opts.JtlPath != nil {
			if err := os.WriteFile(*opts.JtlPath,
				[]byte(csvHeader+successRow("true", "")), 0o600); err != nil {
				return nil, err
			}
		}
		return &runner.RunResult{Returncode: 0, JtlPath: opts.JtlPath}, nil
	})

	denied := ValidateTestPlan(map[string]any{"jmx_file": "post.jmx"})
	if ok, _ := denied["ok"].(bool); ok {
		t.Fatalf("POST phải bị từ chối: %v", denied)
	}
	if !strings.Contains(errText(denied), "POST") {
		t.Fatalf("error = %v", denied["error"])
	}
	if calls != 0 {
		t.Fatalf("runner được gọi %d lần dù bị từ chối", calls)
	}

	allowed := ValidateTestPlan(map[string]any{
		"jmx_file": "post.jmx", "allow_state_changing_requests": true,
	})
	if ok, _ := allowed["ok"].(bool); !ok {
		t.Fatalf("allowed out = %v", allowed)
	}
	if calls != 1 {
		t.Fatalf("runner được gọi %d lần", calls)
	}
}

func TestServerRemovesTemporaryPlanWhenRunnerRaises(t *testing.T) {
	wd := t.TempDir()
	t.Setenv("JMETER_MCP_WORKDIR", wd)
	t.Setenv("JMETER_MCP_ALLOW_RUN", "1")
	source := filepath.Join(wd, "source.jmx")
	sourceXML, err := jmx.BuildTestPlan(&jmx.BuildTestPlanOptions{
		PlanName: "Validation", Host: "127.0.0.1", Protocol: "http",
		ThreadGroups: []*jmx.ThreadGroupSpec{{
			Name: "Load", NumThreads: 1, RampTimeSec: 1, Loops: 1,
		}},
		Requests: []*jmx.HttpRequest{{Name: "request", Path: "/", Method: "GET"}},
	})
	if err != nil {
		t.Fatalf("BuildTestPlan: %v", err)
	}
	if err := os.WriteFile(source, []byte(sourceXML), 0o600); err != nil {
		t.Fatal(err)
	}

	var tmpPath string
	withFakeRunner(t, func(opts *runner.RunOptions) (*runner.RunResult, error) {
		tmpPath = opts.TestFile
		if _, err := os.Stat(opts.TestFile); err != nil {
			t.Errorf("temp không tồn tại khi runner chạy: %v", err)
		}
		return nil, fmt.Errorf("boom")
	})

	out := ValidateTestPlan(map[string]any{"jmx_file": "source.jmx"})
	if ok, _ := out["ok"].(bool); ok {
		t.Fatalf("phải lỗi: %v", out)
	}
	if !strings.Contains(errText(out), "boom") {
		t.Fatalf("error = %v", out["error"])
	}
	if _, err := os.Stat(tmpPath); !os.IsNotExist(err) {
		t.Error("file tạm không bị xóa khi runner lỗi")
	}
}

func TestServerRejectsEmptyValidationJtl(t *testing.T) {
	wd := t.TempDir()
	t.Setenv("JMETER_MCP_WORKDIR", wd)
	t.Setenv("JMETER_MCP_ALLOW_RUN", "1")
	source := filepath.Join(wd, "source.jmx")
	sourceXML, err := jmx.BuildTestPlan(&jmx.BuildTestPlanOptions{
		PlanName: "Validation", Host: "127.0.0.1", Protocol: "http",
		ThreadGroups: []*jmx.ThreadGroupSpec{{
			Name: "Load", NumThreads: 1, RampTimeSec: 1, Loops: 1,
		}},
		Requests: []*jmx.HttpRequest{{Name: "request", Path: "/", Method: "GET"}},
	})
	if err != nil {
		t.Fatalf("BuildTestPlan: %v", err)
	}
	if err := os.WriteFile(source, []byte(sourceXML), 0o600); err != nil {
		t.Fatal(err)
	}
	withFakeRunner(t, func(opts *runner.RunOptions) (*runner.RunResult, error) {
		if opts.JtlPath != nil {
			if err := os.WriteFile(*opts.JtlPath, []byte(csvHeader), 0o600); err != nil {
				return nil, err
			}
		}
		return &runner.RunResult{Returncode: 0, JtlPath: opts.JtlPath}, nil
	})

	out := ValidateTestPlan(map[string]any{"jmx_file": "source.jmx"})
	if ok, _ := out["ok"].(bool); ok {
		t.Fatalf("phải lỗi: %v", out)
	}
	if !numEq(out["sampleCount"], 0) {
		t.Fatalf("sampleCount = %v", out["sampleCount"])
	}
	if note, _ := out["jtlNote"].(string); !strings.Contains(note, "không sinh sample") {
		t.Fatalf("jtlNote = %v", out["jtlNote"])
	}
}

func TestServerMarksFailedValidationSampleUnsuccessful(t *testing.T) {
	wd := t.TempDir()
	t.Setenv("JMETER_MCP_WORKDIR", wd)
	t.Setenv("JMETER_MCP_ALLOW_RUN", "1")
	source := filepath.Join(wd, "source.jmx")
	sourceXML, err := jmx.BuildTestPlan(&jmx.BuildTestPlanOptions{
		PlanName: "Validation", Host: "127.0.0.1", Protocol: "http",
		ThreadGroups: []*jmx.ThreadGroupSpec{{
			Name: "Load", NumThreads: 1, RampTimeSec: 1, Loops: 1,
		}},
		Requests: []*jmx.HttpRequest{{Name: "request", Path: "/", Method: "GET"}},
	})
	if err != nil {
		t.Fatalf("BuildTestPlan: %v", err)
	}
	if err := os.WriteFile(source, []byte(sourceXML), 0o600); err != nil {
		t.Fatal(err)
	}
	withFakeRunner(t, func(opts *runner.RunOptions) (*runner.RunResult, error) {
		if opts.JtlPath != nil {
			if err := os.WriteFile(*opts.JtlPath,
				[]byte(csvHeader+successRow("false", "assertion")), 0o600); err != nil {
				return nil, err
			}
		}
		return &runner.RunResult{Returncode: 0, JtlPath: opts.JtlPath}, nil
	})

	out := ValidateTestPlan(map[string]any{"jmx_file": "source.jmx"})
	if ok, _ := out["ok"].(bool); ok {
		t.Fatalf("phải lỗi: %v", out)
	}
	if !numEq(out["sampleCount"], 1) {
		t.Fatalf("sampleCount = %v", out["sampleCount"])
	}
	failures, _ := out["failures"].([]map[string]any)
	if len(failures) != 1 || failures[0]["message"] != "assertion" {
		t.Fatalf("failures = %v", out["failures"])
	}
}

// Prevent context leaks: ValidateTestPlanContext forwards ctx to the runner.
func TestValidateTestPlanContextPassesContext(t *testing.T) {
	wd := t.TempDir()
	t.Setenv("JMETER_MCP_WORKDIR", wd)
	t.Setenv("JMETER_MCP_ALLOW_RUN", "1")
	source := filepath.Join(wd, "source.jmx")
	sourceXML, err := jmx.BuildTestPlan(&jmx.BuildTestPlanOptions{
		PlanName: "Validation", Host: "127.0.0.1", Protocol: "http",
		ThreadGroups: []*jmx.ThreadGroupSpec{{
			Name: "Load", NumThreads: 1, RampTimeSec: 1, Loops: 1,
		}},
		Requests: []*jmx.HttpRequest{{Name: "request", Path: "/", Method: "GET"}},
	})
	if err != nil {
		t.Fatalf("BuildTestPlan: %v", err)
	}
	if err := os.WriteFile(source, []byte(sourceXML), 0o600); err != nil {
		t.Fatal(err)
	}
	type ctxKey struct{}
	ctx := context.WithValue(context.Background(), ctxKey{}, "v")
	var gotCtx context.Context
	withFakeRunner(t, func(opts *runner.RunOptions) (*runner.RunResult, error) {
		gotCtx = opts.Context
		if opts.JtlPath != nil {
			_ = os.WriteFile(*opts.JtlPath,
				[]byte(csvHeader+successRow("true", "")), 0o600)
		}
		return &runner.RunResult{Returncode: 0, JtlPath: opts.JtlPath}, nil
	})
	_ = ValidateTestPlanContext(ctx, map[string]any{"jmx_file": "source.jmx"})
	if gotCtx == nil || gotCtx.Value(ctxKey{}) != "v" {
		t.Error("context không được truyền xuống runner")
	}
}
