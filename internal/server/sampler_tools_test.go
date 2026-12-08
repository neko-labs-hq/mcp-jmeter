package server

// Port of tool-level tests from tests/test_sampler_timeouts.py — new timeout /
// timer parameters must reach the JMX file, and conflicts must be rejected.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/neko-labs-hq/mcp-jmeter/internal/xmlutil"
)

func createdPlan(t *testing.T, wd, name string, extra map[string]any) (map[string]any, string) {
	t.Helper()
	t.Setenv("JMETER_MCP_WORKDIR", wd)
	args := map[string]any{
		"file_name": name, "host": "api.example.com",
		"requests": []any{map[string]any{"name": "G", "path": "/"}},
	}
	for k, v := range extra {
		args[k] = v
	}
	out := CreateTestPlan(args)
	return out, filepath.Join(wd, name)
}

func parsePlan(t *testing.T, path string) *xmlutil.Elem {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	root, err := xmlutil.Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	return root
}

// propOf finds a property by name regardless of tag (stringProp/doubleProp/intProp/longProp).
func propOf(e *xmlutil.Elem, name string) string {
	for _, c := range e.Children {
		if strings.HasSuffix(c.Tag, "Prop") && c.Get("name") == name {
			return c.TextOf()
		}
	}
	return ""
}

func boolPropOf(e *xmlutil.Elem, name string) string {
	if p := e.Find("./boolProp[@name='" + name + "']"); p != nil {
		return p.TextOf()
	}
	return ""
}

func TestToolDefaultsAreTheShippedTemplateValues(t *testing.T) {
	wd := t.TempDir()
	out, path := createdPlan(t, wd, "a.jmx", nil)
	if ok, _ := out["ok"].(bool); !ok {
		t.Fatalf("out = %v", out)
	}
	s := parsePlan(t, path).Find(".//HTTPSamplerProxy")
	if s == nil {
		t.Fatal("không có sampler")
	}
	if propOf(s, "HTTPSampler.connect_timeout") != "5000" ||
		propOf(s, "HTTPSampler.response_timeout") != "30000" {
		t.Fatalf("timeouts = %q %q", propOf(s, "HTTPSampler.connect_timeout"),
			propOf(s, "HTTPSampler.response_timeout"))
	}
}

func TestToolPerRequestOverrideBeatsPlanLevel(t *testing.T) {
	wd := t.TempDir()
	out, path := createdPlan(t, wd, "b.jmx", map[string]any{
		"requests": []any{
			map[string]any{"name": "fast", "path": "/a", "response_timeout_ms": 2000},
			map[string]any{"name": "slow", "path": "/b"},
		},
		"response_timeout_ms": 45000,
	})
	if ok, _ := out["ok"].(bool); !ok {
		t.Fatalf("out = %v", out)
	}
	root := parsePlan(t, path)
	got := map[string]string{}
	for _, s := range root.FindAll(".//HTTPSamplerProxy") {
		got[s.Get("testname")] = propOf(s, "HTTPSampler.response_timeout")
	}
	if got["fast"] != "2000" || got["slow"] != "45000" {
		t.Fatalf("got = %v", got)
	}
}

func TestToolCanAskForInfiniteTimeoutExplicitly(t *testing.T) {
	wd := t.TempDir()
	out, path := createdPlan(t, wd, "c.jmx", map[string]any{
		"connect_timeout_ms": nil, "response_timeout_ms": nil,
	})
	if ok, _ := out["ok"].(bool); !ok {
		t.Fatalf("out = %v", out)
	}
	s := parsePlan(t, path).Find(".//HTTPSamplerProxy")
	if propOf(s, "HTTPSampler.connect_timeout") != "" {
		t.Fatalf("connect_timeout = %q", propOf(s, "HTTPSampler.connect_timeout"))
	}
}

