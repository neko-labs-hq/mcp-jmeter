package jmx

// Port of tests/test_jmx_elements.py covering 6 element families: assertion,
// extractor, CSV, cookie, open model, and transaction. Each test guards against
// a silent misconfiguration mode.

import (
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/neko-labs-hq/mcp-jmeter/internal/xmlutil"
)

func elemPlan(t *testing.T, o *BuildTestPlanOptions) *xmlutil.Elem {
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

// elemBase returns a minimal test plan for element tests (equivalent to Python's _plan()).
func elemBase() *BuildTestPlanOptions {
	return &BuildTestPlanOptions{
		PlanName:     "T",
		Host:         "example.com",
		Protocol:     "https",
		Parameterize: false,
		ThreadGroups: []*ThreadGroupSpec{
			{NumThreads: 5, RampTimeSec: 10, Loops: 1, OnSampleError: "continue"},
		},
		Requests: []*HttpRequest{{Name: "GET /home", Path: "/home"}},
	}
}

func respAssert(patterns ...string) *AssertionSpec {
	return &AssertionSpec{
		Kind: "response", FieldName: "body", Match: "contains", Patterns: patterns,
	}
}

// --- ResponseAssertion -----------------------------------------------------

func TestResponseAssertionUsesJmeterMisspelling(t *testing.T) {
	o := elemBase()
	o.Assertions = []*AssertionSpec{respAssert("success")}
	root := elemPlan(t, o)
	if len(namedElems(root, "collectionProp", "Asserion.test_strings")) == 0 {
		t.Fatal("phải dùng đúng typo 'Asserion' của JMeter")
	}
	if len(namedElems(root, "collectionProp", "Assertion.test_strings")) != 0 {
		t.Fatal("viết đúng chính tả sẽ làm assertion không kiểm gì")
	}
}

func TestResponseAssertionPatternsAreEmitted(t *testing.T) {
	o := elemBase()
	o.Assertions = []*AssertionSpec{respAssert("alpha", "beta")}
	root := elemPlan(t, o)
	coll := namedElems(root, "collectionProp", "Asserion.test_strings")[0]
	var pats []string
	for _, c := range coll.Children {
		if c.Local() == "stringProp" {
			pats = append(pats, c.TextOf())
		}
	}
	sort.Strings(pats)
	if len(pats) != 2 || pats[0] != "alpha" || pats[1] != "beta" {
		t.Fatalf("patterns = %v", pats)
	}
}

func TestAssertionTestTypeBits(t *testing.T) {
	for _, tc := range []struct {
		match           string
		negate, orLogic bool
		want            int
	}{
		{"matches", false, false, 1},
		{"contains", false, false, 2},
		{"equals", false, false, 8},
		{"substring", false, false, 16},
		{"contains", true, false, 2 | 4},
		{"contains", false, true, 2 | 32},
		{"equals", true, true, 8 | 4 | 32},
	} {
		o := elemBase()
		o.Assertions = []*AssertionSpec{{
			Kind: "response", FieldName: "body", Match: tc.match,
			Patterns: []string{"x"}, Negate: tc.negate, OrLogic: tc.orLogic,
		}}
		root := elemPlan(t, o)
		elems := namedElems(root, "intProp", "Assertion.test_type")
		if len(elems) == 0 {
			t.Fatalf("match=%q: không có Assertion.test_type", tc.match)
		}
		got, err := strconv.Atoi(strings.TrimSpace(elems[0].TextOf()))
		if err != nil {
			t.Fatalf("parse test_type %q: %v", elems[0].TextOf(), err)
		}
		if got != tc.want {
			t.Errorf("match=%q negate=%v or=%v: test_type=%d, muốn %d",
				tc.match, tc.negate, tc.orLogic, got, tc.want)
		}
	}
}

func TestAssertionFieldMapping(t *testing.T) {
	fields := []string{"body", "code", "message", "headers", "request_headers",
		"request_data", "url", "document"}
	for _, field := range fields {
		o := elemBase()
		o.Assertions = []*AssertionSpec{{
			Kind: "response", FieldName: field, Match: "contains", Patterns: []string{"x"},
		}}
		root := elemPlan(t, o)
		want := AssertFields[field]
		var found bool
		for _, e := range namedElems(root, "stringProp", "Assertion.test_field") {
			if e.TextOf() == want {
				found = true
			}
		}
		if !found {
			t.Errorf("field %q: không thấy test_field %q", field, want)
		}
	}
}

func TestAssertionRejectsEmptyPatterns(t *testing.T) {
	a := &AssertionSpec{Kind: "response", FieldName: "body", Match: "contains"}
	err := a.Validate()
	if err == nil || !strings.Contains(err.Error(), "không kiểm gì") {
		t.Fatalf("err = %v", err)
	}
}

func TestAssertionRejectsUnknownField(t *testing.T) {
	a := &AssertionSpec{Kind: "response", FieldName: "khong-ton-tai",
		Match: "contains", Patterns: []string{"x"}}
	if err := a.Validate(); err == nil {
		t.Fatal("field_name lạ phải bị từ chối")
	}
}

func TestAssumeSuccessIsWrittenWhenAsked(t *testing.T) {
	o := elemBase()
	o.Assertions = []*AssertionSpec{{
		Kind: "response", FieldName: "body", Match: "contains",
		Patterns: []string{"x"}, AssumeSuccess: true,
	}}
	root := elemPlan(t, o)
	elems := namedElems(root, "boolProp", "Assertion.assume_success")
	if len(elems) == 0 || elems[0].TextOf() != "true" {
		t.Fatalf("assume_success elems = %v", elems)
	}
}

// --- Duration / Size / JSONPath ---------------------------------------------

func TestDurationAssertion(t *testing.T) {
	o := elemBase()
	o.Assertions = []*AssertionSpec{{Kind: "duration", DurationMs: 800}}
	root := elemPlan(t, o)
	if findTag(root, "DurationAssertion") == nil {
		t.Fatal("không có DurationAssertion")
	}
	if v, ok := propText(findTag(root, "DurationAssertion"), "longProp",
		"DurationAssertion.duration"); !ok || v != "800" {
		t.Fatalf("duration = %q (ok=%v)", v, ok)
	}
}

func TestDurationAssertionRejectsZero(t *testing.T) {
	a := &AssertionSpec{Kind: "duration", DurationMs: 0}
	if err := a.Validate(); err == nil {
		t.Fatal("duration_ms=0 phải bị từ chối")
	}
}

func TestSizeAssertionOperatorOrdinals(t *testing.T) {
	for op, ordinal := range SizeOperators {
		o := elemBase()
		o.Assertions = []*AssertionSpec{{
			Kind: "size", SizeOperator: op, SizeBytes: 100,
		}}
		root := elemPlan(t, o)
		sa := findTag(root, "SizeAssertion")
		if sa == nil {
			t.Fatalf("op %q: không có SizeAssertion", op)
		}
		v, _ := propText(sa, "intProp", "SizeAssertion.operator")
		if v != strconv.Itoa(ordinal) {
			t.Errorf("op %q: operator = %q, muốn %d", op, v, ordinal)
		}
	}
}

func TestSizeAssertionUsesItsOwnTestFieldKey(t *testing.T) {
	o := elemBase()
	o.Assertions = []*AssertionSpec{{Kind: "size", SizeOperator: ">", SizeBytes: 1}}
	root := elemPlan(t, o)
	var found bool
	for _, e := range namedElems(root, "stringProp", "Assertion.test_field") {
		if e.TextOf() == "SizeAssertion.response_data" {
			found = true
		}
	}
	if !found {
		t.Fatal("SizeAssertion phải dùng 'SizeAssertion.response_data'")
	}
}

func TestSizeAssertionRejectsBadOperator(t *testing.T) {
	a := &AssertionSpec{Kind: "size", SizeOperator: "=>", SizeBytes: 1}
	if err := a.Validate(); err == nil {
		t.Fatal("size_operator '=>' phải bị từ chối")
	}
}

func TestJsonpathAssertionPropsAreUnprefixed(t *testing.T) {
	o := elemBase()
	expected := "ok"
	o.Assertions = []*AssertionSpec{{
		Kind: "jsonpath", JsonPath: "$.status", ExpectedValue: &expected,
	}}
	root := elemPlan(t, o)
	if v, _ := propText(findTag(root, "JSONPathAssertion"), "stringProp", "JSON_PATH"); v != "$.status" {
		t.Fatalf("JSON_PATH = %q", v)
	}
	if v, _ := propText(findTag(root, "JSONPathAssertion"), "stringProp", "EXPECTED_VALUE"); v != "ok" {
		t.Fatalf("EXPECTED_VALUE = %q", v)
	}
	if v, _ := propText(findTag(root, "JSONPathAssertion"), "boolProp", "JSONVALIDATION"); v != "true" {
		t.Fatalf("JSONVALIDATION = %q", v)
	}
}

func TestJsonpathWithoutExpectedValueOnlyChecksExistence(t *testing.T) {
	o := elemBase()
	o.Assertions = []*AssertionSpec{{Kind: "jsonpath", JsonPath: "$.token"}}
	root := elemPlan(t, o)
	if v, _ := propText(findTag(root, "JSONPathAssertion"), "boolProp", "JSONVALIDATION"); v != "false" {
		t.Fatalf("JSONVALIDATION = %q", v)
	}
}

func TestJsonpathRejectsEmptyPath(t *testing.T) {
	a := &AssertionSpec{Kind: "jsonpath", JsonPath: "  "}
	if err := a.Validate(); err == nil {
		t.Fatal("json_path rỗng phải bị từ chối")
	}
}

// --- Extractor --------------------------------------------------------------

func TestJsonExtractorProps(t *testing.T) {
	o := elemBase()
	o.Requests = []*HttpRequest{{
		Name: "Login", Path: "/login",
		Extractors: []*ExtractorSpec{{
			Kind: "json", RefName: "token", JsonPath: "$.token", MatchNumber: 1,
		}},
	}}
	root := elemPlan(t, o)
	if v, _ := propText(findTag(root, "JSONPostProcessor"), "stringProp",
		"JSONPostProcessor.referenceNames"); v != "token" {
		t.Fatalf("referenceNames = %q", v)
	}
	if v, _ := propText(findTag(root, "JSONPostProcessor"), "stringProp",
		"JSONPostProcessor.jsonPathExprs"); v != "$.token" {
		t.Fatalf("jsonPathExprs = %q", v)
	}
}

func TestRegexExtractorProps(t *testing.T) {
	o := elemBase()
	o.Requests = []*HttpRequest{{
		Name: "Login", Path: "/login",
		Extractors: []*ExtractorSpec{{
			Kind: "regex", RefName: "csrf", Regex: `name="csrf" value="(.+?)"`,
			MatchNumber: 1,
		}},
	}}
	root := elemPlan(t, o)
	re := findTag(root, "RegexExtractor")
	if re == nil {
		t.Fatal("không có RegexExtractor")
	}
	if v, _ := propText(re, "stringProp", "RegexExtractor.refname"); v != "csrf" {
		t.Fatalf("refname = %q", v)
	}
	// useHeaders is a stringProp "false", not a boolProp.
	if v, ok := propText(re, "stringProp", "RegexExtractor.useHeaders"); !ok || v != "false" {
		t.Fatalf("useHeaders = %q (ok=%v)", v, ok)
	}
}

func TestBoundaryExtractorProps(t *testing.T) {
	o := elemBase()
	o.Requests = []*HttpRequest{{
		Name: "P", Path: "/p",
		Extractors: []*ExtractorSpec{{
			Kind: "boundary", RefName: "v",
			LeftBoundary: "<id>", RightBoundary: "</id>", MatchNumber: 1,
		}},
	}}
	root := elemPlan(t, o)
	be := findTag(root, "BoundaryExtractor")
	if be == nil {
		t.Fatal("không có BoundaryExtractor")
	}
	if v, _ := propText(be, "stringProp", "BoundaryExtractor.lboundary"); v != "<id>" {
		t.Fatalf("lboundary = %q", v)
	}
	if v, _ := propText(be, "stringProp", "BoundaryExtractor.rboundary"); v != "</id>" {
		t.Fatalf("rboundary = %q", v)
	}
}

func TestExtractorRequiresRegex(t *testing.T) {
	e := &ExtractorSpec{Kind: "regex", RefName: "v", MatchNumber: 1}
	if err := e.Validate(); err == nil {
		t.Fatal("regex extractor thiếu regex phải bị từ chối")
	}
}

func TestExtractorRequiresABoundary(t *testing.T) {
	e := &ExtractorSpec{Kind: "boundary", RefName: "v", MatchNumber: 1}
	if err := e.Validate(); err == nil {
		t.Fatal("boundary extractor thiếu boundary phải bị từ chối")
	}
}

func TestExtractorRejectsEmptyRefName(t *testing.T) {
	e := &ExtractorSpec{Kind: "json", RefName: "  ", JsonPath: "$.x", MatchNumber: 1}
	if err := e.Validate(); err == nil {
		t.Fatal("ref_name rỗng phải bị từ chối")
	}
}

// --- CSV Data Set ------------------------------------------------------------

func TestCsvDataSetPropsAreUnprefixed(t *testing.T) {
	o := elemBase()
	o.CsvDataSets = []*CsvDataSetSpec{{
		Filename: "users.csv", VariableNames: "user,pass",
		FileEncoding: "UTF-8", Delimiter: ",", ShareMode: "all", Recycle: true,
	}}
	root := elemPlan(t, o)
	cs := findTag(root, "CSVDataSet")
	if cs == nil {
		t.Fatal("không có CSVDataSet")
	}
	if got := cs.Get("guiclass"); got != "TestBeanGUI" {
		t.Fatalf("guiclass = %q", got)
	}
	if v, _ := propText(cs, "stringProp", "filename"); v != "users.csv" {
		t.Fatalf("filename = %q", v)
	}
	if v, _ := propText(cs, "stringProp", "variableNames"); v != "user,pass" {
		t.Fatalf("variableNames = %q", v)
	}
	if v, _ := propText(cs, "boolProp", "recycle"); v != "true" {
		t.Fatalf("recycle = %q", v)
	}
}

func TestCsvShareModeTags(t *testing.T) {
	for mode, tag := range ShareModes {
		o := elemBase()
		o.CsvDataSets = []*CsvDataSetSpec{{
			Filename: "u.csv", ShareMode: mode,
			FileEncoding: "UTF-8", Delimiter: ",",
		}}
		root := elemPlan(t, o)
		if v, _ := propText(findTag(root, "CSVDataSet"), "stringProp", "shareMode"); v != tag {
			t.Errorf("mode %q: shareMode = %q, muốn %q", mode, v, tag)
		}
	}
}

func TestCsvRejectsRecyclePlusStopThread(t *testing.T) {
	c := &CsvDataSetSpec{Filename: "u.csv", ShareMode: "all", Recycle: true, StopThread: true}
	err := c.Validate()
	if err == nil || !strings.Contains(err.Error(), "mâu thuẫn") {
		t.Fatalf("err = %v, muốn chứa 'mâu thuẫn'", err)
	}
}

func TestCsvRejectsEmptyFilename(t *testing.T) {
	c := &CsvDataSetSpec{Filename: "", ShareMode: "all"}
	if err := c.Validate(); err == nil {
		t.Fatal("filename rỗng phải bị từ chối")
	}
}

func TestCsvRejectsBadShareMode(t *testing.T) {
	c := &CsvDataSetSpec{Filename: "u.csv", ShareMode: "everyone"}
	if err := c.Validate(); err == nil {
		t.Fatal("share_mode lạ phải bị từ chối")
	}
}

// --- Cookie Manager ----------------------------------------------------------

func TestCookieManager(t *testing.T) {
	o := elemBase()
	o.CookieManager = &CookieManagerSpec{ClearEachIteration: true, Policy: "standard"}
	root := elemPlan(t, o)
	if findTag(root, "CookieManager") == nil {
		t.Fatal("không có CookieManager")
	}
	cm := findTag(root, "CookieManager")
	if v, _ := propText(cm, "boolProp", "CookieManager.clearEachIteration"); v != "true" {
		t.Fatalf("clearEachIteration = %q", v)
	}
	if v, _ := propText(cm, "stringProp", "CookieManager.policy"); v != "standard" {
		t.Fatalf("policy = %q", v)
	}
}

func TestCookieManagerRejectsBadPolicy(t *testing.T) {
	c := &CookieManagerSpec{Policy: "khong-co"}
	if err := c.Validate(); err == nil {
		t.Fatal("policy lạ phải bị từ chối")
	}
}

// --- Open Model Thread Group -------------------------------------------------

func TestOpenModelPropNamesArePrefixed(t *testing.T) {
	o := elemBase()
	o.ThreadGroups = nil
	o.OpenModelGroups = []*OpenModelThreadGroupSpec{{
		Schedule: "rate(10/sec) even_arrivals(1 min)", RandomSeed: 42,
		OnSampleError: "continue",
	}}
	root := elemPlan(t, o)
	if findTag(root, "OpenModelThreadGroup") == nil {
		t.Fatal("không có OpenModelThreadGroup")
	}
	omg := findTag(root, "OpenModelThreadGroup")
	if v, ok := propText(omg, "stringProp", "OpenModelThreadGroup.schedule"); !ok ||
		v != "rate(10/sec) even_arrivals(1 min)" {
		t.Fatalf("schedule = %q (ok=%v)", v, ok)
	}
	if v, ok := propText(omg, "stringProp", "OpenModelThreadGroup.random_seed"); !ok || v != "42" {
		t.Fatalf("random_seed = %q (ok=%v)", v, ok)
	}
	if len(namedElems(root, "stringProp", "schedule")) != 0 {
		t.Fatal("tên không prefix là sai và sẽ chạy 0 thread")
	}
}

func TestOpenModelRequiresAPositiveRatePhase(t *testing.T) {
	g := &OpenModelThreadGroupSpec{Schedule: "even_arrivals(1 min)", OnSampleError: "continue"}
	err := g.Validate()
	if err == nil || !strings.Contains(err.Error(), "> 0 RPS") {
		t.Fatalf("err = %v, muốn chứa '> 0 RPS'", err)
	}
}

func TestOpenModelRejectsEmptySchedule(t *testing.T) {
	g := &OpenModelThreadGroupSpec{Schedule: "   ", OnSampleError: "continue"}
	if err := g.Validate(); err == nil {
		t.Fatal("schedule rỗng phải bị từ chối")
	}
}

func TestOpenModelCanCoexistWithClosedGroup(t *testing.T) {
	o := elemBase()
	o.OpenModelGroups = []*OpenModelThreadGroupSpec{{
		Schedule: "rate(5/sec) even_arrivals(30 s)", OnSampleError: "continue",
	}}
	root := elemPlan(t, o)
	if findTag(root, "ThreadGroup") == nil {
		t.Fatal("thiếu ThreadGroup")
	}
	if findTag(root, "OpenModelThreadGroup") == nil {
		t.Fatal("thiếu OpenModelThreadGroup")
	}
}

func TestPlanRequiresAtLeastOneGroup(t *testing.T) {
	o := elemBase()
	o.ThreadGroups = nil
	if _, err := BuildTestPlan(o); err == nil {
		t.Fatal("plan không group phải bị từ chối")
	}
}

// --- Transaction Controller ----------------------------------------------------

func TestTransactionControllerHasBothBoolProps(t *testing.T) {
	name := "Checkout"
	o := elemBase()
	o.TransactionName = &name
	root := elemPlan(t, o)
	tc := findTag(root, "TransactionController")
	if tc == nil || tc.Get("testname") != "Checkout" {
		t.Fatalf("TransactionController = %v", tc)
	}
	if v, _ := propText(tc, "boolProp", "TransactionController.parent"); v != "false" {
		t.Fatalf("parent = %q", v)
	}
	if v, _ := propText(tc, "boolProp", "TransactionController.includeTimers"); v != "false" {
		t.Fatalf("includeTimers = %q", v)
	}
}

func TestTransactionIncludeTimersCanBeEnabled(t *testing.T) {
	name := "Checkout"
	o := elemBase()
	o.TransactionName = &name
	o.TransactionIncludeTimers = true
	root := elemPlan(t, o)
	if v, _ := propText(findTag(root, "TransactionController"), "boolProp",
		"TransactionController.includeTimers"); v != "true" {
		t.Fatalf("includeTimers = %q", v)
	}
}

func TestSamplersLiveInsideTransactionHashtree(t *testing.T) {
	name := "Flow"
	o := elemBase()
	o.TransactionName = &name
	o.Requests = []*HttpRequest{
		{Name: "A", Path: "/a"},
		{Name: "B", Path: "/b"},
	}
	root := elemPlan(t, o)
	for _, parent := range root.Iter() {
		kids := parent.Children
		for i, k := range kids {
			if k.Local() == "TransactionController" {
				if i+1 >= len(kids) || kids[i+1].Local() != "hashTree" {
					t.Fatalf("TransactionController không có hashTree ngay sau")
				}
				var inner []string
				for _, c := range kids[i+1].Children {
					if c.Local() == "HTTPSamplerProxy" {
						inner = append(inner, c.Get("testname"))
					}
				}
				if len(inner) != 2 || inner[0] != "A" || inner[1] != "B" {
					t.Fatalf("sampler trong transaction = %v", inner)
				}
				return
			}
		}
	}
	t.Fatal("không tìm thấy TransactionController")
}

// --- hashTree rules ----------------------------------------------------------

func TestEveryElementIsFollowedByExactlyOneHashtree(t *testing.T) {
	o := elemBase()
	o.Requests = []*HttpRequest{{
		Name: "A", Path: "/a",
		Headers:    map[string]string{"X-Trace": "1"},
		Assertions: []*AssertionSpec{respAssert("ok")},
		Extractors: []*ExtractorSpec{{
			Kind: "json", RefName: "t", JsonPath: "$.t", MatchNumber: 1,
		}},
	}}
	o.Assertions = []*AssertionSpec{{Kind: "duration", DurationMs: 500}}
	o.CsvDataSets = []*CsvDataSetSpec{{
		Filename: "u.csv", ShareMode: "all", FileEncoding: "UTF-8", Delimiter: ",",
	}}
	o.CookieManager = &CookieManagerSpec{Policy: "standard"}
	name := "Flow"
	o.TransactionName = &name
	root := elemPlan(t, o)
	skip := map[string]bool{
		"hashTree": true, "collectionProp": true, "elementProp": true,
		"stringProp": true, "boolProp": true, "intProp": true,
		"longProp": true, "doubleProp": true, "jmeterTestPlan": true,
	}
	for _, parent := range root.Iter() {
		kids := parent.Children
		for i, k := range kids {
			if skip[k.Local()] {
				continue
			}
			if i+1 >= len(kids) {
				t.Fatalf("%s là con cuối, thiếu hashTree", k.Local())
			}
			if kids[i+1].Local() != "hashTree" {
				t.Fatalf("%s (%s) không có hashTree ngay sau nó, thấy %s",
					k.Local(), k.Get("testname"), kids[i+1].Local())
			}
		}
	}
}

// --- Secret warnings ---------------------------------------------------------

func TestSecretHeaderLiteralIsFlagged(t *testing.T) {
	for _, header := range []string{
		"Authorization", "authorization", "Cookie", "X-API-Key", "X-Auth-Token",
	} {
		if len(SecretHeaderWarnings(map[string]string{header: "Bearer abc123"})) == 0 {
			t.Errorf("header %q phải bị flag", header)
		}
	}
}

func TestSecretHeaderWithPropertyReferenceIsOK(t *testing.T) {
	// ${__P(token,)} is safe: the value is passed at runtime rather than stored in the file.
	if got := SecretHeaderWarnings(
		map[string]string{"Authorization": "Bearer ${__P(token,)}"}); len(got) != 0 {
		t.Fatalf("warnings = %v", got)
	}
}

func TestNonSecretHeaderIsNotFlagged(t *testing.T) {
	if got := SecretHeaderWarnings(
		map[string]string{"Content-Type": "application/json"}); len(got) != 0 {
		t.Fatalf("warnings = %v", got)
	}
}
