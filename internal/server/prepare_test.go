package server

import (
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPrepareRejectsIgnoredOrUnsafeFields(t *testing.T) {
	cases := []struct {
		name   string
		change func(map[string]any)
		code   string
	}{
		{"closed-rps", func(a map[string]any) { a["workload"].(map[string]any)["rps"] = 100 }, "USERS_AND_RPS"},
		{"concurrency-rps", func(a map[string]any) {
			a["workload"] = map[string]any{"mode": "concurrency", "users": 2, "hold_sec": 3, "rps": 100}
		}, "USERS_AND_RPS"},
		{"unknown-workload", func(a map[string]any) { a["workload"].(map[string]any)["duration_secs"] = 30 }, "FIELD_NOT_ALLOWED"},
		{"negative-open-ramp", func(a map[string]any) {
			a["workload"] = map[string]any{"mode": "open", "rps": 2, "ramp_sec": -1, "duration_sec": 3}
		}, "INVALID_VALUE"},
		{"concurrency-zero-iterations", func(a map[string]any) {
			a["workload"] = map[string]any{"mode": "concurrency", "users": 2, "hold_sec": 3, "iterations": 0}
		}, "INVALID_VALUE"},
		{"unknown-slo", func(a map[string]any) { a["acceptance"] = map[string]any{"p95_ms": 500} }, "UNKNOWN_SLO_FIELD"},
		{"malformed-slo", func(a map[string]any) { a["acceptance"] = map[string]any{"max_p95_ms": "fast"} }, "INVALID_VALUE"},
		{"nan-slo", func(a map[string]any) { a["acceptance"] = map[string]any{"max_p95_ms": math.NaN()} }, "INVALID_VALUE"},
		{"error-percent", func(a map[string]any) { a["acceptance"] = map[string]any{"max_error_pct": 101} }, "INVALID_VALUE"},
		{"malformed-acceptance", func(a map[string]any) { a["acceptance"] = "p95 < 500" }, "INVALID_VALUE"},
		{"string-boolean", func(a map[string]any) { a["allow_state_changing_requests"] = "false" }, "INVALID_VALUE"},
		{"url-and-host", func(a map[string]any) { a["target"].(map[string]any)["host"] = "different.test" }, "BASE_URL_AND_HOST"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			wd := prepareWorkdir(t)
			a := prepareArgs()
			tc.change(a)
			out := PrepareTestPlan(a)
			if out["ok"] != true || out["ready"] != false {
				t.Fatalf("expected clarification without writing JMX: %v", out)
			}
			found := false
			for _, issue := range issueMaps(out["conflicts"]) {
				if issue["code"] == tc.code {
					found = true
				}
			}
			if !found {
				t.Fatalf("missing %s: %v", tc.code, out)
			}
			entries, err := os.ReadDir(wd)
			if err != nil || len(entries) != 0 {
				t.Fatalf("unexpected files: %v, %v", entries, err)
			}
		})
	}
}

func TestPrepareMixedUsesStandaloneValidation(t *testing.T) {
	cases := []struct {
		name     string
		workload map[string]any
		code     string
	}{
		{"open-ramp-exceeds-duration", map[string]any{"mode": "open", "rps": 2, "ramp_sec": 60, "duration_sec": 30}, "DURATION_WITHIN_RAMP"},
		{"open-think-time", map[string]any{"mode": "open", "rps": 2, "duration_sec": 30, "think_time_ms": 100}, "OPEN_MODEL_THINK_TIME"},
		{"closed-unbounded-loops", map[string]any{"mode": "closed", "users": 2, "loops": -1}, "INVALID_VALUE"},
		{"minutes-duration-alias", map[string]any{"mode": "concurrency", "users": 2, "duration_sec": 30, "unit": "M"}, "MISSING_FIELD"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			wd := prepareWorkdir(t)
			a := prepareArgs()
			target := a["target"].(map[string]any)
			reqs := target["requests"]
			delete(target, "requests")
			a["workload"] = map[string]any{"mode": "mixed", "journeys": []any{map[string]any{"name": "first", "requests": reqs, "workload": tc.workload}}}
			out := PrepareTestPlan(a)
			if out["ok"] != true || out["ready"] != false {
				t.Fatalf("expected clarification: %v", out)
			}
			found := false
			for _, key := range []string{"missing", "conflicts"} {
				for _, issue := range issueMaps(out[key]) {
					if issue["code"] == tc.code && strings.Contains(issue["field"].(string), "first") {
						found = true
					}
				}
			}
			if !found {
				t.Fatalf("missing journey-specific %s: %v", tc.code, out)
			}
			entries, _ := os.ReadDir(wd)
			if len(entries) != 0 {
				t.Fatalf("unexpected files: %v", entries)
			}
		})
	}
}

