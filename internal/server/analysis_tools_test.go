package server

// Port of tests/test_server_tools.py — verifies high-consequence conclusions of
// check_slo, list_failed_samples, compare_runs, analyze_jmeter_log,
// analyze_test_plan, plan_closed_model_curve.

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const csvHeader = "timeStamp,elapsed,label,responseCode,responseMessage," +
	"threadName,dataType,success,failureMessage,bytes,sentBytes,grpThreads," +
	"allThreads,URL,Latency,IdleTime,Connect\n"

func jtlRow(ts, elapsed int64, label, code, success, msg string) string {
	return fmt.Sprintf("%d,%d,%s,%s,OK,TG 1-1,text,%s,%s,512,100,1,1,"+
		"https://x/,%d,0,1\n", ts, elapsed, label, code, success, msg, elapsed)
}

// writeJTL writes CSV to workdir and returns the filename (relative — resolved by policy.Safe).
func writeJTL(t *testing.T, workdir, name string, rows []string) string {
	t.Helper()
	data := csvHeader
	for _, r := range rows {
		data += r
	}
	if err := os.WriteFile(filepath.Join(workdir, name), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	return name
}

func problemsText(out map[string]any) string {
	var sb strings.Builder
	if probs, ok := out["problems"].([]map[string]any); ok {
		for _, p := range probs {
			sb.WriteString(p["message"].(string))
			sb.WriteString("\n")
		}
	}
	return sb.String()
}

func notesText(out map[string]any) string {
	var sb strings.Builder
	if notes, ok := out["notes"].([]string); ok {
		for _, n := range notes {
			sb.WriteString(n)
			sb.WriteString("\n")
		}
	}
	return sb.String()
}

func summaryOf(out map[string]any) map[string]any {
	if s, ok := out["summary"].(map[string]any); ok {
		return s
	}
	return map[string]any{}
}

// numEq compares numbers regardless of int/int64/float64 type in tool output.
func numEq(v any, want float64) bool {
	switch n := v.(type) {
	case int:
		return float64(n) == want
	case int64:
		return float64(n) == want
	case float64:
		return n == want
	}
	return false
}

// --- create_test_plan: absolute path host bypass --------------------------------

func TestCreatePlanRejectsAbsoluteRequestPathHostBypass(t *testing.T) {
	t.Setenv("JMETER_MCP_WORKDIR", t.TempDir())
	t.Setenv("JMETER_MCP_ALLOWED_HOSTS", "allowed.example")
	out := CreateTestPlan(map[string]any{
		"file_name": "absolute-path.jmx",
		"host":      "allowed.example",
		"requests": []any{
			map[string]any{
				"name": "escape",
				"path": "https://not-allowed.example/resource",
			},
		},
	})
	if ok, _ := out["ok"].(bool); ok {
		t.Fatalf("phải bị từ chối: %v", out)
	}
	errStr := fmt.Sprint(out["error"])
	if !strings.Contains(errStr, "path") ||
		!strings.Contains(errStr, "JMETER_MCP_ALLOWED_HOSTS") {
		t.Fatalf("error = %v, muốn chứa 'path' và 'JMETER_MCP_ALLOWED_HOSTS'", out["error"])
	}
}

// --- check_slo ------------------------------------------------------------------

func TestCheckSloNeedsAtLeastOneThreshold(t *testing.T) {
	wd := t.TempDir()
	t.Setenv("JMETER_MCP_WORKDIR", wd)
	writeJTL(t, wd, "a.jtl", []string{jtlRow(1700000000000, 100, "A", "200", "true", "")})
	out := CheckSlo(map[string]any{"jtl_file": "a.jtl"})
	if ok, _ := out["ok"].(bool); ok {
		t.Fatalf("phải lỗi: %v", out)
	}
	if !strings.Contains(fmt.Sprint(out["error"]), "Chưa truyền ngưỡng nào") {
		t.Fatalf("error = %v", out["error"])
	}
}

func TestPlanClosedModelCurveReturnsCreateTestPlanStages(t *testing.T) {
	out := PlanClosedModelCurve(map[string]any{
		"peak_threads": 10, "duration_sec": 300, "steps": 4,
		"ramp_time_sec": 20, "hold_time_sec": 60, "name_prefix": "Load",
	})
	if ok, _ := out["ok"].(bool); !ok {
		t.Fatalf("out = %v", out)
	}
	if out["peakThreads"] != int64(10) || out["steps"] != int64(4) {
		t.Fatalf("peak/steps sai: %v %v", out["peakThreads"], out["steps"])
	}
	stages, _ := out["stages"].([]map[string]any)
	var threads, delays []any
	for _, s := range stages {
		threads = append(threads, s["num_threads"])
		delays = append(delays, s["startup_delay_sec"])
		if s["loops"] != int64(-1) {
			t.Fatalf("loops = %v", s["loops"])
		}
	}
	if fmt.Sprint(threads) != "[3 3 2 2]" {
		t.Fatalf("threads = %v", threads)
	}
	if fmt.Sprint(delays) != "[0 60 120 180]" {
		t.Fatalf("delays = %v", delays)
	}
	timeline, _ := out["timeline"].([]map[string]any)
	if timeline[len(timeline)-1]["cumulativeThreads"] != int64(10) {
		t.Fatalf("cumulative = %v", timeline[len(timeline)-1])
	}
}

func TestPlanClosedModelCurveCapsStepsToPeakThreads(t *testing.T) {
	out := PlanClosedModelCurve(map[string]any{"peak_threads": 2, "steps": 5})
	if ok, _ := out["ok"].(bool); !ok {
		t.Fatalf("out = %v", out)
	}
	if out["steps"] != int64(2) {
		t.Fatalf("steps = %v", out["steps"])
	}
	stages, _ := out["stages"].([]map[string]any)
	var threads []any
	for _, s := range stages {
		threads = append(threads, s["num_threads"])
	}
	if fmt.Sprint(threads) != "[1 1]" {
		t.Fatalf("threads = %v", threads)
	}
	if !strings.Contains(notesText(out), "steps được giảm") {
		t.Fatal("thiếu note 'steps được giảm'")
	}
}

func TestCheckSloFailsWhenP95OverThreshold(t *testing.T) {
	wd := t.TempDir()
	t.Setenv("JMETER_MCP_WORKDIR", wd)
	var rows []string
	for i := 0; i < 19; i++ {
		rows = append(rows, jtlRow(1700000000000+int64(i)*100, 10, "A", "200", "true", ""))
	}
	rows = append(rows, jtlRow(1700000002000, 900, "A", "200", "true", ""))
	writeJTL(t, wd, "slow.jtl", rows)
	out := CheckSlo(map[string]any{"jtl_file": "slow.jtl", "max_p95_ms": 100.0})
	if ok, _ := out["ok"].(bool); !ok {
		t.Fatalf("out = %v", out)
	}
	if out["passed"] != false {
		t.Fatalf("passed = %v", out["passed"])
	}
	failed, _ := out["failedChecks"].([]map[string]any)
	if len(failed) != 1 || failed[0]["metric"] != "p95" {
		t.Fatalf("failedChecks = %v", failed)
	}
	if failed[0]["threshold"] != 100.0 {
		t.Fatalf("threshold = %v", failed[0]["threshold"])
	}
	if !(failed[0]["actual"].(float64) > 100) {
		t.Fatalf("actual = %v", failed[0]["actual"])
	}
	// Must not suggest loosening thresholds.
	if !strings.Contains(notesText(out), "không phải nới ngưỡng") {
		t.Fatal("thiếu note 'không phải nới ngưỡng'")
	}
}

func TestCheckSloPassesWhenWithinThreshold(t *testing.T) {
	wd := t.TempDir()
	t.Setenv("JMETER_MCP_WORKDIR", wd)
	var rows []string
	for i := 0; i < 20; i++ {
		rows = append(rows, jtlRow(1700000000000+int64(i)*10, 5, "A", "200", "true", ""))
	}
	writeJTL(t, wd, "fast.jtl", rows)
	out := CheckSlo(map[string]any{
		"jtl_file": "fast.jtl", "max_p95_ms": 50.0, "max_error_pct": 1.0,
	})
	if out["passed"] != true {
		t.Fatalf("passed = %v: %v", out["passed"], out)
	}
	failed, _ := out["failedChecks"].([]map[string]any)
	if len(failed) != 0 {
		t.Fatalf("failedChecks = %v", failed)
	}
}

func TestCheckSloFlagsZeroErrorWithoutAnyAssertion(t *testing.T) {
	// When errorPct=0 and JTL has no failureMessage, the number only says
	// 'server returned 2xx' — must state this clearly.
	wd := t.TempDir()
	t.Setenv("JMETER_MCP_WORKDIR", wd)
	var rows []string
	for i := 0; i < 5; i++ {
		rows = append(rows, jtlRow(1700000000000+int64(i)*10, 5, "A", "200", "true", ""))
	}
	writeJTL(t, wd, "green.jtl", rows)
	out := CheckSlo(map[string]any{"jtl_file": "green.jtl", "max_error_pct": 1.0})
	if out["passed"] != true {
		t.Fatalf("passed = %v", out["passed"])
	}
	if !strings.Contains(notesText(out), "không nói 'nghiệp vụ đúng'") {
		t.Fatal("thiếu note nghiệp vụ")
	}
}

func TestCheckSloMinThroughputUsesGeNotLe(t *testing.T) {
	wd := t.TempDir()
	t.Setenv("JMETER_MCP_WORKDIR", wd)
	var rows []string
	for i := 0; i < 5; i++ {
		rows = append(rows, jtlRow(1700000000000+int64(i)*1000, 5, "A", "200", "true", ""))
	}
	writeJTL(t, wd, "tp.jtl", rows)
	out := CheckSlo(map[string]any{
		"jtl_file": "tp.jtl", "min_throughput_per_sec": 1000.0,
	})
	checks, _ := out["checks"].([]map[string]any)
	var chk map[string]any
	for _, c := range checks {
		if c["metric"] == "throughputPerSec" {
			chk = c
		}
	}
	if chk == nil {
		t.Fatalf("không có check throughputPerSec: %v", checks)
	}
	if chk["operator"] != ">=" {
		t.Fatalf("operator = %v", chk["operator"])
	}
	if chk["passed"] != false {
		t.Fatalf("passed = %v", chk["passed"])
	}
}

func TestCheckSloPerLabelReportsEachLabel(t *testing.T) {
	wd := t.TempDir()
	t.Setenv("JMETER_MCP_WORKDIR", wd)
	var rows []string
	for i := 0; i < 10; i++ {
		rows = append(rows, jtlRow(1700000000000+int64(i)*10, 5, "fast", "200", "true", ""))
	}
	for i := 0; i < 10; i++ {
		rows = append(rows, jtlRow(1700000001000+int64(i)*10, 800, "slow", "200", "true", ""))
	}
	writeJTL(t, wd, "mixed.jtl", rows)
	out := CheckSlo(map[string]any{
		"jtl_file": "mixed.jtl", "max_p95_ms": 100.0, "per_label": true,
	})
	failed, _ := out["failedChecks"].([]map[string]any)
	labels := map[string]bool{}
	for _, c := range failed {
		labels[c["label"].(string)] = true
	}
	if !labels["slow"] || labels["fast"] {
		t.Fatalf("labels = %v, failed = %v", labels, failed)
	}
}

// --- list_failed_samples ---------------------------------------------------------

func TestListFailedSamplesSeparatesAssertionFailFromProtocolError(t *testing.T) {
	wd := t.TempDir()
	t.Setenv("JMETER_MCP_WORKDIR", wd)
	rows := []string{
		jtlRow(1700000000000, 5, "API", "200", "false",
			"A_body: Test failed: text expected to contain /ok/"),
		jtlRow(1700000000100, 5, "API", "200", "false",
			"A_body: Test failed: text expected to contain /ok/"),
		jtlRow(1700000000200, 5, "API", "500", "false", ""),
		jtlRow(1700000000300, 5, "API", "200", "true", ""),
	}
	writeJTL(t, wd, "f.jtl", rows)
	out := ListFailedSamples(map[string]any{"jtl_file": "f.jtl"})
	if !numEq(out["totalSamples"], 4) || !numEq(out["failedSamples"], 3) ||
		!numEq(out["groupCount"], 2) {
		t.Fatalf("counts sai: %v %v %v", out["totalSamples"],
			out["failedSamples"], out["groupCount"])
	}
	groups, _ := out["groups"].([]map[string]any)
	if len(groups) == 0 {
		t.Fatal("không có groups")
	}
	top := groups[0]
	if !numEq(top["count"], 2) || top["responseCode"] != "200" {
		t.Fatalf("top group = %v", top)
	}
	if !strings.Contains(top["failureMessage"].(string), "expected to contain") {
		t.Fatalf("failureMessage = %v", top["failureMessage"])
	}
	if !strings.Contains(notesText(out), "HTTP 2xx nhưng FAIL vì assertion") {
		t.Fatal("thiếu note assertion")
	}
}

func TestListFailedSamplesNotesAbsenceOfAssertions(t *testing.T) {
	wd := t.TempDir()
	t.Setenv("JMETER_MCP_WORKDIR", wd)
	var rows []string
	for i := 0; i < 3; i++ {
		rows = append(rows, jtlRow(1700000000000+int64(i)*10, 5, "A", "500", "false", ""))
	}
	writeJTL(t, wd, "proto.jtl", rows)
	out := ListFailedSamples(map[string]any{"jtl_file": "proto.jtl"})
	if !numEq(out["failedSamples"], 3) {
		t.Fatalf("failedSamples = %v", out["failedSamples"])
	}
	if !strings.Contains(notesText(out), "không có lỗi assertion nào") {
		t.Fatal("thiếu note không có assertion")
	}
}

func TestListFailedSamplesOnCleanRun(t *testing.T) {
	wd := t.TempDir()
	t.Setenv("JMETER_MCP_WORKDIR", wd)
	writeJTL(t, wd, "clean.jtl",
		[]string{jtlRow(1700000000000, 5, "A", "200", "true", "")})
	out := ListFailedSamples(map[string]any{"jtl_file": "clean.jtl"})
	if !numEq(out["failedSamples"], 0) {
		t.Fatalf("failedSamples = %v", out["failedSamples"])
	}
	groups, _ := out["groups"].([]map[string]any)
	if len(groups) != 0 {
		t.Fatalf("groups = %v", groups)
	}
	if out["errorPct"] != 0.0 {
		t.Fatalf("errorPct = %v", out["errorPct"])
	}
}

func TestListFailedSamplesRespectsMaxGroups(t *testing.T) {
	wd := t.TempDir()
	t.Setenv("JMETER_MCP_WORKDIR", wd)
	var rows []string
	for i := 0; i < 10; i++ {
		rows = append(rows, jtlRow(1700000000000+int64(i)*10, 5,
			fmt.Sprintf("L%d", i), "500", "false", ""))
	}
	writeJTL(t, wd, "many.jtl", rows)
	out := ListFailedSamples(map[string]any{
		"jtl_file": "many.jtl", "max_groups": int64(3),
	})
	if !numEq(out["groupCount"], 10) {
		t.Fatalf("groupCount = %v", out["groupCount"])
	}
	groups, _ := out["groups"].([]map[string]any)
	if len(groups) != 3 {
		t.Fatalf("len(groups) = %d, muốn 3", len(groups))
	}
}

// --- compare_runs ------------------------------------------------------------------

func TestCompareRunsDoesNotFlagTinyAbsoluteChange(t *testing.T) {
	// 2ms -> 3ms is +50% but imperceptible. Using percentage alone would
	// trigger false alarms on every fast API.
	wd := t.TempDir()
	t.Setenv("JMETER_MCP_WORKDIR", wd)
	var bRows, cRows []string
	for i := 0; i < 20; i++ {
		bRows = append(bRows, jtlRow(1700000000000+int64(i)*10, 2, "A", "200", "true", ""))
		cRows = append(cRows, jtlRow(1700000000000+int64(i)*10, 3, "A", "200", "true", ""))
	}
	writeJTL(t, wd, "b.jtl", bRows)
	writeJTL(t, wd, "c.jtl", cRows)
	out := CompareRuns(map[string]any{
		"baseline_jtl": "b.jtl", "candidate_jtl": "c.jtl",
	})
	if out["hasRegression"] != false {
		t.Fatalf("hasRegression = %v", out["hasRegression"])
	}
	byLabel, _ := out["byLabel"].([]map[string]any)
	var row map[string]any
	for _, r := range byLabel {
		if r["label"] == "A" {
			row = r
		}
	}
	if row == nil {
		t.Fatal("không có row label A")
	}
	if row["status"] != "stable" {
		t.Fatalf("status = %v", row["status"])
	}
	if row["p95DeltaPct"] != 50.0 {
		t.Fatalf("p95DeltaPct = %v", row["p95DeltaPct"])
	}
}

func TestCompareRunsFlagsRealRegression(t *testing.T) {
	wd := t.TempDir()
	t.Setenv("JMETER_MCP_WORKDIR", wd)
	var bRows, cRows []string
	for i := 0; i < 20; i++ {
		bRows = append(bRows, jtlRow(1700000000000+int64(i)*10, 100, "A", "200", "true", ""))
		cRows = append(cRows, jtlRow(1700000000000+int64(i)*10, 400, "A", "200", "true", ""))
	}
	writeJTL(t, wd, "b2.jtl", bRows)
	writeJTL(t, wd, "c2.jtl", cRows)
	out := CompareRuns(map[string]any{
		"baseline_jtl": "b2.jtl", "candidate_jtl": "c2.jtl",
	})
	if out["hasRegression"] != true {
		t.Fatalf("hasRegression = %v", out["hasRegression"])
	}
	labels, _ := out["regressedLabels"].([]string)
	if len(labels) != 1 || labels[0] != "A" {
		t.Fatalf("regressedLabels = %v", labels)
	}
}

func TestCompareRunsRejectsMultiplierLeOne(t *testing.T) {
	wd := t.TempDir()
	t.Setenv("JMETER_MCP_WORKDIR", wd)
	writeJTL(t, wd, "b3.jtl", []string{jtlRow(1700000000000, 10, "A", "200", "true", "")})
	writeJTL(t, wd, "c3.jtl", []string{jtlRow(1700000000000, 10, "A", "200", "true", "")})
	out := CompareRuns(map[string]any{
		"baseline_jtl": "b3.jtl", "candidate_jtl": "c3.jtl",
		"regression_multiplier": 1.0,
	})
	if ok, _ := out["ok"].(bool); ok {
		t.Fatalf("phải lỗi: %v", out)
	}
	if !strings.Contains(fmt.Sprint(out["error"]), "regression_multiplier") {
		t.Fatalf("error = %v", out["error"])
	}
}

func TestCompareRunsMarksNewAndMissingLabels(t *testing.T) {
	wd := t.TempDir()
	t.Setenv("JMETER_MCP_WORKDIR", wd)
	writeJTL(t, wd, "b4.jtl",
		[]string{jtlRow(1700000000000, 10, "old", "200", "true", "")})
	writeJTL(t, wd, "c4.jtl",
		[]string{jtlRow(1700000000000, 10, "new", "200", "true", "")})
	out := CompareRuns(map[string]any{
		"baseline_jtl": "b4.jtl", "candidate_jtl": "c4.jtl",
	})
	byLabel, _ := out["byLabel"].([]map[string]any)
	status := map[string]any{}
	for _, r := range byLabel {
		status[r["label"].(string)] = r["status"]
	}
	if status["old"] != "missing_in_candidate" || status["new"] != "new_in_candidate" {
		t.Fatalf("status = %v", status)
	}
}

func TestCompareRunsWarnsOnDifferentLoadLevels(t *testing.T) {
	wd := t.TempDir()
	t.Setenv("JMETER_MCP_WORKDIR", wd)
	var bRows, cRows []string
	for i := 0; i < 10; i++ {
		bRows = append(bRows, jtlRow(1700000000000+int64(i)*10, 10, "A", "200", "true", ""))
	}
	for i := 0; i < 100; i++ {
		cRows = append(cRows, jtlRow(1700000000000+int64(i)*10, 10, "A", "200", "true", ""))
	}
	writeJTL(t, wd, "b5.jtl", bRows)
	writeJTL(t, wd, "c5.jtl", cRows)
	out := CompareRuns(map[string]any{
		"baseline_jtl": "b5.jtl", "candidate_jtl": "c5.jtl",
	})
	if !strings.Contains(notesText(out), "lệch nhiều") {
		t.Fatal("thiếu note lệch tải")
	}
}

// --- analyze_jmeter_log -------------------------------------------------------------

func writeLog(t *testing.T, workdir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(workdir, name), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestAnalyzeJmeterLogCatchesZeroThreads(t *testing.T) {
	wd := t.TempDir()
	t.Setenv("JMETER_MCP_WORKDIR", wd)
	writeLog(t, wd, "z.log",
		"2026-07-29 12:24:18,700 INFO o.a.j.JMeter: Starting the test\n"+
			"2026-07-29 12:24:18,785 INFO o.a.j.e.StandardJMeterEngine: "+
			"Starting 0 threads for group OMTG-bad.\n"+
			"2026-07-29 12:24:18,900 INFO o.a.j.JMeter: Test has ended\n")
	out := AnalyzeJmeterLog(map[string]any{"log_file": "z.log"})
	if out["usableResults"] != false {
		t.Fatalf("usableResults = %v", out["usableResults"])
	}
	zt, _ := out["zeroThreadLines"].([]string)
	if len(zt) != 1 {
		t.Fatalf("zeroThreadLines = %v", zt)
	}
	if !strings.Contains(notesText(out), "Starting 0 threads") {
		t.Fatal("thiếu note zero threads")
	}
}

func TestAnalyzeJmeterLogIgnoresZeroThreadsForHealthyOpenModel(t *testing.T) {
	wd := t.TempDir()
	t.Setenv("JMETER_MCP_WORKDIR", wd)
	writeLog(t, wd, "open-ok.log",
		"2026-08-02 23:42:52,952 INFO o.a.j.e.StandardJMeterEngine: "+
			"Starting ThreadGroup: 1 : Open arrivals\n"+
			"2026-08-02 23:42:52,952 INFO o.a.j.e.StandardJMeterEngine: "+
			"Starting 0 threads for group Open arrivals.\n"+
			"2026-08-02 23:42:52,952 INFO o.a.j.t.o.OpenModelThreadGroup: "+
			"Starting OpenModelThreadGroup#1 with schedule "+
			"rate(2/sec) even_arrivals(3 sec) rate(2/sec)\n"+
			"2026-08-02 23:42:55,875 INFO o.a.j.t.o.OpenModelThreadGroup: "+
			"There will be no more events, will shutdown the thread pool\n")
	out := AnalyzeJmeterLog(map[string]any{"log_file": "open-ok.log"})
	if out["usableResults"] != true {
		t.Fatalf("usableResults = %v: %v", out["usableResults"], out)
	}
	zt, _ := out["zeroThreadLines"].([]string)
	if len(zt) != 0 {
		t.Fatalf("zeroThreadLines = %v", zt)
	}
}

func TestAnalyzeJmeterLogCatchesZeroThreadsForBrokenOpenModel(t *testing.T) {
	wd := t.TempDir()
	t.Setenv("JMETER_MCP_WORKDIR", wd)
	writeLog(t, wd, "open-bad.log",
		"2026-07-29 12:24:18,785 INFO o.a.j.e.StandardJMeterEngine: "+
			"Starting ThreadGroup: 1 : OMTG-bad\n"+
			"2026-07-29 12:24:18,785 INFO o.a.j.e.StandardJMeterEngine: "+
			"Starting 0 threads for group OMTG-bad.\n"+
			"2026-07-29 12:24:18,785 INFO o.a.j.t.o.OpenModelThreadGroup: "+
			"Starting OpenModelThreadGroup#1 with schedule \n"+
			"2026-07-29 12:24:18,795 INFO o.a.j.t.o.OpenModelThreadGroup: "+
			"Thread schedule finished 60 ms ago\n")
	out := AnalyzeJmeterLog(map[string]any{"log_file": "open-bad.log"})
	if out["usableResults"] != false {
		t.Fatalf("usableResults = %v", out["usableResults"])
	}
	zt, _ := out["zeroThreadLines"].([]string)
	if len(zt) != 1 {
		t.Fatalf("zeroThreadLines = %v", zt)
	}
}

func TestAnalyzeJmeterLogDoesNotMaskBrokenClosedWithHealthyOpen(t *testing.T) {
	wd := t.TempDir()
	t.Setenv("JMETER_MCP_WORKDIR", wd)
	writeLog(t, wd, "mixed.log",
		"2026-08-03 10:00:00,000 INFO o.a.j.e.StandardJMeterEngine: "+
			"Starting ThreadGroup: 1 : Closed-bad\n"+
			"2026-08-03 10:00:00,000 INFO o.a.j.e.StandardJMeterEngine: "+
			"Starting 0 threads for group Closed-bad.\n"+
			"2026-08-03 10:00:00,001 INFO o.a.j.e.StandardJMeterEngine: "+
			"Starting ThreadGroup: 2 : Open-ok\n"+
			"2026-08-03 10:00:00,001 INFO o.a.j.e.StandardJMeterEngine: "+
			"Starting 0 threads for group Open-ok.\n"+
			"2026-08-03 10:00:00,001 INFO o.a.j.t.o.OpenModelThreadGroup: "+
			"Starting OpenModelThreadGroup#1 with schedule "+
			"rate(2/sec) even_arrivals(3 sec) rate(2/sec)\n")
	out := AnalyzeJmeterLog(map[string]any{"log_file": "mixed.log"})
	// Closed-bad group's 0-thread must NOT be masked by the healthy open group.
	if out["usableResults"] != false {
		t.Fatalf("usableResults = %v", out["usableResults"])
	}
	zt, _ := out["zeroThreadLines"].([]string)
	if len(zt) != 1 || !strings.Contains(zt[0], "Closed-bad") {
		t.Fatalf("zeroThreadLines = %v", zt)
	}
}

func TestAnalyzeJmeterLogCatchesOOM(t *testing.T) {
	wd := t.TempDir()
	t.Setenv("JMETER_MCP_WORKDIR", wd)
	writeLog(t, wd, "oom.log",
		"2026-07-29 10:00:00,000 ERROR o.a.j.t.JMeterThread: "+
			"java.lang.OutOfMemoryError: Java heap space\n")
	out := AnalyzeJmeterLog(map[string]any{"log_file": "oom.log"})
	if out["usableResults"] != false {
		t.Fatalf("usableResults = %v", out["usableResults"])
	}
	fatal, _ := out["fatalFindings"].([]map[string]any)
	if len(fatal) == 0 {
		t.Fatal("fatalFindings rỗng")
	}
	found := false
	for _, f := range fatal {
		if strings.Contains(f["pattern"].(string), "OutOfMemoryError") {
			found = true
		}
	}
	if !found {
		t.Fatalf("fatalFindings = %v", fatal)
	}
}

func TestAnalyzeJmeterLogCleanLog(t *testing.T) {
	wd := t.TempDir()
	t.Setenv("JMETER_MCP_WORKDIR", wd)
	writeLog(t, wd, "ok.log",
		"2026-07-29 10:00:00,000 INFO o.a.j.JMeter: Starting the test\n"+
			"2026-07-29 10:00:05,000 INFO o.a.j.JMeter: Test has ended\n")
	out := AnalyzeJmeterLog(map[string]any{"log_file": "ok.log"})
	if out["usableResults"] != true {
		t.Fatalf("usableResults = %v", out["usableResults"])
	}
	fatal, _ := out["fatalFindings"].([]map[string]any)
	if len(fatal) != 0 {
		t.Fatalf("fatalFindings = %v", fatal)
	}
	if !numEq(out["errorCount"], 0) {
		t.Fatalf("errorCount = %v", out["errorCount"])
	}
}

// --- analyze_test_plan ---------------------------------------------------------------

const jmxHead = `<?xml version="1.0" encoding="UTF-8"?>
<jmeterTestPlan version="1.2" properties="5.0" jmeter="5.6.3">
  <hashTree>
    <TestPlan guiclass="TestPlanGui" testclass="TestPlan" testname="T" enabled="true"/>
    <hashTree>
`

const jmxTail = `    </hashTree>
  </hashTree>
</jmeterTestPlan>
`

func tgXML(name, enabled string, threads, ramp int, scheduler bool,
	duration, delay string, loops string) string {
	sched := "false"
	if scheduler {
		sched = "true"
	}
	return fmt.Sprintf(`      <ThreadGroup guiclass="ThreadGroupGui" testclass="ThreadGroup" testname="%s" enabled="%s">
        <stringProp name="ThreadGroup.num_threads">%d</stringProp>
        <stringProp name="ThreadGroup.ramp_time">%d</stringProp>
        <boolProp name="ThreadGroup.scheduler">%s</boolProp>
        <stringProp name="ThreadGroup.duration">%s</stringProp>
        <stringProp name="ThreadGroup.delay">%s</stringProp>
        <elementProp name="ThreadGroup.main_controller" elementType="LoopController" guiclass="LoopControlPanel" testclass="LoopController" testname="Loop Controller" enabled="true">
          <stringProp name="LoopController.loops">%s</stringProp>
          <boolProp name="LoopController.continue_forever">false</boolProp>
        </elementProp>
      </ThreadGroup>
`, name, enabled, threads, ramp, sched, duration, delay, loops)
}

// tgDefault — Python defaults: threads=10 ramp=10 scheduler=false duration=0
// delay=0 loops=1.
func tgDefault() string {
	return tgXML("TG", "true", 10, 10, false, "0", "0", "1")
}

const samplerXML = `        <HTTPSamplerProxy guiclass="HttpTestSampleGui" testclass="HTTPSamplerProxy" testname="S1" enabled="true">
          <stringProp name="HTTPSampler.path">/</stringProp>
        </HTTPSamplerProxy>
        <hashTree/>
`

const assertionOK = `        <ResponseAssertion guiclass="AssertionGui" testclass="ResponseAssertion" testname="A" enabled="true">
          <collectionProp name="Asserion.test_strings">
            <stringProp name="1">ok</stringProp>
          </collectionProp>
          <stringProp name="Assertion.test_field">Assertion.response_data</stringProp>
          <intProp name="Assertion.test_type">2</intProp>
          <boolProp name="Assertion.assume_success">false</boolProp>
        </ResponseAssertion>
        <hashTree/>
`

func tgWithTree(tg string, inner string) string {
	return tg + "      <hashTree>\n" + inner + "      </hashTree>\n"
}

func writeJMX(t *testing.T, workdir, name, body string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(workdir, name),
		[]byte(jmxHead+body+jmxTail), 0o600); err != nil {
		t.Fatal(err)
	}
	return name
}

func analyzePlan(t *testing.T, workdir, name string) map[string]any {
	t.Helper()
	t.Setenv("JMETER_MCP_WORKDIR", workdir)
	return AnalyzeTestPlan(map[string]any{"jmx_file": name})
}

func TestAnalyzeTestPlanFlagsCorrectlySpelledTestStrings(t *testing.T) {
	// Spelling 'Assertion.test_strings' CORRECTLY is WRONG for JMeter.
	wd := t.TempDir()
	body := tgWithTree(tgDefault(), samplerXML+`        <ResponseAssertion guiclass="AssertionGui" testclass="ResponseAssertion" testname="A" enabled="true">
          <collectionProp name="Assertion.test_strings">
            <stringProp name="1">ok</stringProp>
          </collectionProp>
        </ResponseAssertion>
        <hashTree/>
`)
	name := writeJMX(t, wd, "typo.jmx", body)
	out := analyzePlan(t, wd, name)
	msgs := problemsText(out)
	if !strings.Contains(msgs, "THIẾU một chữ 't'") {
		t.Fatalf("problems = %s", msgs)
	}
	if out["errorCount"].(int) < 1 {
		t.Fatalf("errorCount = %v", out["errorCount"])
	}
}

func TestAnalyzeTestPlanFlagsEmptyPatternList(t *testing.T) {
	wd := t.TempDir()
	body := tgWithTree(tgDefault(), samplerXML+`        <ResponseAssertion guiclass="AssertionGui" testclass="ResponseAssertion" testname="A" enabled="true">
          <collectionProp name="Asserion.test_strings"/>
        </ResponseAssertion>
        <hashTree/>
`)
	name := writeJMX(t, wd, "emptypat.jmx", body)
	out := analyzePlan(t, wd, name)
	if !strings.Contains(problemsText(out), "danh sách pattern rỗng") {
		t.Fatalf("problems = %s", problemsText(out))
	}
}

func TestAnalyzeTestPlanFlagsAssumeSuccess(t *testing.T) {
	wd := t.TempDir()
	body := tgWithTree(tgDefault(), samplerXML+`        <ResponseAssertion guiclass="AssertionGui" testclass="ResponseAssertion" testname="A" enabled="true">
          <collectionProp name="Asserion.test_strings">
            <stringProp name="1">ok</stringProp>
          </collectionProp>
          <boolProp name="Assertion.assume_success">true</boolProp>
        </ResponseAssertion>
        <hashTree/>
`)
	name := writeJMX(t, wd, "assume.jmx", body)
	out := analyzePlan(t, wd, name)
	if !strings.Contains(problemsText(out), "assume_success=true") {
		t.Fatalf("problems = %s", problemsText(out))
	}
}

func TestAnalyzeTestPlanIgnoresChildrenOfDisabledBranch(t *testing.T) {
	// Children of a disabled thread group live in the SIBLING hashTree immediately after it.
	wd := t.TempDir()
	body := tgXML("TG-OFF", "false", 10, 10, false, "0", "0", "1") +
		"      <hashTree>\n" + samplerXML + assertionOK + "      </hashTree>\n" +
		tgDefault() +
		"      <hashTree>\n" + samplerXML + "      </hashTree>\n"
	name := writeJMX(t, wd, "disabled.jmx", body)
	out := analyzePlan(t, wd, name)
	sum := summaryOf(out)
	if !numEq(sum["threadGroupCount"], 1) || !numEq(sum["httpSamplerCount"], 1) ||
		!numEq(sum["assertionCount"], 0) {
		t.Fatalf("summary = %v", sum)
	}
	msgs := problemsText(out)
	if !strings.Contains(msgs, "KHÔNG CÓ ASSERTION NÀO") {
		t.Fatalf("problems = %s", msgs)
	}
	if !strings.Contains(msgs, "TG-OFF") {
		t.Fatalf("problems thiếu TG-OFF: %s", msgs)
	}
}

func TestAnalyzeTestPlanIgnoresPropertiesOfDisabledAssertion(t *testing.T) {
	wd := t.TempDir()
	assertion := `        <ResponseAssertion guiclass="AssertionGui" testclass="ResponseAssertion" testname="Off" enabled="false">
          <collectionProp name="Assertion.test_strings"/>
          <boolProp name="Assertion.assume_success">true</boolProp>
        </ResponseAssertion>
        <hashTree/>
`
	body := tgWithTree(tgDefault(), samplerXML+assertion)
	name := writeJMX(t, wd, "disabled-assertion.jmx", body)
	out := analyzePlan(t, wd, name)
	msgs := problemsText(out)
	if !numEq(summaryOf(out)["assertionCount"], 0) {
		t.Fatalf("assertionCount = %v", summaryOf(out))
	}
	for _, bad := range []string{"THIẾU một chữ 't'", "assume_success=true"} {
		if strings.Contains(msgs, bad) {
			t.Fatalf("problems chứa %q: %s", bad, msgs)
		}
	}
	if !strings.Contains(msgs, "KHÔNG CÓ ASSERTION NÀO") {
		t.Fatalf("problems = %s", msgs)
	}
}

func TestAnalyzeTestPlanCleanPlanHasNoErrors(t *testing.T) {
	wd := t.TempDir()
	body := tgWithTree(tgDefault(), samplerXML+assertionOK)
	name := writeJMX(t, wd, "clean.jmx", body)
	out := analyzePlan(t, wd, name)
	if !numEq(out["errorCount"], 0) {
		t.Fatalf("errorCount = %v: %s", out["errorCount"], problemsText(out))
	}
	sum := summaryOf(out)
	want := map[string]float64{
		"threadGroupCount": 1, "httpSamplerCount": 1,
		"assertionCount": 1, "listenerCount": 0,
	}
	for k, v := range want {
		if !numEq(sum[k], v) {
			t.Fatalf("summary[%s] = %v, muốn %v (summary=%v)", k, sum[k], v, sum)
		}
	}
}

func TestAnalyzeTestPlanFlagsRampLongerThanDuration(t *testing.T) {
	wd := t.TempDir()
	body := tgWithTree(tgXML("TG", "true", 100, 600, true, "60", "0", "-1"),
		samplerXML+assertionOK)
	name := writeJMX(t, wd, "ramp.jmx", body)
	out := analyzePlan(t, wd, name)
	if !strings.Contains(problemsText(out), "Test kết thúc trước khi đủ tải") {
		t.Fatalf("problems = %s", problemsText(out))
	}
}

func TestAnalyzeTestPlanFlagsSchedulerWithoutDuration(t *testing.T) {
	wd := t.TempDir()
	body := tgWithTree(tgXML("TG", "true", 10, 10, true, "0", "0", "1"),
		samplerXML+assertionOK)
	name := writeJMX(t, wd, "sched.jmx", body)
	out := analyzePlan(t, wd, name)
	if !strings.Contains(problemsText(out), "JMeterStopTestException") {
		t.Fatalf("problems = %s", problemsText(out))
	}
}

func TestAnalyzeTestPlanFlagsDelayWithoutScheduler(t *testing.T) {
	wd := t.TempDir()
	body := tgWithTree(tgXML("TG", "true", 10, 10, false, "0", "60", "1"),
		samplerXML+assertionOK)
	name := writeJMX(t, wd, "delay.jmx", body)
	out := analyzePlan(t, wd, name)
	if !strings.Contains(problemsText(out), "BỎ QUA delay hoàn toàn") {
		t.Fatalf("problems = %s", problemsText(out))
	}
}

func TestAnalyzeTestPlanFlagsInfiniteLoopWithoutScheduler(t *testing.T) {
	wd := t.TempDir()
	body := tgWithTree(tgXML("TG", "true", 10, 10, false, "0", "0", "-1"),
		samplerXML+assertionOK)
	name := writeJMX(t, wd, "inf.jmx", body)
	out := analyzePlan(t, wd, name)
	if !strings.Contains(problemsText(out), "chạy mãi không tự dừng") {
		t.Fatalf("problems = %s", problemsText(out))
	}
}

func TestAnalyzeTestPlanFlagsZeroRampWithManyThreads(t *testing.T) {
	wd := t.TempDir()
	body := tgWithTree(tgXML("TG", "true", 500, 0, false, "0", "0", "1"),
		samplerXML+assertionOK)
	name := writeJMX(t, wd, "spike.jmx", body)
	out := analyzePlan(t, wd, name)
	if !strings.Contains(problemsText(out), "spike test") {
		t.Fatalf("problems = %s", problemsText(out))
	}
}

func TestAnalyzeTestPlanFlagsListener(t *testing.T) {
	wd := t.TempDir()
	body := tgWithTree(tgDefault(), samplerXML+assertionOK+`        <ResultCollector guiclass="ViewResultsFullVisualizer" testclass="ResultCollector" testname="View Results Tree" enabled="true"/>
        <hashTree/>
`)
	name := writeJMX(t, wd, "listener.jmx", body)
	out := analyzePlan(t, wd, name)
	msgs := problemsText(out)
	if !strings.Contains(msgs, "OutOfMemoryError") {
		t.Fatalf("problems = %s", msgs)
	}
	if !numEq(summaryOf(out)["listenerCount"], 1) {
		t.Fatalf("listenerCount = %v", summaryOf(out))
	}
}

func TestAnalyzeTestPlanFlagsCodeExecutionElements(t *testing.T) {
	wd := t.TempDir()
	body := tgWithTree(tgDefault(), samplerXML+assertionOK+`        <JSR223Sampler guiclass="TestBeanGUI" testclass="JSR223Sampler" testname="X" enabled="true">
          <stringProp name="script">println 1</stringProp>
        </JSR223Sampler>
        <hashTree/>
`)
	name := writeJMX(t, wd, "jsr.jmx", body)
	out := analyzePlan(t, wd, name)
	if !strings.Contains(problemsText(out), "thực thi mã tuỳ ý") {
		t.Fatalf("problems = %s", problemsText(out))
	}
}

func TestAnalyzeTestPlanFlagsCalcModeThisThreadOnly(t *testing.T) {
	wd := t.TempDir()
	body := tgWithTree(tgDefault(), samplerXML+assertionOK+`        <ConstantThroughputTimer guiclass="TestBeanGUI" testclass="ConstantThroughputTimer" testname="CTT" enabled="true">
          <intProp name="ConstantThroughputTimer.calcMode">0</intProp>
          <doubleProp><name>throughput</name><value>600.0</value></doubleProp>
        </ConstantThroughputTimer>
        <hashTree/>
`)
	name := writeJMX(t, wd, "ctt.jmx", body)
	out := analyzePlan(t, wd, name)
	if !strings.Contains(problemsText(out), "this thread only") {
		t.Fatalf("problems = %s", problemsText(out))
	}
}

func TestAnalyzeTestPlanFlagsMatchNumberZero(t *testing.T) {
	wd := t.TempDir()
	body := tgWithTree(tgDefault(), samplerXML+assertionOK+`        <RegexExtractor guiclass="RegexExtractorGui" testclass="RegexExtractor" testname="E" enabled="true">
          <stringProp name="RegexExtractor.refname">tok</stringProp>
          <stringProp name="RegexExtractor.regex">t=(.+?)"</stringProp>
          <intProp name="RegexExtractor.match_number">0</intProp>
        </RegexExtractor>
        <hashTree/>
`)
	name := writeJMX(t, wd, "mn0.jmx", body)
	out := analyzePlan(t, wd, name)
	if !strings.Contains(problemsText(out), "CHỌN NGẪU NHIÊN") {
		t.Fatalf("problems = %s", problemsText(out))
	}
}

func TestAnalyzeTestPlanFlagsCSVWithoutRecycleOrStop(t *testing.T) {
	wd := t.TempDir()
	body := tgWithTree(tgDefault(), samplerXML+assertionOK+`        <CSVDataSet guiclass="TestBeanGUI" testclass="CSVDataSet" testname="users" enabled="true">
          <stringProp name="filename">users.csv</stringProp>
          <boolProp name="recycle">false</boolProp>
          <boolProp name="stopThread">false</boolProp>
        </CSVDataSet>
        <hashTree/>
`)
	name := writeJMX(t, wd, "csv.jmx", body)
	out := analyzePlan(t, wd, name)
	msgs := problemsText(out)
	if !strings.Contains(msgs, "giữ giá trị dòng CUỐI") {
		t.Fatalf("problems = %s", msgs)
	}
	if !strings.Contains(msgs, "đường dẫn tương đối") {
		t.Fatalf("problems = %s", msgs)
	}
}

func TestAnalyzeTestPlanRejectsPathOutsideWorkdir(t *testing.T) {
	wd := t.TempDir()
	t.Setenv("JMETER_MCP_WORKDIR", wd)
	out := AnalyzeTestPlan(map[string]any{"jmx_file": "../../etc/passwd"})
	if ok, _ := out["ok"].(bool); ok {
		t.Fatalf("phải lỗi: %v", out)
	}
	if !strings.Contains(fmt.Sprint(out["error"]), "ngoài thư mục làm việc") {
		t.Fatalf("error = %v", out["error"])
	}
}

func TestAnalyzeTestPlanRecognizesThroughputShapingTimer(t *testing.T) {
	// analyze_test_plan recognizes VariableThroughputTimer, extracts schedule,
	// sets requiredPlugins, and does not report an unknown element.
	wd := t.TempDir()
	tst := `        <kg.apc.jmeter.timers.VariableThroughputTimer guiclass="kg.apc.jmeter.timers.VariableThroughputTimerGui" testclass="kg.apc.jmeter.timers.VariableThroughputTimer" testname="jp@gc - Throughput Shaping Timer" enabled="true">
          <collectionProp name="load_profile">
            <collectionProp name="-2069981037">
              <stringProp name="49">1</stringProp>
              <stringProp name="54391">700</stringProp>
              <stringProp name="1722">60</stringProp>
            </collectionProp>
            <collectionProp name="1753218956">
              <stringProp name="54391">700</stringProp>
              <stringProp name="54391">700</stringProp>
              <stringProp name="48687">120</stringProp>
            </collectionProp>
          </collectionProp>
        </kg.apc.jmeter.timers.VariableThroughputTimer>
        <hashTree/>
`
	body := tgWithTree(tgDefault(), samplerXML+assertionOK+tst)
	name := writeJMX(t, wd, "tst_analyze.jmx", body)
	out := analyzePlan(t, wd, name)
	if ok, _ := out["ok"].(bool); !ok {
		t.Fatalf("out = %v", out)
	}
	sum := summaryOf(out)
	rp, _ := sum["requiredPlugins"].([]string)
	if len(rp) != 1 || rp[0] != "jpgc-tst" {
		t.Fatalf("requiredPlugins = %v", sum["requiredPlugins"])
	}
	timers, _ := sum["throughputShapingTimers"].([]map[string]any)
	if len(timers) != 1 {
		t.Fatalf("throughputShapingTimers = %v", sum["throughputShapingTimers"])
	}
	tm := timers[0]
	if tm["name"] != "jp@gc - Throughput Shaping Timer" {
		t.Fatalf("name = %v", tm["name"])
	}
	if !numEq(tm["totalDurationSec"], 180) || !numEq(tm["peakRps"], 700) {
		t.Fatalf("timer = %v", tm)
	}
	sched, _ := tm["schedule"].([]map[string]any)
	if len(sched) != 2 || !numEq(sched[0]["startRps"], 1) ||
		!numEq(sched[0]["endRps"], 700) || !numEq(sched[0]["durationSec"], 60) {
		t.Fatalf("schedule = %v", sched)
	}
}

func rawTST(profileXML, enabled string) string {
	return fmt.Sprintf(`        <kg.apc.jmeter.timers.VariableThroughputTimer guiclass="kg.apc.jmeter.timers.VariableThroughputTimerGui" testclass="kg.apc.jmeter.timers.VariableThroughputTimer" testname="jp@gc - Throughput Shaping Timer" enabled="%s">
%s
        </kg.apc.jmeter.timers.VariableThroughputTimer>
        <hashTree/>
`, enabled, profileXML)
}

func tstProfileRow(start, end, duration string) string {
	return fmt.Sprintf(`          <collectionProp name="load_profile">
            <collectionProp name="row">
              <stringProp name="a">%s</stringProp>
              <stringProp name="b">%s</stringProp>
              <stringProp name="c">%s</stringProp>
            </collectionProp>
          </collectionProp>`, start, end, duration)
}

func TestAnalyzeTestPlanRejectsMalformedTSTProfiles(t *testing.T) {
	cases := []struct {
		profileXML string
		expected   string
	}{
		{"", "thiếu collectionProp"},
		{`          <collectionProp name="load_profile"/>`, "rỗng"},
		{`          <collectionProp name="load_profile">
            <collectionProp name="row">
              <stringProp name="a">1</stringProp>
              <stringProp name="b">2</stringProp>
            </collectionProp>
          </collectionProp>`, "2 cột"},
		{tstProfileRow("abc", "1", "60"), "không phải số hợp lệ"},
		{tstProfileRow("NaN", "1", "60"), "hữu hạn"},
		{tstProfileRow("-1", "1", "60"), ">= 0"},
		{tstProfileRow("1", "1", "0"), "duration_sec"},
		{tstProfileRow("1", "1", "1.5"), "không phải số hợp lệ"},
		{tstProfileRow("0", "0", "60"), "ít nhất một target RPS > 0"},
	}
	for i, tc := range cases {
		wd := t.TempDir()
		body := tgWithTree(tgDefault(), samplerXML+assertionOK+rawTST(tc.profileXML, "true"))
		name := writeJMX(t, wd, "bad_tst.jmx", body)
		out := analyzePlan(t, wd, name)
		if ok, _ := out["ok"].(bool); !ok {
			t.Fatalf("case %d: out = %v", i, out)
		}
		if out["errorCount"].(int) < 1 {
			t.Fatalf("case %d: errorCount = %v", i, out["errorCount"])
		}
		msgs := problemsText(out)
		if !strings.Contains(msgs, tc.expected) {
			t.Fatalf("case %d: problems = %s, muốn chứa %q", i, msgs, tc.expected)
		}
		sum := summaryOf(out)
		rp, _ := sum["requiredPlugins"].([]string)
		if len(rp) != 1 || rp[0] != "jpgc-tst" {
			t.Fatalf("case %d: requiredPlugins = %v", i, sum["requiredPlugins"])
		}
		if _, ok := sum["throughputShapingTimers"]; ok {
			t.Fatalf("case %d: throughputShapingTimers không được có", i)
		}
	}
}

func TestAnalyzeDisabledTSTStillReportsPluginRequirement(t *testing.T) {
	wd := t.TempDir()
	body := tgWithTree(tgDefault(), samplerXML+assertionOK+rawTST("", "false"))
	name := writeJMX(t, wd, "disabled_tst.jmx", body)
	out := analyzePlan(t, wd, name)
	sum := summaryOf(out)
	rp, _ := sum["requiredPlugins"].([]string)
	if len(rp) != 1 || rp[0] != "jpgc-tst" {
		t.Fatalf("requiredPlugins = %v", sum["requiredPlugins"])
	}
	msgs := problemsText(out)
	if !strings.Contains(msgs, `enabled="false"`) {
		t.Fatalf("problems = %s", msgs)
	}
	if strings.Contains(msgs, "thiếu collectionProp") {
		t.Fatalf("problems = %s", msgs)
	}
}
