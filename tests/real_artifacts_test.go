package tests

// Port of tests/test_real_artifacts.py — verifies against REAL ARTIFACTS generated
// by JMeter 5.6.3 in tests/fixtures/, rather than hand-written XML.

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/neko-labs-hq/mcp-jmeter/internal/jtl"
	jmserver "github.com/neko-labs-hq/mcp-jmeter/internal/server"
	"github.com/neko-labs-hq/mcp-jmeter/internal/stats"
)

var fixtureDir = filepath.Join("fixtures")

func numEq(v any, want float64) bool {
	switch n := v.(type) {
	case int64:
		return float64(n) == want
	case int:
		return float64(n) == want
	case float64:
		return n == want
	}
	return false
}

func numGt0(v any) bool {
	switch n := v.(type) {
	case int64:
		return n > 0
	case int:
		return n > 0
	case float64:
		return n > 0
	}
	return false
}

func fixtureSamples(t *testing.T) []*jtl.Sample {
	t.Helper()
	path := filepath.Join(fixtureDir, "real_jmeter_563_assertions.jtl")
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("thiếu fixture %s", path)
	}
	samples, err := jtl.LoadSamples(path, jtl.MaxBytesDefault, true)
	if err != nil {
		t.Fatalf("LoadSamples: %v", err)
	}
	return samples
}

func TestRealFixturesExist(t *testing.T) {
	for _, name := range []string{
		"real_jmeter_563_assertions.jtl",
		"real_jmeter_563_plan.jmx",
		"real_jmeter_563_zero_threads.log",
	} {
		if _, err := os.Stat(filepath.Join(fixtureDir, name)); err != nil {
			t.Fatalf("thiếu fixture %s", name)
		}
	}
}

func TestRealJtlParses(t *testing.T) {
	samples := fixtureSamples(t)
	if len(samples) != 16 {
		t.Fatalf("samples = %d, muốn 16", len(samples))
	}
	labels := map[string]bool{}
	for _, s := range samples {
		labels[s.Label] = true
	}
	want := []string{"ShouldFail", "ShouldPass", "ShouldPassNegate", "TX_Flow"}
	if len(labels) != len(want) {
		t.Fatalf("labels = %v", labels)
	}
	for _, w := range want {
		if !labels[w] {
			t.Fatalf("thiếu label %q trong %v", w, labels)
		}
	}
}

func TestHTTP200RecordedAsFailure(t *testing.T) {
	// Core invariant: assertions turn HTTP 200 OK into a FAIL.
	count := 0
	for _, s := range fixtureSamples(t) {
		if s.Label != "ShouldFail" {
			continue
		}
		count++
		if s.ResponseCode != "200" {
			t.Fatalf("server thật trả 200, got %q", s.ResponseCode)
		}
		if s.Success {
			t.Fatal("assertion phải biến nó thành thất bại")
		}
	}
	if count != 4 {
		t.Fatalf("ShouldFail samples = %d, muốn 4", count)
	}
}

func TestFailureMessageFromAssertionChildElements(t *testing.T) {
	// failure_message lives in a child element, not an attribute.
	count := 0
	for _, s := range fixtureSamples(t) {
		if s.Label != "ShouldFail" {
			continue
		}
		count++
		if s.FailureMessage == "" {
			t.Fatal("phải lấy được failureMessage của assertion")
		}
		if !contains(s.FailureMessage, "A_fail_body") {
			t.Fatalf("phải kèm TÊN assertion: %q", s.FailureMessage)
		}
		if !contains(s.FailureMessage, "THIS_STRING_IS_ABSENT") {
			t.Fatalf("phải kèm pattern: %q", s.FailureMessage)
		}
	}
	if count != 4 {
		t.Fatalf("ShouldFail samples = %d, muốn 4", count)
	}
}

func TestNegatedAssertionPasses(t *testing.T) {
	count := 0
	for _, s := range fixtureSamples(t) {
		if s.Label != "ShouldPassNegate" {
			continue
		}
		count++
		if !s.Success {
			t.Fatalf("negate phải pass: %+v", s)
		}
		if s.FailureMessage != "" {
			t.Fatalf("pass không có failureMessage: %q", s.FailureMessage)
		}
	}
	if count != 4 {
		t.Fatalf("ShouldPassNegate samples = %d, muốn 4", count)
	}
}