func TestPrepareMixedClosedPeakStillCappedWithOpen(t *testing.T) {
	prepareWorkdir(t)
	t.Setenv("JMETER_MCP_MAX_THREADS", "") // default per-group ceiling is 500
	a := prepareArgs()
	target := a["target"].(map[string]any)
	reqs := target["requests"]
	delete(target, "requests")
	journeys := []any{}
	for _, name := range []string{"buyers", "browsers"} {
		journeys = append(journeys, map[string]any{"name": name, "requests": reqs, "workload": map[string]any{"mode": "closed", "users": 300, "duration_sec": 30}})
	}
	journeys = append(journeys, map[string]any{"name": "arrivals", "requests": reqs, "workload": map[string]any{"mode": "open", "rps": 1, "duration_sec": 30}})
	a["workload"] = map[string]any{"mode": "mixed", "journeys": journeys}
	out := PrepareTestPlan(a)
	if out["ready"] != false {
		t.Fatalf("expected peak conflict: %v", out)
	}
	for _, issue := range issueMaps(out["conflicts"]) {
		if issue["code"] == "PEAK_THREADS_EXCEEDS_CAP" {
			return
		}
	}
	t.Fatalf("missing peak conflict: %v", out)
}

func TestPreparePreservesTimeoutAndExplicitSmokeLoops(t *testing.T) {
	prepareWorkdir(t)
	a := prepareArgs()
	a["target"].(map[string]any)["connect_timeout_ms"] = nil
	a["workload"] = map[string]any{"mode": "smoke", "loops": 3}
	out := PrepareTestPlan(a)
	if out["ready"] != true {
		t.Fatalf("prepare: %v", out)
	}
	norm := out["normalized_plan"].(map[string]any)
	if norm["loops"] != int64(3) || norm["duration_sec"] != nil {
		t.Fatalf("smoke ignored explicit loops: %v", norm)
	}
	data, err := os.ReadFile(out["jmx_file"].(string))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), ">5000<") {
		t.Fatalf("explicit infinite timeout became default: %s", data)
	}
}

func TestPrepareRejectsBadPathsBeforePrefix(t *testing.T) {
	for _, path := range []string{"//different.test/health", "https://different.test/health", "health", ""} {
		t.Run(path, func(t *testing.T) {
			prepareWorkdir(t)
			a := prepareArgs()
			target := a["target"].(map[string]any)
			target["base_url"] = "http://localhost:8080/api"
			target["requests"].([]any)[0].(map[string]any)["path"] = path
			if out := PrepareTestPlan(a); out["ok"] == true {
				t.Fatalf("invalid path was masked by prefix: %v", out)
			}
		})
	}
}

func issueMaps(v any) []map[string]any {
	switch t := v.(type) {
	case []map[string]any:
		return t
	case []any:
		var out []map[string]any
		for _, e := range t {
			if m, ok := e.(map[string]any); ok {
				out = append(out, m)
			}
		}
		return out
	}
	return nil
}

func prepareWorkdir(t *testing.T) string {
	t.Helper()
	wd := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(wd); err == nil {
		wd = resolved
	}
	t.Setenv("JMETER_MCP_WORKDIR", wd)
	return wd
}

func prepareArgs() map[string]any {
	return map[string]any{
		"name": "smoke",
		"target": map[string]any{
			"base_url": "http://localhost:8080",
			"requests": []any{
				map[string]any{"name": "health", "method": "GET",
					"path": "/health", "expected_status": 200},
			},
		},
		"workload": map[string]any{
			"mode": "closed", "users": 20, "ramp_sec": 30, "duration_sec": 120,
		},
		"acceptance": map[string]any{"max_p95_ms": 500, "max_error_pct": 1},
	}
}