func TestToolReportsRedirectConflictInsteadOfCrashing(t *testing.T) {
	wd := t.TempDir()
	out, _ := createdPlan(t, wd, "d.jmx", map[string]any{
		"follow_redirects": true, "auto_redirects": true,
	})
	if ok, _ := out["ok"].(bool); ok {
		t.Fatalf("phải lỗi: %v", out)
	}
	if !strings.Contains(errText(out), "loại trừ") {
		t.Fatalf("error = %v", out["error"])
	}
}

func TestToolGaussianThinkTime(t *testing.T) {
	wd := t.TempDir()
	out, path := createdPlan(t, wd, "e.jmx", map[string]any{
		"think_time_ms": 500, "think_time_range_ms": 200,
		"think_time_distribution": "gaussian",
	})
	if ok, _ := out["ok"].(bool); !ok {
		t.Fatalf("out = %v", out)
	}
	root := parsePlan(t, path)
	if root.Find(".//GaussianRandomTimer") == nil {
		t.Fatal("thiếu GaussianRandomTimer")
	}
	if root.Find(".//UniformRandomTimer") != nil {
		t.Fatal("không được có UniformRandomTimer")
	}
}

func TestToolUniformIsTheDefaultDistribution(t *testing.T) {
	wd := t.TempDir()
	out, path := createdPlan(t, wd, "f.jmx", map[string]any{
		"think_time_ms": 500, "think_time_range_ms": 200,
	})
	if ok, _ := out["ok"].(bool); !ok {
		t.Fatalf("out = %v", out)
	}
	if parsePlan(t, path).Find(".//UniformRandomTimer") == nil {
		t.Fatal("thiếu UniformRandomTimer")
	}
}

func TestToolRejectsUnknownDistribution(t *testing.T) {
	wd := t.TempDir()
	out, _ := createdPlan(t, wd, "g.jmx", map[string]any{
		"think_time_ms": 500, "think_time_range_ms": 200,
		"think_time_distribution": "poisson",
	})
	if ok, _ := out["ok"].(bool); ok {
		t.Fatalf("phải lỗi: %v", out)
	}
	if !strings.Contains(errText(out), "think_time_distribution") {
		t.Fatalf("error = %v", out["error"])
	}
}

func TestToolPreciseThroughputTimer(t *testing.T) {
	wd := t.TempDir()
	out, path := createdPlan(t, wd, "h.jmx", map[string]any{
		"precise_throughput_per_sec": 25.0, "precise_period_sec": 60,
	})
	if ok, _ := out["ok"].(bool); !ok {
		t.Fatalf("out = %v", out)
	}
	tm := parsePlan(t, path).Find(".//PreciseThroughputTimer")
	if tm == nil {
		t.Fatal("thiếu PreciseThroughputTimer")
	}
	if tm.Get("guiclass") != "TestBeanGUI" {
		t.Fatalf("guiclass = %q", tm.Get("guiclass"))
	}
	if propOf(tm, "throughput") != "25" && propOf(tm, "throughput") != "25.0" {
		t.Fatalf("throughput = %q", propOf(tm, "throughput"))
	}
	if propOf(tm, "throughputPeriod") != "60" {
		t.Fatalf("throughputPeriod = %q", propOf(tm, "throughputPeriod"))
	}
}

func TestToolRefusesTwoThroughputTimersAtOnce(t *testing.T) {
	// Two rate-limiting timers at once result in min(both) — invalid configuration.
	wd := t.TempDir()
	out, _ := createdPlan(t, wd, "i.jmx", map[string]any{
		"throughput_per_min": 600, "precise_throughput_per_sec": 25.0,
	})
	if ok, _ := out["ok"].(bool); ok {
		t.Fatalf("phải lỗi: %v", out)
	}
	if !strings.Contains(errText(out), "arrival rate") {
		t.Fatalf("error = %v", out["error"])
	}
}

func TestToolRejectsNonPositivePreciseRate(t *testing.T) {
	wd := t.TempDir()
	out, _ := createdPlan(t, wd, "j.jmx", map[string]any{
		"precise_throughput_per_sec": 0,
	})
	if ok, _ := out["ok"].(bool); ok {
		t.Fatalf("phải lỗi: %v", out)
	}
	if !strings.Contains(errText(out), "precise_throughput_per_sec") {
		t.Fatalf("error = %v", out["error"])
	}
}

