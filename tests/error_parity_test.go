package tests

import (
	"os"
	"path/filepath"
	"testing"

	jmserver "github.com/neko-labs-hq/mcp-jmeter/internal/server"
)

// TestErrorParity verifies invalid inputs return {"ok": false, "error": "..."} with
// diagnostic clues in the message (formerly compared against the Python oracle;
// Go is now the sole contract).
func TestErrorParity(t *testing.T) {
	workdir := t.TempDir()

	cases := []struct {
		name string
		tool string
		args map[string]any
		sub  string
	}{
		{"missing_jtl", "analyze_results",
			map[string]any{"jtl_file": "khong-co.jtl"}, "khong-co.jtl"},
		{"missing_jmx", "analyze_test_plan",
			map[string]any{"jmx_file": "khong-co.jmx"}, "khong-co.jmx"},
		{"bad_loops", "create_test_plan",
			map[string]any{"file_name": "bad_loops.jmx", "host": "h",
				"requests": []any{map[string]any{"name": "r", "path": "/", "method": "GET"}},
				"loops":    -1}, "duration_sec"},
		{"no_requests", "create_test_plan",
			map[string]any{"file_name": "no_requests.jmx", "host": "h"}, "request"},
		{"bad_ext", "create_test_plan",
			map[string]any{"file_name": "bad_ext.txt", "host": "h",
				"requests": []any{map[string]any{"name": "r", "path": "/", "method": "GET"}}}, ".jmx"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("JMETER_MCP_WORKDIR", workdir)
			fn, ok := goTools[tc.tool]
			if !ok {
				fn = jmserver.CreateTestPlan
			}
			goOut := fn(tc.args)
			if ok, _ := goOut["ok"].(bool); ok {
				t.Fatalf("không báo lỗi: %v", goOut)
			}
			goErr, _ := goOut["error"].(string)
			if goErr == "" {
				t.Fatalf("thiếu trường error: %v", goOut)
			}
			if !contains(goErr, tc.sub) {
				t.Fatalf("error thiếu %q: %q", tc.sub, goErr)
			}
		})
	}
}

// TestSloNoThreshold verifies check_slo errors when no threshold is provided.
func TestSloNoThreshold(t *testing.T) {
	workdir := t.TempDir()
	jtl := filepath.Join(workdir, "s.jtl")
	data, _ := os.ReadFile(sampleJtl(t))
	os.WriteFile(jtl, data, 0o600)

	t.Setenv("JMETER_MCP_WORKDIR", workdir)
	goOut := jmserver.CheckSlo(map[string]any{"jtl_file": jtl})
	if ok, _ := goOut["ok"].(bool); ok {
		t.Fatalf("không báo lỗi: %v", goOut)
	}
	goErr, _ := goOut["error"].(string)
	if !contains(goErr, "ngưỡng") {
		t.Fatalf("message thiếu manh mối ngưỡng: %q", goErr)
	}
}

func contains(s, sub string) bool {
	return len(s) >= len(sub) && (s == sub || len(sub) == 0 ||
		func() bool {
			for i := 0; i+len(sub) <= len(s); i++ {
				if s[i:i+len(sub)] == sub {
					return true
				}
			}
			return false
		}())
}

// TestHostGuard verifies hosts outside the allow-list are rejected.
func TestHostGuard(t *testing.T) {
	workdir := t.TempDir()
	t.Setenv("JMETER_MCP_ALLOWED_HOSTS", "allowed.example.com")
	args := map[string]any{
		"file_name": "x.jmx", "host": "evil.example.com",
		"requests": []any{map[string]any{"name": "r", "path": "/", "method": "GET"}},
	}
	t.Setenv("JMETER_MCP_WORKDIR", workdir)
	goOut := jmserver.CreateTestPlan(args)
	if ok, _ := goOut["ok"].(bool); ok {
		t.Fatalf("không chặn host: %v", goOut)
	}
	goErr, _ := goOut["error"].(string)
	if !contains(goErr, "ALLOWED_HOSTS") {
		t.Fatalf("message thiếu ALLOWED_HOSTS: %q", goErr)
	}
}

// TestPathTraversal verifies path traversal is blocked.
func TestPathTraversal(t *testing.T) {
	workdir := t.TempDir()
	outside := filepath.Join(filepath.Dir(workdir), "outside.jtl")
	os.WriteFile(outside, []byte("x"), 0o600)
	t.Cleanup(func() { os.Remove(outside) })

	t.Setenv("JMETER_MCP_WORKDIR", workdir)
	out := jmserver.AnalyzeResults(map[string]any{"jtl_file": "../outside.jtl"})
	if ok, _ := out["ok"].(bool); ok {
		t.Fatal("path traversal không bị chặn")
	}
	e, _ := out["error"].(string)
	if e == "" {
		t.Fatalf("thiếu message lỗi: %v", out)
	}
}