func TestPassingSamplesHaveNoFailureMessage(t *testing.T) {
	count := 0
	for _, s := range fixtureSamples(t) {
		if s.Label != "ShouldPass" {
			continue
		}
		count++
		if !s.Success {
			t.Fatalf("ShouldPass phải success: %+v", s)
		}
		if s.FailureMessage != "" {
			t.Fatalf("pass không có failureMessage: %q", s.FailureMessage)
		}
	}
	if count != 4 {
		t.Fatalf("ShouldPass samples = %d, muốn 4", count)
	}
}

func TestTransactionControllerSamplePresent(t *testing.T) {
	// Transaction Controller emits its own sample for business-level TPS.
	// This sample has NO response code because it is not an HTTP request.
	count := 0
	for _, s := range fixtureSamples(t) {
		if s.Label != "TX_Flow" {
			continue
		}
		count++
		if s.ResponseCode != "" {
			t.Fatalf("sample TX không có rc, got %q", s.ResponseCode)
		}
		if s.Success {
			t.Fatalf("con fail thì TX fail theo: %+v", s)
		}
	}
	if count != 4 {
		t.Fatalf("TX_Flow samples = %d, muốn 4", count)
	}
}

func TestStatsOnRealJtlMatchRunSummary(t *testing.T) {
	// JMeter summarizes Err: 4/12 HTTP samples; 16 samples including TX:
	// 8 failed (4 ShouldFail + 4 TX_Flow) out of 16 = 50%.
	rs, err := stats.Compute(fixtureSamples(t), []float64{95, 99})
	if err != nil {
		t.Fatalf("Compute: %v", err)
	}
	if rs.Total.SampleCount != 16 {
		t.Fatalf("total = %+v", rs.Total)
	}
	if rs.Total.ErrorCount != 8 {
		t.Fatalf("errorCount = %d, muốn 8", rs.Total.ErrorCount)
	}
	if rs.Total.ErrorPct < 49.9 || rs.Total.ErrorPct > 50.1 {
		t.Fatalf("errorPct = %v, muốn ~50", rs.Total.ErrorPct)
	}
	by := map[string]*stats.LabelStats{}
	for _, s := range rs.ByLabel {
		by[s.Label] = s
	}
	if by["ShouldFail"].ErrorPct < 99.9 || by["ShouldPass"].ErrorPct > 0.1 {
		t.Fatalf("byLabel = %+v", by)
	}
}

func TestRealJmxLintsCleanOnStructure(t *testing.T) {
	// JMeter opened and executed this JMX file → structural linting must report
	// no errors.
	abs, err := filepath.Abs(fixtureDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("JMETER_MCP_WORKDIR", abs)
	out := jmserver.AnalyzeTestPlan(map[string]any{"jmx_file": "real_jmeter_563_plan.jmx"})
	if ok, _ := out["ok"].(bool); !ok {
		t.Fatalf("out = %v", out)
	}
	summary, _ := out["summary"].(map[string]any)
	if summary == nil {
		t.Fatalf("summary = %v", out["summary"])
	}
	if !numEq(summary["threadGroupCount"], 1) ||
		!numEq(summary["httpSamplerCount"], 3) {
		t.Fatalf("summary = %v", summary)
	}
	if !numGt0(summary["assertionCount"]) {
		t.Fatalf("assertionCount = %v", summary["assertionCount"])
	}
	if !numEq(summary["listenerCount"], 0) {
		t.Fatalf("listenerCount = %v, muốn 0", summary["listenerCount"])
	}
	if !numEq(out["errorCount"], 0) {
		t.Fatalf("errorCount = %v, problems = %v", out["errorCount"], out["problems"])
	}
}

func TestZeroThreadsLogIsDetected(t *testing.T) {
	// "Starting 0 threads" is a silent failure: JMeter exits 0 with an empty JTL.
	abs, err := filepath.Abs(fixtureDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("JMETER_MCP_WORKDIR", abs)
	out := jmserver.AnalyzeJmeterLog(map[string]any{"log_file": "real_jmeter_563_zero_threads.log"})
	if ok, _ := out["ok"].(bool); !ok {
		t.Fatalf("out = %v", out)
	}
	if out["usableResults"] != false {
		t.Fatalf("usableResults = %v, muốn false", out["usableResults"])
	}
	lines, _ := out["zeroThreadLines"].([]string)
	if len(lines) == 0 {
		t.Fatalf("zeroThreadLines = %v", out["zeroThreadLines"])
	}
	if !contains(lines[0], "Starting 0 threads") {
		t.Fatalf("zeroThreadLines[0] = %v", lines[0])
	}
	notes, _ := out["notes"].([]string)
	found := false
	for _, n := range notes {
		if contains(n, "0 thread") {
			found = true
		}
	}
	if !found {
		t.Fatalf("notes = %v", out["notes"])
	}
}