func TestToolSyncTimer(t *testing.T) {
	wd := t.TempDir()
	out, path := createdPlan(t, wd, "k.jmx", map[string]any{
		"sync_group_size": 50, "sync_timeout_ms": 3000,
	})
	if ok, _ := out["ok"].(bool); !ok {
		t.Fatalf("out = %v", out)
	}
	tm := parsePlan(t, path).Find(".//SyncTimer")
	if tm == nil {
		t.Fatal("thiếu SyncTimer")
	}
	if propOf(tm, "groupSize") != "50" {
		t.Fatalf("groupSize = %q", propOf(tm, "groupSize"))
	}
	if textOfProp(tm, "longProp", "timeoutInMs") != "3000" {
		t.Fatalf("timeoutInMs = %q", textOfProp(tm, "longProp", "timeoutInMs"))
	}
}

func textOfProp(e *xmlutil.Elem, tag, name string) string {
	for _, c := range e.Children {
		if c.Tag == tag && c.Get("name") == name {
			return c.TextOf()
		}
	}
	return ""
}

func TestToolSyncGroupSizeZeroIsAllowed(t *testing.T) {
	wd := t.TempDir()
	out, _ := createdPlan(t, wd, "l.jmx", map[string]any{"sync_group_size": 0})
	if ok, _ := out["ok"].(bool); !ok {
		t.Fatalf("out = %v", out)
	}
}

// --- Throughput Shaping Timer via tool ----------------------------------------

func tstRows(t *testing.T, path string) [][]string {
	t.Helper()
	tm := parsePlan(t, path).Find(".//kg.apc.jmeter.timers.VariableThroughputTimer")
	if tm == nil {
		t.Fatal("thiếu VariableThroughputTimer")
	}
	profile := tm.Find("./collectionProp[@name='load_profile']")
	if profile == nil {
		t.Fatal("thiếu load_profile")
	}
	var rows [][]string
	for _, row := range profile.Children {
		if row.Tag != "collectionProp" {
			continue
		}
		var cells []string
		for _, c := range row.Children {
			if c.Tag == "stringProp" {
				cells = append(cells, c.TextOf())
			}
		}
		rows = append(rows, cells)
	}
	return rows
}

func TestToolThroughputShapingSchedule(t *testing.T) {
	wd := t.TempDir()
	schedule := []any{
		map[string]any{"start_rps": 0, "end_rps": 50, "duration_sec": 60},
		map[string]any{"start_rps": 50, "end_rps": 50, "duration_sec": 120},
		map[string]any{"start_rps": 50, "end_rps": 0, "duration_sec": 30},
	}
	out, path := createdPlan(t, wd, "tst.jmx", map[string]any{
		"throughput_shaping_schedule": schedule,
	})
	if ok, _ := out["ok"].(bool); !ok {
		t.Fatalf("out = %v", out)
	}
	rows := tstRows(t, path)
	if len(rows) != 3 {
		t.Fatalf("rows = %v", rows)
	}
	want := [][]string{{"0", "50", "60"}, {"50", "50", "120"}, {"50", "0", "30"}}
	for i := range want {
		if strings.Join(rows[i], ",") != strings.Join(want[i], ",") {
			t.Fatalf("row %d = %v, muốn %v", i, rows[i], want[i])
		}
	}
	ts, _ := derivedOf(out)["throughputShaping"].(map[string]any)
	if ts == nil {
		t.Fatal("thiếu derived.throughputShaping")
	}
	if !numEq(ts["totalDurationSec"], 210) || !numEq(ts["peakRps"], 50) ||
		ts["targetUnit"] != "sample starts per second" {
		t.Fatalf("throughputShaping = %v", ts)
	}
	rp, _ := out["requiredPlugins"].([]string)
	if len(rp) != 1 || rp[0] != "jpgc-tst" {
		t.Fatalf("requiredPlugins = %v", out["requiredPlugins"])
	}
	warns := strings.Join(strList(out["warnings"]), " ")
	for _, want := range []string{"LÀM CHẬM", "sample starts/giây", "loop hữu hạn", "loops=-1"} {
		if !strings.Contains(warns, want) {
			t.Fatalf("warnings thiếu %q: %s", want, warns)
		}
	}
}

