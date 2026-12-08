package jmx

// Port of jmx tests from tests/test_sampler_timeouts.py covering sampler
// timeouts, three timers (precise/sync/throughput_shaping), and the TST emitter.

import (
	"math"
	"strings"
	"testing"

	"github.com/neko-labs-hq/mcp-jmeter/internal/xmlutil"
)

func samplerPlan(t *testing.T, req *HttpRequest, timers []*TimerSpec) *xmlutil.Elem {
	t.Helper()
	o := &BuildTestPlanOptions{
		PlanName: "T", Host: "example.com", Protocol: "https",
		ThreadGroups: []*ThreadGroupSpec{
			{NumThreads: 2, RampTimeSec: 2, Loops: 1, OnSampleError: "continue"},
		},
		Requests: []*HttpRequest{req},
		Timers:   timers,
	}
	xmlText, err := BuildTestPlan(o)
	if err != nil {
		t.Fatalf("BuildTestPlan: %v", err)
	}
	root, err := xmlutil.Parse([]byte(xmlText))
	if err != nil {
		t.Fatalf("parse JMX: %v", err)
	}
	return root
}

func TestTimeoutsWrittenWithVerifiedPropertyNames(t *testing.T) {
	root := samplerPlan(t, &HttpRequest{
		Name: "G", Path: "/",
		ConnectTimeoutMs: intptr64(5000), ResponseTimeoutMs: intptr64(30000),
	}, nil)
	s := findTag(root, "HTTPSamplerProxy")
	if s == nil {
		t.Fatal("không có HTTPSamplerProxy")
	}
	if v, _ := propText(s, "stringProp", "HTTPSampler.connect_timeout"); v != "5000" {
		t.Fatalf("connect_timeout = %q", v)
	}
	if v, _ := propText(s, "stringProp", "HTTPSampler.response_timeout"); v != "30000" {
		t.Fatalf("response_timeout = %q", v)
	}
}

func TestTimeoutNoneIsWrittenAsEmptyStringNotOmitted(t *testing.T) {
	// Empty string means infinite; JMeter writes an empty stringProp, so preserve that form.
	root := samplerPlan(t, &HttpRequest{Name: "G", Path: "/"}, nil)
	s := findTag(root, "HTTPSamplerProxy")
	for _, prop := range []string{"HTTPSampler.connect_timeout", "HTTPSampler.response_timeout"} {
		elems := namedElems(s, "stringProp", prop)
		if len(elems) != 1 {
			t.Fatalf("%s: phải có đúng 1 key, thấy %d", prop, len(elems))
		}
		if elems[0].TextOf() != "" {
			t.Fatalf("%s = %q, None phải ra chuỗi rỗng", prop, elems[0].TextOf())
		}
	}
}

func TestRedirectAndKeepalivePropsPresent(t *testing.T) {
	root := samplerPlan(t, &HttpRequest{
		Name: "G", Path: "/", FollowRedirects: true, UseKeepalive: true,
	}, nil)
	s := findTag(root, "HTTPSamplerProxy")
	for prop, want := range map[string]string{
		"HTTPSampler.follow_redirects": "true",
		"HTTPSampler.auto_redirects":   "false",
		"HTTPSampler.use_keepalive":    "true",
	} {
		if v, ok := propText(s, "boolProp", prop); !ok || v != want {
			t.Errorf("%s = %q (ok=%v), muốn %q", prop, v, ok, want)
		}
	}
}

func TestAutoRedirectsCanBeChosenInstead(t *testing.T) {
	root := samplerPlan(t, &HttpRequest{
		Name: "G", Path: "/", FollowRedirects: false, AutoRedirects: true,
	}, nil)
	s := findTag(root, "HTTPSamplerProxy")
	if v, _ := propText(s, "boolProp", "HTTPSampler.follow_redirects"); v != "false" {
		t.Fatalf("follow_redirects = %q", v)
	}
	if v, _ := propText(s, "boolProp", "HTTPSampler.auto_redirects"); v != "true" {
		t.Fatalf("auto_redirects = %q", v)
	}
}

