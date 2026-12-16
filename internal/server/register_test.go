package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"sort"
	"strings"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

// expectedTools is the MCP surface contract. Adding/removing a tool must update
// this list to avoid accidentally dropping a tool clients depend on.
var expectedTools = []string{
	"analyze_jmeter_log",
	"analyze_results",
	"analyze_test_plan",
	"build_html_report",
	"cancel_test",
	"check_slo",
	"check_throughput_profile",
	"compare_runs",
	"create_test_plan",
	"get_status",
	"import_test_plan",
	"jmeter_info",
	"list_failed_samples",
	"list_plugins",
	"plan_closed_model_curve",
	"plan_load_profile",
	"plan_open_model_curve",
	"prepare_test_plan",
	"results_over_time",
	"run_test",
	"run_test_suite",
	"submit_test",
	"validate_test_plan",
}

func TestRegisterAllSchemasMatchHandlers(t *testing.T) {
	s := server.NewMCPServer("mcp-jmeter-test", "0.0.0")
	RegisterAll(s)

	tools := s.ListTools()
	names := make([]string, 0, len(tools))
	for name := range tools {
		names = append(names, name)
	}
	sort.Strings(names)
	if len(names) != len(expectedTools) {
		t.Fatalf("số tool = %d, muốn %d: %v", len(names), len(expectedTools), names)
	}
	for i, want := range expectedTools {
		if names[i] != want {
			t.Fatalf("tool[%d] = %q, muốn %q (toàn bộ: %v)", i, names[i], want, names)
		}
	}

	for name, st := range tools {
		t.Run(name, func(t *testing.T) {
			if st.Handler == nil {
				t.Fatal("handler là nil")
			}
			if st.Tool.Name != name {
				t.Fatalf("Tool.Name = %q, khóa map = %q", st.Tool.Name, name)
			}
			if st.Tool.Description == "" {
				t.Fatal("description rỗng")
			}
			if len(st.Tool.RawInputSchema) == 0 {
				t.Fatal("RawInputSchema rỗng")
			}

			var schema struct {
				Type       string                     `json:"type"`
				Properties map[string]json.RawMessage `json:"properties"`
				Required   []string                   `json:"required"`
			}
			if err := json.Unmarshal(st.Tool.RawInputSchema, &schema); err != nil {
				t.Fatalf("input schema không phải JSON hợp lệ: %v", err)
			}
			if schema.Type != "object" {
				t.Fatalf("input schema type = %q, muốn object", schema.Type)
			}
			if schema.Properties == nil {
				t.Fatal("input schema thiếu properties")
			}
			for _, field := range schema.Required {
				if _, ok := schema.Properties[field]; !ok {
					t.Fatalf("required %q không có trong properties", field)
				}
			}
			for field, raw := range schema.Properties {
				var prop map[string]any
				if err := json.Unmarshal(raw, &prop); err != nil {
					t.Fatalf("property %q không phải JSON object: %v", field, err)
				}
				if _, ok := prop["type"]; !ok {
					if _, hasEnum := prop["enum"]; !hasEnum {
						t.Fatalf("property %q thiếu type/enum", field)
					}
				}
			}

			// MarshalJSON is what clients actually receive; it fails if a tool sets
			// both InputSchema and RawInputSchema.
			raw, err := json.Marshal(st.Tool)
			if err != nil {
				t.Fatalf("marshal tool thất bại: %v", err)
			}
			var wire map[string]json.RawMessage
			if err := json.Unmarshal(raw, &wire); err != nil {
				t.Fatalf("tool wire JSON không hợp lệ: %v", err)
			}
			if _, ok := wire["inputSchema"]; !ok {
				t.Fatal("wire JSON thiếu inputSchema")
			}
		})
	}
}

func TestWrapRecoversPanic(t *testing.T) {
	h := wrap(nil, "boom", func(_ context.Context, _ map[string]any) map[string]any {
		panic("nổ")
	})
	result, err := h(context.Background(), mcp.CallToolRequest{})
	if err != nil {
		t.Fatalf("wrap trả lỗi Go: %v", err)
	}
	if result == nil || len(result.Content) == 0 {
		t.Fatal("wrap không trả nội dung")
	}
	text, ok := result.Content[0].(mcp.TextContent)
	if !ok {
		t.Fatalf("content type = %T, muốn mcp.TextContent", result.Content[0])
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(text.Text), &payload); err != nil {
		t.Fatalf("payload không phải JSON: %v", err)
	}
	if payload["ok"] != false {
		t.Fatalf("ok = %v, muốn false", payload["ok"])
	}
}

// TestWrapPanicDoesNotLeakValue verifies a panic with credentials never leaks into
// stderr logs or MCP responses; only the diagnostic ID remains for log correlation.
func TestWrapPanicDoesNotLeakValue(t *testing.T) {
	var logBuf bytes.Buffer
	old := log.Writer()
	log.SetOutput(&logBuf)
	defer log.SetOutput(old)

	secret := "s3cr3t-token-gia-khong-duoc-lo"
	h := wrap(nil, "leak", func(_ context.Context, _ map[string]any) map[string]any {
		panic(errors.New("auth failed for " + secret))
	})
	result, err := h(context.Background(), mcp.CallToolRequest{})
	if err != nil {
		t.Fatalf("wrap trả lỗi Go: %v", err)
	}
	text := result.Content[0].(mcp.TextContent).Text
	if strings.Contains(text, secret) {
		t.Fatalf("MCP response lộ panic value: %s", text)
	}
	if !strings.Contains(text, "diagnostic id") {
		t.Fatalf("response thiếu diagnostic id: %s", text)
	}
	if strings.Contains(logBuf.String(), secret) {
		t.Fatalf("stderr log lộ panic value:\n%s", logBuf.String())
	}
	if !strings.Contains(logBuf.String(), "panic trong tool leak") {
		t.Fatalf("log thiếu tool name:\n%s", logBuf.String())
	}
}

func TestRegisterToolsetProfiles(t *testing.T) {
	cases := []struct {
		profile string
		want    int
	}{
		{"full", 23},
		{"", 23},
		{"minimal", 3},
		{"core", 6},
		{"analysis", 9},
	}
	for _, tc := range cases {
		s := server.NewMCPServer("mcp-jmeter-test", "0.0.0")
		if err := RegisterToolset(s, tc.profile); err != nil {
			t.Fatalf("RegisterToolset(%q) failed: %v", tc.profile, err)
		}
		got := len(s.ListTools())
		if got != tc.want {
			t.Fatalf("RegisterToolset(%q) registered %d tools, want %d", tc.profile, got, tc.want)
		}
	}

	s := server.NewMCPServer("mcp-jmeter-test", "0.0.0")
	if err := RegisterToolset(s, "unknown-profile"); err == nil {
		t.Fatal("expected error for unknown toolset profile")
	}
}
