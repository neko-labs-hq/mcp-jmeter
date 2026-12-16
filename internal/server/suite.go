package server

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// RunTestSuite is the compact one-call workflow: validate → run → analyze →
// check SLO. It reuses the existing tools (and therefore the same sandbox,
// allow-list and run gate), but sends only one compact result to the model.
// Pass detail=true to get the full stage outputs for debugging.
func RunTestSuite(args map[string]any) map[string]any {
	return RunTestSuiteContext(context.Background(), args)
}

// suiteDeps isolates the four stages so tests can exercise failure branches
// without spawning JMeter. Production uses the real tool functions.
type suiteDeps struct {
	validate func(context.Context, map[string]any) map[string]any
	run      func(context.Context, map[string]any) map[string]any
	analyze  func(map[string]any) map[string]any
	workload func(jmxFile, jtlPath string) map[string]any
	checkSlo func(map[string]any) map[string]any
	stat     func(string) (os.FileInfo, error)
}

var defaultSuiteDeps = suiteDeps{
	validate: ValidateTestPlanContext,
	run:      RunTestContext,
	analyze:  AnalyzeResults,
	workload: checkWorkloadAttainment,
	checkSlo: CheckSlo,
	stat:     os.Stat,
}

func RunTestSuiteContext(ctx context.Context, args map[string]any) map[string]any {
	return runTestSuite(ctx, args, defaultSuiteDeps)
}

func runTestSuite(ctx context.Context, args map[string]any, deps suiteDeps) map[string]any {
	out := runTestSuiteInner(ctx, args, deps)
	out["summary"] = suiteSummary(out)
	return out
}

