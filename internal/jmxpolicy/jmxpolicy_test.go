package jmxpolicy

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/neko-labs-hq/mcp-jmeter/internal/xmlutil"
)

func plan(body string) []byte {
	return []byte(`<?xml version="1.0" encoding="UTF-8"?>
<jmeterTestPlan version="1.2"><hashTree>` + body + `</hashTree></jmeterTestPlan>`)
}

func TestScanAllowsPlainHTTPSampler(t *testing.T) {
	v, err := Scan(plan(`<HTTPSamplerProxy testclass="HTTPSamplerProxy" testname="get"/>`), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(v) != 0 {
		t.Fatalf("unexpected violations: %v", v)
	}
}

func TestScanRejectsCodeExecutionClasses(t *testing.T) {
	cases := []string{
		`<JSR223Sampler testclass="JSR223Sampler" testname="jsr"/>`,
		`<BeanShellSampler testclass="BeanShellSampler" testname="bsh"/>`,
		`<SystemSampler testclass="SystemSampler" testname="cmd"/>`,
		`<JavaSampler testclass="JavaSampler" testname="java"/>`,
		`<JUnitSampler testclass="JUnitSampler" testname="junit"/>`,
		`<BSFSampler testclass="BSFSampler" testname="bsf"/>`,
		`<kg.apc.jmeter.samplers.OSProcessSampler testclass="kg.apc.jmeter.samplers.OSProcessSampler" testname="cmd"/>`,
		// Fully-qualified names in either the element or testclass must not
		// bypass the short-name matcher.
		`<JSR223Sampler testclass="org.example.JSR223Sampler" testname="fq-jsr"/>`,
		`<org.example.BeanShellSampler testclass="BeanShellSampler" testname="fq-bsh"/>`,
		`<HTTPSamplerProxy testclass="org.example.JavaSampler" testname="fq-java"/>`,
		`<HTTPSamplerProxy testclass="org.example.JUnitSampler" testname="fq-junit"/>`,
		`<HTTPSamplerProxy testclass="org.example.SystemSampler" testname="fq-system"/>`,
		`<HTTPSamplerProxy testclass="org.example.BSFPostProcessor" testname="fq-bsf"/>`,
	}
	for _, body := range cases {
		v, err := Scan(plan(body), "")
		if err != nil {
			t.Fatal(err)
		}
		if len(v) == 0 || v[0].Kind != "code-execution" {
			t.Fatalf("%s: violations=%v", body, v)
		}
	}
}

func TestScanRejectsDisguisedTestclass(t *testing.T) {
	// JMeter chooses the class from the element name; a harmless testclass
	// attribute must not hide a script sampler.
	v, err := Scan(plan(`<JSR223Sampler testclass="HTTPSamplerProxy"/>`), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(v) != 1 || v[0].Kind != "code-execution" || v[0].Element != "JSR223Sampler" {
		t.Fatalf("violations=%v", v)
	}
	v, err = Scan(plan(`<IncludeController testclass="HTTPSamplerProxy"/>`), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(v) != 1 || v[0].Kind != "external-include" {
		t.Fatalf("violations=%v", v)
	}
}

func TestScanIgnoresDisabledCodeExecution(t *testing.T) {
	v, err := Scan(plan(`<JSR223Sampler testclass="JSR223Sampler" enabled="false"/>`), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(v) != 0 {
		t.Fatalf("disabled element flagged: %v", v)
	}
	v, err = Scan(plan(`<ThreadGroup testclass="ThreadGroup" enabled="false"><hashTree>`+
		`<JSR223Sampler testclass="JSR223Sampler"/></hashTree></ThreadGroup>`), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(v) != 0 {
		t.Fatalf("element under disabled ancestor flagged: %v", v)
	}
}

func TestScanRejectsIncludeController(t *testing.T) {
	for _, body := range []string{
		`<IncludeController testclass="IncludeController"/>`,
		`<IncludeController testclass="org.example.IncludeController"/>`,
	} {
		v, err := Scan(plan(body), "")
		if err != nil {
			t.Fatal(err)
		}
		if len(v) != 1 || v[0].Kind != "external-include" {
			t.Fatalf("%s: violations=%v", body, v)
		}
	}
}

func TestScanCSVPathConfinement(t *testing.T) {
	root := filepath.Join(t.TempDir(), "work")
	ok := `<CSVDataSet testclass="CSVDataSet"><stringProp name="filename">data.csv</stringProp></CSVDataSet>`
	if v, err := Scan(plan(ok), root); err != nil || len(v) != 0 {
		t.Fatalf("relative CSV: v=%v err=%v", v, err)
	}
	escape := `<CSVDataSet testclass="CSVDataSet"><stringProp name="filename">../../etc/passwd</stringProp></CSVDataSet>`
	if v, err := Scan(plan(escape), root); err != nil || len(v) != 1 || v[0].Kind != "file-escape" {
		t.Fatalf("escaping CSV: v=%v err=%v", v, err)
	}
	abs := `<CSVDataSet testclass="CSVDataSet"><stringProp name="filename">` +
		filepath.ToSlash(filepath.Join(root, "..", "secret.csv")) +
		`</stringProp></CSVDataSet>`
	if v, err := Scan(plan(abs), root); err != nil || len(v) != 1 || v[0].Kind != "file-escape" {
		t.Fatalf("absolute CSV: v=%v err=%v", v, err)
	}
	variable := `<CSVDataSet testclass="CSVDataSet"><stringProp name="filename">${__P(csvfile)}</stringProp></CSVDataSet>`
	if v, err := Scan(plan(variable), root); err != nil || len(v) != 1 || v[0].Kind != "file-variable" {
		t.Fatalf("variable CSV: v=%v err=%v", v, err)
	}
}

func TestScanRejectsDangerousFunctionsInText(t *testing.T) {
	for _, expr := range []string{
		`${__groovy(new File("/etc/passwd").text)}`,
		`${__jexl3("Runtime".getRuntime().exec("id"))}`,
	} {
		v, err := Scan(plan(`<stringProp name="Argument.value">`+expr+`</stringProp>`), "")
		if err != nil {
			t.Fatal(err)
		}
		if len(v) != 1 || v[0].Kind != "code-execution-function" {
			t.Fatalf("%s: violations=%v", expr, v)
		}
	}
}

func TestScanRejectsDangerousFunctionInAttribute(t *testing.T) {
	v, err := Scan(plan(`<HTTPSamplerProxy testclass="HTTPSamplerProxy" testname="${__groovy(new File(&quot;/etc/passwd&quot;).text)}"/>`), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(v) != 1 || v[0].Kind != "code-execution-function" {
		t.Fatalf("violations=%v", v)
	}
}

func TestErrorFormatting(t *testing.T) {
	err := (&Error{Violations: []Violation{
		{Kind: "code-execution", Element: "JSR223Sampler", Detail: "bad"},
	}}).Error()
	if !strings.Contains(err, "JSR223Sampler") || !strings.Contains(err, "code-execution") {
		t.Fatalf("message=%q", err)
	}
}

func TestScanRejectsIfControllerJavaScriptMode(t *testing.T) {
	body := `<IfController testclass="IfController">` +
		`<stringProp name="IfController.condition">new java.io.File('/tmp/x').createNewFile(); true;</stringProp>` +
		`<boolProp name="IfController.useExpression">false</boolProp>` +
		`</IfController>`
	v, err := Scan(plan(body), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(v) != 1 || v[0].Kind != "code-execution" || v[0].Element != "IfController" {
		t.Fatalf("violations=%v", v)
	}
	// Missing useExpression is the JMeter default (JavaScript) and must fail
	// closed just like an explicit false.
	v, err = Scan(plan(`<IfController testclass="IfController">`+
		`<stringProp name="IfController.condition">true</stringProp></IfController>`), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(v) != 1 || v[0].Kind != "code-execution" {
		t.Fatalf("missing useExpression violations=%v", v)
	}
}

func TestScanAllowsIfControllerExpressionVariable(t *testing.T) {
	body := `<IfController testclass="IfController">` +
		`<stringProp name="IfController.condition">${flag}</stringProp>` +
		`<boolProp name="IfController.useExpression">true</boolProp>` +
		`</IfController>`
	v, err := Scan(plan(body), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(v) != 0 {
		t.Fatalf("plain variable condition rejected: %v", v)
	}
}

func TestScanRejectsIfControllerExpressionThatIsCode(t *testing.T) {
	body := `<IfController testclass="IfController">` +
		`<stringProp name="IfController.condition">1 == 1</stringProp>` +
		`<boolProp name="IfController.useExpression">true</boolProp>` +
		`</IfController>`
	v, err := Scan(plan(body), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(v) != 1 || v[0].Kind != "code-execution" {
		t.Fatalf("expression code accepted: %v", v)
	}
}

func TestScanRejectsClassAttributeCodeExecution(t *testing.T) {
	body := `<HTTPSamplerProxy class="org.apache.jmeter.protocol.java.sampler.JSR223Sampler" ` +
		`testclass="HTTPSamplerProxy" testname="disguised"/>`
	v, err := Scan(plan(body), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(v) != 1 || v[0].Kind != "code-execution" || v[0].Element != "JSR223Sampler" {
		t.Fatalf("violations=%v", v)
	}
}

func TestScanDoesNotTrustStructuralEnabled(t *testing.T) {
	// JMeter ignores enabled on structural nodes; trusting them would hide
	// every child while the engine still runs the plan.
	cases := []string{
		`<jmeterTestPlan version="1.2" enabled="false"><hashTree>` +
			`<JSR223Sampler testclass="JSR223Sampler"/></hashTree></jmeterTestPlan>`,
		`<jmeterTestPlan version="1.2"><hashTree>` +
			`<TestPlan testclass="TestPlan" enabled="false"/><hashTree>` +
			`<JSR223Sampler testclass="JSR223Sampler"/></hashTree></hashTree></jmeterTestPlan>`,
	}
	for _, data := range cases {
		v, err := Scan([]byte(data), "")
		if err != nil {
			t.Fatal(err)
		}
		if len(v) != 1 || v[0].Kind != "code-execution" {
			t.Fatalf("violations=%v", v)
		}
	}
}

func TestScanUsesEffectiveEnabled(t *testing.T) {
	executing := []string{
		// The converter restores enabled="false" from the attribute, then the
		// child property overwrites it with TestElement.enabled=true.
		`<JSR223Sampler testclass="JSR223Sampler" enabled="false">` +
			`<boolProp name="TestElement.enabled">true</boolProp></JSR223Sampler>`,
		// Same override on an ancestor: the child is not actually disabled.
		`<ThreadGroup testclass="ThreadGroup" enabled="false">` +
			`<boolProp name="TestElement.enabled">true</boolProp><hashTree>` +
			`<JSR223Sampler testclass="JSR223Sampler"/></hashTree></ThreadGroup>`,
	}
	for _, body := range executing {
		v, err := Scan(plan(body), "")
		if err != nil {
			t.Fatal(err)
		}
		if len(v) != 1 || v[0].Kind != "code-execution" {
			t.Fatalf("%s: violations=%v", body, v)
		}
	}

	// The property can also disable an element the attribute left enabled.
	disabled := `<JSR223Sampler testclass="JSR223Sampler" enabled="true">` +
		`<boolProp name="TestElement.enabled">false</boolProp></JSR223Sampler>`
	if v, err := Scan(plan(disabled), ""); err != nil || len(v) != 0 {
		t.Fatalf("effectively disabled element: v=%v err=%v", v, err)
	}
}

func TestScanRejectsDuplicateProperties(t *testing.T) {
	// First values look safe; JMeter's converter overwrites them with the
	// JavaScript-mode values that follow.
	body := `<IfController testclass="IfController">` +
		`<stringProp name="IfController.condition">true</stringProp>` +
		`<boolProp name="IfController.useExpression">true</boolProp>` +
		`<stringProp name="IfController.condition">new java.io.File('/tmp/x').createNewFile(); true;</stringProp>` +
		`<boolProp name="IfController.useExpression">false</boolProp>` +
		`</IfController>`
	v, err := Scan(plan(body), "")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, violation := range v {
		if violation.Kind == "duplicate-property" {
			found = true
		}
	}
	if !found {
		t.Fatalf("duplicate property not rejected: %v", v)
	}
}

func TestScanRejectsDuplicateAttributes(t *testing.T) {
	// Test the ambiguity check directly: depending on the XML parser, duplicate
	// attributes may be rejected before Scan, but the scanner itself must not
	// silently pick one value.
	el := xmlutil.New("JSR223Sampler",
		xmlutil.Attr{Name: "class", Value: "HTTPSamplerProxy"},
		xmlutil.Attr{Name: "class", Value: "JSR223Sampler"})
	var violations []Violation
	checkDuplicateAttrs(el, func(v Violation) { violations = append(violations, v) })
	if len(violations) != 1 || violations[0].Kind != "duplicate-attribute" {
		t.Fatalf("violations=%v", violations)
	}
}

func TestScanRejectsLegacyVersion(t *testing.T) {
	data := []byte(`<jmeterTestPlan version="1.0"><hashTree>` +
		`<HTTPSamplerProxy testclass="HTTPSamplerProxy"/></hashTree></jmeterTestPlan>`)
	v, err := Scan(data, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(v) != 1 || v[0].Kind != "legacy-version" {
		t.Fatalf("violations=%v", v)
	}
}

func TestScanAllowsRepeatedValuesInCollection(t *testing.T) {
	// Repeated HTTP parameter names live inside collectionProp and are data,
	// not overwritten properties; rejecting them would break real plans.
	body := `<HTTPSamplerProxy testclass="HTTPSamplerProxy">` +
		`<elementProp name="" elementType="Arguments">` +
		`<collectionProp name="Arguments.arguments">` +
		`<elementProp name="tag" elementType="HTTPArgument">` +
		`<stringProp name="Argument.value">a</stringProp></elementProp>` +
		`<elementProp name="tag" elementType="HTTPArgument">` +
		`<stringProp name="Argument.value">b</stringProp></elementProp>` +
		`</collectionProp></elementProp></HTTPSamplerProxy>`
	v, err := Scan(plan(body), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(v) != 0 {
		t.Fatalf("collection items rejected: %v", v)
	}
}

func TestScanRejectsDuplicateEnabledProperty(t *testing.T) {
	// Both variants are ambiguous: JMeter's converter overwrites the first
	// TestElement.enabled with the second, so a scanner taking the first could
	// either hide an executing sampler or flag a disabled one. Reject the plan
	// before trusting either value.
	cases := []string{
		`<JSR223Sampler testclass="JSR223Sampler" enabled="true">` +
			`<boolProp name="TestElement.enabled">true</boolProp>` +
			`<boolProp name="TestElement.enabled">false</boolProp></JSR223Sampler>`,
		`<JSR223Sampler testclass="JSR223Sampler" enabled="false">` +
			`<boolProp name="TestElement.enabled">false</boolProp>` +
			`<boolProp name="TestElement.enabled">true</boolProp></JSR223Sampler>`,
	}
	for _, body := range cases {
		v, err := Scan(plan(body), "")
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, violation := range v {
			if violation.Kind == "duplicate-property" {
				found = true
			}
		}
		if !found {
			t.Fatalf("%s: duplicate enabled property not rejected: %v", body, v)
		}
	}
}

func TestScanUsesEffectiveEnabledFromStringProperty(t *testing.T) {
	// The converter restores enabled from the attribute as a StringProperty,
	// then a child property replaces it. A stringProp whose text parses as
	// true is enough to make JMeter execute the element.
	for _, value := range []string{"true", "TRUE"} {
		body := `<JSR223Sampler testclass="JSR223Sampler" enabled="false">` +
			`<stringProp name="TestElement.enabled">` + value + `</stringProp>` +
			`</JSR223Sampler>`
		v, err := Scan(plan(body), "")
		if err != nil {
			t.Fatal(err)
		}
		if len(v) != 1 || v[0].Kind != "code-execution" {
			t.Fatalf("enabled=%s: violations=%v", value, v)
		}
	}
}
