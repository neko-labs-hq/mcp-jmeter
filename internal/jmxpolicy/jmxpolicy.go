// Package jmxpolicy is the worker-side fail-closed gate for submitted JMX.
//
// The MCP analysis tool warns humans about code-execution elements; this
// package is the enforcement point. A JMX file that contains JSR223,
// BeanShell, BSF, SystemSampler, Java/JUnit/OSProcess samplers, or external
// includes is rejected before JMeter is started unless the worker opts in.
package jmxpolicy

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/neko-labs-hq/mcp-jmeter/internal/xmlutil"
)

// Violation is one reason a plan may not run on an untrusted worker.
type Violation struct {
	Kind    string `json:"kind"`
	Element string `json:"element,omitempty"`
	Detail  string `json:"detail"`
}

func (v Violation) String() string {
	if v.Element != "" {
		return fmt.Sprintf("%s (%s): %s", v.Kind, v.Element, v.Detail)
	}
	return fmt.Sprintf("%s: %s", v.Kind, v.Detail)
}

// Error aggregates all violations into one terminal executor error.
type Error struct {
	Violations []Violation
}

func (e *Error) Error() string {
	if e == nil || len(e.Violations) == 0 {
		return "JMX policy violation"
	}
	parts := make([]string, 0, len(e.Violations))
	for _, v := range e.Violations {
		parts = append(parts, v.String())
	}
	return "JMX bị từ chối bởi worker policy: " + strings.Join(parts, "; ")
}