func runTestSuiteInner(ctx context.Context, args map[string]any, deps suiteDeps) map[string]any {
	started := time.Now()
	jmxFile := optionalStr(mustKeyOr(args, "jmx_file"))
	detail := pyBool(mget(args, "detail", false))
	out := map[string]any{
		"ok":    false,
		"jmx":   jmxFile,
		"stage": "validate",
	}

	validateArgs := map[string]any{
		"jmx_file":                      jmxFile,
		"timeout_sec":                   mget(args, "validate_timeout_sec", int64(300)),
		"allow_state_changing_requests": mget(args, "allow_state_changing_requests", false),
	}
	if props, ok := args["properties"]; ok && props != nil {
		validateArgs["properties"] = props
	}
	emitProgress(ctx, 0, float64Ptr(4), "Stage 1/4: validate_test_plan")
	validate := deps.validate(ctx, validateArgs)
	validateSummary := map[string]any{
		"ok":      validate["ok"] == true,
		"samples": validate["sampleCount"],
	}
	if rc := validate["returncode"]; rc != nil {
		validateSummary["returncode"] = rc
	}
	if !detail {
		if failures, ok := validate["failures"].([]map[string]any); ok && len(failures) > 0 {
			validateSummary["failures"] = trimFailures(failures, 5)
		}
	} else {
		validateSummary["details"] = validate
	}
	out["validate"] = validateSummary
	if validate["ok"] != true {
		out["verdict"] = "ERROR"
		// JMeter launch failures (missing Java, broken JMeter, missing plugin) have
		// returncode != 0 with the cause in the jmeter launcher's stdout/stderr —
		// surfacing that is clearer than jtlNote "no samples produced". Only read
		// the diagnostic when the process exits non-zero; returncode 0 with no
		// samples means the plan was skipped, so jtlNote is the right message.
		diag := ""
		if rc, rerr := pyFloat(validate["returncode"]); rerr == nil && rc != 0 {
			diag = launcherDiagnostic(validate)
		}
		out["error"] = firstNonEmpty(
			optionalStr(validate["error"]),
			diag,
			optionalStr(validate["jtlNote"]),
			"validate_test_plan failed",
		)
		out["elapsedSec"] = roundSeconds(time.Since(started))
		return out
	}

	out["stage"] = "run"
	emitProgress(ctx, 1, float64Ptr(4), "Stage 2/4: run_test")
	runArgs := map[string]any{"jmx_file": jmxFile}
	for _, key := range []string{
		"jtl_name", "generate_html_report", "properties", "timeout_sec", "heap_mb",
	} {
		if value, ok := args[key]; ok && value != nil {
			runArgs[key] = value
		}
	}
	run := deps.run(ctx, runArgs)
	runSummary := map[string]any{
		"ok":          run["ok"] == true,
		"returncode":  run["returncode"],
		"timedOut":    run["timedOut"],
		"durationSec": run["durationSec"],
	}
	if detail {
		runSummary["details"] = run
	}
	out["run"] = runSummary
	jtlPath := optionalStr(run["jtlPath"])
	logPath := optionalStr(run["logPath"])
	out["jtl"] = jtlPath
	if jtlPath != "" {
		out["log"] = logPath
	}
	if reportDir := optionalStr(run["reportDir"]); reportDir != "" {
		out["report"] = reportDir
	}
	artifacts := map[string]any{}
	if jtlPath != "" {
		artifacts["jtl"] = jtlPath
	}
	if logPath != "" {
		artifacts["jmeter_log"] = logPath
	}
	if reportDir := optionalStr(run["reportDir"]); reportDir != "" {
		artifacts["html_report"] = reportDir
	}
	if len(artifacts) > 0 {
		out["artifacts"] = artifacts
	}
	if run["ok"] != true {
		out["verdict"] = "ERROR"
		out["error"] = firstNonEmpty(optionalStr(run["error"]), "run_test failed")
		out["elapsedSec"] = roundSeconds(time.Since(started))
		return out
	}
	if jtlPath == "" {
		out["verdict"] = "ERROR"
		out["error"] = "run_test returned no jtlPath"
		out["elapsedSec"] = roundSeconds(time.Since(started))
		return out
	}

	out["stage"] = "analyze"
	emitProgress(ctx, 2, float64Ptr(4), "Stage 3/4: analyze_results")
	analyzeArgs := map[string]any{
		"jtl_file":   jtlPath,
		"max_labels": int64(0),
	}
	if v, ok := args["percentiles"]; ok && v != nil {
		analyzeArgs["percentiles"] = v
	}
	if logPath != "" {
		if _, err := deps.stat(logPath); err == nil {
			analyzeArgs["log_file"] = logPath
		}
	}
	analyze := deps.analyze(analyzeArgs)
	if analyze["ok"] != true {
		out["verdict"] = "ERROR"
		out["error"] = firstNonEmpty(optionalStr(analyze["error"]), "analyze_results failed")
		out["elapsedSec"] = roundSeconds(time.Since(started))
		return out
	}
	metrics := compactMetrics(analyze)
	out["metrics"] = metrics
	if detail {
		out["analyzeDetails"] = analyze
	} else if assessment, ok := analyze["assessment"].(map[string]any); ok {
		if verdict := optionalStr(assessment["verdict"]); verdict != "" {
			out["assessment"] = verdict
		}
	}

	// Workload attainment: did the generator actually deliver the requested
	// load? Only measurable for plans declaring an arrival profile; other
	// workload kinds report NOT_EVALUATED rather than guessing.
	if deps.workload != nil {
		out["stage"] = "workload"
		out["workload"] = deps.workload(jmxFile, jtlPath)
	}

	// SLO is optional; when thresholds are supplied, the compact verdict is the
	// same one check_slo would produce.
	sloArgs := map[string]any{"jtl_file": jtlPath}
	anyThreshold := false
	for _, key := range []string{
		"max_p95_ms", "max_p99_ms", "max_error_pct",
		"min_throughput_per_sec", "max_mean_ms", "per_label",
	} {
		if value, ok := args[key]; ok && value != nil {
			sloArgs[key] = value
			if key != "per_label" {
				anyThreshold = true
			}
		}
	}
	out["stage"] = "slo"
	emitProgress(ctx, 3, float64Ptr(4), "Stage 4/4: check_slo")
	if !anyThreshold {
		out["slo"] = map[string]any{"passed": nil, "note": "no SLO thresholds supplied"}
		out["ok"] = true
		out["verdict"] = "NO_SLO"
		if workloadUnconfirmed(out["workload"]) {
			out["verdict"] = "INCONCLUSIVE"
		}
		out["elapsedSec"] = roundSeconds(time.Since(started))
		return out
	}
	slo := deps.checkSlo(sloArgs)
	if slo["ok"] != true {
		out["verdict"] = "ERROR"
		out["error"] = firstNonEmpty(optionalStr(slo["error"]), "check_slo failed")
		out["elapsedSec"] = roundSeconds(time.Since(started))
		return out
	}
	passed := slo["passed"] == true
	failed, _ := slo["failedChecks"].([]map[string]any)
	sloSummary := map[string]any{
		"passed": passed,
		"failed": trimChecks(failed, 5),
	}
	if detail {
		sloSummary["details"] = slo
	}
	out["slo"] = sloSummary
	out["ok"] = true
	if passed {
		out["verdict"] = "PASS"
		if workloadUnconfirmed(out["workload"]) {
			out["verdict"] = "INCONCLUSIVE"
		}
	} else {
		out["verdict"] = "FAIL"
	}
	out["elapsedSec"] = roundSeconds(time.Since(started))
	return out
}

