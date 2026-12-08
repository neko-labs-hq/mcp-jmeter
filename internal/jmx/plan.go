package jmx

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/neko-labs-hq/mcp-jmeter/internal/xmlutil"
)

func emitOneSampler(tree *xmlutil.Elem, req *HttpRequest) error {
	if req.Dummy != nil {
		tree.Append(dummySamplerElement(req.Dummy, req.Name))
	} else {
		tree.Append(httpSampler(req))
	}
	samplerTree := xmlutil.Sub(tree, "hashTree")
	if len(req.Headers) > 0 && req.Dummy == nil {
		samplerTree.Append(headerManager(req.Headers, "Headers - "+req.Name))
		xmlutil.Sub(samplerTree, "hashTree")
	}
	for _, ex := range req.Extractors {
		el, err := extractorElement(ex)
		if err != nil {
			return err
		}
		samplerTree.Append(el)
		xmlutil.Sub(samplerTree, "hashTree")
	}
	for _, asrt := range req.Assertions {
		el, err := assertionElement(asrt)
		if err != nil {
			return err
		}
		samplerTree.Append(el)
		xmlutil.Sub(samplerTree, "hashTree")
	}
	return nil
}

func emitSamplers(tree *xmlutil.Elem, requests []*HttpRequest, transactionName *string,
	transactionParent, transactionIncludeTimers bool, logicControllers []*LogicControllerSpec) error {
	if transactionName != nil {
		tree.Append(transactionControllerElement(*transactionName, transactionParent, transactionIncludeTimers))
		tree = xmlutil.Sub(tree, "hashTree")
	}
	for _, req := range requests {
		if err := emitOneSampler(tree, req); err != nil {
			return err
		}
	}
	for _, ctrl := range logicControllers {
		el, err := logicControllerElement(ctrl)
		if err != nil {
			return err
		}
		tree.Append(el)
		ctrlTree := xmlutil.Sub(tree, "hashTree")
		for _, req := range ctrl.Requests {
			if err := emitOneSampler(ctrlTree, req); err != nil {
				return err
			}
		}
	}
	return nil
}

func threadGroupElement(spec *ThreadGroupSpec, parameterize bool) *xmlutil.Elem {
	tg := xmlutil.New("ThreadGroup",
		xmlutil.Attr{Name: "guiclass", Value: "ThreadGroupGui"},
		xmlutil.Attr{Name: "testclass", Value: "ThreadGroup"},
		xmlutil.Attr{Name: "testname", Value: spec.Name},
		xmlutil.Attr{Name: "enabled", Value: "true"})

	var threadsValue, rampValue string
	if parameterize {
		threadsValue = "${__P(threads," + strconv.FormatInt(spec.NumThreads, 10) + ")}"
		rampValue = "${__P(rampup," + strconv.FormatInt(spec.RampTimeSec, 10) + ")}"
	} else {
		threadsValue = strconv.FormatInt(spec.NumThreads, 10)
		rampValue = strconv.FormatInt(spec.RampTimeSec, 10)
	}

	prop(tg, "stringProp", "ThreadGroup.on_sample_error", spec.OnSampleError)
	loop := xmlutil.Sub(tg, "elementProp",
		xmlutil.Attr{Name: "name", Value: "ThreadGroup.main_controller"},
		xmlutil.Attr{Name: "elementType", Value: "LoopController"},
		xmlutil.Attr{Name: "guiclass", Value: "LoopControlPanel"},
		xmlutil.Attr{Name: "testclass", Value: "LoopController"},
		xmlutil.Attr{Name: "testname", Value: "Loop Controller"},
		xmlutil.Attr{Name: "enabled", Value: "true"})
	prop(loop, "boolProp", "LoopController.continue_forever", "false")
	prop(loop, "stringProp", "LoopController.loops", spec.Loops)
	prop(tg, "stringProp", "ThreadGroup.num_threads", threadsValue)
	prop(tg, "stringProp", "ThreadGroup.ramp_time", rampValue)
	prop(tg, "boolProp", "ThreadGroup.same_user_on_next_iteration",
		boolText(spec.SameUserOnNextIteration))

	if spec.DurationSec != nil {
		durationValue := strconv.FormatInt(*spec.DurationSec, 10)
		if parameterize {
			durationValue = "${__P(duration," + durationValue + ")}"
		}
		prop(tg, "boolProp", "ThreadGroup.scheduler", "true")
		prop(tg, "stringProp", "ThreadGroup.duration", durationValue)
	} else {
		prop(tg, "boolProp", "ThreadGroup.scheduler", "false")
		prop(tg, "stringProp", "ThreadGroup.duration", "")
	}
	prop(tg, "stringProp", "ThreadGroup.delay", spec.StartupDelaySec)
	prop(tg, "boolProp", "ThreadGroup.delayedStart", "false")
	return tg
}

