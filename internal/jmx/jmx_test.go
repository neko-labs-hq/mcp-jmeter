package jmx

// Port of tests/test_jmx.py verifying generated JMX: property names, calcMode,
// and silent configuration traps (ordinals, shared timer keys, Scheduler).

import (
	"math"
	"strconv"
	"strings"
	"testing"

	"github.com/neko-labs-hq/mcp-jmeter/internal/xmlutil"
)

var testReq = &HttpRequest{Name: "GET /home", Path: "/home"}

func planXML(t *testing.T, o *BuildTestPlanOptions) string {
	t.Helper()
	xmlText, err := BuildTestPlan(o)
	if err != nil {
		t.Fatalf("BuildTestPlan: %v", err)
	}
	return xmlText
}

func basePlan() *BuildTestPlanOptions {
	return &BuildTestPlanOptions{
		PlanName:     "T",
		Host:         "example.com",
		Protocol:     "https",
		Parameterize: true,
		ThreadGroups: []*ThreadGroupSpec{
			{Name: "", NumThreads: 10, RampTimeSec: 20, Loops: 1, OnSampleError: "continue"},
		},
		Requests: []*HttpRequest{testReq},
	}
}

func parseRoot(t *testing.T, xmlText string) *xmlutil.Elem {
	t.Helper()
	root, err := xmlutil.Parse([]byte(xmlText))
	if err != nil {
		t.Fatalf("parse JMX: %v", err)
	}
	return root
}

// namedElems returns all elements matching tag and name attribute (equivalent
// to Python's _named(root, tag, name)).
func namedElems(root *xmlutil.Elem, tag, name string) []*xmlutil.Elem {
	var out []*xmlutil.Elem
	for _, e := range root.Iter() {
		if e.Local() == tag && e.Get("name") == name {
			out = append(out, e)
		}
	}
	return out
}

func findTag(root *xmlutil.Elem, tag string) *xmlutil.Elem {
	for _, e := range root.Iter() {
		if e.Local() == tag {
			return e
		}
	}
	return nil
}

func findAllTag(root *xmlutil.Elem, tag string) []*xmlutil.Elem {
	var out []*xmlutil.Elem
	for _, e := range root.Iter() {
		if e.Local() == tag {
			out = append(out, e)
		}
	}
	return out
}

func propText(e *xmlutil.Elem, tag, name string) (string, bool) {
	for _, p := range namedElems(e, tag, name) {
		return p.TextOf(), true
	}
	return "", false
}

func TestJmxWellformedAndDeclaresVersion(t *testing.T) {
	xmlText := planXML(t, basePlan())
	if !strings.HasPrefix(xmlText, `<?xml version="1.0" encoding="UTF-8"?>`) {
		t.Fatalf("thiếu XML declaration: %.60q", xmlText)
	}
	root := parseRoot(t, xmlText)
	if root.Local() != "jmeterTestPlan" {
		t.Fatalf("root tag = %q", root.Local())
	}
	if got := root.Get("version"); got != "1.2" {
		t.Fatalf("version = %q", got)
	}
	if got := root.Get("jmeter"); got != VersionAttr {
		t.Fatalf("jmeter = %q", got)
	}
}

func TestThreadGroupPropertyNames(t *testing.T) {
	root := parseRoot(t, planXML(t, basePlan()))
	tg := findTag(root, "ThreadGroup")
	if tg == nil {
		t.Fatal("không có ThreadGroup")
	}
	names := map[string]bool{}
	for _, c := range tg.Children {
		if n := c.Get("name"); n != "" {
			names[n] = true
		}
	}
	for _, expected := range []string{
		"ThreadGroup.num_threads", "ThreadGroup.ramp_time", "ThreadGroup.duration",
		"ThreadGroup.delay", "ThreadGroup.scheduler", "ThreadGroup.on_sample_error",
		"ThreadGroup.same_user_on_next_iteration",
	} {
		if !names[expected] {
			t.Errorf("thiếu %s", expected)
		}
	}
	loop := tg.Find("./elementProp[@name='ThreadGroup.main_controller']")
	if loop == nil {
		t.Fatal("thiếu elementProp ThreadGroup.main_controller")
	}
	if got := loop.Get("testclass"); got != "LoopController" {
		t.Fatalf("main_controller testclass = %q", got)
	}
	if v, ok := propText(loop, "stringProp", "LoopController.loops"); !ok || v != "1" {
		t.Fatalf("LoopController.loops = %q (ok=%v)", v, ok)
	}
}

