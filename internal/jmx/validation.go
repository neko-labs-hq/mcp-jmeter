package jmx

import (
	"sort"
	"strings"

	"github.com/neko-labs-hq/mcp-jmeter/internal/xmlutil"
)

var (
	unsupportedControllers = map[string]bool{
		"WhileController": true, "RuntimeController": true, "RunTime": true,
		"ForeachController": true, "IncludeController": true, "ModuleController": true,
	}
	safeMethods  = map[string]bool{"GET": true, "HEAD": true, "OPTIONS": true}
	knownMethods = map[string]bool{"GET": true, "HEAD": true, "OPTIONS": true, "POST": true, "PUT": true, "PATCH": true, "DELETE": true}
	scriptFuncs  = []string{"__groovy(", "__beanshell(", "__javascript(", "__jexl(", "__jexl2(", "__jexl3("}
)

func shortNames(e *xmlutil.Elem) map[string]bool {
	out := map[string]bool{}
	for _, v := range []string{e.Local(), e.Get("class"), e.Get("testclass"), e.Get("guiclass")} {
		if v != "" {
			if i := strings.LastIndex(v, "."); i >= 0 {
				v = v[i+1:]
			}
			out[v] = true
		}
	}
	return out
}

func directProp(e *xmlutil.Elem, name string) *xmlutil.Elem {
	for _, c := range e.Children {
		if c.Get("name") == name {
			return c
		}
	}
	return nil
}

func setProp(e *xmlutil.Elem, kind, name string, value any) *xmlutil.Elem {
	p := directProp(e, name)
	if p == nil {
		p = xmlutil.Sub(e, kind, xmlutil.Attr{Name: "name", Value: name})
	} else {
		p.Tag = kind
		p.Set("name", name)
	}
	if value == nil {
		p.Text = ""
	} else {
		p.Text = pyStr(value)
	}
	return p
}

// logicalOwner returns the logical parent element following JMX element/hashTree pairing.
func logicalOwner(e *xmlutil.Elem) *xmlutil.Elem {
	container := e.Parent
	if container == nil {
		return nil
	}
	if container.Local() != "hashTree" {
		return container
	}
	grand := container.Parent
	if grand == nil {
		return nil
	}
	kids := grand.Children
	idx := -1
	for i, k := range kids {
		if k == container {
			idx = i
			break
		}
	}
	if idx < 0 {
		return nil
	}
	for i := idx - 1; i >= 0; i-- {
		if kids[i].Local() != "hashTree" {
			return kids[i]
		}
	}
	return nil
}

func isActiveValidation(e *xmlutil.Elem) bool {
	if e.Get("enabled") == "false" {
		return false
	}
	current := e
	for i := 0; i < 128; i++ {
		owner := logicalOwner(current)
		if owner == nil {
			return true
		}
		if owner.Get("enabled") == "false" {
			return false
		}
		current = owner
	}
	return false
}

