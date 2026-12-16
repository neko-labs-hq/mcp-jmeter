package server

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"runtime"
	"strings"
	"sync/atomic"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

// ToolHandler is the common signature for all tools: receives the MCP context
// (cancelled on client disconnect) and JSON args, returning a JSON object.
type ToolHandler func(ctx context.Context, args map[string]any) map[string]any

var panicSeq atomic.Int64

// panicDiagnosticID generates a short ID to correlate stderr logs with client errors.
func panicDiagnosticID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err == nil {
		return hex.EncodeToString(b[:])
	}
	return fmt.Sprintf("p%d", panicSeq.Add(1))
}

// panicStack returns a stack containing ONLY function/file/line. Avoid debug.Stack():
// it prints frame argument values, which may contain credentials.
func panicStack() string {
	var pcs [64]uintptr
	// Skip runtime.Callers + panicStack. Remaining frames (deferred func,
	// runtime panic machinery, panicking function/tool) only expose names, not args.
	n := runtime.Callers(2, pcs[:])
	frames := runtime.CallersFrames(pcs[:n])
	var b strings.Builder
	for {
		f, more := frames.Next()
		fmt.Fprintf(&b, "%s %s:%d\n", f.Function, f.File, f.Line)
		if !more {
			break
		}
	}
	return b.String()
}

func wrap(s *server.MCPServer, name string, h ToolHandler) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (result *mcp.CallToolResult, err error) {
		var stopProgress func()
		if req.Params.Meta != nil && req.Params.Meta.ProgressToken != nil {
			ctx, stopProgress = withProgress(ctx, newMCPProgressReporter(s, ctx, req.Params.Meta.ProgressToken))
			defer stopProgress()
		}
		defer func() {
			if r := recover(); r != nil {
				// NEVER print the panic value: it may contain credentials, in either
				// stderr or the MCP response. Log only tool name, diagnostic id,
				// panic type, and sanitized stack; return a generic error + id to correlate.
				id := panicDiagnosticID()
				log.Printf("panic trong tool %s (id=%s, type=%T):\n%s",
					name, id, r, panicStack())
				errPayload, _ := json.Marshal(map[string]any{
					"ok":    false,
					"error": fmt.Sprintf("internal error trong tool %s (diagnostic id: %s)", name, id),
				})
				result = mcp.NewToolResultText(string(errPayload))
				err = nil
			}
		}()
		args := req.GetArguments()
		if args == nil {
			args = map[string]any{}
		}
		out := h(ctx, args)
		payload, merr := json.Marshal(out)
		if merr != nil {
			fallback, _ := json.Marshal(map[string]any{
				"ok": false, "error": fmt.Sprintf("marshal kết quả thất bại: %v", merr),
			})
			return mcp.NewToolResultText(string(fallback)), nil
		}
		return mcp.NewToolResultText(string(payload)), nil
	}
}

// RegisterAll registers all 20 single-node tools and 3 async coordinator tools.
func RegisterAll(s *server.MCPServer) {
	_ = RegisterToolset(s, ToolsetFull)
}