func TestParameterizeWritesPropertyFunctions(t *testing.T) {
	o := basePlan()
	o.ThreadGroups = []*ThreadGroupSpec{
		{NumThreads: 25, RampTimeSec: 30, Loops: -1, DurationSec: intptr64(300), OnSampleError: "continue"},
	}
	root := parseRoot(t, planXML(t, o))
	tg := findTag(root, "ThreadGroup")
	for prop, want := range map[string]string{
		"ThreadGroup.num_threads": "${__P(threads,25)}",
		"ThreadGroup.ramp_time":   "${__P(rampup,30)}",
		"ThreadGroup.duration":    "${__P(duration,300)}",
	} {
		if v, ok := propText(tg, "stringProp", prop); !ok || v != want {
			t.Errorf("%s = %q (ok=%v), muốn %q", prop, v, ok, want)
		}
	}
	if v, ok := propText(tg, "boolProp", "ThreadGroup.scheduler"); !ok || v != "true" {
		t.Fatalf("scheduler = %q (ok=%v)", v, ok)
	}
}

func TestParameterizeOffWritesPlainNumbers(t *testing.T) {
	o := basePlan()
	o.Parameterize = false
	root := parseRoot(t, planXML(t, o))
	tg := findTag(root, "ThreadGroup")
	if v, _ := propText(tg, "stringProp", "ThreadGroup.num_threads"); v != "10" {
		t.Fatalf("num_threads = %q", v)
	}
	if v, _ := propText(tg, "stringProp", "ThreadGroup.ramp_time"); v != "20" {
		t.Fatalf("ramp_time = %q", v)
	}
}

func TestSchedulerOffWhenNoDuration(t *testing.T) {
	root := parseRoot(t, planXML(t, basePlan()))
	tg := findTag(root, "ThreadGroup")
	if v, ok := propText(tg, "boolProp", "ThreadGroup.scheduler"); !ok || v != "false" {
		t.Fatalf("scheduler = %q (ok=%v)", v, ok)
	}
}

func TestInfiniteLoopsWithoutDurationIsRefused(t *testing.T) {
	// Validate() is equivalent to __post_init__, called by the server before BuildTestPlan.
	g := &ThreadGroupSpec{NumThreads: 1, RampTimeSec: 1, Loops: -1, OnSampleError: "continue"}
	err := g.Validate()
	if err == nil || !strings.Contains(err.Error(), "duration_sec") {
		t.Fatalf("err = %v, muốn chứa 'duration_sec'", err)
	}
}

func TestThreadGapFormula(t *testing.T) {
	g := &ThreadGroupSpec{NumThreads: 10, RampTimeSec: 20}
	if math.Abs(g.ThreadGapSec()-2.0) > 1e-9 {
		t.Fatalf("gap = %v", g.ThreadGapSec())
	}
	if math.Abs(g.LastThreadStartSec()-18.0) > 1e-9 {
		t.Fatalf("last = %v", g.LastThreadStartSec())
	}
	g2 := &ThreadGroupSpec{NumThreads: 100, RampTimeSec: 60}
	if math.Abs(g2.ThreadGapSec()-0.6) > 1e-9 {
		t.Fatalf("gap2 = %v", g2.ThreadGapSec())
	}
	if math.Abs(g2.LastThreadStartSec()-59.4) > 1e-9 {
		t.Fatalf("last2 = %v", g2.LastThreadStartSec())
	}
}

func TestSingleThreadStartsImmediately(t *testing.T) {
	g := &ThreadGroupSpec{NumThreads: 1, RampTimeSec: 60}
	if math.Abs(g.ThreadGapSec()-60.0) > 1e-9 {
		t.Fatalf("gap = %v", g.ThreadGapSec())
	}
	if g.LastThreadStartSec() != 0.0 {
		t.Fatalf("last = %v", g.LastThreadStartSec())
	}
}

