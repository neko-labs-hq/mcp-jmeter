package jmx

// Port of tests/test_jmx_thread_cap.py and the jmx tests from tests/test_validation_plan.py.

import (
	"strings"
	"testing"

	"github.com/neko-labs-hq/mcp-jmeter/internal/xmlutil"
)

// --- num_threads cap ----------------------------------------------------------

func TestThreadCapDefaultIs500(t *testing.T) {
	t.Setenv("JMETER_MCP_MAX_THREADS", "")
	// Empty value -> Atoi fails -> default 500. t.Setenv("") sets an empty env
	// var (cannot unset directly), and Atoi("") still falls back to 500.
	g := &ThreadGroupSpec{NumThreads: 501, RampTimeSec: 1, Loops: 1, OnSampleError: "continue"}
	err := g.Validate()
	if err == nil || !strings.Contains(err.Error(), "500") {
		t.Fatalf("err = %v, muốn chứa '500'", err)
	}
	g.NumThreads = 500
	if err := g.Validate(); err != nil {
		t.Fatalf("500 phải hợp lệ: %v", err)
	}
}

func TestThreadCapErrorMentionsEnv(t *testing.T) {
	t.Setenv("JMETER_MCP_MAX_THREADS", "3")
	g := &ThreadGroupSpec{NumThreads: 4, RampTimeSec: 1, Loops: 1, OnSampleError: "continue"}
	err := g.Validate()
	if err == nil || !strings.Contains(err.Error(), "vượt trần 3") {
		t.Fatalf("err = %v, muốn 'vượt trần 3'", err)
	}
	if err == nil || !strings.Contains(err.Error(), "JMETER_MCP_MAX_THREADS") {
		t.Fatalf("err = %v, muốn nêu env", err)
	}
	g.NumThreads = 3
	if err := g.Validate(); err != nil {
		t.Fatalf("3 phải hợp lệ: %v", err)
	}
}

func TestThreadCapInvalidEnvFallsBackToDefault(t *testing.T) {
	t.Setenv("JMETER_MCP_MAX_THREADS", "not-a-number")
	if got := MaxThreads(); got != 500 {
		t.Fatalf("MaxThreads = %d, muốn 500", got)
	}
}

func TestThreadCapNonPositiveEnvFallsBackToDefault(t *testing.T) {
	// 0 or negative values must fall back to default 500 rather than clamping to 1.
	for _, raw := range []string{"0", "-5"} {
		t.Setenv("JMETER_MCP_MAX_THREADS", raw)
		if got := MaxThreads(); got != 500 {
			t.Fatalf("MaxThreads(%q) = %d, muốn 500", raw, got)
		}
	}
}

// --- BuildValidationPlan -------------------------------------------------------

func validationPlan(t *testing.T, o *BuildTestPlanOptions) string {
	t.Helper()
	xmlText, err := BuildTestPlan(o)
	if err != nil {
		t.Fatalf("BuildTestPlan: %v", err)
	}
	out, err := BuildValidationPlan(xmlText, false)
	if err != nil {
		t.Fatalf("BuildValidationPlan: %v", err)
	}
	return out
}

func vText(e *xmlutil.Elem, name string) string {
	for _, c := range e.Children {
		if c.Get("name") == name {
			return c.TextOf()
		}
	}
	return ""
}

