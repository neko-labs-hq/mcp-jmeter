package server

// Port of tests/test_load_model_server.py — create_test_plan with open model /
// stages and planners.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/neko-labs-hq/mcp-jmeter/internal/jmx"
	"github.com/neko-labs-hq/mcp-jmeter/internal/xmlutil"
)

func reqA() []any {
	return []any{map[string]any{"name": "A", "path": "/api"}}
}

func derivedOf(out map[string]any) map[string]any {
	if d, ok := out["derived"].(map[string]any); ok {
		return d
	}
	return map[string]any{}
}

func TestCreatePlanAcceptsTypedOpenModelProfile(t *testing.T) {
	wd := t.TempDir()
	t.Setenv("JMETER_MCP_WORKDIR", wd)
	out := CreateTestPlan(map[string]any{
		"file_name": "typed-open.jmx", "host": "example.test",
		"requests": reqA(),
		"open_model_profile": []any{
			map[string]any{"start_rps": 0, "end_rps": 2, "duration_sec": 3},
			map[string]any{"start_rps": 2, "end_rps": 0, "duration_sec": 3,
				"distribution": "even"},
		},
	})
	if ok, _ := out["ok"].(bool); !ok {
		t.Fatalf("out = %v", out)
	}
	d := derivedOf(out)
	if d["model"] != "open (arrival rate)" {
		t.Fatalf("model = %v", d["model"])
	}
	if !numEq(d["durationSec"], 6) || !numEq(d["peakRps"], 2) ||
		!numEq(d["phaseCount"], 2) {
		t.Fatalf("derived = %v", d)
	}
	want := "rate(0/sec) random_arrivals(3 sec) rate(2/sec) " +
		"even_arrivals(3 sec) rate(0/sec)"
	if d["schedule"] != want {
		t.Fatalf("schedule = %v", d["schedule"])
	}
	data, err := os.ReadFile(filepath.Join(wd, "typed-open.jmx"))
	if err != nil {
		t.Fatal(err)
	}
	root, err := xmlutil.Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	el := root.Find(".//OpenModelThreadGroup/stringProp[@name='OpenModelThreadGroup.schedule']")
	if el == nil || el.TextOf() != want {
		t.Fatalf("schedule prop = %v", el)
	}
}

func TestTypedAndRawOpenInputsAreMutuallyExclusive(t *testing.T) {
	wd := t.TempDir()
	t.Setenv("JMETER_MCP_WORKDIR", wd)
	out := CreateTestPlan(map[string]any{
		"file_name": "conflict.jmx", "host": "example.test",
		"requests":            reqA(),
		"open_model_schedule": "rate(1/sec) even_arrivals(1 sec)",
		"open_model_profile": []any{
			map[string]any{"start_rps": 0, "end_rps": 1, "duration_sec": 1},
		},
	})
	if ok, _ := out["ok"].(bool); ok {
		t.Fatalf("phải lỗi: %v", out)
	}
	if !strings.Contains(errText(out), "loại trừ nhau") {
		t.Fatalf("error = %v", out["error"])
	}
}

func TestOpenModelAndClosedStagesAreMutuallyExclusive(t *testing.T) {
	wd := t.TempDir()
	t.Setenv("JMETER_MCP_WORKDIR", wd)
	out := CreateTestPlan(map[string]any{
		"file_name": "conflict.jmx", "host": "example.test",
		"requests":            reqA(),
		"open_model_schedule": "rate(1/sec) even_arrivals(1 sec)",
		"stages": []any{
			map[string]any{"num_threads": 1, "duration_sec": 1},
		},
	})
	if ok, _ := out["ok"].(bool); ok {
		t.Fatalf("phải lỗi: %v", out)
	}
	e := errText(out)
	if !strings.Contains(e, "stages") || !strings.Contains(e, "loại trừ nhau") {
		t.Fatalf("error = %v", out["error"])
	}
}

func TestOpenModelRejectsClosedModelOverrides(t *testing.T) {
	wd := t.TempDir()
	t.Setenv("JMETER_MCP_WORKDIR", wd)
	out := CreateTestPlan(map[string]any{
		"file_name": "conflict.jmx", "host": "example.test",
		"requests":            reqA(),
		"open_model_schedule": "rate(1/sec) even_arrivals(1 sec)",
		"num_threads":         20, "duration_sec": 10,
	})
	if ok, _ := out["ok"].(bool); ok {
		t.Fatalf("phải lỗi: %v", out)
	}
	e := errText(out)
	for _, want := range []string{"closed model", "num_threads", "duration_sec"} {
		if !strings.Contains(e, want) {
			t.Fatalf("error = %v, thiếu %q", out["error"], want)
		}
	}
}

func TestCreatePlanRejectsMalformedRawOpenSchedule(t *testing.T) {
	wd := t.TempDir()
	t.Setenv("JMETER_MCP_WORKDIR", wd)
	out := CreateTestPlan(map[string]any{
		"file_name": "bad-open.jmx", "host": "example.test",
		"requests":            reqA(),
		"open_model_schedule": "rate(1/sec); __groovy('unsafe')",
	})
	if ok, _ := out["ok"].(bool); ok {
		t.Fatalf("phải lỗi: %v", out)
	}
	if !strings.Contains(errText(out), "token không hợp lệ") {
		t.Fatalf("error = %v", out["error"])
	}
}

