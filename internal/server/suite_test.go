package server

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeSuitePlan(t *testing.T, workdir, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(workdir, "plan.jmx"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestRunTestSuiteStopsAtValidateWhenRunDisabled(t *testing.T) {
	workdir := t.TempDir()
	t.Setenv("JMETER_MCP_WORKDIR", workdir)
	t.Setenv("JMETER_MCP_ALLOW_RUN", "0")
	writeSuitePlan(t, workdir, `<jmeterTestPlan version="1.2"><hashTree/></jmeterTestPlan>`)

	out := RunTestSuite(map[string]any{
		"jmx_file":   "plan.jmx",
		"max_p95_ms": 200,
	})
	if out["ok"] == true || out["stage"] != "validate" {
		t.Fatalf("suite did not stop at validate: %+v", out)
	}
	if errText, _ := out["error"].(string); !strings.Contains(errText, "ALLOW_RUN") {
		t.Fatalf("error=%q", errText)
	}
}

func TestRunTestSuiteStopsAtValidateWhenHostBlocked(t *testing.T) {
	workdir := t.TempDir()
	t.Setenv("JMETER_MCP_WORKDIR", workdir)
	t.Setenv("JMETER_MCP_ALLOW_RUN", "1")
	t.Setenv("JMETER_MCP_ALLOWED_HOSTS", "allowed.example")
	writeSuitePlan(t, workdir, `<jmeterTestPlan version="1.2"><hashTree>`+
		`<HTTPSamplerProxy testclass="HTTPSamplerProxy">`+
		`<stringProp name="HTTPSampler.domain">evil.example</stringProp>`+
		`</HTTPSamplerProxy></hashTree></jmeterTestPlan>`)

	out := RunTestSuite(map[string]any{
		"jmx_file":   "plan.jmx",
		"max_p95_ms": 200,
	})
	if out["ok"] == true || out["stage"] != "validate" {
		t.Fatalf("suite did not stop at validate: %+v", out)
	}
	if errText, _ := out["error"].(string); !strings.Contains(errText, "ALLOWED_HOSTS") &&
		!strings.Contains(errText, "không nằm") {
		t.Fatalf("error=%q", errText)
	}
}

func TestRunTestSuiteRequiresJmxFile(t *testing.T) {
	workdir := t.TempDir()
	t.Setenv("JMETER_MCP_WORKDIR", workdir)
	out := RunTestSuite(map[string]any{})
	if out["ok"] == true || out["stage"] != "validate" {
		t.Fatalf("suite accepted missing jmx_file: %+v", out)
	}
}

func suiteStatMissing(string) (os.FileInfo, error) { return nil, os.ErrNotExist }

func suiteValidateOK(map[string]any) map[string]any {
	return map[string]any{"ok": true, "sampleCount": 2}
}

func suiteRunOK(map[string]any) map[string]any {
	return map[string]any{
		"ok": true, "returncode": 0, "timedOut": false, "durationSec": 1.0,
		"jtlPath": "results.jtl", "logPath": "results.log", "stdout": "big output",
		"reportDir": "report-dir",
	}
}

func suiteAnalyzeOK() map[string]any {
	return map[string]any{
		"ok": true,
		"total": map[string]any{
			"sampleCount":      100,
			"errorPct":         0.0,
			"meanResTime":      6.5,
			"throughputPerSec": 100.0,
			"durationSec":      1.0,
			"percentiles":      map[string]any{"p90": 7.0, "p95": 7.0, "p99": 10.0},
		},
		"stdout": "large analyzer detail",
	}
}

func suiteSloOK() map[string]any {
	return map[string]any{"ok": true, "passed": true, "failedChecks": []map[string]any{}}
}

func TestRunTestSuiteSLOFailIsNotExecutionFailure(t *testing.T) {
	deps := suiteDeps{
		validate: func(context.Context, map[string]any) map[string]any { return suiteValidateOK(nil) },
		run:      func(context.Context, map[string]any) map[string]any { return suiteRunOK(nil) },
		analyze:  func(map[string]any) map[string]any { return suiteAnalyzeOK() },
		checkSlo: func(map[string]any) map[string]any {
			return map[string]any{
				"ok":     true,
				"passed": false,
				"failedChecks": []map[string]any{{
					"metric": "p95", "actual": 250.0, "operator": "<=", "threshold": 200.0,
				}},
			}
		},
		stat: suiteStatMissing,
	}
	out := runTestSuite(context.Background(), map[string]any{
		"jmx_file": "plan.jmx", "max_p95_ms": 200,
	}, deps)
	if out["ok"] != true {
		t.Fatalf("ok must mean the chain executed, got %+v", out)
	}
	if out["verdict"] != "FAIL" {
		t.Fatalf("verdict=%v, want FAIL", out["verdict"])
	}
	slo, _ := out["slo"].(map[string]any)
	if slo["passed"] != false {
		t.Fatalf("slo.passed=%v, want false", slo["passed"])
	}
	if failed, _ := slo["failed"].([]map[string]any); len(failed) != 1 {
		t.Fatalf("failed checks=%+v", slo["failed"])
	}
}

func TestRunTestSuiteWithoutThresholdsIsNO_SLO(t *testing.T) {
	checkSloCalled := false
	deps := suiteDeps{
		validate: func(context.Context, map[string]any) map[string]any { return suiteValidateOK(nil) },
		run:      func(context.Context, map[string]any) map[string]any { return suiteRunOK(nil) },
		analyze:  func(map[string]any) map[string]any { return suiteAnalyzeOK() },
		checkSlo: func(map[string]any) map[string]any {
			checkSloCalled = true
			return suiteSloOK()
		},
		stat: suiteStatMissing,
	}
	out := runTestSuite(context.Background(), map[string]any{"jmx_file": "plan.jmx"}, deps)
	if checkSloCalled {
		t.Fatal("check_slo must not run without thresholds")
	}
	if out["ok"] != true || out["verdict"] != "NO_SLO" {
		t.Fatalf("out=%+v, want ok=true verdict=NO_SLO", out)
	}
	slo, _ := out["slo"].(map[string]any)
	if slo["passed"] != nil {
		t.Fatalf("slo.passed=%v, want nil", slo["passed"])
	}
}

func TestRunTestSuiteStopsAtFailedStage(t *testing.T) {
	type stageCase struct {
		name     string
		args     map[string]any
		validate map[string]any
		run      map[string]any
		analyze  map[string]any
		slo      map[string]any
		want     string
		wantErr  string
	}
	cases := []stageCase{
		{
			name: "validate", args: map[string]any{"jmx_file": "plan.jmx", "max_p95_ms": 200},
			validate: map[string]any{"ok": false, "error": "validate boom"},
			want:     "validate", wantErr: "validate boom",
		},
		{
			name: "run timed out", args: map[string]any{"jmx_file": "plan.jmx", "max_p95_ms": 200},
			validate: suiteValidateOK(nil),
			run:      map[string]any{"ok": false, "timedOut": true, "error": "run timed out"},
			want:     "run", wantErr: "run timed out",
		},
		{
			name: "run missing jtl", args: map[string]any{"jmx_file": "plan.jmx", "max_p95_ms": 200},
			validate: suiteValidateOK(nil),
			run:      map[string]any{"ok": true, "returncode": 0, "timedOut": false},
			want:     "run", wantErr: "no jtlPath",
		},
		{
			name: "analyze", args: map[string]any{"jmx_file": "plan.jmx", "max_p95_ms": 200},
			validate: suiteValidateOK(nil),
			run:      suiteRunOK(nil),
			analyze:  map[string]any{"ok": false, "error": "analyze boom"},
			want:     "analyze", wantErr: "analyze boom",
		},
		{
			name: "slo", args: map[string]any{"jmx_file": "plan.jmx", "max_p95_ms": 200},
			validate: suiteValidateOK(nil),
			run:      suiteRunOK(nil),
			analyze:  suiteAnalyzeOK(),
			slo:      map[string]any{"ok": false, "error": "slo boom"},
			want:     "slo", wantErr: "slo boom",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			laterCalled := false
			deps := suiteDeps{
				validate: func(context.Context, map[string]any) map[string]any { return tc.validate },
				run: func(context.Context, map[string]any) map[string]any {
					if tc.run == nil {
						laterCalled = true
						return suiteRunOK(nil)
					}
					return tc.run
				},
				analyze: func(map[string]any) map[string]any {
					if tc.analyze == nil {
						laterCalled = true
						return suiteAnalyzeOK()
					}
					return tc.analyze
				},
				checkSlo: func(map[string]any) map[string]any {
					if tc.slo == nil {
						laterCalled = true
						return suiteSloOK()
					}
					return tc.slo
				},
				stat: suiteStatMissing,
			}
			out := runTestSuite(context.Background(), tc.args, deps)
			if out["ok"] == true {
				t.Fatalf("failed stage must leave ok=false: %+v", out)
			}
			if out["stage"] != tc.want {
				t.Fatalf("stage=%v, want %s", out["stage"], tc.want)
			}
			errText, _ := out["error"].(string)
			if !strings.Contains(errText, tc.wantErr) {
				t.Fatalf("error=%q, want contains %q", errText, tc.wantErr)
			}
			if laterCalled {
				t.Fatalf("stage after %s ran after failure", tc.want)
			}
			if tc.name == "run timed out" {
				run, _ := out["run"].(map[string]any)
				if run["timedOut"] != true {
					t.Fatalf("timedOut not preserved: %+v", run)
				}
			}
		})
	}
}

func TestRunTestSuiteCancellationStopsChainAtRun(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	analyzeCalled := false
	deps := suiteDeps{
		validate: func(context.Context, map[string]any) map[string]any { return suiteValidateOK(nil) },
		run: func(context.Context, map[string]any) map[string]any {
			return map[string]any{"ok": false, "timedOut": true, "error": "context canceled"}
		},
		analyze: func(map[string]any) map[string]any {
			analyzeCalled = true
			return suiteAnalyzeOK()
		},
		checkSlo: func(map[string]any) map[string]any { return suiteSloOK() },
		stat:     suiteStatMissing,
	}
	out := runTestSuite(ctx, map[string]any{"jmx_file": "plan.jmx", "max_p95_ms": 200}, deps)
	if out["ok"] == true || out["stage"] != "run" {
		t.Fatalf("cancellation did not stop at run: %+v", out)
	}
	if analyzeCalled {
		t.Fatal("analyze ran after cancellation")
	}
	run, _ := out["run"].(map[string]any)
	if run["timedOut"] != true {
		t.Fatalf("timedOut=%v", run["timedOut"])
	}
}

func TestRunTestSuiteSummaryAndArtifacts(t *testing.T) {
	deps := suiteDeps{
		validate: func(context.Context, map[string]any) map[string]any { return suiteValidateOK(nil) },
		run:      func(context.Context, map[string]any) map[string]any { return suiteRunOK(nil) },
		analyze:  func(map[string]any) map[string]any { return suiteAnalyzeOK() },
		checkSlo: func(map[string]any) map[string]any { return suiteSloOK() },
		stat:     suiteStatMissing,
	}
	out := runTestSuite(context.Background(), map[string]any{
		"jmx_file": "plan.jmx", "max_p95_ms": 200,
	}, deps)
	summary, _ := out["summary"].(string)
	for _, want := range []string{"PASS", "100 samples", "error 0%", "p95 7 ms", "p99 10 ms", "throughput 100 req/s", "SLO: PASS"} {
		if !strings.Contains(summary, want) {
			t.Fatalf("summary=%q, want contains %q", summary, want)
		}
	}
	artifacts, _ := out["artifacts"].(map[string]any)
	for key, want := range map[string]string{
		"jtl":         "results.jtl",
		"jmeter_log":  "results.log",
		"html_report": "report-dir",
	} {
		if artifacts[key] != want {
			t.Fatalf("artifacts[%s]=%v, want %q", key, artifacts[key], want)
		}
	}
}

func TestRunTestSuiteSummaryOnError(t *testing.T) {
	deps := suiteDeps{
		validate: func(context.Context, map[string]any) map[string]any {
			return map[string]any{"ok": false, "error": "validate boom"}
		},
		run:      func(context.Context, map[string]any) map[string]any { return suiteRunOK(nil) },
		analyze:  func(map[string]any) map[string]any { return suiteAnalyzeOK() },
		checkSlo: func(map[string]any) map[string]any { return suiteSloOK() },
		stat:     suiteStatMissing,
	}
	out := runTestSuite(context.Background(), map[string]any{"jmx_file": "plan.jmx"}, deps)
	summary, _ := out["summary"].(string)
	if !strings.Contains(summary, "ERROR at validate") || !strings.Contains(summary, "validate boom") {
		t.Fatalf("summary=%q", summary)
	}
	if _, has := out["artifacts"]; has {
		t.Fatalf("artifacts leaked on validate failure: %+v", out["artifacts"])
	}
}

func TestRunTestSuiteCompactByDefaultDetailOnRequest(t *testing.T) {
	deps := suiteDeps{
		validate: func(context.Context, map[string]any) map[string]any { return suiteValidateOK(nil) },
		run:      func(context.Context, map[string]any) map[string]any { return suiteRunOK(nil) },
		analyze:  func(map[string]any) map[string]any { return suiteAnalyzeOK() },
		checkSlo: func(map[string]any) map[string]any { return suiteSloOK() },
		stat:     suiteStatMissing,
	}
	compact := runTestSuite(context.Background(), map[string]any{
		"jmx_file": "plan.jmx", "max_p95_ms": 200,
	}, deps)
	run, _ := compact["run"].(map[string]any)
	if _, has := run["details"]; has {
		t.Fatalf("compact run leaked details: %+v", run)
	}
	if _, has := compact["analyzeDetails"]; has {
		t.Fatal("compact output leaked analyze details")
	}
	if compact["verdict"] != "PASS" {
		t.Fatalf("verdict=%v", compact["verdict"])
	}
	slo, _ := compact["slo"].(map[string]any)
	if slo["passed"] != true {
		t.Fatalf("slo.passed=%v", slo["passed"])
	}

	detailed := runTestSuite(context.Background(), map[string]any{
		"jmx_file": "plan.jmx", "max_p95_ms": 200, "detail": true,
	}, deps)
	run, _ = detailed["run"].(map[string]any)
	if _, has := run["details"]; !has {
		t.Fatal("detail=true did not include run details")
	}
	if _, has := detailed["analyzeDetails"]; !has {
		t.Fatal("detail=true did not include analyze details")
	}
}

func suiteDepsWithWorkload(wl map[string]any) suiteDeps {
	return suiteDeps{
		validate: func(context.Context, map[string]any) map[string]any {
			return suiteValidateOK(nil)
		},
		run:      func(context.Context, map[string]any) map[string]any { return suiteRunOK(nil) },
		analyze:  func(map[string]any) map[string]any { return suiteAnalyzeOK() },
		workload: func(string, string) map[string]any { return wl },
		checkSlo: func(map[string]any) map[string]any { return suiteSloOK() },
		stat:     suiteStatMissing,
	}
}

func TestRunTestSuiteWorkloadNotMetDowngradesToInconclusive(t *testing.T) {
	deps := suiteDepsWithWorkload(map[string]any{
		"status": "NOT_MET", "kind": "open", "passed": false,
		"achievedRps": 42.0, "peakRps": 100.0,
	})
	out := runTestSuite(context.Background(), map[string]any{
		"jmx_file": "plan.jmx", "max_p95_ms": 200,
	}, deps)
	if out["ok"] != true {
		t.Fatalf("ok must mean the chain executed: %+v", out)
	}
	if out["verdict"] != "INCONCLUSIVE" {
		t.Fatalf("verdict=%v, want INCONCLUSIVE (SLO pass + load not met)",
			out["verdict"])
	}
	summary, _ := out["summary"].(string)
	for _, want := range []string{"INCONCLUSIVE", "SLO: PASS", "Workload: NOT_MET"} {
		if !strings.Contains(summary, want) {
			t.Fatalf("summary=%q, want contains %q", summary, want)
		}
	}
}

func TestRunTestSuiteWorkloadMetKeepsPass(t *testing.T) {
	deps := suiteDepsWithWorkload(map[string]any{
		"status": "MET", "kind": "open", "passed": true,
	})
	out := runTestSuite(context.Background(), map[string]any{
		"jmx_file": "plan.jmx", "max_p95_ms": 200,
	}, deps)
	if out["verdict"] != "PASS" {
		t.Fatalf("verdict=%v, want PASS", out["verdict"])
	}
	summary, _ := out["summary"].(string)
	if !strings.Contains(summary, "Workload: MET") {
		t.Fatalf("summary=%q", summary)
	}
}

func TestRunTestSuiteWorkloadNotEvaluatedKeepsVerdict(t *testing.T) {
	deps := suiteDepsWithWorkload(map[string]any{
		"status": "NOT_EVALUATED", "kind": "none",
		"reason": "no measurable arrival profile",
	})
	out := runTestSuite(context.Background(), map[string]any{
		"jmx_file": "plan.jmx", "max_p95_ms": 200,
	}, deps)
	if out["verdict"] != "PASS" {
		t.Fatalf("verdict=%v, want PASS (NOT_EVALUATED must not downgrade)",
			out["verdict"])
	}
}

func TestRunTestSuiteWorkloadErrorIsInconclusive(t *testing.T) {
	deps := suiteDepsWithWorkload(map[string]any{
		"status": "ERROR", "kind": "unknown", "error": "jtl unreadable",
	})
	out := runTestSuite(context.Background(), map[string]any{
		"jmx_file": "plan.jmx", "max_p95_ms": 200,
	}, deps)
	if out["verdict"] != "INCONCLUSIVE" {
		t.Fatalf("verdict=%v, want INCONCLUSIVE", out["verdict"])
	}
}

func TestRunTestSuiteWorkloadNotMetWithoutSloIsInconclusive(t *testing.T) {
	deps := suiteDepsWithWorkload(map[string]any{
		"status": "NOT_MET", "kind": "open", "passed": false,
	})
	out := runTestSuite(context.Background(), map[string]any{
		"jmx_file": "plan.jmx",
	}, deps)
	if out["verdict"] != "INCONCLUSIVE" {
		t.Fatalf("verdict=%v, want INCONCLUSIVE (NO_SLO + load not met)",
			out["verdict"])
	}
}

func TestWorkloadSummaryTextComparesAverages(t *testing.T) {
	// Ramp profile: achieved avg vs requested avg — peak is for reference
	// only. int64 peakRps (jsonNumber) must format cleanly.
	wl := map[string]any{
		"status": "NOT_MET", "kind": "tst",
		"achievedRps":      42.0,
		"requestedCount":   int64(1200),
		"totalDurationSec": 30.0, // requested avg = 40
		"peakRps":          int64(100),
	}
	text := workloadSummaryText(wl)
	for _, want := range []string{"NOT_MET", "avg 42", "requested 40 sample starts/s", "peak 100"} {
		if !strings.Contains(text, want) {
			t.Fatalf("workloadSummaryText=%q, want contains %q", text, want)
		}
	}
	if strings.Contains(text, "vs target peak") {
		t.Fatalf("summary must not compare avg against peak: %q", text)
	}
}

func TestWorkloadSummaryTextTstMetIdentifiesSampleStarts(t *testing.T) {
	summary := workloadSummaryText(map[string]any{"status": "MET", "kind": "tst"})
	if summary != "MET (sample starts)" {
		t.Fatalf("summary = %q, want sample-start attainment", summary)
	}
}

func TestWorkloadSummaryTextOpenUsesJourneyStarts(t *testing.T) {
	wl := map[string]any{
		"status": "NOT_MET", "kind": "open",
		"achievedRps":      8.0,
		"requestedCount":   100.0,
		"totalDurationSec": 10.0, // requested avg = 10
		"peakRps":          20.0,
	}
	text := workloadSummaryText(wl)
	if !strings.Contains(text, "journey starts/s") {
		t.Fatalf("open model phải ghi journey starts/s: %q", text)
	}
}

func TestRunTestSuiteValidateErrorSurfacesLauncherCause(t *testing.T) {
	deps := suiteDeps{
		validate: func(context.Context, map[string]any) map[string]any {
			return map[string]any{
				"ok": false, "sampleCount": 0, "returncode": 2,
				"stdout": "Not able to find Java executable or version. " +
					"Please check your Java installation." +
					"\r\nerrorlevel=2\r\nPress any key to continue . . . ",
				"jtlNote": "Validation không sinh sample nào; plan có thể bị skip.",
			}
		},
		run:      func(context.Context, map[string]any) map[string]any { return suiteRunOK(nil) },
		analyze:  func(map[string]any) map[string]any { return suiteAnalyzeOK() },
		checkSlo: func(map[string]any) map[string]any { return suiteSloOK() },
		stat:     suiteStatMissing,
	}
	out := runTestSuite(context.Background(), map[string]any{
		"jmx_file": "plan.jmx",
	}, deps)
	if out["verdict"] != "ERROR" {
		t.Fatalf("verdict=%v", out["verdict"])
	}
	errMsg, _ := out["error"].(string)
	if !strings.Contains(errMsg, "Not able to find Java") {
		t.Fatalf("error=%q — phải surface nguyên nhân launcher, không phải jtlNote", errMsg)
	}
	v, _ := out["validate"].(map[string]any)
	if v["returncode"] != 2 {
		t.Fatalf("validate.returncode=%v", v["returncode"])
	}
}

func TestRunTestSuiteValidateErrorKeepsJtlNoteOnCleanExit(t *testing.T) {
	deps := suiteDeps{
		validate: func(context.Context, map[string]any) map[string]any {
			return map[string]any{
				"ok": false, "sampleCount": 0, "returncode": 0,
				"jtlNote": "Validation không sinh sample nào; plan có thể bị skip.",
			}
		},
		run:      func(context.Context, map[string]any) map[string]any { return suiteRunOK(nil) },
		analyze:  func(map[string]any) map[string]any { return suiteAnalyzeOK() },
		checkSlo: func(map[string]any) map[string]any { return suiteSloOK() },
		stat:     suiteStatMissing,
	}
	out := runTestSuite(context.Background(), map[string]any{
		"jmx_file": "plan.jmx",
	}, deps)
	errMsg, _ := out["error"].(string)
	if !strings.Contains(errMsg, "không sinh sample") {
		t.Fatalf("error=%q — returncode 0 phải giữ jtlNote", errMsg)
	}
}