func TestHttpDefaultsCarryHostAndProtocol(t *testing.T) {
	o := basePlan()
	o.Protocol = "http"
	o.Host = "api.local"
	port := int64(8080)
	o.Port = &port
	root := parseRoot(t, planXML(t, o))
	cfg := findTag(root, "ConfigTestElement")
	if cfg == nil || cfg.Get("guiclass") != "HttpDefaultsGui" {
		t.Fatal("thiếu HttpDefaultsGui")
	}
	for prop, want := range map[string]string{
		"HTTPSampler.domain":   "api.local",
		"HTTPSampler.protocol": "http",
		"HTTPSampler.port":     "8080",
	} {
		if v, ok := propText(cfg, "stringProp", prop); !ok || v != want {
			t.Errorf("%s = %q (ok=%v), muốn %q", prop, v, ok, want)
		}
	}
}

func TestSamplerPathAndMethod(t *testing.T) {
	body := `{"a":1}`
	o := basePlan()
	o.Requests = []*HttpRequest{
		{Name: "POST /login", Path: "/login", Method: "post", Body: &body},
	}
	root := parseRoot(t, planXML(t, o))
	s := findTag(root, "HTTPSamplerProxy")
	if s == nil {
		t.Fatal("không có HTTPSamplerProxy")
	}
	if got := s.Get("testname"); got != "POST /login" {
		t.Fatalf("testname = %q", got)
	}
	if v, _ := propText(s, "stringProp", "HTTPSampler.path"); v != "/login" {
		t.Fatalf("path = %q", v)
	}
	if v, _ := propText(s, "stringProp", "HTTPSampler.method"); v != "POST" {
		t.Fatalf("method = %q", v)
	}
	if v, ok := propText(s, "boolProp", "HTTPSampler.postBodyRaw"); !ok || v != "true" {
		t.Fatalf("postBodyRaw = %q (ok=%v)", v, ok)
	}
	var argVal string
	for _, e := range s.Iter() {
		if e.Local() == "stringProp" && e.Get("name") == "Argument.value" {
			argVal = e.TextOf()
		}
	}
	if argVal != body {
		t.Fatalf("Argument.value = %q", argVal)
	}
}

func TestBodyAndParamsTogetherIsRefused(t *testing.T) {
	body := "a"
	r := &HttpRequest{Name: "x", Path: "/x", Body: &body, Params: map[string]string{"b": "c"}}
	if err := r.Validate(); err == nil {
		t.Fatal("body+params phải bị từ chối")
	}
}

func TestConstantTimerKey(t *testing.T) {
	o := basePlan()
	o.Timers = []*TimerSpec{{Kind: "constant", DelayMs: 1500}}
	root := parseRoot(t, planXML(t, o))
	tm := findTag(root, "ConstantTimer")
	if tm == nil {
		t.Fatal("không có ConstantTimer")
	}
	if v, _ := propText(tm, "stringProp", "ConstantTimer.delay"); v != "1500" {
		t.Fatalf("delay = %q", v)
	}
}

func TestUniformTimerReusesConstantTimerDelayKey(t *testing.T) {
	o := basePlan()
	o.Timers = []*TimerSpec{{Kind: "uniform", DelayMs: 1000, RangeMs: 2000}}
	root := parseRoot(t, planXML(t, o))
	tm := findTag(root, "UniformRandomTimer")
	if tm == nil {
		t.Fatal("không có UniformRandomTimer")
	}
	if v, _ := propText(tm, "stringProp", "ConstantTimer.delay"); v != "1000" {
		t.Fatalf("ConstantTimer.delay = %q", v)
	}
	if v, _ := propText(tm, "stringProp", "RandomTimer.range"); v != "2000.0" {
		t.Fatalf("RandomTimer.range = %q", v)
	}
}

func TestGaussianTimerSameKeys(t *testing.T) {
	o := basePlan()
	o.Timers = []*TimerSpec{{Kind: "gaussian", DelayMs: 300, RangeMs: 100}}
	root := parseRoot(t, planXML(t, o))
	tm := findTag(root, "GaussianRandomTimer")
	if tm == nil {
		t.Fatal("không có GaussianRandomTimer")
	}
	if v, _ := propText(tm, "stringProp", "ConstantTimer.delay"); v != "300" {
		t.Fatalf("ConstantTimer.delay = %q", v)
	}
	if v, _ := propText(tm, "stringProp", "RandomTimer.range"); v != "100.0" {
		t.Fatalf("RandomTimer.range = %q", v)
	}
}