func userVariablesElement(values map[string]string) *xmlutil.Elem {
	args := xmlutil.New("Arguments",
		xmlutil.Attr{Name: "guiclass", Value: "ArgumentsPanel"},
		xmlutil.Attr{Name: "testclass", Value: "Arguments"},
		xmlutil.Attr{Name: "testname", Value: "User Defined Variables"},
		xmlutil.Attr{Name: "enabled", Value: "true"})
	collection := xmlutil.Sub(args, "collectionProp", xmlutil.Attr{Name: "name", Value: "Arguments.arguments"})
	for _, k := range sortedKeys(values) {
		item := xmlutil.Sub(collection, "elementProp",
			xmlutil.Attr{Name: "name", Value: k},
			xmlutil.Attr{Name: "elementType", Value: "Argument"})
		prop(item, "stringProp", "Argument.name", k)
		prop(item, "stringProp", "Argument.value", values[k])
		prop(item, "stringProp", "Argument.metadata", "=")
	}
	return args
}

func emitScenarioSetup(tree *xmlutil.Elem, scenario *ScenarioGroupSpec) error {
	if len(scenario.DefaultHeaders) > 0 {
		tree.Append(headerManager(scenario.DefaultHeaders,
			"HTTP Header Manager - "+scenario.GroupName()))
		xmlutil.Sub(tree, "hashTree")
	}
	if len(scenario.UserVariables) > 0 {
		tree.Append(userVariablesElement(scenario.UserVariables))
		xmlutil.Sub(tree, "hashTree")
	}
	for _, spec := range scenario.CsvDataSets {
		tree.Append(csvDataSetElement(spec))
		xmlutil.Sub(tree, "hashTree")
	}
	if scenario.CookieManager != nil {
		tree.Append(cookieManagerElement(scenario.CookieManager))
		xmlutil.Sub(tree, "hashTree")
	}
	if scenario.CacheManager != nil {
		tree.Append(cacheManagerElement(scenario.CacheManager))
		xmlutil.Sub(tree, "hashTree")
	}
	if scenario.AuthManager != nil {
		tree.Append(authManagerElement(scenario.AuthManager))
		xmlutil.Sub(tree, "hashTree")
	}
	if scenario.DnsCacheManager != nil {
		tree.Append(dnsCacheManagerElement(scenario.DnsCacheManager))
		xmlutil.Sub(tree, "hashTree")
	}
	for _, timer := range scenario.Timers {
		el, err := timerElement(timer)
		if err != nil {
			return err
		}
		tree.Append(el)
		xmlutil.Sub(tree, "hashTree")
	}
	for _, assertion := range scenario.Assertions {
		el, err := assertionElement(assertion)
		if err != nil {
			return err
		}
		tree.Append(el)
		xmlutil.Sub(tree, "hashTree")
	}
	return nil
}

// BuildTestPlanOptions holds all parameters for BuildTestPlan.
type BuildTestPlanOptions struct {
	PlanName                 string
	Host                     string
	ThreadGroups             []*ThreadGroupSpec
	Requests                 []*HttpRequest
	Protocol                 string
	Port                     *int64
	DefaultHeaders           map[string]string
	Timers                   []*TimerSpec
	UserVariables            map[string]string
	Parameterize             bool
	Assertions               []*AssertionSpec
	CsvDataSets              []*CsvDataSetSpec
	CookieManager            *CookieManagerSpec
	CacheManager             *CacheManagerSpec
	AuthManager              *AuthManagerSpec
	DnsCacheManager          *DnsCacheManagerSpec
	OpenModelGroups          []*OpenModelThreadGroupSpec
	TransactionName          *string
	TransactionParent        bool
	TransactionIncludeTimers bool
	LogicControllers         []*LogicControllerSpec
	ScenarioGroups           []*ScenarioGroupSpec
}