// RegisterToolset registers the tools belonging to toolset (full, core, minimal, analysis).
func RegisterToolset(s *server.MCPServer, toolset string) error {
	profile, err := NormalizeToolset(toolset)
	if err != nil {
		return err
	}
	reg := func(name, description, schema string, h ToolHandler) {
		if !ToolsetAllows(profile, name) {
			return
		}
		s.AddTool(mcp.NewToolWithRawSchema(name, description,
			json.RawMessage(compactSchema(schema))), wrap(s, name, h))
	}

	reg("prepare_test_plan",
		"High-level planner: short schema (name/target/workload/acceptance) → validated .jmx + next-step arguments for run_test_suite. Does not run the test. Preserve every stated requirement, including conflicting users/rps or open-model think time; ready=false asks for clarification. Modes: closed, open, concurrency, mixed, smoke.",
		`{
			"type":"object",
			"properties":{
				"name":{"type":"string","description":"Stable plan name; also used as the default .jmx filename."},
				"file_name":{"type":["string","null"],"description":"Optional filename inside JMETER_MCP_WORKDIR."},
				"target":{
					"type":"object",
					"description":"The HTTP target and one shared request flow. Use base_url when possible.",
					"properties":{
						"base_url":{"type":"string","description":"Absolute http:// or https:// URL without credentials."},
						"host":{"type":"string","description":"Hostname only when base_url is not used."},
						"protocol":{"type":"string","enum":["http","https"],"default":"https"},
						"port":{"type":["integer","null"]},
						"requests":{
							"type":"array",
							"description":"At least one request for closed/open/concurrency modes.",
							"items":{
								"type":"object",
								"properties":{
									"name":{"type":"string","description":"JTL label."},
									"method":{"type":"string","enum":["GET","POST","PUT","PATCH","DELETE","HEAD","OPTIONS"],"default":"GET"},
									"path":{"type":"string","description":"Relative path beginning with /."},
									"expected_status":{"type":["integer","string"],"description":"Optional expected HTTP status; converted to a response-code assertion."},
									"type":{"type":"string","enum":["http","dummy"],"default":"http","description":"http = real HTTPSampler; dummy = jpgc-dummy synthetic sampler (no server needed, requires plugin)."},
									"response_time_ms":{"type":["integer","null"],"description":"Dummy sampler: simulated response time."},
									"latency_ms":{"type":["integer","null"],"description":"Dummy sampler: simulated latency."},
									"connect_ms":{"type":["integer","null"],"description":"Dummy sampler: simulated connect time."},
									"response_code":{"type":["string","null"],"description":"Dummy sampler: response code."},
									"response_message":{"type":["string","null"],"description":"Dummy sampler: response message."},
									"request_data":{"type":["string","null"],"description":"Dummy sampler: request body to echo."},
									"response_data":{"type":["string","null"],"description":"Dummy sampler: response body."},
									"url":{"type":["string","null"],"description":"Dummy sampler: URL label."},
									"is_waiting":{"type":["boolean","null"],"description":"Dummy sampler: wait for response."},
									"success":{"type":["boolean","null"],"description":"Dummy sampler: mark sample successful."},
									"connect_timeout_ms":{"type":["integer","null"]},
									"response_timeout_ms":{"type":["integer","null"]},
									"follow_redirects":{"type":["boolean","null"]},
									"auto_redirects":{"type":["boolean","null"]},
									"use_keepalive":{"type":["boolean","null"]},
									"headers":{"type":"object"},
									"params":{"type":"object","description":"Query or form parameters."},
									"body":{"type":["string","null"]},
									"assertions":{"type":"array","items":{"type":"object"}},
									"extractors":{"type":"array","items":{"type":"object"}}
								},
								"required":["name","method","path"]
							}
						},
						"headers":{"type":"object"},
						"assertions":{"type":"array","items":{"type":"object"}},
						"user_variables":{"type":"object"},
						"csv_data_sets":{"type":"array","items":{"type":"object"}},
						"use_cookie_manager":{"type":"boolean"},
						"cookie_clear_each_iteration":{"type":"boolean"},
						"parameterize":{"type":"boolean"},
						"cache_manager":{"type":["object","null"]},
						"auth_manager":{"type":["object","null"]},
						"dns_cache_manager":{"type":["object","null"]},
						"think_time_ms":{"type":"integer"},
						"think_time_range_ms":{"type":"integer"},
						"think_time_distribution":{"type":"string"},
						"connect_timeout_ms":{"type":["integer","null"]},
						"response_timeout_ms":{"type":["integer","null"]},
						"follow_redirects":{"type":"boolean"},
						"auto_redirects":{"type":"boolean"},
						"use_keepalive":{"type":"boolean"},
						"overwrite":{"type":"boolean"}
					}
				},
				"workload":{
					"type":"object",
					"description":"Choose the closest workload mode. Preserve all explicit user constraints even if incompatible with that mode; the server will ask for clarification.",
					"properties":{
						"mode":{"type":"string","enum":["closed","open","concurrency","mixed","smoke"]},
						"users":{"type":"integer","description":"Requested users/threads. Include this even with open mode if the user explicitly specifies users alongside an arrival rate; never drop it to make the call valid."},
						"rps":{"type":"number","description":"Open-model journey starts per second; not total HTTP request RPS for multi-request journeys. Cannot be combined with users: if the user gave both a user count and a per-second goal (requests or journeys) without naming a mode, use mode=closed with target_rps instead; if the user explicitly asked for open mode, pass both and let the server clarify."},
						"target_rps":{"type":"number","description":"Closed/smoke only: throughput goal shaped by a Throughput Shaping Timer while keeping fixed users. Use whenever the user states both a user count and a per-second goal without naming a mode. With rps_basis='journeys' the goal is journey iterations/s (converted internally to sample starts/s); with 'requests' it is HTTP request starts/s. A shaping target, not a guarantee — actual attainment is checked after the run. Requires duration_sec."},
						"rps_basis":{"type":"string","enum":["requests","journeys"],"description":"Use with target_rps. Default 'requests' shapes sample starts directly. 'journeys' means the stated goal is journey iterations per second; the server converts it to an approximate sample-start rate (target_rps x requests per journey). TST attainment measures sample starts only."},
						"ramp_sec":{"type":"integer"},
						"ramp_start_rps":{"type":"number"},
						"duration_sec":{"type":"integer","description":"Total seconds including ramp for closed/open. Concurrency alias for hold_sec only with unit=S."},
						"loops":{"type":"integer"},
						"hold_sec":{"type":"integer"},
						"steps":{"type":"integer"},
						"iterations":{"type":"integer","minimum":1,"default":1,"description":"Concurrency: finite iterations per thread so threads drain after hold; new threads are scheduled while load is active."},
						"unit":{"type":"string","enum":["S","M"],"default":"S","description":"Concurrency only: native CASUTG unit for ramp/hold values; prefer S. M interprets both values as minutes."},
						"distribution":{"type":"string","enum":["random","even"],"default":"random"},
						"random_seed":{"type":"integer"},
						"on_sample_error":{"type":"string"},
						"think_time_ms":{"type":"integer","description":"Closed/concurrency delay before each request. Preserve an explicitly requested think time even in open mode so the server can flag the conflict; do not silently omit it."},
						"think_time_range_ms":{"type":"integer"},
						"think_time_distribution":{"type":"string","enum":["uniform","gaussian"]},
						"journeys":{
							"type":"array","description":"Mixed mode only: independently scheduled journeys.",
							"items":{
								"type":"object",
								"properties":{
									"name":{"type":"string"},
									"requests":{"type":"array","items":{"$ref":"#/properties/target/properties/requests/items"}},
									"workload":{
										"type":"object","description":"Same workload fields and semantics as a single journey; no nested mixed mode. Preserve conflicting users/rps and explicit think time for server clarification.",
										"properties":{
											"mode":{"type":"string","enum":["closed","open","concurrency"]},
											"users":{"type":"integer"},
											"rps":{"type":"number","description":"Journey starts per second."},
											"target_rps":{"type":"number","description":"Closed journey only: throughput goal shaped by a group-scoped Throughput Shaping Timer. Requires duration_sec."},
											"rps_basis":{"type":"string","enum":["requests","journeys"],"description":"Use with target_rps. Default 'requests' means sample starts/s. 'journeys' converts the goal to an approximate sample rate using requests per journey. Group-scoped attainment is not evaluated."},
											"ramp_sec":{"type":"integer"},
											"ramp_start_rps":{"type":"number"},
											"duration_sec":{"type":"integer"},
											"loops":{"type":"integer"},
											"hold_sec":{"type":"integer"},
											"steps":{"type":"integer"},
											"iterations":{"type":"integer","minimum":1,"default":1},
											"unit":{"type":"string","enum":["S","M"]},
											"distribution":{"type":"string","enum":["random","even"]},
											"random_seed":{"type":"integer"},
											"on_sample_error":{"type":"string"},
											"think_time_ms":{"type":"integer"},
											"think_time_range_ms":{"type":"integer"},
											"think_time_distribution":{"type":"string","enum":["uniform","gaussian"]}
										},
										"required":["mode"]
									}
								},
								"required":["name","requests","workload"]
							}
						}
					},
					"required":["mode"]
				},
				"acceptance":{
					"type":"object",
					"description":"Optional SLO thresholds forwarded to run_test_suite.",
					"properties":{
						"max_p95_ms":{"type":["number","null"]},
						"max_p99_ms":{"type":["number","null"]},
						"max_error_pct":{"type":["number","null"]},
						"min_throughput_per_sec":{"type":["number","null"]},
						"max_mean_ms":{"type":["number","null"]},
						"per_label":{"type":"boolean","default":false}
					}
				},
				"allow_state_changing_requests":{"type":"boolean","default":false,"description":"Enable only when the user explicitly authorizes state-changing smoke validation. A request to include POST/PUT/PATCH/DELETE in the plan does not by itself authorize the additional validation request."}
			},
			"required":["name","target","workload"]
		}`,
		func(_ context.Context, args map[string]any) map[string]any { return PrepareTestPlan(args) })

	reg("jmeter_info",
		"Check the environment: whether JMeter was found, its version, and the workdir. Call this tool first.",
		`{"type":"object","properties":{}}`,
		func(_ context.Context, _ map[string]any) map[string]any { return JmeterInfo() })

	reg("list_plugins",
		"List known JMeter plugins (jpgc-tst, jpgc-casutg, bzm-parallel, jpgc-dummy): installed or not, class location, and the install command when missing.",
		`{"type":"object","properties":{}}`,
		func(_ context.Context, _ map[string]any) map[string]any { return ListPlugins() })

	reg("create_test_plan",
		"Generate a .jmx file inside the workdir, with config warnings when the numbers do not line up.",
		`{
			"type":"object",
			"properties":{
				"file_name":{"type":"string"},
				"host":{"type":"string"},
				"requests":{"type":"array","items":{"type":"object"}},
				"num_threads":{"type":"integer","default":10},
				"ramp_time_sec":{"type":"integer","default":10},
				"loops":{"type":"integer","default":1},
				"duration_sec":{"type":["integer","null"]},
				"protocol":{"type":"string","default":"https"},
				"port":{"type":["integer","null"]},
				"headers":{"type":"object"},
				"think_time_ms":{"type":"integer","default":0},
				"think_time_range_ms":{"type":"integer","default":0},
				"think_time_distribution":{"type":"string","default":"uniform"},
				"throughput_per_min":{"type":["number","null"]},
				"calc_mode":{"type":"string","default":"all active threads (shared)"},
				"overwrite":{"type":"boolean","default":false},
				"parameterize":{"type":["boolean","null"]},
				"assertions":{"type":"array","items":{"type":"object"}},
				"csv_data_sets":{"type":"array","items":{"type":"object"}},
				"use_cookie_manager":{"type":"boolean","default":false},
				"cookie_clear_each_iteration":{"type":"boolean","default":false},
				"transaction_name":{"type":["string","null"]},
				"stages":{"type":"array","items":{"type":"object"}},
				"open_model_schedule":{"type":["string","null"]},
				"open_model_profile":{"type":"array","items":{"type":"object"}},
				"open_model_random_seed":{"type":"integer","default":0},
				"open_model_on_sample_error":{"type":"string","default":"continue"},
				"connect_timeout_ms":{"type":["integer","null"],"default":5000},
				"response_timeout_ms":{"type":["integer","null"],"default":30000},
				"follow_redirects":{"type":"boolean","default":true},
				"auto_redirects":{"type":"boolean","default":false},
				"use_keepalive":{"type":"boolean","default":true},
				"user_variables":{"type":"object"},
				"precise_throughput_per_sec":{"type":["number","null"]},
				"precise_period_sec":{"type":"integer","default":3600},
				"throughput_shaping_schedule":{"type":"array","items":{"type":"object"}},
				"sync_group_size":{"type":["integer","null"]},
				"sync_timeout_ms":{"type":"integer","default":0},
				"cache_manager":{"type":["object","null"]},
				"auth_manager":{"type":["object","null"]},
				"dns_cache_manager":{"type":["object","null"]},
				"logic_controllers":{"type":"array","items":{"type":"object"}},
				"scenario_groups":{"type":"array","items":{"type":"object"}}
			},
			"required":["file_name","host"]
		}`,
		func(_ context.Context, args map[string]any) map[string]any { return CreateTestPlan(args) })

	reg("analyze_test_plan",
		"Inspect an existing .jmx file and point out problems (does not run JMeter).",
		`{"type":"object","properties":{"jmx_file":{"type":"string"}},"required":["jmx_file"]}`,
		func(_ context.Context, args map[string]any) map[string]any { return AnalyzeTestPlan(args) })

	reg("validate_test_plan",
		"Run a bounded smoke test — 1 thread, 1 iteration, timers disabled.",
		`{"type":"object","properties":{
			"jmx_file":{"type":"string"},
			"properties":{"type":["object","null"]},
			"timeout_sec":{"type":"integer","default":300},
			"allow_state_changing_requests":{"type":"boolean","default":false}
		},"required":["jmx_file"]}`,
		func(ctx context.Context, args map[string]any) map[string]any {
			return ValidateTestPlanContext(ctx, args)
		})

	reg("run_test",
		"Run the test in non-GUI mode and write a JTL.",
		`{"type":"object","properties":{
			"jmx_file":{"type":"string"},
			"jtl_name":{"type":["string","null"]},
			"generate_html_report":{"type":"boolean","default":false},
			"properties":{"type":["object","null"]},
			"timeout_sec":{"type":"integer","default":1800},
			"heap_mb":{"type":["integer","null"]}
		},"required":["jmx_file"]}`,
		func(ctx context.Context, args map[string]any) map[string]any {
			return RunTestContext(ctx, args)
		})

	reg("run_test_suite",
		"One call: validate → run → analyze → workload attainment → check SLO. Returns a one-line summary + verdict (PASS/FAIL/NO_SLO/INCONCLUSIVE/ERROR), metrics, workload, slo, and artifacts (jtl/log/html report); detail=true for per-stage output. INCONCLUSIVE means SLO passed but the requested load was not measurably delivered (or the check failed); NOT_EVALUATED means the plan has no measurable arrival profile.",
		`{
			"type":"object",
			"properties":{
				"jmx_file":{"type":"string"},
				"jtl_name":{"type":["string","null"]},
				"properties":{"type":["object","null"]},
				"timeout_sec":{"type":"integer","default":1800},
				"validate_timeout_sec":{"type":"integer","default":300},
				"heap_mb":{"type":["integer","null"]},
				"generate_html_report":{"type":"boolean","default":false},
				"allow_state_changing_requests":{"type":"boolean","default":false},
				"percentiles":{"type":"array","items":{"type":"number"}},
				"max_p95_ms":{"type":["number","null"]},
				"max_p99_ms":{"type":["number","null"]},
				"max_error_pct":{"type":["number","null"]},
				"min_throughput_per_sec":{"type":["number","null"]},
				"max_mean_ms":{"type":["number","null"]},
				"per_label":{"type":"boolean","default":false},
				"detail":{"type":"boolean","default":false}
			},
			"required":["jmx_file"]
		}`,
		func(ctx context.Context, args map[string]any) map[string]any {
			return RunTestSuiteContext(ctx, args)
		})

	reg("submit_test",
		"Upload a JMX to the coordinator and schedule an asynchronous run.",
		`{"type":"object","properties":{
			"jmx_file":{"type":"string"},
			"jtl_name":{"type":["string","null"]},
			"generate_html_report":{"type":"boolean","default":false},
			"properties":{"type":["object","null"]},
			"timeout_sec":{"type":"integer","default":1800},
			"heap_mb":{"type":["integer","null"]},
			"idempotency_key":{"type":["string","null"]},
			"max_attempts":{"type":"integer","default":3}
		},"required":["jmx_file"]}`,
		func(ctx context.Context, args map[string]any) map[string]any {
			return SubmitTestContext(ctx, args)
		})

	reg("get_status",
		"Get the status and artifacts of an asynchronous job.",
		`{"type":"object","properties":{"job_id":{"type":"string"}},"required":["job_id"]}`,
		func(ctx context.Context, args map[string]any) map[string]any {
			return GetStatusContext(ctx, args)
		})

	reg("cancel_test",
		"Ask the coordinator to cancel a queued or running job.",
		`{"type":"object","properties":{"job_id":{"type":"string"}},"required":["job_id"]}`,
		func(ctx context.Context, args map[string]any) map[string]any {
			return CancelTestContext(ctx, args)
		})

	reg("analyze_results",
		"Compute the Aggregate Report from a JTL using JMeter's exact percentile algorithm. "+
			"Pass log_file (the run's jmeter.log) for an assessment: "+
			"verdict clean/generator_limited/sut_limited/inconclusive.",
		`{"type":"object","properties":{
			"jtl_file":{"type":"string"},
			"percentiles":{"type":"array","items":{"type":"number"}},
			"max_labels":{"type":"integer","default":30},
			"log_file":{"type":"string"}
		},"required":["jtl_file"]}`,
		func(_ context.Context, args map[string]any) map[string]any { return AnalyzeResults(args) })

	reg("results_over_time",
		"Bucket results over time to show the trend.",
		`{"type":"object","properties":{
			"jtl_file":{"type":"string"},
			"granularity_sec":{"type":"integer","default":60},
			"percentiles":{"type":"array","items":{"type":"number"}}
		},"required":["jtl_file"]}`,
		func(_ context.Context, args map[string]any) map[string]any { return ResultsOverTime(args) })

	reg("check_throughput_profile",
		"Check whether sample RPS or Open Model iteration arrivals follow the profile.",
		`{"type":"object","properties":{
			"jmx_file":{"type":"string"},
			"jtl_file":{"type":"string"},
			"bucket_sec":{"type":"integer","default":10},
			"tolerance_pct":{"type":"number","default":10.0},
			"arrival_marker_label":{"type":["string","null"]}
		},"required":["jmx_file","jtl_file"]}`,
		func(_ context.Context, args map[string]any) map[string]any { return CheckThroughputProfile(args) })

	reg("build_html_report",
		"Build an HTML dashboard from an existing JTL (jmeter -g).",
		`{"type":"object","properties":{
			"jtl_file":{"type":"string"},
			"report_dir_name":{"type":["string","null"]},
			"heap_mb":{"type":["integer","null"]}
		},"required":["jtl_file"]}`,
		func(ctx context.Context, args map[string]any) map[string]any {
			return BuildHtmlReportContext(ctx, args)
		})

	reg("plan_load_profile",
		"Compute the thread count and ramp-up needed for a target RPS. Runs nothing.",
		`{"type":"object","properties":{
			"target_rps":{"type":"number"},
			"avg_response_time_ms":{"type":"number"},
			"think_time_ms":{"type":"integer","default":0},
			"duration_sec":{"type":"integer","default":600},
			"ramp_share":{"type":"number","default":0.2}
		},"required":["target_rps","avg_response_time_ms"]}`,
		func(_ context.Context, args map[string]any) map[string]any { return PlanLoadProfile(args) })

	reg("plan_closed_model_curve",
		"Build a closed-model ramp curve from multiple Thread Groups. Runs nothing.",
		`{"type":"object","properties":{
			"peak_threads":{"type":"integer"},
			"duration_sec":{"type":"integer","default":600},
			"steps":{"type":"integer","default":5},
			"ramp_time_sec":{"type":"integer","default":30},
			"hold_time_sec":{"type":"integer","default":60},
			"name_prefix":{"type":"string","default":"Stage"}
		},"required":["peak_threads"]}`,
		func(_ context.Context, args map[string]any) map[string]any { return PlanClosedModelCurve(args) })

	reg("plan_open_model_curve",
		"Compile a typed arrival-rate profile into Open Model DSL; runs nothing.",
		`{"type":"object","properties":{
			"phases":{"type":"array","items":{"type":"object"}}
		},"required":["phases"]}`,
		func(_ context.Context, args map[string]any) map[string]any { return PlanOpenModelCurve(args) })

	reg("check_slo",
		"Compare results against SLO thresholds and return a clear PASS/FAIL.",
		`{"type":"object","properties":{
			"jtl_file":{"type":"string"},
			"max_p95_ms":{"type":["number","null"]},
			"max_p99_ms":{"type":["number","null"]},
			"max_error_pct":{"type":["number","null"]},
			"min_throughput_per_sec":{"type":["number","null"]},
			"max_mean_ms":{"type":["number","null"]},
			"per_label":{"type":"boolean","default":false}
		},"required":["jtl_file"]}`,
		func(_ context.Context, args map[string]any) map[string]any { return CheckSlo(args) })

	reg("list_failed_samples",
		"Group failed samples by (label, response code, message) to find the cause.",
		`{"type":"object","properties":{
			"jtl_file":{"type":"string"},
			"max_groups":{"type":"integer","default":20},
			"max_examples_per_group":{"type":"integer","default":3}
		},"required":["jtl_file"]}`,
		func(_ context.Context, args map[string]any) map[string]any { return ListFailedSamples(args) })

	reg("compare_runs",
		"Compare two runs and show which labels regressed.",
		`{"type":"object","properties":{
			"baseline_jtl":{"type":"string"},
			"candidate_jtl":{"type":"string"},
			"regression_multiplier":{"type":"number","default":1.10},
			"regression_absolute_ms":{"type":"number","default":20.0},
			"max_labels":{"type":"integer","default":30}
		},"required":["baseline_jtl","candidate_jtl"]}`,
		func(_ context.Context, args map[string]any) map[string]any { return CompareRuns(args) })

	reg("analyze_jmeter_log",
		"Read jmeter.log and flag errors that make the RESULTS UNUSABLE.",
		`{"type":"object","properties":{
			"log_file":{"type":"string"},
			"max_lines":{"type":"integer","default":40}
		},"required":["log_file"]}`,
		func(_ context.Context, args map[string]any) map[string]any { return AnalyzeJmeterLog(args) })

	reg("import_test_plan",
		"Import cURL, OpenAPI/Swagger (JSON/YAML), or HAR 1.2 into a validated .jmx test plan via prepare_test_plan. Redacts sensitive auth/cookie/API-key headers into ${__P(...)} placeholders by default.",
		`{"type":"object","properties":{
			"name":{"type":"string","description":"Plan name used for the generated .jmx file."},
			"source":{"type":"string","description":"Inline cURL snippet, OpenAPI/Swagger JSON/YAML, or HAR 1.2 JSON."},
			"source_file":{"type":"string","description":"Path to source file inside JMETER_MCP_WORKDIR."},
			"format":{"type":"string","enum":["auto","curl","openapi","har"],"default":"auto"},
			"base_url":{"type":"string","description":"Optional target origin override (e.g. https://api.example.com)."},
			"file_name":{"type":["string","null"]},
			"workload":{"type":"object","description":"Optional prepare_test_plan workload; defaults to smoke when omitted."},
			"acceptance":{"type":"object","description":"Optional SLO thresholds."},
			"redact_secrets":{"type":"boolean","default":true},
			"exclude_static":{"type":"boolean","default":true},
			"include_paths":{"type":"array","items":{"type":"string"}},
			"include_methods":{"type":"array","items":{"type":"string"}},
			"max_requests":{"type":"integer","default":25},
			"overwrite":{"type":"boolean","default":false}
		},"required":["name"]}`,
		func(_ context.Context, args map[string]any) map[string]any { return ImportTestPlan(args) })
	return nil
}

// compactSchema removes JSON whitespace from tool schemas. Original schemas are
// pretty-printed for maintainability, but every whitespace byte is re-sent by
// the client on every model turn. The schema semantics are unchanged.
func compactSchema(raw string) string {
	var buf bytes.Buffer
	if err := json.Compact(&buf, []byte(raw)); err != nil {
		return raw
	}
	return buf.String()
}
