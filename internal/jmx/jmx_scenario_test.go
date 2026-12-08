package jmx

// Port of jmx tests from tests/test_scenario_groups.py covering mixed
// closed/open scenario_groups with per-group flow and config.

import (
	"strings"
	"testing"

	"github.com/neko-labs-hq/mcp-jmeter/internal/xmlutil"
)

func scenarioBuild(t *testing.T, scenarios []*ScenarioGroupSpec, o *BuildTestPlanOptions) *xmlutil.Elem {
	t.Helper()
	if o == nil {
		o = &BuildTestPlanOptions{}
	}
	o.PlanName = "Mixed"
	o.Host = "example.test"
	o.Protocol = "https"
	o.ScenarioGroups = scenarios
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

// groupTree returns the hashTree immediately following the element with testname=name in the plan tree.
func groupTree(t *testing.T, root *xmlutil.Elem, name string) *xmlutil.Elem {
	t.Helper()
	planTree := root.Find("./hashTree/hashTree")
	if planTree == nil {
		t.Fatal("thiếu plan hashTree")
	}
	kids := planTree.Children
	for i, el := range kids {
		if el.Get("testname") == name {
			if i+1 >= len(kids) || kids[i+1].Local() != "hashTree" {
				t.Fatalf("group %q thiếu hashTree đi kèm", name)
			}
			return kids[i+1]
		}
	}
	t.Fatalf("group not found: %s", name)
	return nil
}

func closedScenario(name string, extra func(*ScenarioGroupSpec)) *ScenarioGroupSpec {
	s := &ScenarioGroupSpec{
		Group: &ThreadGroupSpec{
			Name: name, NumThreads: 2, RampTimeSec: 1, Loops: 2,
			OnSampleError: "continue",
		},
		Requests: []*HttpRequest{{Name: "FLOW " + name, Path: "/"}},
	}
	if extra != nil {
		extra(s)
	}
	return s
}

func TestMixedScenarioGroupsEmitIndependentFlowsAndSetup(t *testing.T) {
	closed := &ScenarioGroupSpec{
		Group: &ThreadGroupSpec{
			Name: "Closed buyers", NumThreads: 2, RampTimeSec: 1, Loops: 2,
			OnSampleError: "continue",
		},
		Requests: []*HttpRequest{{Name: "BUY", Path: "/buy"}},
		LogicControllers: []*LogicControllerSpec{{
			Kind: "once", Name: strptr("Buyer setup"),
			Requests: []*HttpRequest{{Name: "BUY LOGIN", Path: "/login"}},
		}},
		DefaultHeaders:  map[string]string{"X-Flow": "closed"},
		UserVariables:   map[string]string{"role": "buyer"},
		CookieManager:   &CookieManagerSpec{Policy: "standard"},
		Timers:          []*TimerSpec{{Kind: "constant", DelayMs: 10}},
		Assertions:      []*AssertionSpec{{Kind: "duration", DurationMs: 1000}},
		TransactionName: strptr("BUYER FLOW"),
	}
	opened := &ScenarioGroupSpec{
		Group: &OpenModelThreadGroupSpec{
			Name:       "Open browsers",
			Schedule:   "rate(1/sec) even_arrivals(2 sec) rate(1/sec)",
			RandomSeed: 7, OnSampleError: "continue",
		},
		Requests:       []*HttpRequest{{Name: "BROWSE", Path: "/browse"}},
		DefaultHeaders: map[string]string{"X-Flow": "open"},
		UserVariables:  map[string]string{"role": "browser"},
	}
	for _, s := range []*ScenarioGroupSpec{closed, opened} {
		if err := s.Validate(); err != nil {
			t.Fatalf("scenario.Validate: %v", err)
		}
	}
	root := scenarioBuild(t, []*ScenarioGroupSpec{closed, opened}, nil)

	if v, _ := propText(findTag(root, "TestPlan"), "boolProp",
		"TestPlan.serialize_threadgroups"); v != "false" {
		t.Fatalf("serialize_threadgroups = %q", v)
	}
	if n := len(findAllTag(root, "ThreadGroup")); n != 1 {
		t.Fatalf("ThreadGroup count = %d", n)
	}
	if n := len(findAllTag(root, "OpenModelThreadGroup")); n != 1 {
		t.Fatalf("OpenModelThreadGroup count = %d", n)
	}

	closedTree := groupTree(t, root, "Closed buyers")
	openTree := groupTree(t, root, "Open browsers")
	var closedNames, openNames []string
	for _, s := range closedTree.Iter() {
		if s.Local() == "HTTPSamplerProxy" {
			closedNames = append(closedNames, s.Get("testname"))
		}
	}
	for _, s := range openTree.Iter() {
		if s.Local() == "HTTPSamplerProxy" {
			openNames = append(openNames, s.Get("testname"))
		}
	}
	if strings.Join(closedNames, ",") != "BUY,BUY LOGIN" {
		t.Fatalf("closed samplers = %v", closedNames)
	}
	if len(openNames) != 1 || openNames[0] != "BROWSE" {
		t.Fatalf("open samplers = %v", openNames)
	}
	if findTag(closedTree, "CookieManager") == nil {
		t.Error("closed group thiếu CookieManager")
	}
	if findTag(closedTree, "ConstantTimer") == nil {
		t.Error("closed group thiếu ConstantTimer")
	}
	if findTag(closedTree, "DurationAssertion") == nil {
		t.Error("closed group thiếu DurationAssertion")
	}
	if findTag(openTree, "CookieManager") != nil {
		t.Error("open group không được có CookieManager")
	}
	if findTag(openTree, "ConstantTimer") != nil {
		t.Error("open group không được có ConstantTimer")
	}

	headerVals := func(tree *xmlutil.Elem) []string {
		var out []string
		for _, e := range tree.Iter() {
			if e.Local() == "stringProp" && e.Get("name") == "Header.value" {
				out = append(out, e.TextOf())
			}
		}
		return out
	}
	if got := headerVals(closedTree); len(got) != 1 || got[0] != "closed" {
		t.Fatalf("closed headers = %v", got)
	}
	if got := headerVals(openTree); len(got) != 1 || got[0] != "open" {
		t.Fatalf("open headers = %v", got)
	}
	varVal := func(tree *xmlutil.Elem, key string) string {
		for _, e := range tree.Iter() {
			if e.Local() == "elementProp" && e.Get("name") == key &&
				e.Get("elementType") == "Argument" {
				for _, c := range e.Children {
					if c.Local() == "stringProp" && c.Get("name") == "Argument.value" {
						return c.TextOf()
					}
				}
			}
		}
		return ""
	}
	if v := varVal(closedTree, "role"); v != "buyer" {
		t.Fatalf("closed role = %q", v)
	}
	if v := varVal(openTree, "role"); v != "browser" {
		t.Fatalf("open role = %q", v)
	}

	tg := findTag(root, "ThreadGroup")
	if v, _ := propText(tg, "stringProp", "ThreadGroup.num_threads"); v != "2" {
		t.Fatalf("num_threads = %q", v)
	}
	for _, e := range root.Iter() {
		if e.Local() == "stringProp" && strings.Contains(e.Text, "__P(threads") {
			t.Fatal("scenario mode không được parameterize")
		}
	}
}

func TestScenarioGroupsRejectLegacyGroupOrFlowMix(t *testing.T) {
	scenario := &ScenarioGroupSpec{
		Group:    &ThreadGroupSpec{NumThreads: 1, RampTimeSec: 1, Loops: 1, OnSampleError: "continue"},
		Requests: []*HttpRequest{{Name: "SCENARIO", Path: "/"}},
	}
	if err := scenario.Validate(); err != nil {
		t.Fatalf("scenario hợp lệ: %v", err)
	}
	_, err := BuildTestPlan(&BuildTestPlanOptions{
		PlanName: "T", Host: "example.test", Protocol: "https",
		ThreadGroups: []*ThreadGroupSpec{
			{NumThreads: 1, RampTimeSec: 1, Loops: 1, OnSampleError: "continue"},
		},
		ScenarioGroups: []*ScenarioGroupSpec{scenario},
	})
	if err == nil || !strings.Contains(err.Error(), "legacy group/flow") {
		t.Fatalf("err = %v, muốn 'legacy group/flow'", err)
	}
	_, err = BuildTestPlan(&BuildTestPlanOptions{
		PlanName: "T", Host: "example.test", Protocol: "https",
		Requests:       []*HttpRequest{{Name: "LEGACY", Path: "/"}},
		ScenarioGroups: []*ScenarioGroupSpec{scenario},
	})
	if err == nil || !strings.Contains(err.Error(), "legacy group/flow") {
		t.Fatalf("err = %v, muốn 'legacy group/flow'", err)
	}
}

func TestScenarioGroupsRequireNonemptyGroupAndFlow(t *testing.T) {
	if _, err := BuildTestPlan(&BuildTestPlanOptions{
		PlanName: "Mixed", Host: "example.test", Protocol: "https",
		ScenarioGroups: []*ScenarioGroupSpec{},
	}); err == nil || !strings.Contains(err.Error(), "không rỗng") {
		t.Fatalf("err = %v, muốn 'không rỗng'", err)
	}
	s := &ScenarioGroupSpec{Group: &ThreadGroupSpec{}}
	if err := s.Validate(); err == nil || !strings.Contains(err.Error(), "ít nhất một HTTP request") {
		t.Fatalf("err = %v, muốn 'ít nhất một HTTP request'", err)
	}
}

func TestOpenScenarioRejectsRateTimerAndGlobalRateTimer(t *testing.T) {
	openGroup := &OpenModelThreadGroupSpec{
		Schedule: "rate(1/sec) even_arrivals(1 sec) rate(1/sec)", OnSampleError: "continue",
	}
	// rate timer inside an open scenario -> reject
	s := &ScenarioGroupSpec{
		Group:    openGroup,
		Requests: []*HttpRequest{{Name: "OPEN", Path: "/"}},
		Timers:   []*TimerSpec{{Kind: "precise", ThroughputPerSec: 1, ThroughputPeriodSec: 1}},
	}
	if err := s.Validate(); err == nil || !strings.Contains(err.Error(), "không đặt thêm") {
		t.Fatalf("err = %v, muốn 'không đặt thêm'", err)
	}
	// rate timer at plan scope with an open group -> reject
	scenario := &ScenarioGroupSpec{
		Group:    openGroup,
		Requests: []*HttpRequest{{Name: "OPEN", Path: "/"}},
	}
	if err := scenario.Validate(); err != nil {
		t.Fatalf("scenario hợp lệ: %v", err)
	}
	_, err := BuildTestPlan(&BuildTestPlanOptions{
		PlanName: "Mixed", Host: "example.test", Protocol: "https",
		ScenarioGroups: []*ScenarioGroupSpec{scenario},
		Timers:         []*TimerSpec{{Kind: "throughput", ThroughputPerMin: 60, CalcMode: "all active threads"}},
	})
	if err == nil || !strings.Contains(err.Error(), "Test Plan scope") {
		t.Fatalf("err = %v, muốn 'Test Plan scope'", err)
	}
}

func TestClosedScenariosAllowOneIndependentRateTimerEach(t *testing.T) {
	var scenarios []*ScenarioGroupSpec
	for i, name := range []string{"Closed 1", "Closed 2"} {
		s := &ScenarioGroupSpec{
			Group: &ThreadGroupSpec{
				Name: name, NumThreads: 1, RampTimeSec: 1, Loops: 1,
				OnSampleError: "continue",
			},
			Requests: []*HttpRequest{{Name: "FLOW " + name, Path: "/"}},
			Timers:   []*TimerSpec{{Kind: "precise", ThroughputPerSec: float64(i + 1), ThroughputPeriodSec: 1}},
		}
		if err := s.Validate(); err != nil {
			t.Fatalf("scenario %d: %v", i, err)
		}
		scenarios = append(scenarios, s)
	}
	root := scenarioBuild(t, scenarios, nil)
	if n := len(findAllTag(root, "PreciseThroughputTimer")); n != 2 {
		t.Fatalf("PreciseThroughputTimer count = %d", n)
	}
	for _, name := range []string{"Closed 1", "Closed 2"} {
		tree := groupTree(t, root, name)
		if findTag(tree, "PreciseThroughputTimer") == nil {
			t.Errorf("group %q thiếu PreciseThroughputTimer", name)
		}
	}
}

func TestGlobalAndGroupRateTimersDoNotStack(t *testing.T) {
	scenario := &ScenarioGroupSpec{
		Group: &ThreadGroupSpec{
			NumThreads: 1, RampTimeSec: 1, Loops: 1, OnSampleError: "continue",
		},
		Requests: []*HttpRequest{{Name: "FLOW", Path: "/"}},
		Timers:   []*TimerSpec{{Kind: "precise", ThroughputPerSec: 1, ThroughputPeriodSec: 1}},
	}
	if err := scenario.Validate(); err != nil {
		t.Fatalf("scenario hợp lệ: %v", err)
	}
	_, err := BuildTestPlan(&BuildTestPlanOptions{
		PlanName: "Mixed", Host: "example.test", Protocol: "https",
		ScenarioGroups: []*ScenarioGroupSpec{scenario},
		Timers:         []*TimerSpec{{Kind: "throughput", ThroughputPerMin: 60, CalcMode: "all active threads"}},
	})
	if err == nil || !strings.Contains(err.Error(), "Test Plan scope") {
		t.Fatalf("err = %v, muốn 'Test Plan scope'", err)
	}
}