// BuildTestPlan builds a complete Test Plan and returns its XML string.
func BuildTestPlan(o *BuildTestPlanOptions) (string, error) {
	scenarioMode := o.ScenarioGroups != nil
	if scenarioMode {
		if len(o.ScenarioGroups) == 0 {
			return "", berr("scenario_groups phải là danh sách không rỗng.")
		}
		var legacy []string
		if len(o.ThreadGroups) > 0 {
			legacy = append(legacy, "thread_groups")
		}
		if len(o.OpenModelGroups) > 0 {
			legacy = append(legacy, "open_model_groups")
		}
		if len(o.Requests) > 0 {
			legacy = append(legacy, "requests")
		}
		if len(o.LogicControllers) > 0 {
			legacy = append(legacy, "logic_controllers")
		}
		if o.TransactionName != nil || o.TransactionParent || o.TransactionIncludeTimers {
			legacy = append(legacy, "transaction_*")
		}
		if len(legacy) > 0 {
			return "", berr("scenario_groups không được trộn với legacy group/flow fields: %s.",
				strings.Join(legacy, ", "))
		}
	} else {
		if len(o.ThreadGroups) == 0 && len(o.OpenModelGroups) == 0 {
			return "", berr("Cần ít nhất một thread group (closed model) hoặc một open model thread group.")
		}
		hasReq := len(o.Requests) > 0
		if !hasReq {
			for _, c := range o.LogicControllers {
				if len(c.Requests) > 0 {
					hasReq = true
					break
				}
			}
		}
		if !hasReq {
			return "", berr("Cần ít nhất một HTTP request.")
		}
	}
	if o.Protocol != "http" && o.Protocol != "https" {
		return "", berr("protocol phải là http hoặc https, nhận %q", o.Protocol)
	}

	rateTimerKinds := map[string]bool{
		"throughput": true, "precise": true, "throughput_shaping": true, "sync": true,
	}
	var rateTimers []*TimerSpec
	for _, t := range o.Timers {
		if rateTimerKinds[t.Kind] {
			rateTimers = append(rateTimers, t)
		}
	}
	if len(rateTimers) > 1 {
		names := make([]string, len(rateTimers))
		for i, t := range rateTimers {
			names[i] = t.Kind
		}
		return "", berr("Không dùng đồng thời nhiều timer điều khiển rate/cadence: %s.", strings.Join(names, ", "))
	}
	hasOpenModel := len(o.OpenModelGroups) > 0
	if !hasOpenModel {
		for _, sc := range o.ScenarioGroups {
			if _, ok := sc.Group.(*OpenModelThreadGroupSpec); ok {
				hasOpenModel = true
				break
			}
		}
	}
	if hasOpenModel && len(rateTimers) > 0 {
		return "", berr("Open Model Thread Group đã điều khiển arrival rate; không đặt thêm "+
			"timer %q ở Test Plan scope (sync gom thread bắn cùng lúc cũng làm lệch arrival cadence).",
			rateTimers[0].Kind)
	}
	var scenarioRateTimers []*TimerSpec
	for _, sc := range o.ScenarioGroups {
		for _, t := range sc.Timers {
			if rateTimerKinds[t.Kind] {
				scenarioRateTimers = append(scenarioRateTimers, t)
			}
		}
	}
	if len(rateTimers) > 0 && len(scenarioRateTimers) > 0 {
		return "", berr("Không kết hợp rate/cadence timer ở Test Plan scope với rate/cadence timer trong scenario group.")
	}

	root := xmlutil.New("jmeterTestPlan",
		xmlutil.Attr{Name: "version", Value: "1.2"},
		xmlutil.Attr{Name: "properties", Value: "5.0"},
		xmlutil.Attr{Name: "jmeter", Value: VersionAttr})
	outer := xmlutil.Sub(root, "hashTree")

	plan := xmlutil.Sub(outer, "TestPlan",
		xmlutil.Attr{Name: "guiclass", Value: "TestPlanGui"},
		xmlutil.Attr{Name: "testclass", Value: "TestPlan"},
		xmlutil.Attr{Name: "testname", Value: o.PlanName},
		xmlutil.Attr{Name: "enabled", Value: "true"})
	prop(plan, "stringProp", "TestPlan.comments", "Sinh bởi thruput-jmeter. Sửa tay được, JMeter GUI mở bình thường.")
	prop(plan, "boolProp", "TestPlan.functional_mode", "false")
	prop(plan, "boolProp", "TestPlan.tearDown_on_shutdown", "true")
	prop(plan, "boolProp", "TestPlan.serialize_threadgroups", "false")

	// Match Python order: user_variables first (sorted deterministically since Go
	// maps are unordered), followed by threads, rampup, and duration.
	var variables []Var
	seen := map[string]bool{}
	for _, k := range sortedKeys(o.UserVariables) {
		variables = append(variables, Var{K: k, V: o.UserVariables[k]})
		seen[k] = true
	}
	if o.Parameterize && len(o.ThreadGroups) > 0 {
		first := o.ThreadGroups[0]
		if !seen["threads"] {
			variables = append(variables, Var{K: "threads", V: strconv.FormatInt(first.NumThreads, 10)})
		}
		if !seen["rampup"] {
			variables = append(variables, Var{K: "rampup", V: strconv.FormatInt(first.RampTimeSec, 10)})
		}
		if first.DurationSec != nil && !seen["duration"] {
			variables = append(variables, Var{K: "duration", V: strconv.FormatInt(*first.DurationSec, 10)})
		}
	}
	arguments(plan, "TestPlan.user_defined_variables", variables, "ArgumentsPanel")
	prop(plan, "stringProp", "TestPlan.user_define_classpath", "")

	planTree := xmlutil.Sub(outer, "hashTree")

	defaults := xmlutil.Sub(planTree, "ConfigTestElement",
		xmlutil.Attr{Name: "guiclass", Value: "HttpDefaultsGui"},
		xmlutil.Attr{Name: "testclass", Value: "ConfigTestElement"},
		xmlutil.Attr{Name: "testname", Value: "HTTP Request Defaults"},
		xmlutil.Attr{Name: "enabled", Value: "true"})
	arguments(defaults, "HTTPsampler.Arguments", nil, "HTTPArgumentsPanel")
	prop(defaults, "stringProp", "HTTPSampler.domain", o.Host)
	prop(defaults, "stringProp", "HTTPSampler.protocol", o.Protocol)
	var portStr string
	if o.Port != nil {
		portStr = strconv.FormatInt(*o.Port, 10)
	}
	prop(defaults, "stringProp", "HTTPSampler.port", portStr)
	xmlutil.Sub(planTree, "hashTree")

	if len(o.DefaultHeaders) > 0 {
		planTree.Append(headerManager(o.DefaultHeaders, "HTTP Header Manager"))
		xmlutil.Sub(planTree, "hashTree")
	}
	for _, spec := range o.CsvDataSets {
		planTree.Append(csvDataSetElement(spec))
		xmlutil.Sub(planTree, "hashTree")
	}
	if o.CookieManager != nil {
		planTree.Append(cookieManagerElement(o.CookieManager))
		xmlutil.Sub(planTree, "hashTree")
	}
	if o.CacheManager != nil {
		planTree.Append(cacheManagerElement(o.CacheManager))
		xmlutil.Sub(planTree, "hashTree")
	}
	if o.AuthManager != nil {
		planTree.Append(authManagerElement(o.AuthManager))
		xmlutil.Sub(planTree, "hashTree")
	}
	if o.DnsCacheManager != nil {
		planTree.Append(dnsCacheManagerElement(o.DnsCacheManager))
		xmlutil.Sub(planTree, "hashTree")
	}
	for _, spec := range o.Timers {
		el, err := timerElement(spec)
		if err != nil {
			return "", err
		}
		planTree.Append(el)
		xmlutil.Sub(planTree, "hashTree")
	}
	for _, spec := range o.Assertions {
		el, err := assertionElement(spec)
		if err != nil {
			return "", err
		}
		planTree.Append(el)
		xmlutil.Sub(planTree, "hashTree")
	}

	for i, group := range o.ThreadGroups {
		planTree.Append(threadGroupElement(group, o.Parameterize && i == 0))
		groupTree := xmlutil.Sub(planTree, "hashTree")
		if err := emitSamplers(groupTree, o.Requests, o.TransactionName,
			o.TransactionParent, o.TransactionIncludeTimers, o.LogicControllers); err != nil {
			return "", err
		}
	}
	for _, group := range o.OpenModelGroups {
		planTree.Append(openModelThreadGroupElement(group))
		groupTree := xmlutil.Sub(planTree, "hashTree")
		if err := emitSamplers(groupTree, o.Requests, o.TransactionName,
			o.TransactionParent, o.TransactionIncludeTimers, o.LogicControllers); err != nil {
			return "", err
		}
	}
	for _, scenario := range o.ScenarioGroups {
		var groupElement *xmlutil.Elem
		switch g := scenario.Group.(type) {
		case *ThreadGroupSpec:
			groupElement = threadGroupElement(g, false)
		case *OpenModelThreadGroupSpec:
			groupElement = openModelThreadGroupElement(g)
		case *ConcurrencyThreadGroupSpec:
			groupElement = concurrencyThreadGroupElement(g)
		}
		planTree.Append(groupElement)
		groupTree := xmlutil.Sub(planTree, "hashTree")
		if err := emitScenarioSetup(groupTree, scenario); err != nil {
			return "", err
		}
		if err := emitSamplers(groupTree, scenario.Requests, scenario.TransactionName,
			scenario.TransactionParent, scenario.TransactionIncludeTimers,
			scenario.LogicControllers); err != nil {
			return "", err
		}
	}

	return xmlutil.Pretty(root), nil
}