func TestKeepaliveOff(t *testing.T) {
	root := samplerPlan(t, &HttpRequest{Name: "G", Path: "/", UseKeepalive: false}, nil)
	s := findTag(root, "HTTPSamplerProxy")
	if v, _ := propText(s, "boolProp", "HTTPSampler.use_keepalive"); v != "false" {
		t.Fatalf("use_keepalive = %q", v)
	}
}

func TestFollowAndAutoRedirectsTogetherRefused(t *testing.T) {
	r := &HttpRequest{Name: "G", Path: "/", FollowRedirects: true, AutoRedirects: true}
	err := r.Validate()
	if err == nil || !strings.Contains(err.Error(), "loại trừ") {
		t.Fatalf("err = %v, muốn chứa 'loại trừ'", err)
	}
}

func TestInvalidTimeoutValuesRefused(t *testing.T) {
	for _, v := range []int64{0, -1} {
		r := &HttpRequest{Name: "G", Path: "/", ConnectTimeoutMs: &v}
		if err := r.Validate(); err == nil {
			t.Fatalf("connect_timeout_ms=%d phải bị từ chối", v)
		}
		r = &HttpRequest{Name: "G", Path: "/", ResponseTimeoutMs: &v}
		if err := r.Validate(); err == nil {
			t.Fatalf("response_timeout_ms=%d phải bị từ chối", v)
		}
	}
}

func TestPreciseThroughputTimerProps(t *testing.T) {
	root := samplerPlan(t, &HttpRequest{Name: "G", Path: "/"}, []*TimerSpec{{
		Kind: "precise", ThroughputPerSec: 12.5, ThroughputPeriodSec: 60,
	}})
	tm := findTag(root, "PreciseThroughputTimer")
	if tm == nil {
		t.Fatal("không có PreciseThroughputTimer")
	}
	// TestBean properties are unprefixed.
	if got := tm.Get("guiclass"); got != "TestBeanGUI" {
		t.Fatalf("guiclass = %q", got)
	}
	if v, _ := propText(tm, "doubleProp", "throughput"); v != "12.5" {
		t.Fatalf("throughput = %q", v)
	}
	if v, _ := propText(tm, "intProp", "throughputPeriod"); v != "60" {
		t.Fatalf("throughputPeriod = %q", v)
	}
}

// --- Throughput Shaping Timer (jpgc-tst) --------------------------------------

func tstTimer(t *testing.T, root *xmlutil.Elem) *xmlutil.Elem {
	t.Helper()
	tm := findTag(root, TstClassName)
	if tm == nil {
		t.Fatal("không có VariableThroughputTimer")
	}
	return tm
}

func tstRows(tm *xmlutil.Elem) [][]string {
	var profile *xmlutil.Elem
	for _, e := range tm.Iter() {
		if e.Local() == "collectionProp" && e.Get("name") == "load_profile" {
			profile = e
			break
		}
	}
	if profile == nil {
		return nil
	}
	var rows [][]string
	for _, row := range profile.Children {
		if row.Local() != "collectionProp" {
			continue
		}
		var cells []string
		for _, c := range row.Children {
			if c.Local() == "stringProp" {
				cells = append(cells, c.TextOf())
			}
		}
		rows = append(rows, cells)
	}
	return rows
}

func TestThroughputShapingEmitterStructure(t *testing.T) {
	root := samplerPlan(t, &HttpRequest{Name: "G", Path: "/"}, []*TimerSpec{{
		Kind: "throughput_shaping",
		ThroughputShapingSteps: []*ThroughputShapingStep{
			{StartRps: 1, EndRps: 700, DurationSec: 60},
			{StartRps: 700, EndRps: 700, DurationSec: 120},
		},
	}})
	tm := tstTimer(t, root)
	if got := tm.Get("guiclass"); got != "kg.apc.jmeter.timers.VariableThroughputTimerGui" {
		t.Fatalf("guiclass = %q", got)
	}
	if got := tm.Get("testclass"); got != TstClassName {
		t.Fatalf("testclass = %q", got)
	}
	if got := tm.Get("testname"); got != "jp@gc - Throughput Shaping Timer" {
		t.Fatalf("testname = %q", got)
	}
	rows := tstRows(tm)
	if len(rows) != 2 {
		t.Fatalf("rows = %d", len(rows))
	}
	// Row 1: ramp 1->700 over 60s; row 2: hold 700 for 120s.
	if strings.Join(rows[0], ",") != "1,700,60" {
		t.Fatalf("row1 = %v", rows[0])
	}
	if strings.Join(rows[1], ",") != "700,700,120" {
		t.Fatalf("row2 = %v", rows[1])
	}
}