func TestPrepareClosedHappyPath(t *testing.T) {
	wd := prepareWorkdir(t)
	out := PrepareTestPlan(prepareArgs())
	if out["ok"] != true || out["ready"] != true {
		t.Fatalf("out = %v", out)
	}
	jmxPath, _ := out["jmx_file"].(string)
	if !strings.HasPrefix(jmxPath, wd) || !strings.HasSuffix(jmxPath, "smoke.jmx") {
		t.Fatalf("jmx_file = %q", jmxPath)
	}
	if _, err := os.Stat(jmxPath); err != nil {
		t.Fatalf("JMX không được ghi: %v", err)
	}
	next, _ := out["next"].(map[string]any)
	args, _ := next["arguments"].(map[string]any)
	if next["tool"] != "run_test_suite" || args["jmx_file"] != jmxPath {
		t.Fatalf("next = %v", next)
	}
	if args["max_p95_ms"] != 500 || args["max_error_pct"] != 1 {
		t.Fatalf("acceptance không được forward: %v", args)
	}
	norm, _ := out["normalized_plan"].(map[string]any)
	if norm["model"] != "closed" || norm["users"] != int64(20) {
		t.Fatalf("normalized_plan = %v", norm)
	}
}

func TestPrepareExpectedStatusBecomesAssertion(t *testing.T) {
	prepareWorkdir(t)
	args := prepareArgs()
	out := PrepareTestPlan(args)
	if out["ready"] != true {
		t.Fatalf("out = %v", out)
	}
	// JMX must contain response-code assertion 200.
	jmxPath := out["jmx_file"].(string)
	data, err := os.ReadFile(jmxPath)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	if !strings.Contains(text, "Assertion.response_code") ||
		!strings.Contains(text, ">200<") {
		t.Fatalf("expected_status không thành assertion:\n%s", text[:2000])
	}
}

func TestPrepareExpectedStatusValidation(t *testing.T) {
	bad := []struct {
		name string
		v    any
	}{
		{"composite-string", "101 or 200"},
		{"out-of-range-high", 999},
		{"out-of-range-low", 99},
		{"boolean", true},
		{"non-integral-float", 200.5},
		{"array", []any{200, 201}},
		{"non-numeric-string", "OK"},
	}
	for _, tc := range bad {
		t.Run(tc.name, func(t *testing.T) {
			wd := prepareWorkdir(t)
			args := prepareArgs()
			args["target"].(map[string]any)["requests"].([]any)[0].(map[string]any)["expected_status"] = tc.v
			out := PrepareTestPlan(args)
			if out["ok"] != true || out["ready"] != false {
				t.Fatalf("expected ready=false, got %v", out)
			}
			found := false
			for _, issue := range issueMaps(out["conflicts"]) {
				if issue["code"] == "INVALID_VALUE" &&
					strings.Contains(issue["field"].(string), "expected_status") {
					found = true
				}
			}
			if !found {
				t.Fatalf("missing INVALID_VALUE on expected_status: %v", out["conflicts"])
			}
			entries, err := os.ReadDir(wd)
			if err != nil || len(entries) != 0 {
				t.Fatalf("JMX must not be written: %v, %v", entries, err)
			}
		})
	}

	t.Run("numeric-string-ok", func(t *testing.T) {
		prepareWorkdir(t)
		args := prepareArgs()
		args["target"].(map[string]any)["requests"].([]any)[0].(map[string]any)["expected_status"] = "201"
		out := PrepareTestPlan(args)
		if out["ready"] != true {
			t.Fatalf("numeric string expected_status should pass: %v", out)
		}
		data, err := os.ReadFile(out["jmx_file"].(string))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), ">201<") {
			t.Fatal("expected_status \"201\" không thành assertion 201")
		}
	})
}

func TestPrepareMissingDuration(t *testing.T) {
	prepareWorkdir(t)
	args := prepareArgs()
	args["workload"] = map[string]any{"mode": "closed", "users": 20, "ramp_sec": 30}
	out := PrepareTestPlan(args)
	if out["ok"] != true || out["ready"] != false {
		t.Fatalf("out = %v", out)
	}
	missing := issueMaps(out["missing"])
	found := false
	for _, mm := range missing {
		if mm["field"] == "workload.duration_sec" {
			found = true
		}
	}
	if !found {
		t.Fatalf("missing = %v", missing)
	}
	if _, err := os.Stat(filepath.Join(os.Getenv("JMETER_MCP_WORKDIR"), "smoke.jmx")); err == nil {
		t.Fatal("JMX không được ghi khi ready=false")
	}
}