// Scan parses a JMX document and returns all policy violations. workRoot is
// the directory the worker extracted the JMX into; relative CSV paths are
// allowed inside it, absolute or variable-driven paths are not.
func Scan(data []byte, workRoot string) ([]Violation, error) {
	root, err := xmlutil.Parse(data)
	if err != nil {
		return nil, fmt.Errorf("parse JMX: %w", err)
	}
	var out []Violation
	seen := map[string]bool{}
	add := func(v Violation) {
		key := v.Kind + "|" + v.Element + "|" + v.Detail
		if seen[key] {
			return
		}
		seen[key] = true
		out = append(out, v)
	}

	// JMeter 1.0 plans URL-decode property names and values before applying
	// them. A scanner reading raw XML can therefore see different names/values
	// than the engine (including an encoded duplicate property). Old plans are
	// not worth the ambiguity on an untrusted worker.
	if strings.TrimSpace(root.Get("version")) == "1.0" {
		add(Violation{
			Kind:    "legacy-version",
			Element: "jmeterTestPlan",
			Detail: "JMX version 1.0 URL-decodes property names/values; " +
				"scanner không thể so khớp an toàn — lưu lại bằng JMeter 5.x",
		})
	}

	for _, el := range root.Iter() {
		// Duplicate attributes/properties are ambiguous: JMeter's converter and
		// our reader may pick different values (the converter overwrites later
		// properties). Reject them before any enabled/mode decision, otherwise
		// a safe first value can mask an executing last value.
		checkDuplicateAttrs(el, add)
		checkDuplicateProps(el, add)
		if disabled(el) {
			continue
		}
		// JMeter resolves the element class from the XML element name, while
		// testclass is attacker-controlled metadata. Check both so a malicious
		// plan cannot disguise a script sampler behind a harmless testclass.
		local := el.Local()
		classes := []string{local}
		if tc := strings.TrimSpace(el.Get("testclass")); tc != "" && tc != local {
			classes = append(classes, tc)
		}
		// Some hand-crafted plans put the class in a "class" attribute instead
		// of the element name/testclass. JMeter has honoured it in the wild, so
		// treat it as another class declaration rather than a free-text hint.
		if cn := strings.TrimSpace(el.Get("class")); cn != "" && cn != local {
			classes = append(classes, cn)
		}
		for _, class := range classes {
			// JMeter uses the short class name in both element names and
			// testclass values, but a hand-crafted plan can put a
			// fully-qualified name in either place. Normalize to the final
			// segment before matching so com.example.JSR223Sampler is not a
			// policy bypass.
			base := classBase(class)
			if isCodeExecution(base) {
				add(Violation{
					Kind:    "code-execution",
					Element: base,
					Detail: "chạy script/lệnh hệ điều hành với quyền của tiến trình JMeter; " +
						"chỉ bật JMETER_WORKER_ALLOW_UNSAFE_JMX nếu submitter hoàn toàn tin cậy",
				})
			}
			if base == "IncludeController" {
				add(Violation{
					Kind:    "external-include",
					Element: base,
					Detail:  "nạp một file JMX bên ngoài, có thể chứa script hoặc đường dẫn ngoài sandbox",
				})
			}
			if base == "IfController" {
				checkIfController(el, add)
			}
			if base == "CSVDataSet" {
				checkCSVPath(el, workRoot, add)
			}
		}
		if fn := dangerousFunction(el.Text); fn != "" {
			add(Violation{
				Kind:    "code-execution-function",
				Element: fn,
				Detail:  "JMeter function thực thi mã trong property; không cho phép trên worker",
			})
		}
		// JMeter evaluates functions in some attribute values too (for
		// example test names), so text-only scanning is not sufficient.
		for _, attr := range el.Attrs {
			if fn := dangerousFunction(attr.Value); fn != "" {
				add(Violation{
					Kind:    "code-execution-function",
					Element: fn,
					Detail:  "JMeter function thực thi mã trong attribute; không cho phép trên worker",
				})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		if out[i].Element != out[j].Element {
			return out[i].Element < out[j].Element
		}
		return out[i].Detail < out[j].Detail
	})
	return out, nil
}

func dangerousFunction(text string) string {
	text = strings.ToLower(text)
	for _, fn := range []string{"__groovy(", "__beanshell(", "__javascript(", "__jexl"} {
		if strings.Contains(text, fn) {
			return fn
		}
	}
	return ""
}

func disabled(el *xmlutil.Elem) bool {
	for cur := el; cur != nil; cur = cur.Parent {
		// jmeterTestPlan/hashTree are structural, not JMeter components. JMeter
		// ignores enabled on them, so trusting it there would hide every child
		// from the scanner while the engine still runs the plan.
		if isStructural(cur) {
			continue
		}
		if !effectiveEnabled(cur) {
			return true
		}
	}
	return false
}

// effectiveEnabled mirrors TestElementConverter: restoreSpecialProperties sets
// enabled from the XML attribute, then the child-property loop calls
// setProperty for each property and can overwrite it with TestElement.enabled.
// Duplicate properties are rejected separately, so at most one override exists.
func effectiveEnabled(el *xmlutil.Elem) bool {
	if prop := directProp(el, "TestElement.enabled"); prop != nil {
		return !strings.EqualFold(prop.TextOf(), "false")
	}
	return !strings.EqualFold(el.Get("enabled"), "false")
}

// isStructural reports nodes whose enabled attribute is not a reliable gate:
// jmeterTestPlan/hashTree are XML structure, and JMeter does not consistently
// apply enabled to the TestPlan/WorkBench containers. Ignoring it keeps the
// scan fail-closed: their children are still scanned even if an attacker (or a
// surprising GUI state) marks the container disabled.
func isStructural(el *xmlutil.Elem) bool {
	switch el.Local() {
	case "jmeterTestPlan", "hashTree", "TestPlan", "WorkBench":
		return true
	}
	return false
}

func checkDuplicateAttrs(el *xmlutil.Elem, add func(Violation)) {
	seen := map[string]bool{}
	for _, attr := range el.Attrs {
		if seen[attr.Name] {
			add(Violation{
				Kind:    "duplicate-attribute",
				Element: el.Local(),
				Detail: "attribute " + attr.Name + " xuất hiện nhiều lần; " +
					"XML parser và scanner có thể chọn giá trị khác nhau",
			})
		}
		seen[attr.Name] = true
	}
}

// checkDuplicateProps rejects repeated property names on the same test element.
// JMeter's TestElementConverter calls setProperty for every child, so the last
// value wins; taking the first (as a scanner naturally does) is a bypass.
// collectionProp children are excluded because they are collection items (for
// example repeated HTTP parameter names), not overwriting properties.
func checkDuplicateProps(el *xmlutil.Elem, add func(Violation)) {
	if el.Local() == "collectionProp" {
		return
	}
	seen := map[string]bool{}
	for _, child := range el.Children {
		name := strings.TrimSpace(child.Get("name"))
		if name == "" {
			continue
		}
		if seen[name] {
			add(Violation{
				Kind:    "duplicate-property",
				Element: el.Local(),
				Detail: "property " + name + " xuất hiện nhiều lần; " +
					"JMeter ghi đè theo thứ tự nên scanner không thể xác định giá trị hiệu lực",
			})
		}
		seen[name] = true
	}
}

func directProp(el *xmlutil.Elem, name string) *xmlutil.Elem {
	for _, child := range el.Children {
		if child.Get("name") == name {
			return child
		}
	}
	return nil
}

// checkIfController enforces an allow-list for the one controller whose default
// mode is raw JavaScript. JMeter evaluates IfController.condition as JavaScript
// unless useExpression is explicitly true; that is arbitrary code execution and
// was the bypass the deny-list missed. Expression mode is accepted only when
// the condition is a literal or plain variable reference, so a function call
// cannot slip through as "expression mode".
func checkIfController(el *xmlutil.Elem, add func(Violation)) {
	useExpr := directProp(el, "IfController.useExpression")
	if useExpr == nil || !strings.EqualFold(useExpr.TextOf(), "true") {
		add(Violation{
			Kind:    "code-execution",
			Element: "IfController",
			Detail: "JavaScript mode (hoặc thiếu useExpression=true) thực thi code " +
				"với quyền của tiến trình JMeter; chỉ cho expression mode với biến/literal",
		})
		return
	}
	cond := directProp(el, "IfController.condition")
	if cond == nil {
		return
	}
	if condition := cond.TextOf(); condition != "" && !safeIfCondition(condition) {
		add(Violation{
			Kind:    "code-execution",
			Element: "IfController",
			Detail: "condition phải là literal true/false hoặc tham chiếu biến ${...} " +
				"thuần (không hàm/biểu thức): " + condition,
		})
	}
}

func safeIfCondition(condition string) bool {
	rest := strings.TrimSpace(condition)
	if strings.EqualFold(rest, "true") || strings.EqualFold(rest, "false") {
		return true
	}
	for rest != "" {
		rest = strings.TrimSpace(rest)
		if rest == "" {
			return true
		}
		if !strings.HasPrefix(rest, "${") {
			return false
		}
		end := strings.Index(rest, "}")
		if end < 0 {
			return false
		}
		if !safeVariableName(rest[2:end]) {
			return false
		}
		rest = rest[end+1:]
	}
	return true
}

func safeVariableName(name string) bool {
	if name == "" {
		return false
	}
	for i, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r == '_':
		case i > 0 && (r >= '0' && r <= '9' || r == '.' || r == '-'):
		default:
			return false
		}
	}
	return true
}