func TestConstantThroughputTimerCalcModeOrdinals(t *testing.T) {
	for mode, ordinal := range map[string]int{
		"this thread only":                                    0,
		"all active threads":                                  1,
		"all active threads in current thread group":          2,
		"all active threads (shared)":                         3,
		"all active threads in current thread group (shared)": 4,
	} {
		o := basePlan()
		o.Timers = []*TimerSpec{{Kind: "throughput", ThroughputPerMin: 600, CalcMode: mode}}
		root := parseRoot(t, planXML(t, o))
		tm := findTag(root, "ConstantThroughputTimer")
		if tm == nil {
			t.Fatalf("mode %q: không có ConstantThroughputTimer", mode)
		}
		if v, _ := propText(tm, "intProp", "calcMode"); v != strconv.Itoa(ordinal) {
			t.Errorf("mode %q: calcMode = %q, muốn %d", mode, v, ordinal)
		}
		var dpName, dpVal string
		for _, e := range tm.Iter() {
			if e.Local() == "doubleProp" {
				if e.Find("./name") != nil {
					dpName = e.Find("./name").TextOf()
					dpVal = e.Find("./value").TextOf()
				}
			}
		}
		if dpName != "throughput" || dpVal != "600.0" {
			t.Errorf("mode %q: doubleProp = (%q,%q)", mode, dpName, dpVal)
		}
		if CalcModes[mode] != ordinal {
			t.Errorf("CalcModes[%q] = %d, muốn %d", mode, CalcModes[mode], ordinal)
		}
	}
}

func TestBadCalcModeIsRefused(t *testing.T) {
	tm := &TimerSpec{Kind: "throughput", ThroughputPerMin: 60, CalcMode: "all threads"}
	err := tm.Validate()
	if err == nil || !strings.Contains(err.Error(), "calc_mode") {
		t.Fatalf("err = %v, muốn chứa 'calc_mode'", err)
	}
}

func TestSyncTimerKeys(t *testing.T) {
	o := basePlan()
	o.Timers = []*TimerSpec{{Kind: "sync", GroupSize: 0, TimeoutMs: 5000}}
	root := parseRoot(t, planXML(t, o))
	tm := findTag(root, "SyncTimer")
	if tm == nil {
		t.Fatal("không có SyncTimer")
	}
	if v, _ := propText(tm, "intProp", "groupSize"); v != "0" {
		t.Fatalf("groupSize = %q", v)
	}
	if v, _ := propText(tm, "longProp", "timeoutInMs"); v != "5000" {
		t.Fatalf("timeoutInMs = %q", v)
	}
}

func TestHeaderManagerAtPlanLevel(t *testing.T) {
	o := basePlan()
	o.DefaultHeaders = map[string]string{"Content-Type": "application/json"}
	root := parseRoot(t, planXML(t, o))
	hm := findTag(root, "HeaderManager")
	if hm == nil {
		t.Fatal("không có HeaderManager")
	}
	var name, value string
	for _, e := range hm.Iter() {
		if e.Get("name") == "Header.name" {
			name = e.TextOf()
		}
		if e.Get("name") == "Header.value" {
			value = e.TextOf()
		}
	}
	if name != "Content-Type" || value != "application/json" {
		t.Fatalf("header = (%q,%q)", name, value)
	}
}

func TestMultipleThreadGroupsWithStartupDelay(t *testing.T) {
	o := basePlan()
	o.Parameterize = false
	o.ThreadGroups = []*ThreadGroupSpec{
		{Name: "Bậc 1", NumThreads: 10, RampTimeSec: 10, Loops: 1,
			DurationSec: intptr64(300), OnSampleError: "continue"},
		{Name: "Bậc 2", NumThreads: 10, RampTimeSec: 10, Loops: 1,
			DurationSec: intptr64(300), StartupDelaySec: 120, OnSampleError: "continue"},
	}
	root := parseRoot(t, planXML(t, o))
	groups := findAllTag(root, "ThreadGroup")
	if len(groups) != 2 {
		t.Fatalf("số ThreadGroup = %d", len(groups))
	}
	if groups[0].Get("testname") != "Bậc 1" || groups[1].Get("testname") != "Bậc 2" {
		t.Fatalf("testname = %q, %q", groups[0].Get("testname"), groups[1].Get("testname"))
	}
	if v, _ := propText(groups[1], "stringProp", "ThreadGroup.delay"); v != "120" {
		t.Fatalf("delay nhóm 2 = %q", v)
	}
	if v, _ := propText(groups[1], "stringProp", "ThreadGroup.num_threads"); v != "10" {
		t.Fatalf("num_threads nhóm 2 = %q (không được parameterize)", v)
	}
}

