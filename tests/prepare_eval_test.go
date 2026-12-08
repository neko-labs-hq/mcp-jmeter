package tests

// Eval harness for prepare_test_plan: cases.json holds natural-language prompts +
// canonical tool arguments (what a valid model should produce) + expected server
// outputs. This test deterministically verifies "arguments → JMX";
// benchmarks/prepare-eval/run_eval.py measures "chat → arguments" against real
// models (opt-in).

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	jmserver "github.com/neko-labs-hq/mcp-jmeter/internal/server"
)

type prepareEvalCase struct {
	ID       string         `json:"id"`
	Prompt   string         `json:"prompt"`
	PromptVI string         `json:"prompt_vi"`
	Args     map[string]any `json:"args"`
	Expect   prepareExpect  `json:"expect"`
}

type prepareExpect struct {
	OK                   *bool           `json:"ok"`
	Ready                *bool           `json:"ready"`
	Normalized           map[string]any  `json:"normalized"`
	JMXContains          []string        `json:"jmx_contains"`
	JMXContainsAny       [][]string      `json:"jmx_contains_any"`
	JMXLacks             []string        `json:"jmx_lacks"`
	Codes                []string        `json:"codes"`
	MissingFields        []string        `json:"missing_fields"`
	NoJMX                bool            `json:"no_jmx"`
	NextTool             string          `json:"next_tool"`
	NextArgsHas          []string        `json:"next_args_has"`
	NextArgsValues       map[string]any  `json:"next_args_values"`
	RequestExpect        []requestExpect `json:"request_expect"`
	RequiredPluginsHas   []string        `json:"required_plugins_has"`
	RequiredPluginsLacks []string        `json:"required_plugins_lacks"`
	WarningsContain      []string        `json:"warnings_contain"`
}

type requestExpect struct {
	Method         string `json:"method"`
	Path           string `json:"path"`
	ExpectedStatus any    `json:"expected_status"`
}