func TestValidationBoundsEveryStandardGroupAndDisablesTimers(t *testing.T) {
	source := &BuildTestPlanOptions{
		PlanName: "Validation", Host: "127.0.0.1", Protocol: "https",
		ThreadGroups: []*ThreadGroupSpec{
			{Name: "Load", NumThreads: 25, RampTimeSec: 60, Loops: -1,
				DurationSec: intptr64(600), OnSampleError: "continue"},
			{Name: "Second", NumThreads: 10, RampTimeSec: 20, Loops: 8,
				DurationSec: intptr64(300), StartupDelaySec: 90,
				OnSampleError: "continue"},
		},
		Requests: []*HttpRequest{{Name: "request", Path: "/"}},
		Timers:   []*TimerSpec{{Kind: "constant", DelayMs: 5000}},
	}
	out := validationPlan(t, source)
	root, err := xmlutil.Parse([]byte(out))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	groups := findAllTag(root, "ThreadGroup")
	if len(groups) != 2 {
		t.Fatalf("groups = %d", len(groups))
	}
	for _, g := range groups {
		if v := vText(g, "ThreadGroup.num_threads"); v != "1" {
			t.Errorf("num_threads = %q", v)
		}
		if v := vText(g, "ThreadGroup.ramp_time"); v != "0" {
			t.Errorf("ramp_time = %q", v)
		}
		if v := vText(g, "ThreadGroup.scheduler"); v != "false" {
			t.Errorf("scheduler = %q", v)
		}
		if v := vText(g, "ThreadGroup.duration"); v != "" {
			t.Errorf("duration = %q", v)
		}
		if v := vText(g, "ThreadGroup.delay"); v != "0" {
			t.Errorf("delay = %q", v)
		}
		if v := vText(g, "ThreadGroup.delayedStart"); v != "false" {
			t.Errorf("delayedStart = %q", v)
		}
		loop := g.Find("./elementProp[@name='ThreadGroup.main_controller']")
		if loop == nil {
			t.Error("thiếu main_controller")
			continue
		}
		if v := vText(loop, "LoopController.loops"); v != "1" {
			t.Errorf("loops = %q", v)
		}
		if v := vText(loop, "LoopController.continue_forever"); v != "false" {
			t.Errorf("continue_forever = %q", v)
		}
	}
	var timers []*xmlutil.Elem
	for _, e := range root.Iter() {
		if strings.HasSuffix(e.Local(), "Timer") {
			timers = append(timers, e)
		}
	}
	if len(timers) == 0 {
		t.Fatal("phải còn timer (disabled)")
	}
	for _, tm := range timers {
		if tm.Get("enabled") != "false" {
			t.Errorf("timer %s enabled = %q", tm.Local(), tm.Get("enabled"))
		}
	}
	plan := findTag(root, "TestPlan")
	if v := vText(plan, "TestPlan.serialize_threadgroups"); v != "true" {
		t.Fatalf("serialize_threadgroups = %q", v)
	}
}

func TestValidationConvertsOpenModelInPlaceAndKeepsSamplerTree(t *testing.T) {
	xmlText, err := BuildTestPlan(&BuildTestPlanOptions{
		PlanName: "Open", Host: "127.0.0.1", Protocol: "https",
		OpenModelGroups: []*OpenModelThreadGroupSpec{{
			Schedule: "rate(20/sec) even_arrivals(10 min)", OnSampleError: "continue",
		}},
		Requests: []*HttpRequest{{Name: "request", Path: "/"}},
	})
	if err != nil {
		t.Fatalf("BuildTestPlan: %v", err)
	}
	out, err := BuildValidationPlan(xmlText, false)
	if err != nil {
		t.Fatalf("BuildValidationPlan: %v", err)
	}
	root, err := xmlutil.Parse([]byte(out))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if findTag(root, "OpenModelThreadGroup") != nil {
		t.Fatal("OpenModelThreadGroup phải được chuyển thành ThreadGroup")
	}
	group := findTag(root, "ThreadGroup")
	if group == nil {
		t.Fatal("thiếu ThreadGroup")
	}
	if v := vText(group, "ThreadGroup.num_threads"); v != "1" {
		t.Fatalf("num_threads = %q", v)
	}
	planTree := root.Find("./hashTree/hashTree")
	if planTree == nil {
		t.Fatal("thiếu plan tree")
	}
	kids := planTree.Children
	idx := -1
	for i, c := range kids {
		if c == group {
			idx = i
		}
	}
	if idx < 0 || idx+1 >= len(kids) || kids[idx+1].Local() != "hashTree" {
		t.Fatal("sampler tree sau group bị mất")
	}
	if kids[idx+1].Find(".//HTTPSamplerProxy") == nil {
		t.Fatal("sampler phải được giữ trong group tree")
	}
}

func componentPlan(component string) string {
	return `<?xml version="1.0" encoding="UTF-8"?>
<jmeterTestPlan version="1.2" properties="5.0" jmeter="5.6.3">
  <hashTree>
    <TestPlan testclass="TestPlan" testname="T" enabled="true"/>
    <hashTree>
      <ThreadGroup testclass="ThreadGroup" testname="TG" enabled="true"/>
      <hashTree>
        ` + component + `
        <hashTree/>
      </hashTree>
    </hashTree>
  </hashTree>
</jmeterTestPlan>
`
}