func TestHashtreeCountMatchesElements(t *testing.T) {
	o := basePlan()
	o.DefaultHeaders = map[string]string{"A": "b"}
	o.Timers = []*TimerSpec{{Kind: "constant", DelayMs: 1}}
	root := parseRoot(t, planXML(t, o))
	planTree := root.Find("./hashTree")
	if planTree == nil {
		t.Fatal("thiếu hashTree gốc")
	}
	var tree *xmlutil.Elem
	for _, c := range planTree.Children {
		if c.Local() == "hashTree" {
			tree = c
			break
		}
	}
	if tree == nil {
		t.Fatal("thiếu hashTree trong TestPlan")
	}
	children := tree.Children
	for i := 0; i < len(children); {
		if children[i].Local() == "hashTree" {
			t.Fatalf("element rỗng ở vị trí %d", i)
		}
		if i+1 >= len(children) {
			t.Fatalf("%s thiếu hashTree đi kèm", children[i].Local())
		}
		if children[i+1].Local() != "hashTree" {
			t.Fatalf("%s không có hashTree ngay sau, thấy %s",
				children[i].Local(), children[i+1].Local())
		}
		i += 2
	}
}

func TestHttpRequestPathMustBeRelative(t *testing.T) {
	for _, path := range []string{"https://evil.example/x", "//evil.example/x", "relative"} {
		r := &HttpRequest{Name: "unsafe", Path: path}
		err := r.Validate()
		if err == nil || !strings.Contains(err.Error(), "tương đối") {
			t.Fatalf("path %q: err = %v, muốn chứa 'tương đối'", path, err)
		}
	}
}

func TestEmptyInputsRefused(t *testing.T) {
	cases := []*BuildTestPlanOptions{
		{PlanName: "T", Host: "h", Protocol: "https", ThreadGroups: nil, Requests: []*HttpRequest{testReq}},
		{PlanName: "T", Host: "h", Protocol: "https",
			ThreadGroups: []*ThreadGroupSpec{{NumThreads: 1, RampTimeSec: 1, Loops: 1, OnSampleError: "continue"}},
			Requests:     nil},
		{PlanName: "T", Host: "h", Protocol: "ftp",
			ThreadGroups: []*ThreadGroupSpec{{NumThreads: 1, RampTimeSec: 1, Loops: 1, OnSampleError: "continue"}},
			Requests:     []*HttpRequest{testReq}},
	}
	for i, o := range cases {
		if _, err := BuildTestPlan(o); err == nil {
			t.Fatalf("case %d phải bị từ chối", i)
		}
	}
}

func TestWriteRequiresJmxSuffix(t *testing.T) {
	xmlText := planXML(t, basePlan())
	dir := t.TempDir()
	bad := dir + "/plan.xml"
	if _, err := WriteTestPlan(bad, xmlText, false); err == nil {
		t.Fatal(".xml phải bị từ chối")
	}
	good := dir + "/plan.jmx"
	out, err := WriteTestPlan(good, xmlText, false)
	if err != nil {
		t.Fatalf("ghi plan.jmx: %v", err)
	}
	if !strings.HasSuffix(out, "plan.jmx") {
		t.Fatalf("out = %q", out)
	}
	if _, err := WriteTestPlan(out, xmlText, false); err == nil {
		t.Fatal("ghi đè không overwrite phải bị từ chối")
	}
	if _, err := WriteTestPlan(out, xmlText, true); err != nil {
		t.Fatalf("overwrite: %v", err)
	}
}

func intptr64(v int64) *int64 { return &v }
