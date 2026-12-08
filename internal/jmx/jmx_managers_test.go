package jmx

// Port of jmx tests from tests/test_managers_and_controllers.py covering three
// config managers (Cache / Auth / DNS) and four logic controllers (If / While /
// OnceOnly / Throughput). Wrong property names fail silently in JMeter by falling
// back to defaults.

import (
	"strings"
	"testing"

	"github.com/neko-labs-hq/mcp-jmeter/internal/xmlutil"
)

func mgrPlan(t *testing.T, o *BuildTestPlanOptions) *xmlutil.Elem {
	t.Helper()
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

func mgrBase() *BuildTestPlanOptions {
	return &BuildTestPlanOptions{
		PlanName: "T", Host: "example.com", Protocol: "https",
		ThreadGroups: []*ThreadGroupSpec{
			{NumThreads: 2, RampTimeSec: 2, Loops: 1, OnSampleError: "continue"},
		},
		Requests: []*HttpRequest{{Name: "G", Path: "/"}},
	}
}

func strptr(s string) *string { return &s }

// controllerAndChildTree returns (controller, immediate-sibling-hashTree), verifying
// placement since wrapped samplers must live inside the following hashTree.
func controllerAndChildTree(t *testing.T, root *xmlutil.Elem, tag string) (*xmlutil.Elem, *xmlutil.Elem) {
	t.Helper()
	for _, parent := range root.Iter() {
		kids := parent.Children
		for i, el := range kids {
			if el.Local() == tag {
				if i+1 >= len(kids) {
					t.Fatalf("%s phải có hashTree theo sau", tag)
				}
				if kids[i+1].Local() != "hashTree" {
					t.Fatalf("%s: sibling sau phải là hashTree, thấy %s", tag, kids[i+1].Local())
				}
				return el, kids[i+1]
			}
		}
	}
	return nil, nil
}

// --- HTTP Cache Manager -------------------------------------------------------

func TestCacheManagerMixedPrefixPropertyNames(t *testing.T) {
	// clearEachIteration/useExpires/maxSize are unprefixed; controlledByThread is prefixed.
	o := mgrBase()
	o.CacheManager = &CacheManagerSpec{
		ClearEachIteration: true, UseExpires: false,
		ControlledByThreadGroup: true, MaxSize: 1000,
	}
	root := mgrPlan(t, o)
	cm := findTag(root, "CacheManager")
	if cm == nil {
		t.Fatal("không có CacheManager")
	}
	if got := cm.Get("guiclass"); got != "CacheManagerGui" {
		t.Fatalf("guiclass = %q", got)
	}
	if got := cm.Get("testclass"); got != "CacheManager" {
		t.Fatalf("testclass = %q", got)
	}
	for prop, want := range map[string]string{
		"clearEachIteration":              "true",
		"useExpires":                      "false",
		"CacheManager.controlledByThread": "true",
	} {
		var tag string
		if prop == "CacheManager.controlledByThread" {
			tag = "boolProp"
		} else {
			tag = "boolProp"
		}
		if v, ok := propText(cm, tag, prop); !ok || v != want {
			t.Errorf("%s = %q (ok=%v), muốn %q", prop, v, ok, want)
		}
	}
	if v, ok := propText(cm, "intProp", "maxSize"); !ok || v != "1000" {
		t.Fatalf("maxSize = %q (ok=%v)", v, ok)
	}
}

func TestCacheManagerDefaults(t *testing.T) {
	o := mgrBase()
	o.CacheManager = &CacheManagerSpec{}
	root := mgrPlan(t, o)
	cm := findTag(root, "CacheManager")
	if cm == nil {
		t.Fatal("không có CacheManager")
	}
	// Python defaults (clear=False, use_expires=True, max_size=5000) are set by
	// server builders; raw specs use zero-values. The jmx layer only checks key presence.
	for _, prop := range []string{"clearEachIteration", "useExpires"} {
		if _, ok := propText(cm, "boolProp", prop); !ok {
			t.Errorf("thiếu boolProp %s", prop)
		}
	}
	if _, ok := propText(cm, "intProp", "maxSize"); !ok {
		t.Error("thiếu intProp maxSize")
	}
}

func TestCacheManagerNegativeMaxSizeRefused(t *testing.T) {
	c := &CacheManagerSpec{MaxSize: -1}
	if err := c.Validate(); err == nil {
		t.Fatal("max_size=-1 phải bị từ chối")
	}
}

func TestNoCacheManagerWhenAbsent(t *testing.T) {
	root := mgrPlan(t, mgrBase())
	if findTag(root, "CacheManager") != nil {
		t.Fatal("không đặt cache_manager thì không được có CacheManager")
	}
}

// --- HTTP Authorization Manager ----------------------------------------------

func TestAuthManagerStructureAndMechanismByName(t *testing.T) {
	o := mgrBase()
	o.AuthManager = &AuthManagerSpec{Authorizations: []*AuthorizationSpec{{
		Url: "https://api.x/", Username: "u", Password: "p",
		Domain: "d", Realm: "r", Mechanism: "DIGEST",
	}}}
	root := mgrPlan(t, o)
	am := findTag(root, "AuthManager")
	if am == nil {
		t.Fatal("không có AuthManager")
	}
	if got := am.Get("guiclass"); got != "AuthPanel" {
		t.Fatalf("guiclass = %q", got)
	}
	if len(namedElems(am, "collectionProp", "AuthManager.auth_list")) == 0 {
		t.Fatal("thiếu collectionProp AuthManager.auth_list")
	}
	var item *xmlutil.Elem
	for _, e := range am.Iter() {
		if e.Local() == "elementProp" && e.Get("elementType") == "Authorization" {
			item = e
			break
		}
	}
	if item == nil {
		t.Fatal("thiếu elementProp Authorization")
	}
	if got := item.Get("name"); got != "" {
		t.Fatalf("elementProp name = %q, SaveService ghi rỗng", got)
	}
	for prop, want := range map[string]string{
		"Authorization.url":       "https://api.x/",
		"Authorization.username":  "u",
		"Authorization.password":  "p",
		"Authorization.domain":    "d",
		"Authorization.realm":     "r",
		"Authorization.mechanism": "DIGEST",
	} {
		if v, ok := propText(item, "stringProp", prop); !ok || v != want {
			t.Errorf("%s = %q (ok=%v), muốn %q", prop, v, ok, want)
		}
	}
}

func TestAuthManagerClearAndControlledPrefixedKeys(t *testing.T) {
	o := mgrBase()
	o.AuthManager = &AuthManagerSpec{
		Authorizations:          []*AuthorizationSpec{{Url: "https://a/"}},
		ClearEachIteration:      true,
		ControlledByThreadGroup: true,
	}
	root := mgrPlan(t, o)
	am := findTag(root, "AuthManager")
	if v, _ := propText(am, "boolProp", "AuthManager.clearEachIteration"); v != "true" {
		t.Fatalf("clearEachIteration = %q", v)
	}
	if v, _ := propText(am, "boolProp", "AuthManager.controlledByThreadGroup"); v != "true" {
		t.Fatalf("controlledByThreadGroup = %q", v)
	}
}

func TestAuthManagerEmptyRefused(t *testing.T) {
	a := &AuthManagerSpec{}
	if err := a.Validate(); err == nil {
		t.Fatal("AuthManager rỗng phải bị từ chối")
	}
}

func TestAuthorizationBadMechanismRefused(t *testing.T) {
	a := &AuthorizationSpec{Url: "https://a/", Mechanism: "OAUTH"}
	if err := a.Validate(); err == nil {
		t.Fatal("mechanism OAUTH phải bị từ chối")
	}
}

func TestAuthorizationEmptyURLRefused(t *testing.T) {
	a := &AuthorizationSpec{Url: "   ", Mechanism: "BASIC"}
	if err := a.Validate(); err == nil {
		t.Fatal("url rỗng phải bị từ chối")
	}
}

// --- DNS Cache Manager ---------------------------------------------------------

func TestDnsCacheManagerCustomResolverOnWithHosts(t *testing.T) {
	o := mgrBase()
	o.DnsCacheManager = &DnsCacheManagerSpec{
		StaticHosts:        []*StaticHostSpec{{Name: "api.local", Address: "10.0.0.5"}},
		ClearEachIteration: true,
	}
	root := mgrPlan(t, o)
	dns := findTag(root, "DNSCacheManager")
	if dns == nil {
		t.Fatal("không có DNSCacheManager")
	}
	if got := dns.Get("guiclass"); got != "DNSCachePanel" {
		t.Fatalf("guiclass = %q", got)
	}
	if len(namedElems(dns, "collectionProp", "DNSCacheManager.servers")) == 0 {
		t.Fatal("servers collectionProp phải luôn có mặt, rỗng")
	}
	if v, _ := propText(dns, "boolProp", "DNSCacheManager.clearEachIteration"); v != "true" {
		t.Fatalf("clearEachIteration = %q", v)
	}
	if v, _ := propText(dns, "boolProp", "DNSCacheManager.isCustomResolver"); v != "true" {
		t.Fatalf("isCustomResolver = %q", v)
	}
	var item *xmlutil.Elem
	for _, e := range dns.Iter() {
		if e.Local() == "elementProp" && e.Get("elementType") == "StaticHost" {
			item = e
			break
		}
	}
	if item == nil {
		t.Fatal("thiếu elementProp StaticHost")
	}
	if got := item.Get("name"); got != "api.local" {
		t.Fatalf("elementProp name = %q", got)
	}
	if v, _ := propText(item, "stringProp", "StaticHost.Name"); v != "api.local" {
		t.Fatalf("StaticHost.Name = %q", v)
	}
	if v, _ := propText(item, "stringProp", "StaticHost.Address"); v != "10.0.0.5" {
		t.Fatalf("StaticHost.Address = %q", v)
	}
}

func TestDnsCacheManagerCustomResolverOffWithoutHosts(t *testing.T) {
	o := mgrBase()
	o.DnsCacheManager = &DnsCacheManagerSpec{}
	root := mgrPlan(t, o)
	dns := findTag(root, "DNSCacheManager")
	if v, _ := propText(dns, "boolProp", "DNSCacheManager.isCustomResolver"); v != "false" {
		t.Fatalf("isCustomResolver = %q", v)
	}
}

func TestDnsCacheManagerDuplicateHostRefused(t *testing.T) {
	d := &DnsCacheManagerSpec{StaticHosts: []*StaticHostSpec{
		{Name: "a", Address: "1.1.1.1"},
		{Name: "a", Address: "2.2.2.2"},
	}}
	if err := d.Validate(); err == nil {
		t.Fatal("host trùng phải bị từ chối")
	}
}

// --- Logic controllers ---------------------------------------------------------

func TestIfControllerWrapsRequestsInFollowingHashtree(t *testing.T) {
	cond := "${__jexl3(${c}==200)}"
	o := mgrBase()
	o.LogicControllers = []*LogicControllerSpec{{
		Kind: "if", Condition: &cond, UseExpression: true,
		Requests: []*HttpRequest{{Name: "Inside", Path: "/x"}},
	}}
	root := mgrPlan(t, o)
	ctrl, child := controllerAndChildTree(t, root, "IfController")
	if ctrl == nil {
		t.Fatal("không có IfController")
	}
	if got := ctrl.Get("guiclass"); got != "IfControllerPanel" {
		t.Fatalf("guiclass = %q", got)
	}
	if v, _ := propText(ctrl, "stringProp", "IfController.condition"); v != cond {
		t.Fatalf("condition = %q", v)
	}
	if v, _ := propText(ctrl, "boolProp", "IfController.evaluateAll"); v != "false" {
		t.Fatalf("evaluateAll = %q", v)
	}
	if v, _ := propText(ctrl, "boolProp", "IfController.useExpression"); v != "true" {
		t.Fatalf("useExpression = %q", v)
	}
	if child.Find(".//HTTPSamplerProxy") == nil {
		t.Fatal("sampler Inside phải nằm trong hashTree sau IfController")
	}
	var names []string
	for _, s := range child.Iter() {
		if s.Local() == "HTTPSamplerProxy" {
			names = append(names, s.Get("testname"))
		}
	}
	if len(names) != 1 || names[0] != "Inside" {
		t.Fatalf("sampler trong if = %v", names)
	}
}

func TestWhileControllerConditionWritten(t *testing.T) {
	cond := "${__jexl3(${more})}"
	o := mgrBase()
	o.LogicControllers = []*LogicControllerSpec{{
		Kind: "while", Condition: &cond,
		Requests: []*HttpRequest{{Name: "W", Path: "/w"}},
	}}
	root := mgrPlan(t, o)
	ctrl, child := controllerAndChildTree(t, root, "WhileController")
	if ctrl == nil {
		t.Fatal("không có WhileController")
	}
	if got := ctrl.Get("guiclass"); got != "WhileControllerGui" {
		t.Fatalf("guiclass = %q", got)
	}
	if v, _ := propText(ctrl, "stringProp", "WhileController.condition"); v != cond {
		t.Fatalf("condition = %q", v)
	}
	found := false
	for _, s := range child.Iter() {
		if s.Local() == "HTTPSamplerProxy" && s.Get("testname") == "W" {
			found = true
		}
	}
	if !found {
		t.Fatal("sampler W phải nằm trong hashTree sau WhileController")
	}
}

func TestOnceOnlyControllerHasNoProperties(t *testing.T) {
	o := mgrBase()
	o.LogicControllers = []*LogicControllerSpec{{
		Kind:     "once",
		Requests: []*HttpRequest{{Name: "O", Path: "/o"}},
	}}
	root := mgrPlan(t, o)
	ctrl, child := controllerAndChildTree(t, root, "OnceOnlyController")
	if ctrl == nil {
		t.Fatal("không có OnceOnlyController")
	}
	if got := ctrl.Get("guiclass"); got != "OnceOnlyControllerGui" {
		t.Fatalf("guiclass = %q", got)
	}
	if len(ctrl.Children) != 0 {
		t.Fatalf("OnceOnly không có property nào, thấy %d children", len(ctrl.Children))
	}
	found := false
	for _, s := range child.Iter() {
		if s.Local() == "HTTPSamplerProxy" && s.Get("testname") == "O" {
			found = true
		}
	}
	if !found {
		t.Fatal("sampler O phải nằm trong hashTree sau OnceOnlyController")
	}
}

func TestThroughputControllerPercentIsFullFloatProperty(t *testing.T) {
	o := mgrBase()
	o.LogicControllers = []*LogicControllerSpec{{
		Kind: "throughput", Style: "percent", Throughput: 50.0,
		Requests: []*HttpRequest{{Name: "Tp", Path: "/t"}},
	}}
	root := mgrPlan(t, o)
	ctrl, _ := controllerAndChildTree(t, root, "ThroughputController")
	if ctrl == nil {
		t.Fatal("không có ThroughputController")
	}
	if got := ctrl.Get("guiclass"); got != "ThroughputControllerGui" {
		t.Fatalf("guiclass = %q", got)
	}
	if v, _ := propText(ctrl, "intProp", "ThroughputController.style"); v != "1" {
		t.Fatalf("style = %q", v)
	}
	if v, _ := propText(ctrl, "boolProp", "ThroughputController.perThread"); v != "false" {
		t.Fatalf("perThread = %q", v)
	}
	// percentThroughput is a full <FloatProperty> element, NOT a floatProp.
	if len(namedElems(ctrl, "floatProp", "ThroughputController.percentThroughput")) != 0 {
		t.Fatal("percentThroughput không được là floatProp")
	}
	var fp *xmlutil.Elem
	for _, e := range ctrl.Children {
		if e.Local() == "FloatProperty" {
			fp = e
			break
		}
	}
	if fp == nil {
		t.Fatal("percentThroughput phải là <FloatProperty>")
	}
	texts := map[string]string{}
	for _, c := range fp.Children {
		texts[c.Local()] = c.TextOf()
	}
	if texts["name"] != "ThroughputController.percentThroughput" {
		t.Fatalf("FloatProperty name = %q", texts["name"])
	}
	if texts["value"] != "50.0" {
		t.Fatalf("FloatProperty value = %q", texts["value"])
	}
	if texts["savedValue"] != "0.0" {
		t.Fatalf("FloatProperty savedValue = %q", texts["savedValue"])
	}
}

func TestThroughputControllerCountStyleUsesMaxThroughput(t *testing.T) {
	o := mgrBase()
	o.LogicControllers = []*LogicControllerSpec{{
		Kind: "throughput", Style: "count", Throughput: 3, PerThread: true,
		Requests: []*HttpRequest{{Name: "Tp", Path: "/t"}},
	}}
	root := mgrPlan(t, o)
	ctrl, _ := controllerAndChildTree(t, root, "ThroughputController")
	if ctrl == nil {
		t.Fatal("không có ThroughputController")
	}
	if v, _ := propText(ctrl, "intProp", "ThroughputController.style"); v != "0" {
		t.Fatalf("style = %q", v)
	}
	if v, _ := propText(ctrl, "boolProp", "ThroughputController.perThread"); v != "true" {
		t.Fatalf("perThread = %q", v)
	}
	if v, _ := propText(ctrl, "intProp", "ThroughputController.maxThroughput"); v != "3" {
		t.Fatalf("maxThroughput = %q", v)
	}
}

func TestLogicControllerEmptyRequestsRefused(t *testing.T) {
	c := &LogicControllerSpec{Kind: "if", Condition: strptr("x")}
	if err := c.Validate(); err == nil {
		t.Fatal("controller rỗng phải bị từ chối")
	}
}

func TestIfControllerMissingConditionRefused(t *testing.T) {
	c := &LogicControllerSpec{Kind: "if",
		Requests: []*HttpRequest{{Name: "G", Path: "/"}}}
	if err := c.Validate(); err == nil {
		t.Fatal("if thiếu condition phải bị từ chối")
	}
}

func TestThroughputPercentAbove100Refused(t *testing.T) {
	c := &LogicControllerSpec{Kind: "throughput", Style: "percent", Throughput: 150,
		Requests: []*HttpRequest{{Name: "G", Path: "/"}}}
	if err := c.Validate(); err == nil {
		t.Fatal("percent > 100 phải bị từ chối")
	}
}

func TestFlatRequestsAndControllersCoexist(t *testing.T) {
	o := mgrBase()
	o.Requests = []*HttpRequest{{Name: "Flat", Path: "/flat"}}
	o.LogicControllers = []*LogicControllerSpec{{
		Kind: "if", Condition: strptr("true"),
		Requests: []*HttpRequest{{Name: "Wrapped", Path: "/w"}},
	}}
	root := mgrPlan(t, o)
	var names []string
	for _, s := range findAllTag(root, "HTTPSamplerProxy") {
		names = append(names, s.Get("testname"))
	}
	joined := strings.Join(names, ",")
	if !strings.Contains(joined, "Flat") || !strings.Contains(joined, "Wrapped") {
		t.Fatalf("sampler = %v", names)
	}
}

func TestControllerOnlyPlanIsAllowed(t *testing.T) {
	o := mgrBase()
	o.Requests = nil
	o.LogicControllers = []*LogicControllerSpec{{
		Kind: "if", Condition: strptr("true"),
		Requests: []*HttpRequest{{Name: "Wrapped", Path: "/w"}},
	}}
	root := mgrPlan(t, o)
	var names []string
	for _, s := range findAllTag(root, "HTTPSamplerProxy") {
		names = append(names, s.Get("testname"))
	}
	if len(names) != 1 || names[0] != "Wrapped" {
		t.Fatalf("sampler = %v", names)
	}
}