func TestValidationRejectsUnboundedOrExecutableComponents(t *testing.T) {
	for _, tc := range []struct {
		component string
		want      string
	}{
		{`<WhileController testclass="WhileController" enabled="true"/>`, "controller"},
		{`<JSR223Sampler testclass="JSR223Sampler" enabled="true"/>`, "code/script"},
		{`<JavaSampler testclass="JavaSampler" enabled="true"/>`, "HTTP sampler"},
		{`<SetupThreadGroup testclass="SetupThreadGroup" enabled="true"/>`, "thread group"},
	} {
		_, err := BuildValidationPlan(componentPlan(tc.component), false)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("component %s: err = %v, muốn chứa %q", tc.component[:40], err, tc.want)
		}
	}
}

func TestValidationRejectsIfControllerJavaScriptMode(t *testing.T) {
	for _, component := range []string{
		`<IfController testclass="IfController" enabled="true"/>`,
		`<IfController testclass="IfController" enabled="true">` +
			`<boolProp name="IfController.useExpression">false</boolProp></IfController>`,
	} {
		_, err := BuildValidationPlan(componentPlan(component), false)
		if err == nil || !strings.Contains(err.Error(), "expression mode") {
			t.Fatalf("component: err = %v, muốn 'expression mode'", err)
		}
	}
}

func TestValidationIgnoresDisabledUnsafeComponent(t *testing.T) {
	out, err := BuildValidationPlan(componentPlan(
		`<JSR223Sampler testclass="JSR223Sampler" testname="off" enabled="false"/>`), false)
	if err != nil {
		t.Fatalf("BuildValidationPlan: %v", err)
	}
	root, err := xmlutil.Parse([]byte(out))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if el := findTag(root, "JSR223Sampler"); el == nil || el.Get("enabled") != "false" {
		t.Fatal("JSR223Sampler disabled phải được giữ nguyên")
	}
}

func TestValidationRejectsStateChangingMethodWithoutOptIn(t *testing.T) {
	o := &BuildTestPlanOptions{
		PlanName: "Validation", Host: "127.0.0.1", Protocol: "https",
		ThreadGroups: []*ThreadGroupSpec{
			{NumThreads: 1, RampTimeSec: 1, Loops: 1, OnSampleError: "continue"},
		},
		Requests: []*HttpRequest{{Name: "request", Path: "/", Method: "post"}},
	}
	xmlText, err := BuildTestPlan(o)
	if err != nil {
		t.Fatalf("BuildTestPlan: %v", err)
	}
	if _, err := BuildValidationPlan(xmlText, false); err == nil ||
		!strings.Contains(err.Error(), "POST") {
		t.Fatalf("err = %v, muốn chứa 'POST'", err)
	}
	out, err := BuildValidationPlan(xmlText, true)
	if err != nil {
		t.Fatalf("opt-in: %v", err)
	}
	root, err := xmlutil.Parse([]byte(out))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	s := findTag(root, "HTTPSamplerProxy")
	if v := vText(s, "HTTPSampler.method"); v != "POST" {
		t.Fatalf("method = %q", v)
	}
}

func TestValidationRejectsScriptFunctionHiddenInSamplerProperty(t *testing.T) {
	o := &BuildTestPlanOptions{
		PlanName: "Validation", Host: "127.0.0.1", Protocol: "https",
		ThreadGroups: []*ThreadGroupSpec{
			{NumThreads: 1, RampTimeSec: 1, Loops: 1, OnSampleError: "continue"},
		},
		Requests: []*HttpRequest{{
			Name: "request", Path: "/${__groovy(java.lang.System.exit(0))}",
		}},
	}
	xmlText, err := BuildTestPlan(o)
	if err != nil {
		t.Fatalf("BuildTestPlan: %v", err)
	}
	_, err = BuildValidationPlan(xmlText, false)
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "script") {
		t.Fatalf("err = %v, muốn chứa 'script'", err)
	}
}