func strList(v any) []string {
	if l, ok := v.([]string); ok {
		return l
	}
	return nil
}

func TestToolThroughputShapingWithStages(t *testing.T) {
	// Combine stages (concurrency curve) with throughput shaping (RPS curve).
	wd := t.TempDir()
	out, _ := createdPlan(t, wd, "tst_stages.jmx", map[string]any{
		"stages": []any{
			map[string]any{"num_threads": 20, "ramp_time_sec": 10, "duration_sec": 120},
			map[string]any{"num_threads": 50, "ramp_time_sec": 10, "duration_sec": 120},
		},
		"throughput_shaping_schedule": []any{
			map[string]any{"start_rps": 10, "end_rps": 100, "duration_sec": 240},
		},
	})
	if ok, _ := out["ok"].(bool); !ok {
		t.Fatalf("out = %v", out)
	}
	d := derivedOf(out)
	ts, _ := d["throughputShaping"].(map[string]any)
	if !numEq(ts["peakRps"], 100) {
		t.Fatalf("peakRps = %v", ts["peakRps"])
	}
	if !numEq(d["peakThreads"], 70) {
		t.Fatalf("peakThreads = %v", d["peakThreads"])
	}
}

func TestToolThroughputShapingConflicts(t *testing.T) {
	wd := t.TempDir()
	schedule := []any{
		map[string]any{"start_rps": 10, "end_rps": 10, "duration_sec": 60},
	}
	for name, extra := range map[string]map[string]any{
		"c1.jmx": {"throughput_shaping_schedule": schedule, "throughput_per_min": 600},
		"c2.jmx": {"throughput_shaping_schedule": schedule, "precise_throughput_per_sec": 25},
		"c3.jmx": {"throughput_shaping_schedule": schedule,
			"open_model_schedule": "rate(10/sec) even_arrivals(1 min)"},
	} {
		out, _ := createdPlan(t, wd, name, extra)
		if ok, _ := out["ok"].(bool); ok {
			t.Fatalf("%s: phải lỗi: %v", name, out)
		}
		if !strings.Contains(errText(out), "arrival rate") {
			t.Fatalf("%s: error = %v", name, out["error"])
		}
	}
}

func TestToolThroughputShapingInvalidRows(t *testing.T) {
	cases := []struct {
		name string
		rows any
		want string
	}{
		{"e1.jmx", []any{}, ""},
		{"e2.jmx", []any{map[string]any{"start_rps": 1, "end_rps": 1}}, "duration_sec"},
		{"e3.jmx", []any{"bad"}, "object"},
		{"e4.jmx", []any{map[string]any{"start_rps": -1, "end_rps": 10, "duration_sec": 60}}, ""},
		{"e5.jmx", []any{map[string]any{"start_rps": 1, "end_rps": 1, "duration_sec": 0}}, ""},
		{"e6.jmx", []any{map[string]any{"start_rps": true, "end_rps": 1, "duration_sec": 60}}, ""},
		{"e7.jmx", []any{map[string]any{"start_rps": 0, "end_rps": 0, "duration_sec": 60}}, ""},
	}
	for _, tc := range cases {
		wd := t.TempDir()
		out, _ := createdPlan(t, wd, tc.name, map[string]any{
			"throughput_shaping_schedule": tc.rows,
		})
		if ok, _ := out["ok"].(bool); ok {
			t.Fatalf("%s: phải lỗi: %v", tc.name, out)
		}
		if tc.want != "" && !strings.Contains(errText(out), tc.want) {
			t.Fatalf("%s: error = %v, muốn chứa %q", tc.name, out["error"], tc.want)
		}
	}
}