func TestPrepareUsersAndRpsConflict(t *testing.T) {
	prepareWorkdir(t)
	args := prepareArgs()
	args["workload"] = map[string]any{
		"mode": "open", "rps": 100, "users": 20, "duration_sec": 120,
	}
	out := PrepareTestPlan(args)
	if out["ready"] != false {
		t.Fatalf("out = %v", out)
	}
	conflicts := issueMaps(out["conflicts"])
	found := false
	for _, cm := range conflicts {
		if cm["code"] == "USERS_AND_RPS" {
			found = true
		}
	}
	if !found {
		t.Fatalf("conflicts = %v", conflicts)
	}
}

func TestPrepareOpenHappyPath(t *testing.T) {
	prepareWorkdir(t)
	args := prepareArgs()
	args["workload"] = map[string]any{
		"mode": "open", "rps": 50, "ramp_sec": 10, "duration_sec": 120,
	}
	out := PrepareTestPlan(args)
	if out["ready"] != true {
		t.Fatalf("out = %v", out)
	}
	norm, _ := out["normalized_plan"].(map[string]any)
	phases, _ := norm["phases"].([]any)
	if len(phases) != 2 {
		t.Fatalf("phases = %v", phases)
	}
	plugins, _ := out["requiredPlugins"].([]string)
	for _, p := range plugins {
		if p == "jpgc-tst" {
			t.Fatalf("open model không cần jpgc-tst: %v", plugins)
		}
	}
}

func TestPrepareConcurrencyHappyPath(t *testing.T) {
	prepareWorkdir(t)
	args := prepareArgs()
	args["workload"] = map[string]any{
		"mode": "concurrency", "users": 50, "ramp_sec": 30, "hold_sec": 90,
	}
	out := PrepareTestPlan(args)
	if out["ready"] != true {
		t.Fatalf("out = %v", out)
	}
	plugins, _ := out["requiredPlugins"].([]string)
	found := false
	for _, p := range plugins {
		if p == "jpgc-casutg" {
			found = true
		}
	}
	if !found {
		t.Fatalf("requiredPlugins = %v, muốn có jpgc-casutg", plugins)
	}
}

func TestPrepareMixedJourneys(t *testing.T) {
	prepareWorkdir(t)
	args := prepareArgs()
	delete(args["target"].(map[string]any), "requests")
	args["workload"] = map[string]any{
		"mode": "mixed",
		"journeys": []any{
			map[string]any{
				"name": "buyers",
				"requests": []any{
					map[string]any{"name": "buy", "method": "POST",
						"path": "/buy", "expected_status": 200},
				},
				"workload": map[string]any{
					"mode": "closed", "users": 10, "ramp_sec": 10, "duration_sec": 60,
				},
			},
			map[string]any{
				"name": "browsers",
				"requests": []any{
					map[string]any{"name": "browse", "method": "GET",
						"path": "/catalog", "expected_status": 200},
				},
				"workload": map[string]any{
					"mode": "open", "rps": 20, "duration_sec": 60,
				},
			},
		},
	}
	out := PrepareTestPlan(args)
	if out["ready"] != true {
		t.Fatalf("out = %v", out)
	}
	// POST without allow_state_changing_requests -> must emit a warning.
	warnings, _ := out["warnings"].([]string)
	found := false
	for _, w := range warnings {
		if strings.Contains(w, "POST") {
			found = true
		}
	}
	if !found {
		t.Fatalf("warnings = %v", warnings)
	}
}

func TestPrepareSmokePreset(t *testing.T) {
	prepareWorkdir(t)
	args := prepareArgs()
	args["workload"] = map[string]any{"mode": "smoke"}
	out := PrepareTestPlan(args)
	if out["ready"] != true {
		t.Fatalf("out = %v", out)
	}
	norm, _ := out["normalized_plan"].(map[string]any)
	if norm["users"] != int64(2) || norm["duration_sec"] != int64(15) {
		t.Fatalf("smoke preset = %v", norm)
	}
}

func TestPrepareDurationWithinRamp(t *testing.T) {
	prepareWorkdir(t)
	args := prepareArgs()
	args["workload"] = map[string]any{
		"mode": "closed", "users": 10, "ramp_sec": 60, "duration_sec": 30,
	}
	out := PrepareTestPlan(args)
	if out["ready"] != false {
		t.Fatalf("out = %v", out)
	}
	conflicts := issueMaps(out["conflicts"])
	found := false
	for _, cm := range conflicts {
		if cm["code"] == "DURATION_WITHIN_RAMP" {
			found = true
		}
	}
	if !found {
		t.Fatalf("conflicts = %v", conflicts)
	}
}