// workloadUnconfirmed reports whether the workload stage produced evidence
// that the requested load was NOT delivered (NOT_MET) or could not be
// checked at all (ERROR). NOT_EVALUATED does not downgrade the verdict —
// the plan simply has no measurable arrival target.
func workloadUnconfirmed(v any) bool {
	wl, ok := v.(map[string]any)
	if !ok {
		return false
	}
	switch wl["status"] {
	case "NOT_MET", "ERROR":
		return true
	}
	return false
}

// suiteSummary renders the one-line verdict a chat client can relay without
// parsing the structured fields, e.g.:
//
//	PASS — 1,200 samples, error 0%, p95 142 ms, p99 210 ms, throughput 31.4 req/s. SLO: PASS
func suiteSummary(out map[string]any) string {
	if out["ok"] != true {
		errText := optionalStr(out["error"])
		if errText == "" {
			errText = "unknown error"
		}
		return fmt.Sprintf("ERROR at %s: %s", optionalStr(out["stage"]), errText)
	}
	verdict := optionalStr(out["verdict"])
	metrics, _ := out["metrics"].(map[string]any)
	if len(metrics) == 0 {
		return verdict
	}
	parts := []string{fmt.Sprintf("%s samples", formatCount(metrics["samples"]))}
	if v, ok := metrics["errorPct"]; ok {
		parts = append(parts, fmt.Sprintf("error %s%%", numText(v)))
	}
	for _, key := range []string{"p95", "p99"} {
		if v, ok := metrics[key]; ok {
			parts = append(parts, fmt.Sprintf("%s %s ms", key, numText(v)))
		}
	}
	if v, ok := metrics["throughputPerSec"]; ok {
		parts = append(parts, fmt.Sprintf("throughput %s req/s", numText(v)))
	}
	summary := fmt.Sprintf("%s — %s", verdict, strings.Join(parts, ", "))
	if slo, ok := out["slo"].(map[string]any); ok {
		switch slo["passed"] {
		case true:
			summary += ". SLO: PASS"
		case false:
			summary += ". SLO: FAIL"
		}
	}
	if wl, ok := out["workload"].(map[string]any); ok {
		summary += ". Workload: " + workloadSummaryText(wl)
	}
	return summary
}

// workloadSummaryText renders the compact workload verdict and measured rate.
func workloadSummaryText(wl map[string]any) string {
	switch wl["status"] {
	case "MET":
		if wl["kind"] == "tst" {
			return "MET (sample starts)"
		}
		return "MET"
	case "NOT_MET":
		// Compare achieved AVERAGE against requested AVERAGE
		// (requestedCount/totalDurationSec) — for ramp profiles, achieved avg
		// below peak is expected, not underload. Peak is for reference only.
		// Open Model counts journey starts, not HTTP requests.
		text := "NOT_MET"
		achieved, aok := wlFloat(wl["achievedRps"])
		var reqAvg float64
		if rc, ok1 := wlFloat(wl["requestedCount"]); ok1 {
			if td, ok2 := wlFloat(wl["totalDurationSec"]); ok2 && td > 0 {
				reqAvg = rc / td
			}
		}
		if aok && reqAvg > 0 {
			unit := "sample starts/s"
			if wl["kind"] == "open" {
				unit = "journey starts/s"
			}
			text += fmt.Sprintf(" (avg %.4g vs requested %.4g %s",
				achieved, reqAvg, unit)
			if peak, ok := wlFloat(wl["peakRps"]); ok {
				text += fmt.Sprintf(", peak %.4g", peak)
			}
			text += ")"
		}
		return text
	case "NOT_EVALUATED":
		return "N/A"
	case "ERROR":
		return "ERROR"
	default:
		return numText(wl["status"])
	}
}