func TestPlanOpenModelCurveReturnsCreateReadyProfile(t *testing.T) {
	out := PlanOpenModelCurve(map[string]any{
		"phases": []any{
			map[string]any{"start_rps": 0, "end_rps": 4, "duration_sec": 10},
			map[string]any{"start_rps": 4, "end_rps": 4, "duration_sec": 20,
				"distribution": "even"},
		},
	})
	if ok, _ := out["ok"].(bool); !ok {
		t.Fatalf("out = %v", out)
	}
	if !numEq(out["durationSec"], 30) || !numEq(out["peakRps"], 4) ||
		!numEq(out["phaseCount"], 2) {
		t.Fatalf("summary = %v %v %v", out["durationSec"], out["peakRps"], out["phaseCount"])
	}
	profile, _ := out["profile"].([]map[string]any)
	if len(profile) != 2 {
		t.Fatalf("profile = %v", profile)
	}
	p0 := profile[0]
	if p0["start_rps"] != 0.0 || p0["end_rps"] != 4.0 ||
		p0["duration_sec"] != int64(10) || p0["distribution"] != "random" {
		t.Fatalf("profile[0] = %v", p0)
	}
	if !strings.Contains(out["schedule"].(string), "rate(4/sec)") {
		t.Fatalf("schedule = %v", out["schedule"])
	}
}

func TestNonOverlappingClosedGroupsDoNotInflatePeakThreads(t *testing.T) {
	wd := t.TempDir()
	t.Setenv("JMETER_MCP_WORKDIR", wd)
	out := CreateTestPlan(map[string]any{
		"file_name": "non-overlap.jmx", "host": "example.test",
		"requests": reqA(),
		"stages": []any{
			map[string]any{"name": "A", "num_threads": 2, "ramp_time_sec": 1,
				"duration_sec": 5, "startup_delay_sec": 0},
			map[string]any{"name": "B", "num_threads": 3, "ramp_time_sec": 1,
				"duration_sec": 5, "startup_delay_sec": 5},
		},
	})
	if ok, _ := out["ok"].(bool); !ok {
		t.Fatalf("out = %v", out)
	}
	if !numEq(derivedOf(out)["peakThreads"], 3) {
		t.Fatalf("peakThreads = %v", derivedOf(out)["peakThreads"])
	}
}

func TestOverlappingClosedGroupsReportTemporalPeak(t *testing.T) {
	wd := t.TempDir()
	t.Setenv("JMETER_MCP_WORKDIR", wd)
	out := CreateTestPlan(map[string]any{
		"file_name": "overlap.jmx", "host": "example.test",
		"requests": reqA(),
		"stages": []any{
			map[string]any{"num_threads": 2, "duration_sec": 10,
				"startup_delay_sec": 0},
			map[string]any{"num_threads": 3, "duration_sec": 5,
				"startup_delay_sec": 5},
		},
	})
	if ok, _ := out["ok"].(bool); !ok {
		t.Fatalf("out = %v", out)
	}
	if !numEq(derivedOf(out)["peakThreads"], 5) {
		t.Fatalf("peakThreads = %v", derivedOf(out)["peakThreads"])
	}
}

func TestStagedPlanDefaultsToLiteralValuesAndRejectsSharedParameters(t *testing.T) {
	wd := t.TempDir()
	t.Setenv("JMETER_MCP_WORKDIR", wd)
	stages := []any{
		map[string]any{"num_threads": 2, "duration_sec": 5},
		map[string]any{"num_threads": 3, "duration_sec": 5, "startup_delay_sec": 1},
	}
	out := CreateTestPlan(map[string]any{
		"file_name": "literal.jmx", "host": "example.test",
		"requests": reqA(), "stages": stages,
	})
	if ok, _ := out["ok"].(bool); !ok {
		t.Fatalf("out = %v", out)
	}
	xmlBytes, err := os.ReadFile(filepath.Join(wd, "literal.jmx"))
	if err != nil {
		t.Fatal(err)
	}
	xml := string(xmlBytes)
	if strings.Contains(xml, "${__P(threads,") || strings.Contains(xml, "${__P(duration,") {
		t.Fatal("staged plan không được parameterize mặc định")
	}
	conflict := CreateTestPlan(map[string]any{
		"file_name": "parameterized.jmx", "host": "example.test",
		"requests": reqA(), "stages": stages, "parameterize": true,
	})
	if ok, _ := conflict["ok"].(bool); ok {
		t.Fatalf("phải lỗi: %v", conflict)
	}
	if !strings.Contains(errText(conflict), "đúng một closed Thread Group") {
		t.Fatalf("error = %v", conflict["error"])
	}
}