func TestToolThroughputShapingDurationMismatchWarning(t *testing.T) {
	wd := t.TempDir()
	out, _ := createdPlan(t, wd, "mismatch.jmx", map[string]any{
		"duration_sec": 300,
		"throughput_shaping_schedule": []any{
			map[string]any{"start_rps": 10, "end_rps": 10, "duration_sec": 60},
		},
	})
	if ok, _ := out["ok"].(bool); !ok {
		t.Fatalf("out = %v", out)
	}
	warns := strings.Join(strList(out["warnings"]), " ")
	if !strings.Contains(warns, "60s") || !strings.Contains(warns, "300s") {
		t.Fatalf("warnings = %s", warns)
	}
}

func TestToolThroughputShapingCapacityWarning(t *testing.T) {
	// Think time sets a theoretical ceiling; peak RPS above ceiling triggers a warning.
	wd := t.TempDir()
	out, _ := createdPlan(t, wd, "cap.jmx", map[string]any{
		"num_threads": 5, "think_time_ms": 1000,
		"throughput_shaping_schedule": []any{
			map[string]any{"start_rps": 0, "end_rps": 100, "duration_sec": 60},
		},
	})
	if ok, _ := out["ok"].(bool); !ok {
		t.Fatalf("out = %v", out)
	}
	if !strings.Contains(strings.Join(strList(out["warnings"]), " "), "tối đa") {
		t.Fatalf("warnings = %v", out["warnings"])
	}
}

func TestToolNoRequiredPluginsWithoutShaping(t *testing.T) {
	wd := t.TempDir()
	out, _ := createdPlan(t, wd, "noplug.jmx", nil)
	if ok, _ := out["ok"].(bool); !ok {
		t.Fatalf("out = %v", out)
	}
	rp, _ := out["requiredPlugins"].([]string)
	if len(rp) != 0 {
		t.Fatalf("requiredPlugins = %v", out["requiredPlugins"])
	}
}

func TestToolRejectsNegativeSyncGroupSize(t *testing.T) {
	wd := t.TempDir()
	out, _ := createdPlan(t, wd, "m.jmx", map[string]any{"sync_group_size": -1})
	if ok, _ := out["ok"].(bool); ok {
		t.Fatalf("phải lỗi: %v", out)
	}
	if !strings.Contains(errText(out), "sync_group_size") {
		t.Fatalf("error = %v", out["error"])
	}
}