var portSuffixRe = regexp.MustCompile(`:\d+$`)

// ExtractHttpTargets collects target hosts from all enabled HTTP samplers and
// defaults, returning (hosts, unprovable, error).
func ExtractHttpTargets(xmlText string) ([]string, []string, error) {
	root, err := xmlutil.Parse([]byte(xmlText))
	if err != nil {
		return nil, nil, berr("JMX lỗi cú pháp XML: %v", err)
	}
	var hosts, unprovable []string
	for _, element := range root.Iter() {
		if element.Get("enabled") == "false" {
			continue
		}
		testclass := element.Get("testclass")
		isSampler := testclass == "HTTPSamplerProxy"
		isDefaults := testclass == "ConfigTestElement" && element.Get("guiclass") == "HttpDefaultsGui"
		if !isSampler && !isDefaults {
			continue
		}
		var domain string
		if dp := element.Find("./stringProp[@name='HTTPSampler.domain']"); dp != nil {
			domain = dp.TextOf()
		}
		if domain == "" {
			continue
		}
		if strings.Contains(domain, "${") {
			unprovable = append(unprovable, domain)
			continue
		}
		domain = portSuffixRe.ReplaceAllString(domain, "")
		hosts = append(hosts, domain)
	}
	return hosts, unprovable, nil
}

// WriteTestPlan writes the XML content to a .jmx file.
func WriteTestPlan(path, xmlText string, overwrite bool) (string, error) {
	p, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	if strings.ToLower(filepath.Ext(p)) != ".jmx" {
		return "", berr("Tên file phải kết thúc .jmx, nhận: %s", filepath.Base(p))
	}
	if _, err := os.Stat(p); err == nil && !overwrite {
		return "", berr("File đã tồn tại: %s. Đặt overwrite=True nếu muốn ghi đè.", p)
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(p, []byte(xmlText), 0o644); err != nil {
		return "", err
	}
	return p, nil
}