func TestClosedCurveKeepsEarlierGroupsAliveUntilPeak(t *testing.T) {
	out := PlanClosedModelCurve(map[string]any{
		"peak_threads": 10, "duration_sec": 300, "steps": 4,
		"hold_time_sec": 60,
	})
	if ok, _ := out["ok"].(bool); !ok {
		t.Fatalf("out = %v", out)
	}
	stages, _ := out["stages"].([]map[string]any)
	want := []float64{480, 420, 360, 300}
	if len(stages) != len(want) {
		t.Fatalf("stages = %v", stages)
	}
	for i, s := range stages {
		if !numEq(s["duration_sec"], want[i]) {
			t.Fatalf("stage %d duration_sec = %v, muốn %v", i, s["duration_sec"], want[i])
		}
	}
}

func TestLowLevelBuilderRejectsMultipleRateControllers(t *testing.T) {
	tg := &jmx.ThreadGroupSpec{
		Name: "TG", NumThreads: 1, RampTimeSec: 1, Loops: 1, OnSampleError: "continue",
	}
	_, err := jmx.BuildTestPlan(&jmx.BuildTestPlanOptions{
		PlanName: "conflicting rates", Host: "example.test", Protocol: "https",
		ThreadGroups: []*jmx.ThreadGroupSpec{tg},
		Requests:     []*jmx.HttpRequest{{Name: "A", Path: "/"}},
		Timers: []*jmx.TimerSpec{
			{Kind: "throughput", ThroughputPerMin: 60},
			{Kind: "precise", ThroughputPerSec: 1},
		},
	})
	if err == nil || !strings.Contains(err.Error(), "nhiều timer") {
		t.Fatalf("err = %v, muốn chứa 'nhiều timer'", err)
	}

	_, err = jmx.BuildTestPlan(&jmx.BuildTestPlanOptions{
		PlanName: "open with timer", Host: "example.test", Protocol: "https",
		Requests: []*jmx.HttpRequest{{Name: "A", Path: "/"}},
		OpenModelGroups: []*jmx.OpenModelThreadGroupSpec{
			{Schedule: "rate(1/sec) even_arrivals(1 sec)", OnSampleError: "continue"},
		},
		Timers: []*jmx.TimerSpec{{Kind: "throughput", ThroughputPerMin: 60}},
	})
	if err == nil || !strings.Contains(err.Error(), "Open Model Thread Group") {
		t.Fatalf("err = %v, muốn chứa 'Open Model Thread Group'", err)
	}
}

func TestPlannersRejectNonPositiveDuration(t *testing.T) {
	out := PlanLoadProfile(map[string]any{
		"target_rps": 1.0, "avg_response_time_ms": 100.0, "duration_sec": 0,
	})
	if ok, _ := out["ok"].(bool); ok {
		t.Fatalf("phải lỗi: %v", out)
	}
	if !strings.Contains(errText(out), "duration_sec") {
		t.Fatalf("error = %v", out["error"])
	}
}

func TestStagesRejectNonIntegerValuesWithoutTruncating(t *testing.T) {
	cases := []struct {
		stage map[string]any
		want  string
	}{
		{map[string]any{"num_threads": 2.9, "duration_sec": 5}, "stages[0].num_threads"},
		{map[string]any{"num_threads": true, "duration_sec": 5}, "stages[0].num_threads"},
		{map[string]any{"num_threads": 2, "ramp_time_sec": 1.5, "duration_sec": 5},
			"stages[0].ramp_time_sec"},
		{map[string]any{"num_threads": 2, "duration_sec": 5, "startup_delay_sec": 1.5},
			"stages[0].startup_delay_sec"},
		{map[string]any{"num_threads": 2, "loops": 1.5}, "stages[0].loops"},
	}
	for i, tc := range cases {
		wd := t.TempDir()
		t.Setenv("JMETER_MCP_WORKDIR", wd)
		out := CreateTestPlan(map[string]any{
			"file_name": "truncate.jmx", "host": "example.test",
			"requests": reqA(), "stages": []any{tc.stage},
		})
		if ok, _ := out["ok"].(bool); ok {
			t.Fatalf("case %d: phải lỗi: %v", i, out)
		}
		if !strings.Contains(errText(out), tc.want) {
			t.Fatalf("case %d: error = %v, muốn chứa %q", i, out["error"], tc.want)
		}
	}
}

func TestStagesAcceptIntegerFloats(t *testing.T) {
	wd := t.TempDir()
	t.Setenv("JMETER_MCP_WORKDIR", wd)
	out := CreateTestPlan(map[string]any{
		"file_name": "float-int.jmx", "host": "example.test",
		"requests": reqA(),
		"stages": []any{
			map[string]any{"num_threads": 2.0, "ramp_time_sec": 1.0, "duration_sec": 5.0},
		},
	})
	if ok, _ := out["ok"].(bool); !ok {
		t.Fatalf("out = %v", out)
	}
	if !numEq(derivedOf(out)["peakThreads"], 2) {
		t.Fatalf("peakThreads = %v", derivedOf(out)["peakThreads"])
	}
}