// BuildValidationPlan creates a smoke-test JMX bounded to 1 thread and 1 iteration.
func BuildValidationPlan(xmlText string, allowStateChangingRequests bool) (string, error) {
	root, err := xmlutil.Parse([]byte(xmlText))
	if err != nil {
		return "", berr("JMX lỗi cú pháp XML: %v", err)
	}

	elements := root.Iter()

	for _, element := range elements {
		if !isActiveValidation(element) {
			continue
		}
		names := shortNames(element)
		var bad []string
		for n := range names {
			if unsupportedControllers[n] {
				bad = append(bad, n)
			}
		}
		if len(bad) > 0 {
			sort.Strings(bad)
			return "", berr("Validation từ chối controller có thể lặp/mở rộng execution: %s.", bad)
		}
		var tgNames []string
		for n := range names {
			if strings.HasSuffix(n, "ThreadGroup") {
				tgNames = append(tgNames, n)
			}
		}
		if len(tgNames) > 0 {
			ok := true
			for _, n := range tgNames {
				if n != "ThreadGroup" && n != "OpenModelThreadGroup" {
					ok = false
				}
			}
			if !ok {
				sort.Strings(tgNames)
				return "", berr("Validation chưa thể giới hạn an toàn thread group: %s.", tgNames)
			}
		}
		if names["IfController"] {
			expressionProp := directProp(element, "IfController.useExpression")
			if expressionProp == nil || strings.ToLower(expressionProp.TextOf()) != "true" {
				return "", berr("Validation chỉ cho If Controller ở expression mode; " +
					"JavaScript mode (hoặc thiếu useExpression=true) có thể thực thi code.")
			}
		}
		for n := range names {
			if strings.HasPrefix(n, "JSR223") || strings.HasPrefix(n, "BeanShell") || strings.HasPrefix(n, "BSF") {
				name := element.Get("testname")
				if name == "" {
					name = element.Local()
				}
				return "", berr("Validation không chạy phần tử thực thi code/script: %s.", name)
			}
		}
		text := strings.ToLower(element.Text)
		for _, fn := range scriptFuncs {
			if strings.Contains(text, fn) {
				name := element.Get("name")
				if name == "" {
					name = element.Get("testname")
				}
				if name == "" {
					name = element.Local()
				}
				return "", berr("Validation không chạy JMeter function thực thi script/code: %s.", name)
			}
		}
		var nonHTTP []string
		for n := range names {
			if strings.Contains(strings.ToLower(n), "sampler") &&
				n != "HTTPSamplerProxy" && n != "DummySampler" {
				nonHTTP = append(nonHTTP, n)
			}
		}
		if len(nonHTTP) > 0 || names["TestAction"] {
			badSet := nonHTTP
			if len(badSet) == 0 {
				badSet = []string{"TestAction"}
			}
			sort.Strings(badSet)
			return "", berr("Validation chỉ chạy HTTP sampler; phần tử không hỗ trợ: %s.", badSet)
		}
		if names["HTTPSamplerProxy"] {
			method := "GET"
			if mp := directProp(element, "HTTPSampler.method"); mp != nil {
				if t := mp.TextOf(); t != "" {
					method = t
				}
			}
			method = strings.ToUpper(strings.TrimSpace(method))
			if strings.Contains(method, "${") || !knownMethods[method] {
				return "", berr("Validation không chạy HTTP method động/không xác định: %q.", method)
			}
			if !safeMethods[method] && !allowStateChangingRequests {
				return "", berr("Validation từ chối %s mặc định vì request có thể đổi dữ "+
					"liệu. Đặt allow_state_changing_requests=true khi đã xác nhận.", method)
			}
		}
	}

	mainLoop := func(tg *xmlutil.Elem) *xmlutil.Elem {
		controller := directProp(tg, "ThreadGroup.main_controller")
		if controller == nil {
			controller = xmlutil.Sub(tg, "elementProp",
				xmlutil.Attr{Name: "name", Value: "ThreadGroup.main_controller"},
				xmlutil.Attr{Name: "elementType", Value: "LoopController"},
				xmlutil.Attr{Name: "guiclass", Value: "LoopControlPanel"},
				xmlutil.Attr{Name: "testclass", Value: "LoopController"},
				xmlutil.Attr{Name: "testname", Value: "Loop Controller"},
				xmlutil.Attr{Name: "enabled", Value: "true"})
		}
		setProp(controller, "stringProp", "LoopController.loops", 1)
		setProp(controller, "boolProp", "LoopController.continue_forever", "false")
		return controller
	}
	boundThreadGroup := func(tg *xmlutil.Elem) {
		mainLoop(tg)
		setProp(tg, "stringProp", "ThreadGroup.num_threads", 1)
		setProp(tg, "stringProp", "ThreadGroup.ramp_time", 0)
		setProp(tg, "boolProp", "ThreadGroup.scheduler", "false")
		setProp(tg, "stringProp", "ThreadGroup.duration", "")
		setProp(tg, "stringProp", "ThreadGroup.delay", 0)
		setProp(tg, "boolProp", "ThreadGroup.delayedStart", "false")
	}

	for _, element := range elements {
		names := shortNames(element)
		if names["OpenModelThreadGroup"] {
			onError := directProp(element, "ThreadGroup.on_sample_error")
			onErrorText := "continue"
			if onError != nil && onError.Text != "" {
				onErrorText = onError.Text
			}
			testname := element.Get("testname")
			if testname == "" {
				testname = "Validation Thread Group"
			}
			enabled := element.Get("enabled")
			if enabled == "" {
				enabled = "true"
			}
			element.Clear()
			element.Tag = "ThreadGroup"
			element.Set("guiclass", "ThreadGroupGui")
			element.Set("testclass", "ThreadGroup")
			element.Set("testname", testname)
			element.Set("enabled", enabled)
			setProp(element, "stringProp", "ThreadGroup.on_sample_error", onErrorText)
			boundThreadGroup(element)
		} else if names["ThreadGroup"] {
			boundThreadGroup(element)
		}

		if names["LoopController"] {
			setProp(element, "stringProp", "LoopController.loops", 1)
			setProp(element, "boolProp", "LoopController.continue_forever", "false")
		}
		for n := range names {
			if strings.HasSuffix(n, "Timer") {
				element.Set("enabled", "false")
				break
			}
		}
		if names["TestPlan"] {
			setProp(element, "boolProp", "TestPlan.serialize_threadgroups", "true")
		}
	}

	return xmlutil.Pretty(root), nil
}