func TestToolUserVariablesReachThePlan(t *testing.T) {
	wd := t.TempDir()
	out, path := createdPlan(t, wd, "n.jmx", map[string]any{
		"user_variables": map[string]any{"apiVersion": "v2", "pageSize": "50"},
		"requests": []any{
			map[string]any{"name": "G", "path": "/${apiVersion}/items"},
		},
	})
	if ok, _ := out["ok"].(bool); !ok {
		t.Fatalf("out = %v", out)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	root, err := xmlutil.Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, e := range root.FindAll(".//elementProp[@elementType='Argument']") {
		if p := e.Find("./stringProp[@name='Argument.name']"); p != nil {
			names[p.TextOf()] = true
		}
	}
	if !names["apiVersion"] || !names["pageSize"] {
		t.Fatalf("names = %v", names)
	}
	if !strings.Contains(string(data), "/${apiVersion}/items") {
		t.Fatal("path không chứa biến")
	}
}

// --- Warnings: two runnable configurations that yield meaningless results ---

func warnText(out map[string]any) string {
	return strings.Join(strList(out["warnings"]), " | ")
}

func TestSyncGroupBiggerThanThreadCountWarnsAboutHang(t *testing.T) {
	// group_size > thread count + timeout 0 = hang forever.
	wd := t.TempDir()
	out, _ := createdPlan(t, wd, "s1.jmx", map[string]any{
		"num_threads": 5, "sync_group_size": 10, "sync_timeout_ms": 0,
	})
	if ok, _ := out["ok"].(bool); !ok {
		t.Fatalf("out = %v", out)
	}
	w := warnText(out)
	if !strings.Contains(w, "KHÔNG BAO GIỜ ĐỦ") {
		t.Fatalf("warnings = %s", w)
	}
	if !strings.Contains(w, "group_size=10") || !strings.Contains(w, "(5)") {
		t.Fatalf("warnings = %s", w)
	}
}

func TestSyncGroupBiggerWithTimeoutWarnsItIsJustADelay(t *testing.T) {
	wd := t.TempDir()
	out, _ := createdPlan(t, wd, "s2.jmx", map[string]any{
		"num_threads": 5, "sync_group_size": 10, "sync_timeout_ms": 3000,
	})
	w := warnText(out)
	if !strings.Contains(w, "delay cố") {
		t.Fatalf("warnings = %s", w)
	}
	if strings.Contains(w, "KHÔNG BAO GIỜ ĐỦ") {
		t.Fatalf("có timeout thì không treo: %s", w)
	}
}

func TestSyncGroupNotDividingThreadCountWarnsAboutRemainder(t *testing.T) {
	wd := t.TempDir()
	out, _ := createdPlan(t, wd, "s3.jmx", map[string]any{
		"num_threads": 10, "sync_group_size": 3,
	})
	w := warnText(out)
	if !strings.Contains(w, "không chia hết") || !strings.Contains(w, "dư 1") {
		t.Fatalf("warnings = %s", w)
	}
}

func TestSyncGroupDividingEvenlyGivesNoWarning(t *testing.T) {
	wd := t.TempDir()
	out, _ := createdPlan(t, wd, "s4.jmx", map[string]any{
		"num_threads": 10, "sync_group_size": 5, "sync_timeout_ms": 1000,
	})
	w := warnText(out)
	if strings.Contains(w, "chia hết") || strings.Contains(w, "KHÔNG BAO GIỜ ĐỦ") {
		t.Fatalf("warnings = %s", w)
	}
}

func TestSyncGroupSizeZeroNeverDividesByZero(t *testing.T) {
	// 0 = 'all threads in group', always divides evenly.
	wd := t.TempDir()
	out, _ := createdPlan(t, wd, "s5.jmx", map[string]any{
		"num_threads": 7, "sync_group_size": 0,
	})
	if ok, _ := out["ok"].(bool); !ok {
		t.Fatalf("out = %v", out)
	}
	if strings.Contains(warnText(out), "chia hết") {
		t.Fatalf("warnings = %s", warnText(out))
	}
}

func TestPreciseRateAboveTheoreticalCeilingWarns(t *testing.T) {
	// 5 threads, think 1000ms -> ceiling 5/s even at zero response time.
	wd := t.TempDir()
	out, _ := createdPlan(t, wd, "p1.jmx", map[string]any{
		"num_threads": 5, "think_time_ms": 1000, "precise_throughput_per_sec": 20,
	})
	if ok, _ := out["ok"].(bool); !ok {
		t.Fatalf("out = %v", out)
	}
	w := warnText(out)
	if !strings.Contains(w, "5.00/s") || !strings.Contains(w, "LÀM CHẬM") {
		t.Fatalf("warnings = %s", w)
	}
}

func TestPreciseRateWithinCeilingGivesNoCeilingWarning(t *testing.T) {
	wd := t.TempDir()
	out, _ := createdPlan(t, wd, "p2.jmx", map[string]any{
		"num_threads": 50, "think_time_ms": 1000, "precise_throughput_per_sec": 20,
	})
	if strings.Contains(warnText(out), "LÀM CHẬM") {
		t.Fatalf("warnings = %s", warnText(out))
	}
}

func TestPreciseWithoutThinkTimeSaysItCannotBeComputed(t *testing.T) {
	wd := t.TempDir()
	out, _ := createdPlan(t, wd, "p3.jmx", map[string]any{
		"num_threads": 5, "think_time_ms": 0, "precise_throughput_per_sec": 20,
	})
	if !strings.Contains(warnText(out), "không tính được") {
		t.Fatalf("warnings = %s", warnText(out))
	}
}