func loadPrepareEvalCases(t *testing.T) []prepareEvalCase {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("prepare_eval", "cases.json"))
	if err != nil {
		t.Fatalf("đọc cases.json: %v", err)
	}
	var doc struct {
		Cases []prepareEvalCase `json:"cases"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("parse cases.json: %v", err)
	}
	if len(doc.Cases) == 0 {
		t.Fatal("cases.json không có case nào")
	}
	return doc.Cases
}

func jsonScalarEqual(t *testing.T, got any, want any, path string) {
	t.Helper()
	gb, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("%s: marshal got: %v", path, err)
	}
	wb, err := json.Marshal(want)
	if err != nil {
		t.Fatalf("%s: marshal want: %v", path, err)
	}
	if !bytes.Equal(gb, wb) {
		t.Errorf("%s = %s, want %s", path, gb, wb)
	}
}

func TestPrepareEvalCorpus(t *testing.T) {
	t.Setenv("JMETER_MCP_WORKDIR", t.TempDir())
	t.Setenv("JMETER_MCP_MAX_THREADS", "")
	t.Setenv("JMETER_MCP_ALLOWED_HOSTS", "")

	cases := loadPrepareEvalCases(t)
	for _, tc := range cases {
		t.Run(tc.ID, func(t *testing.T) {
			out := jmserver.PrepareTestPlan(tc.Args)
			exp := tc.Expect

			if exp.Ready != nil {
				if got, _ := out["ready"].(bool); got != *exp.Ready {
					t.Fatalf("ready = %v, want %v; out=%v", got, *exp.Ready, out)
				}
			}
			wantOK := true
			if exp.OK != nil {
				wantOK = *exp.OK
			}
			if ok, _ := out["ok"].(bool); ok != wantOK {
				t.Fatalf("ok = %v, want %v; out=%v", ok, wantOK, out)
			}

			// normalized_plan — compare each expected key.
			norm, _ := out["normalized_plan"].(map[string]any)
			for k, want := range exp.Normalized {
				jsonScalarEqual(t, norm[k], want, "normalized_plan."+k)
			}

			// issues: conflicts[].code and missing[].field (subset match).
			gotCodes := map[string]bool{}
			for _, c := range toAnySlice(out["conflicts"]) {
				if cm, ok := c.(map[string]any); ok {
					gotCodes[pyLikeStr(cm["code"])] = true
				}
			}
			for _, code := range exp.Codes {
				if !gotCodes[code] {
					t.Errorf("thiếu conflict code %q; có %v", code, gotCodes)
				}
			}
			gotMissing := map[string]bool{}
			for _, m := range toAnySlice(out["missing"]) {
				if mm, ok := m.(map[string]any); ok {
					gotMissing[pyLikeStr(mm["field"])] = true
				}
			}
			for _, f := range exp.MissingFields {
				if !gotMissing[f] {
					t.Errorf("thiếu missing field %q; có %v", f, gotMissing)
				}
			}

			// warnings substring.
			warnings := strings.Join(pyLikeStrSlice(out["warnings"]), "\n")
			for _, w := range exp.WarningsContain {
				if !strings.Contains(warnings, w) {
					t.Errorf("warnings thiếu %q; warnings=%v", w, out["warnings"])
				}
			}

			// plugins.
			plugins := map[string]bool{}
			for _, p := range pyLikeStrSlice(out["requiredPlugins"]) {
				plugins[p] = true
			}
			for _, p := range exp.RequiredPluginsHas {
				if !plugins[p] {
					t.Errorf("requiredPlugins thiếu %q; có %v", p, out["requiredPlugins"])
				}
			}
			for _, p := range exp.RequiredPluginsLacks {
				if plugins[p] {
					t.Errorf("requiredPlugins không được chứa %q", p)
				}
			}

			// JMX.
			jmxPath, _ := out["jmx_file"].(string)
			if exp.NoJMX {
				if jmxPath != "" {
					t.Errorf("expected no JMX, got %q", jmxPath)
				}
			} else if jmxPath == "" {
				t.Fatalf("ready nhưng không có jmx_file; out=%v", out)
			} else {
				raw, err := os.ReadFile(jmxPath)
				if err != nil {
					t.Fatalf("đọc JMX %q: %v", jmxPath, err)
				}
				jmx := string(raw)
				for _, s := range exp.JMXContains {
					if !strings.Contains(jmx, s) {
						t.Errorf("JMX thiếu %q", s)
					}
				}
				for _, s := range exp.JMXLacks {
					if strings.Contains(jmx, s) {
						t.Errorf("JMX không được chứa %q", s)
					}
				}
				if len(exp.JMXContainsAny) > 0 {
					anyMatch := false
					for _, group := range exp.JMXContainsAny {
						all := true
						for _, s := range group {
							if !strings.Contains(jmx, s) {
								all = false
								break
							}
						}
						if all {
							anyMatch = true
							break
						}
					}
					if !anyMatch {
						t.Errorf("JMX không match jmx_contains_any group nào: %v", exp.JMXContainsAny)
					}
				}
				// request_expect — check method/path/status values.
				for i, re := range exp.RequestExpect {
					if re.Method != "" &&
						!strings.Contains(jmx, `HTTPSampler.method">`+re.Method+`<`) {
						t.Errorf("request_expect[%d]: method %s không có trong JMX", i, re.Method)
					}
					if re.Path != "" && !strings.Contains(jmx, re.Path) {
						t.Errorf("request_expect[%d]: path %s không có trong JMX", i, re.Path)
					}
					if re.ExpectedStatus != nil {
						if !strings.Contains(jmx, "Assertion.response_code") {
							t.Errorf("request_expect[%d]: thiếu response_code assertion", i)
						} else {
							b, _ := json.Marshal(re.ExpectedStatus)
							var v any
							_ = json.Unmarshal(b, &v)
							if f, ok := v.(float64); ok && f == float64(int64(f)) {
								v = int64(f)
							}
							vb, _ := json.Marshal(v)
							if !strings.Contains(jmx, ">"+string(vb)+"<") {
								t.Errorf("request_expect[%d]: status %s không có trong JMX", i, vb)
							}
						}
					}
				}
			}

			// next step.
			if exp.NextTool != "" {
				next, _ := out["next"].(map[string]any)
				if next == nil {
					t.Fatalf("thiếu next; out=%v", out)
				}
				jsonScalarEqual(t, next["tool"], exp.NextTool, "next.tool")
				args, _ := next["arguments"].(map[string]any)
				for _, k := range exp.NextArgsHas {
					if _, ok := args[k]; !ok {
						t.Errorf("next.arguments thiếu %q", k)
					}
				}
				for k, want := range exp.NextArgsValues {
					jsonScalarEqual(t, args[k], want, "next.arguments."+k)
				}
			}
		})
	}
}

func pyLikeStr(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case nil:
		return ""
	default:
		b, _ := json.Marshal(x)
		return string(b)
	}
}

// toAnySlice normalizes any slice (including []string, []map[string]any) to []any
// via a JSON round-trip — tool outputs use concrete slice types.
func toAnySlice(v any) []any {
	if v == nil {
		return nil
	}
	if rows, ok := v.([]any); ok {
		return rows
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	var out []any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil
	}
	return out
}

func pyLikeStrSlice(v any) []string {
	rows := toAnySlice(v)
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, pyLikeStr(r))
	}
	return out
}