func TestPrepareBaseURLParse(t *testing.T) {
	prepareWorkdir(t)
	args := prepareArgs()
	args["target"].(map[string]any)["base_url"] = "https://user:pass@example.com:8443/api"
	out := PrepareTestPlan(args)
	if out["ok"] == true {
		t.Fatalf("userinfo phải bị từ chối: %v", out)
	}
}

func TestPrepareBaseURLPathPrefix(t *testing.T) {
	prepareWorkdir(t)
	args := prepareArgs()
	args["target"].(map[string]any)["base_url"] = "http://localhost:8080/api"
	out := PrepareTestPlan(args)
	if out["ready"] != true {
		t.Fatalf("out = %v", out)
	}
	jmxPath := out["jmx_file"].(string)
	data, _ := os.ReadFile(jmxPath)
	if !strings.Contains(string(data), "/api/health") {
		t.Fatalf("path prefix không được áp:\n%s", string(data)[:2000])
	}
}

func TestPrepareTargetRpsClosed(t *testing.T) {
	wd := prepareWorkdir(t)
	args := prepareArgs()
	args["workload"].(map[string]any)["target_rps"] = 100
	out := PrepareTestPlan(args)
	if out["ok"] != true || out["ready"] != true {
		t.Fatalf("out = %v", out)
	}
	jmxPath, _ := out["jmx_file"].(string)
	data, err := os.ReadFile(jmxPath)
	if err != nil {
		t.Fatal(err)
	}
	jmxText := string(data)
	if !strings.Contains(jmxText, "VariableThroughputTimer") {
		t.Fatal("JMX thiếu Throughput Shaping Timer")
	}
	if !strings.Contains(jmxText, ">100<") && !strings.Contains(jmxText, "100.0") {
		t.Fatalf("JMX thiếu rate 100 trong schedule")
	}
	norm, _ := out["normalized_plan"].(map[string]any)
	if norm["target_rps"] != 100.0 && norm["target_rps"] != 100 {
		t.Fatalf("normalized_plan.target_rps = %v", norm["target_rps"])
	}
	if norm["rps_basis"] != "requests" {
		t.Fatalf("rps_basis = %v", norm["rps_basis"])
	}
	plugins, _ := out["requiredPlugins"].([]string)
	found := false
	for _, p := range plugins {
		if p == "jpgc-tst" {
			found = true
		}
	}
	if !found {
		t.Fatalf("requiredPlugins = %v, muốn có jpgc-tst", plugins)
	}
	_ = wd
}

func TestPrepareTargetRpsJourneysBasis(t *testing.T) {
	prepareWorkdir(t)
	args := prepareArgs()
	// 2-request journey (health + another) -> journeys basis: rate = rps*2
	args["target"].(map[string]any)["requests"] = []any{
		map[string]any{"name": "a", "method": "GET", "path": "/a"},
		map[string]any{"name": "b", "method": "GET", "path": "/b"},
	}
	wl := args["workload"].(map[string]any)
	wl["target_rps"] = 10
	wl["rps_basis"] = "journeys"
	out := PrepareTestPlan(args)
	if out["ready"] != true {
		t.Fatalf("out = %v", out)
	}
	norm, _ := out["normalized_plan"].(map[string]any)
	if norm["sample_rate_rps"] != 20.0 {
		t.Fatalf("sample_rate_rps = %v, want 20 (10 journeys/s x 2 requests)",
			norm["sample_rate_rps"])
	}
	assumptions, _ := out["assumptions"].([]string)
	if !strings.Contains(strings.Join(assumptions, "\n"), "journey starts and completions are unverified") {
		t.Fatalf("journey approximation is not explained: %v", assumptions)
	}
}

func TestPrepareTargetRpsBasisRequiresTarget(t *testing.T) {
	for _, name := range []string{"omitted", "null"} {
		t.Run(name, func(t *testing.T) {
			wd := prepareWorkdir(t)
			args := prepareArgs()
			workload := args["workload"].(map[string]any)
			workload["rps_basis"] = "journeys"
			if name == "null" {
				workload["target_rps"] = nil
			}
			out := PrepareTestPlan(args)
			if out["ok"] != true || out["ready"] != false || out["next"] != nil {
				t.Fatalf("expected clarification without next step: %v", out)
			}
			conflicts := issueMaps(out["conflicts"])
			if len(conflicts) != 1 || conflicts[0]["code"] != "INVALID_VALUE" || conflicts[0]["field"] != "workload.rps_basis" {
				t.Fatalf("expected a conflict for rps_basis: %v", conflicts)
			}
			files, err := os.ReadDir(wd)
			if err != nil || len(files) != 0 {
				t.Fatalf("expected no JMX: files=%v err=%v", files, err)
			}
		})
	}
}