// formatCount renders integers with thousands separators (1,200) for chat
// readability; non-integer values fall back to numText.
func formatCount(v any) string {
	var n int64
	switch x := v.(type) {
	case int64:
		n = x
	case int:
		n = int64(x)
	case float64:
		n = int64(x)
	default:
		return numText(v)
	}
	s := strconv.FormatInt(n, 10)
	if n < 0 {
		s = s[1:]
	}
	var b strings.Builder
	for i, c := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(c)
	}
	if n < 0 {
		return "-" + b.String()
	}
	return b.String()
}

func wlFloat(v any) (float64, bool) {
	f, err := pyFloat(v)
	return f, err == nil
}

func numText(v any) string {
	switch n := v.(type) {
	case float64:
		return strconv.FormatFloat(n, 'g', -1, 64)
	case int64:
		return strconv.FormatInt(n, 10)
	case int:
		return strconv.Itoa(n)
	case string:
		return n
	default:
		return fmt.Sprint(v)
	}
}

func compactMetrics(analyze map[string]any) map[string]any {
	total, _ := analyze["total"].(map[string]any)
	if total == nil {
		return map[string]any{}
	}
	metrics := map[string]any{
		"samples":          total["sampleCount"],
		"errorPct":         total["errorPct"],
		"meanMs":           total["meanResTime"],
		"throughputPerSec": total["throughputPerSec"],
		"durationSec":      total["durationSec"],
	}
	if pcts, ok := total["percentiles"].(map[string]any); ok {
		for _, key := range []string{"p50", "p90", "p95", "p99"} {
			if value, ok := pcts[key]; ok {
				metrics[key] = value
			}
		}
	}
	return metrics
}

func trimFailures(failures []map[string]any, max int) []map[string]any {
	if len(failures) <= max {
		return failures
	}
	return failures[:max]
}

func trimChecks(checks []map[string]any, max int) []map[string]any {
	out := make([]map[string]any, 0, len(checks))
	for _, check := range checks {
		out = append(out, map[string]any{
			"metric":    check["metric"],
			"actual":    check["actual"],
			"operator":  check["operator"],
			"threshold": check["threshold"],
		})
		if len(out) >= max {
			break
		}
	}
	return out
}

// launcherDiagnostic extracts the tail of JMeter's stdout/stderr when it exits
// non-zero — usually a single reason line (e.g. "Not able to find Java
// executable"). Capped at 400 chars to keep the summary concise.
func launcherDiagnostic(validate map[string]any) string {
	for _, key := range []string{"stderr", "stdout"} {
		text := strings.TrimSpace(optionalStr(validate[key]))
		if text == "" {
			continue
		}
		lines := strings.Split(text, "\n")
		for i := len(lines) - 1; i >= 0; i-- {
			line := strings.TrimSpace(lines[i])
			// Ignore shell trailer lines like "errorlevel=2" /
			// "Press any key to continue" — not the root cause.
			if line == "" || strings.HasPrefix(strings.ToLower(line), "errorlevel=") ||
				strings.HasPrefix(strings.ToLower(line), "press any key") {
				continue
			}
			if len(line) > 400 {
				line = line[:400] + "…"
			}
			return line
		}
	}
	return ""
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

// optionalStr is pyStr without Python's nil → "None" conversion. Tool result
// maps use nil for absent optional paths/errors; treating "None" as a path is
// how an empty jtlPath could slip past validation.
func optionalStr(v any) string {
	if v == nil {
		return ""
	}
	return pyStr(v)
}

func roundSeconds(d time.Duration) float64 {
	return float64(d.Round(time.Millisecond)) / float64(time.Second)
}