func classBase(class string) string {
	class = strings.TrimSpace(class)
	if i := strings.LastIndex(class, "."); i >= 0 {
		class = class[i+1:]
	}
	return class
}

func isCodeExecution(class string) bool {
	class = classBase(class)
	for _, prefix := range []string{"JSR223", "BeanShell", "BSF"} {
		if strings.HasPrefix(class, prefix) {
			return true
		}
	}
	switch class {
	case "SystemSampler", "JavaSampler", "JUnitSampler":
		return true
	}
	// OS Process Sampler (jpgc) executes an arbitrary local command.
	if strings.HasSuffix(class, "OSProcessSampler") {
		return true
	}
	return false
}

func checkCSVPath(el *xmlutil.Elem, workRoot string, add func(Violation)) {
	filename := ""
	for _, child := range el.Iter() {
		if child.Get("name") == "filename" {
			filename = strings.TrimSpace(child.Text)
			break
		}
	}
	if filename == "" {
		return
	}
	if strings.Contains(filename, "${") || strings.Contains(filename, "#{") {
		add(Violation{
			Kind:    "file-variable",
			Element: "CSVDataSet",
			Detail: "CSV filename chứa biến/function (" + filename + "); " +
				"không thể chứng minh nó nằm trong sandbox",
		})
		return
	}
	if filepath.IsAbs(filename) {
		add(Violation{
			Kind:    "file-escape",
			Element: "CSVDataSet",
			Detail:  "CSV filename tuyệt đối (" + filename + ")",
		})
		return
	}
	if workRoot == "" {
		return
	}
	abs := filepath.Join(workRoot, filepath.FromSlash(filename))
	rel, err := filepath.Rel(workRoot, abs)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		add(Violation{
			Kind:    "file-escape",
			Element: "CSVDataSet",
			Detail:  "CSV filename thoát khỏi workdir (" + filename + ")",
		})
	}
}