func TestPrepareTargetRpsNeedsDuration(t *testing.T) {
	prepareWorkdir(t)
	args := prepareArgs()
	wl := args["workload"].(map[string]any)
	delete(wl, "duration_sec")
	wl["loops"] = 5
	wl["target_rps"] = 50
	out := PrepareTestPlan(args)
	if out["ready"] != false {
		t.Fatalf("loops-only + target_rps phải ready:false: %v", out)
	}
	found := false
	for _, issue := range issueMaps(out["conflicts"]) {
		if issue["code"] == "TARGET_RPS_NEEDS_DURATION" {
			found = true
		}
	}
	if !found {
		t.Fatalf("thiếu TARGET_RPS_NEEDS_DURATION: %v", out["conflicts"])
	}
}

func TestPrepareTargetRpsModeRestrictions(t *testing.T) {
	cases := []struct {
		name string
		wl   map[string]any
	}{
		{"open", map[string]any{"mode": "open", "rps": 10, "duration_sec": 30,
			"target_rps": 10}},
		{"concurrency", map[string]any{"mode": "concurrency", "users": 5,
			"hold_sec": 30, "target_rps": 10}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			prepareWorkdir(t)
			args := prepareArgs()
			args["workload"] = tc.wl
			out := PrepareTestPlan(args)
			if out["ready"] != false {
				t.Fatalf("%s + target_rps phải ready:false: %v", tc.name, out)
			}
			found := false
			for _, issue := range issueMaps(out["conflicts"]) {
				if issue["code"] == "FIELD_NOT_ALLOWED" {
					found = true
				}
			}
			if !found {
				t.Fatalf("thiếu FIELD_NOT_ALLOWED: %v", out["conflicts"])
			}
		})
	}
}

func TestPrepareTargetRpsBadValues(t *testing.T) {
	for _, v := range []any{0, -5, "fast"} {
		prepareWorkdir(t)
		args := prepareArgs()
		args["workload"].(map[string]any)["target_rps"] = v
		out := PrepareTestPlan(args)
		if out["ok"] == true && out["ready"] == true {
			t.Fatalf("target_rps=%v phải bị từ chối: %v", v, out)
		}
	}
	prepareWorkdir(t)
	args := prepareArgs()
	args["workload"].(map[string]any)["rps_basis"] = "iterations"
	out := PrepareTestPlan(args)
	// invalid rps_basis enum -> error from mapClosedArgs
	if out["ok"] == true && out["ready"] == true {
		t.Fatalf("rps_basis=iterations phải bị từ chối: %v", out)
	}
}

func TestPrepareTargetRpsSmokeAndMixedJourney(t *testing.T) {
	// smoke + target_rps
	prepareWorkdir(t)
	args := prepareArgs()
	args["workload"] = map[string]any{
		"mode": "smoke", "target_rps": 5, "duration_sec": 20,
	}
	out := PrepareTestPlan(args)
	if out["ready"] != true {
		t.Fatalf("smoke + target_rps: %v", out)
	}

	// mixed: closed journey with target_rps -> group-scoped TST
	prepareWorkdir(t)
	args = prepareArgs()
	delete(args["target"].(map[string]any), "requests")
	args["workload"] = map[string]any{
		"mode": "mixed",
		"journeys": []any{
			map[string]any{
				"name": "paced", "requests": []any{
					map[string]any{"name": "h", "method": "GET", "path": "/h"},
				},
				"workload": map[string]any{
					"mode": "closed", "users": 5, "duration_sec": 30,
					"target_rps": 20,
				},
			},
		},
	}
	out = PrepareTestPlan(args)
	if out["ready"] != true {
		t.Fatalf("mixed journey + target_rps: %v", out)
	}
	jmxPath, _ := out["jmx_file"].(string)
	data, _ := os.ReadFile(jmxPath)
	if !strings.Contains(string(data), "VariableThroughputTimer") {
		t.Fatal("JMX mixed thiếu group-scoped TST")
	}
}