func TestThroughputShapingDecimalRps(t *testing.T) {
	root := samplerPlan(t, &HttpRequest{Name: "G", Path: "/"}, []*TimerSpec{{
		Kind: "throughput_shaping",
		ThroughputShapingSteps: []*ThroughputShapingStep{
			{StartRps: 0.5, EndRps: 12.5, DurationSec: 30},
		},
	}})
	rows := tstRows(tstTimer(t, root))
	if len(rows) != 1 || strings.Join(rows[0], ",") != "0.5,12.5,30" {
		t.Fatalf("rows = %v", rows)
	}
}

func TestThroughputShapingIntegerRpsNotFloatified(t *testing.T) {
	// Integers must be written as '50', not '50.0', matching how the plugin parses them.
	root := samplerPlan(t, &HttpRequest{Name: "G", Path: "/"}, []*TimerSpec{{
		Kind: "throughput_shaping",
		ThroughputShapingSteps: []*ThroughputShapingStep{
			{StartRps: 50, EndRps: 50, DurationSec: 60},
		},
	}})
	rows := tstRows(tstTimer(t, root))
	if len(rows) != 1 || rows[0][0] != "50" || rows[0][1] != "50" {
		t.Fatalf("rows = %v", rows)
	}
}

func TestThroughputShapingSiblingHashtree(t *testing.T) {
	// Each timer element must be followed immediately by an empty hashTree.
	root := samplerPlan(t, &HttpRequest{Name: "G", Path: "/"}, []*TimerSpec{{
		Kind: "throughput_shaping",
		ThroughputShapingSteps: []*ThroughputShapingStep{
			{StartRps: 10, EndRps: 10, DurationSec: 60},
		},
	}})
	for _, parent := range root.Iter() {
		kids := parent.Children
		for i, el := range kids {
			if el.Local() == TstClassName {
				if i+1 >= len(kids) || kids[i+1].Local() != "hashTree" {
					t.Fatalf("%s không có hashTree ngay sau", TstClassName)
				}
				if len(kids[i+1].Children) != 0 {
					t.Fatal("hashTree sau TST phải rỗng")
				}
				return
			}
		}
	}
	t.Fatal("VariableThroughputTimer không có trong cây")
}

func TestThroughputShapingRejectsEmptySteps(t *testing.T) {
	tm := &TimerSpec{Kind: "throughput_shaping"}
	err := tm.Validate()
	if err == nil || !strings.Contains(err.Error(), "không được rỗng") {
		t.Fatalf("err = %v, muốn 'không được rỗng'", err)
	}
}

func TestThroughputShapingRejectsAllZero(t *testing.T) {
	tm := &TimerSpec{Kind: "throughput_shaping",
		ThroughputShapingSteps: []*ThroughputShapingStep{
			{StartRps: 0, EndRps: 0, DurationSec: 60},
		}}
	err := tm.Validate()
	if err == nil || !strings.Contains(err.Error(), "ít nhất một target RPS > 0") {
		t.Fatalf("err = %v", err)
	}
}

func TestThroughputShapingStepValidation(t *testing.T) {
	cases := []struct {
		step *ThroughputShapingStep
		want string
	}{
		{&ThroughputShapingStep{StartRps: 1, EndRps: 1, DurationSec: 0}, "duration_sec"},
		{&ThroughputShapingStep{StartRps: 1, EndRps: 1, DurationSec: -5}, "duration_sec"},
		{&ThroughputShapingStep{StartRps: -1, EndRps: 1, DurationSec: 60}, "start_rps"},
		{&ThroughputShapingStep{StartRps: 1, EndRps: math.Inf(1), DurationSec: 60}, "end_rps"},
	}
	for i, tc := range cases {
		if err := tc.step.Validate(); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("case %d: err = %v, muốn chứa %q", i, err, tc.want)
		}
	}
}
