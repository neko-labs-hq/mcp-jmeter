package jmx

import (
	"fmt"
	"math"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/neko-labs-hq/mcp-jmeter/internal/loadmodel"
	"github.com/neko-labs-hq/mcp-jmeter/internal/xmlutil"
)

// AssertionSpec configures an assertion; Kind determines which fields apply.
type AssertionSpec struct {
	Kind          string // response|duration|size|jsonpath
	Name          *string
	FieldName     string
	Match         string // contains|matches|equals|substring
	Patterns      []string
	Negate        bool
	OrLogic       bool
	AssumeSuccess bool
	DurationMs    int64
	SizeBytes     int64
	SizeOperator  string
	JsonPath      string
	ExpectedValue *string
	ExpectNull    bool
	Invert        bool
	IsRegex       bool
}

// Validate validates the assertion spec (equivalent to __post_init__).
func (a *AssertionSpec) Validate() error {
	switch a.Kind {
	case "response":
		if len(a.Patterns) == 0 {
			return berr("ResponseAssertion không có patterns thì không kiểm gì cả. Truyền ít nhất một chuỗi.")
		}
		if _, ok := AssertFields[a.FieldName]; !ok {
			return berr("field_name không hợp lệ: %q. Chọn một trong: %s", a.FieldName, sortedKeys(AssertFields))
		}
	case "duration":
		if a.DurationMs <= 0 {
			return berr("duration_ms phải > 0.")
		}
	case "size":
		if _, ok := SizeOperators[a.SizeOperator]; !ok {
			return berr("size_operator không hợp lệ: %q. Chọn một trong: %s", a.SizeOperator, sortedKeys(SizeOperators))
		}
		if a.SizeBytes < 0 {
			return berr("size_bytes không được âm.")
		}
	case "jsonpath":
		if strings.TrimSpace(a.JsonPath) == "" {
			return berr("json_path không được rỗng.")
		}
	default:
		return berr("Loại assertion chưa hỗ trợ: %s", a.Kind)
	}
	return nil
}

func assertionElement(spec *AssertionSpec) (*xmlutil.Elem, error) {
	name := func(def string) string {
		if spec.Name != nil {
			return *spec.Name
		}
		return def
	}
	switch spec.Kind {
	case "response":
		typeBits := map[string]int{
			"matches": raMatch, "contains": raContains,
			"equals": raEquals, "substring": raSubstring,
		}[spec.Match]
		if spec.Negate {
			typeBits |= raNot
		}
		if spec.OrLogic {
			typeBits |= raOr
		}
		a := xmlutil.New("ResponseAssertion",
			xmlutil.Attr{Name: "guiclass", Value: "AssertionGui"},
			xmlutil.Attr{Name: "testclass", Value: "ResponseAssertion"},
			xmlutil.Attr{Name: "testname", Value: name(fmt.Sprintf("Assert %s %s", spec.FieldName, spec.Match))},
			xmlutil.Attr{Name: "enabled", Value: "true"})
		// NOTE: "Asserion" (missing 't') is intentional — it matches JMeter's source typo.
		coll := xmlutil.Sub(a, "collectionProp", xmlutil.Attr{Name: "name", Value: "Asserion.test_strings"})
		for _, pat := range spec.Patterns {
			prop(coll, "stringProp", strconv.FormatInt(int64(javaHash(pat)), 10), pat)
		}
		prop(a, "stringProp", "Assertion.test_field", AssertFields[spec.FieldName])
		prop(a, "intProp", "Assertion.test_type", typeBits)
		prop(a, "boolProp", "Assertion.assume_success", boolText(spec.AssumeSuccess))
		return a, nil

	case "duration":
		a := xmlutil.New("DurationAssertion",
			xmlutil.Attr{Name: "guiclass", Value: "DurationAssertionGui"},
			xmlutil.Attr{Name: "testclass", Value: "DurationAssertion"},
			xmlutil.Attr{Name: "testname", Value: name(fmt.Sprintf("Duration < %dms", spec.DurationMs))},
			xmlutil.Attr{Name: "enabled", Value: "true"})
		prop(a, "longProp", "DurationAssertion.duration", spec.DurationMs)
		return a, nil

	case "size":
		a := xmlutil.New("SizeAssertion",
			xmlutil.Attr{Name: "guiclass", Value: "SizeAssertionGui"},
			xmlutil.Attr{Name: "testclass", Value: "SizeAssertion"},
			xmlutil.Attr{Name: "testname", Value: name(fmt.Sprintf("Size %s %d", spec.SizeOperator, spec.SizeBytes))},
			xmlutil.Attr{Name: "enabled", Value: "true"})
		prop(a, "stringProp", "Assertion.test_field", "SizeAssertion.response_data")
		prop(a, "intProp", "SizeAssertion.operator", SizeOperators[spec.SizeOperator])
		prop(a, "stringProp", "SizeAssertion.size", spec.SizeBytes)
		return a, nil

	case "jsonpath":
		a := xmlutil.New("JSONPathAssertion",
			xmlutil.Attr{Name: "guiclass", Value: "JSONPathAssertionGui"},
			xmlutil.Attr{Name: "testclass", Value: "JSONPathAssertion"},
			xmlutil.Attr{Name: "testname", Value: name("JSONPath " + spec.JsonPath)},
			xmlutil.Attr{Name: "enabled", Value: "true"})
		prop(a, "stringProp", "JSON_PATH", spec.JsonPath)
		validate := spec.ExpectedValue != nil
		prop(a, "boolProp", "JSONVALIDATION", boolText(validate))
		var ev string
		if spec.ExpectedValue != nil {
			ev = *spec.ExpectedValue
		}
		prop(a, "stringProp", "EXPECTED_VALUE", ev)
		prop(a, "boolProp", "EXPECT_NULL", boolText(spec.ExpectNull))
		prop(a, "boolProp", "INVERT", boolText(spec.Invert))
		prop(a, "boolProp", "ISREGEX", boolText(spec.IsRegex))
		return a, nil
	}
	return nil, berr("Loại assertion chưa hỗ trợ: %s", spec.Kind)
}

// ExtractorSpec configures a post-processor extracting values from responses.
type ExtractorSpec struct {
	Kind          string // json|regex|boundary
	RefName       string
	Name          *string
	JsonPath      string
	Regex         string
	Template      string
	LeftBoundary  string
	RightBoundary string
	MatchNumber   int64
	DefaultValue  string
}

// Validate validates the extractor spec (equivalent to __post_init__).
func (e *ExtractorSpec) Validate() error {
	if strings.TrimSpace(e.RefName) == "" {
		return berr("ref_name không được rỗng.")
	}
	switch e.Kind {
	case "regex":
		if e.Regex == "" {
			return berr("RegexExtractor cần regex.")
		}
	case "boundary":
		if e.LeftBoundary == "" && e.RightBoundary == "" {
			return berr("BoundaryExtractor cần ít nhất một trong hai boundary.")
		}
	case "json":
		if strings.TrimSpace(e.JsonPath) == "" {
			return berr("JSONPostProcessor cần json_path.")
		}
	default:
		return berr("Loại extractor chưa hỗ trợ: %s", e.Kind)
	}
	return nil
}

func extractorElement(spec *ExtractorSpec) (*xmlutil.Elem, error) {
	name := func(def string) string {
		if spec.Name != nil {
			return *spec.Name
		}
		return def
	}
	switch spec.Kind {
	case "json":
		e := xmlutil.New("JSONPostProcessor",
			xmlutil.Attr{Name: "guiclass", Value: "JSONPostProcessorGui"},
			xmlutil.Attr{Name: "testclass", Value: "JSONPostProcessor"},
			xmlutil.Attr{Name: "testname", Value: name("Extract " + spec.RefName)},
			xmlutil.Attr{Name: "enabled", Value: "true"})
		prop(e, "stringProp", "JSONPostProcessor.referenceNames", spec.RefName)
		prop(e, "stringProp", "JSONPostProcessor.jsonPathExprs", spec.JsonPath)
		prop(e, "stringProp", "JSONPostProcessor.match_numbers", spec.MatchNumber)
		prop(e, "stringProp", "JSONPostProcessor.defaultValues", spec.DefaultValue)
		return e, nil
	case "regex":
		e := xmlutil.New("RegexExtractor",
			xmlutil.Attr{Name: "guiclass", Value: "RegexExtractorGui"},
			xmlutil.Attr{Name: "testclass", Value: "RegexExtractor"},
			xmlutil.Attr{Name: "testname", Value: name("Extract " + spec.RefName)},
			xmlutil.Attr{Name: "enabled", Value: "true"})
		prop(e, "stringProp", "RegexExtractor.refname", spec.RefName)
		prop(e, "stringProp", "RegexExtractor.regex", spec.Regex)
		prop(e, "stringProp", "RegexExtractor.template", spec.Template)
		prop(e, "stringProp", "RegexExtractor.default", spec.DefaultValue)
		prop(e, "intProp", "RegexExtractor.match_number", spec.MatchNumber)
		prop(e, "stringProp", "RegexExtractor.useHeaders", "false")
		return e, nil
	case "boundary":
		e := xmlutil.New("BoundaryExtractor",
			xmlutil.Attr{Name: "guiclass", Value: "BoundaryExtractorGui"},
			xmlutil.Attr{Name: "testclass", Value: "BoundaryExtractor"},
			xmlutil.Attr{Name: "testname", Value: name("Extract " + spec.RefName)},
			xmlutil.Attr{Name: "enabled", Value: "true"})
		prop(e, "stringProp", "BoundaryExtractor.refname", spec.RefName)
		prop(e, "stringProp", "BoundaryExtractor.lboundary", spec.LeftBoundary)
		prop(e, "stringProp", "BoundaryExtractor.rboundary", spec.RightBoundary)
		prop(e, "stringProp", "BoundaryExtractor.default", spec.DefaultValue)
		prop(e, "intProp", "BoundaryExtractor.match_number", spec.MatchNumber)
		prop(e, "stringProp", "BoundaryExtractor.useHeaders", "false")
		return e, nil
	}
	return nil, berr("Loại extractor chưa hỗ trợ: %s", spec.Kind)
}

// CsvDataSetSpec — CSV Data Set Config.
type CsvDataSetSpec struct {
	Filename        string
	VariableNames   string
	Name            *string
	Delimiter       string
	FileEncoding    string
	QuotedData      bool
	Recycle         bool
	StopThread      bool
	ShareMode       string
	IgnoreFirstLine bool
}

// Validate validates the CSV data set spec (equivalent to __post_init__).
func (c *CsvDataSetSpec) Validate() error {
	if strings.TrimSpace(c.Filename) == "" {
		return berr("filename của CSV Data Set không được rỗng.")
	}
	if _, ok := ShareModes[c.ShareMode]; !ok {
		return berr("share_mode không hợp lệ: %q. Chọn một trong: %s", c.ShareMode, sortedKeys(ShareModes))
	}
	if c.Recycle && c.StopThread {
		return berr("recycle=True và stop_thread=True mâu thuẫn: đã quay vòng thì không bao giờ hết dữ liệu để dừng thread.")
	}
	return nil
}

func csvDataSetElement(spec *CsvDataSetSpec) *xmlutil.Elem {
	name := filepath.Base(spec.Filename)
	if spec.Name != nil {
		name = *spec.Name
	}
	c := xmlutil.New("CSVDataSet",
		xmlutil.Attr{Name: "guiclass", Value: "TestBeanGUI"},
		xmlutil.Attr{Name: "testclass", Value: "CSVDataSet"},
		xmlutil.Attr{Name: "testname", Value: name},
		xmlutil.Attr{Name: "enabled", Value: "true"})
	prop(c, "stringProp", "filename", spec.Filename)
	prop(c, "stringProp", "fileEncoding", spec.FileEncoding)
	prop(c, "stringProp", "variableNames", spec.VariableNames)
	prop(c, "stringProp", "delimiter", spec.Delimiter)
	prop(c, "boolProp", "quotedData", boolText(spec.QuotedData))
	prop(c, "boolProp", "recycle", boolText(spec.Recycle))
	prop(c, "boolProp", "stopThread", boolText(spec.StopThread))
	prop(c, "stringProp", "shareMode", ShareModes[spec.ShareMode])
	prop(c, "boolProp", "ignoreFirstLine", boolText(spec.IgnoreFirstLine))
	return c
}

// CookieManagerSpec — HTTP Cookie Manager.
type CookieManagerSpec struct {
	Name               *string
	ClearEachIteration bool
	Policy             string
}

// Validate validates the cookie manager spec (equivalent to __post_init__).
func (c *CookieManagerSpec) Validate() error {
	if !CookiePolicies[c.Policy] {
		return berr("policy không hợp lệ: %q. Chọn một trong: %s", c.Policy, sortedKeys(CookiePolicies))
	}
	return nil
}

func cookieManagerElement(spec *CookieManagerSpec) *xmlutil.Elem {
	name := "HTTP Cookie Manager"
	if spec.Name != nil {
		name = *spec.Name
	}
	c := xmlutil.New("CookieManager",
		xmlutil.Attr{Name: "guiclass", Value: "CookiePanel"},
		xmlutil.Attr{Name: "testclass", Value: "CookieManager"},
		xmlutil.Attr{Name: "testname", Value: name},
		xmlutil.Attr{Name: "enabled", Value: "true"})
	xmlutil.Sub(c, "collectionProp", xmlutil.Attr{Name: "name", Value: "CookieManager.cookies"})
	prop(c, "boolProp", "CookieManager.clearEachIteration", boolText(spec.ClearEachIteration))
	prop(c, "stringProp", "CookieManager.policy", spec.Policy)
	prop(c, "stringProp", "CookieManager.implementation",
		"org.apache.jmeter.protocol.http.control.HC4CookieHandler")
	return c
}

// CacheManagerSpec — HTTP Cache Manager.
type CacheManagerSpec struct {
	Name                    *string
	ClearEachIteration      bool
	UseExpires              bool
	ControlledByThreadGroup bool
	MaxSize                 int64
}

// Validate validates the cache manager spec (equivalent to __post_init__).
func (c *CacheManagerSpec) Validate() error {
	if c.MaxSize < 0 {
		return berr("max_size không được âm, nhận %d.", c.MaxSize)
	}
	return nil
}

func cacheManagerElement(spec *CacheManagerSpec) *xmlutil.Elem {
	name := "HTTP Cache Manager"
	if spec.Name != nil {
		name = *spec.Name
	}
	c := xmlutil.New("CacheManager",
		xmlutil.Attr{Name: "guiclass", Value: "CacheManagerGui"},
		xmlutil.Attr{Name: "testclass", Value: "CacheManager"},
		xmlutil.Attr{Name: "testname", Value: name},
		xmlutil.Attr{Name: "enabled", Value: "true"})
	prop(c, "boolProp", "clearEachIteration", boolText(spec.ClearEachIteration))
	prop(c, "boolProp", "useExpires", boolText(spec.UseExpires))
	prop(c, "boolProp", "CacheManager.controlledByThread", boolText(spec.ControlledByThreadGroup))
	prop(c, "intProp", "maxSize", spec.MaxSize)
	return c
}

// AuthorizationSpec configures a row in the Authorization Manager table.
type AuthorizationSpec struct {
	Url       string
	Username  string
	Password  string
	Domain    string
	Realm     string
	Mechanism string
}

// Validate validates the authorization entry (equivalent to __post_init__).
func (a *AuthorizationSpec) Validate() error {
	if strings.TrimSpace(a.Url) == "" {
		return berr("Authorization.url không được rỗng.")
	}
	if !AuthMechanisms[a.Mechanism] {
		return berr("mechanism không hợp lệ: %q. Chọn một trong: %s", a.Mechanism, sortedKeys(AuthMechanisms))
	}
	return nil
}

// AuthManagerSpec — HTTP Authorization Manager.
type AuthManagerSpec struct {
	Authorizations          []*AuthorizationSpec
	Name                    *string
	ClearEachIteration      bool
	ControlledByThreadGroup bool
}

// Validate validates the auth manager spec (equivalent to __post_init__).
func (a *AuthManagerSpec) Validate() error {
	if len(a.Authorizations) == 0 {
		return berr("AuthManagerSpec cần ít nhất một AuthorizationSpec (một manager rỗng không làm gì).")
	}
	for _, auth := range a.Authorizations {
		if err := auth.Validate(); err != nil {
			return err
		}
	}
	return nil
}

func authManagerElement(spec *AuthManagerSpec) *xmlutil.Elem {
	name := "HTTP Authorization Manager"
	if spec.Name != nil {
		name = *spec.Name
	}
	am := xmlutil.New("AuthManager",
		xmlutil.Attr{Name: "guiclass", Value: "AuthPanel"},
		xmlutil.Attr{Name: "testclass", Value: "AuthManager"},
		xmlutil.Attr{Name: "testname", Value: name},
		xmlutil.Attr{Name: "enabled", Value: "true"})
	coll := xmlutil.Sub(am, "collectionProp", xmlutil.Attr{Name: "name", Value: "AuthManager.auth_list"})
	for _, a := range spec.Authorizations {
		item := xmlutil.Sub(coll, "elementProp",
			xmlutil.Attr{Name: "name", Value: ""},
			xmlutil.Attr{Name: "elementType", Value: "Authorization"})
		prop(item, "stringProp", "Authorization.url", a.Url)
		prop(item, "stringProp", "Authorization.username", a.Username)
		prop(item, "stringProp", "Authorization.password", a.Password)
		prop(item, "stringProp", "Authorization.domain", a.Domain)
		prop(item, "stringProp", "Authorization.realm", a.Realm)
		prop(item, "stringProp", "Authorization.mechanism", a.Mechanism)
	}
	prop(am, "boolProp", "AuthManager.clearEachIteration", boolText(spec.ClearEachIteration))
	prop(am, "boolProp", "AuthManager.controlledByThreadGroup", boolText(spec.ControlledByThreadGroup))
	return am
}

// StaticHostSpec maps a hostname to a static IP address.
type StaticHostSpec struct {
	Name    string
	Address string
}

// Validate validates the static host entry (equivalent to __post_init__).
func (h *StaticHostSpec) Validate() error {
	if strings.TrimSpace(h.Name) == "" || strings.TrimSpace(h.Address) == "" {
		return berr("StaticHost cần cả name và address.")
	}
	return nil
}

// DnsCacheManagerSpec — DNS Cache Manager.
type DnsCacheManagerSpec struct {
	StaticHosts        []*StaticHostSpec
	Name               *string
	ClearEachIteration bool
}

// Validate validates the DNS cache manager spec (equivalent to __post_init__).
func (d *DnsCacheManagerSpec) Validate() error {
	seen := map[string]bool{}
	for _, h := range d.StaticHosts {
		if err := h.Validate(); err != nil {
			return err
		}
		if seen[h.Name] {
			return berr("host tĩnh trùng: %q", h.Name)
		}
		seen[h.Name] = true
	}
	return nil
}

func dnsCacheManagerElement(spec *DnsCacheManagerSpec) *xmlutil.Elem {
	name := "DNS Cache Manager"
	if spec.Name != nil {
		name = *spec.Name
	}
	dns := xmlutil.New("DNSCacheManager",
		xmlutil.Attr{Name: "guiclass", Value: "DNSCachePanel"},
		xmlutil.Attr{Name: "testclass", Value: "DNSCacheManager"},
		xmlutil.Attr{Name: "testname", Value: name},
		xmlutil.Attr{Name: "enabled", Value: "true"})
	xmlutil.Sub(dns, "collectionProp", xmlutil.Attr{Name: "name", Value: "DNSCacheManager.servers"})
	prop(dns, "boolProp", "DNSCacheManager.clearEachIteration", boolText(spec.ClearEachIteration))
	prop(dns, "boolProp", "DNSCacheManager.isCustomResolver", boolText(len(spec.StaticHosts) > 0))
	hosts := xmlutil.Sub(dns, "collectionProp", xmlutil.Attr{Name: "name", Value: "DNSCacheManager.hosts"})
	for _, h := range spec.StaticHosts {
		item := xmlutil.Sub(hosts, "elementProp",
			xmlutil.Attr{Name: "name", Value: h.Name},
			xmlutil.Attr{Name: "elementType", Value: "StaticHost"})
		prop(item, "stringProp", "StaticHost.Name", h.Name)
		prop(item, "stringProp", "StaticHost.Address", h.Address)
	}
	return dns
}

// OpenModelThreadGroupSpec configures an Open Model Thread Group.
type OpenModelThreadGroupSpec struct {
	Schedule      string
	Name          string
	RandomSeed    int64
	OnSampleError string
}

// Validate validates the open-model thread group spec (equivalent to __post_init__).
func (g *OpenModelThreadGroupSpec) Validate() error {
	if strings.TrimSpace(g.Schedule) == "" {
		return berr("schedule không được rỗng.")
	}
	if _, err := loadmodel.ValidateSchedule(g.Schedule); err != nil {
		return berr("Open Model schedule không hợp lệ: %s", err.Error())
	}
	if g.RandomSeed < 0 {
		return berr("random_seed phải >= 0.")
	}
	if !OnSampleErrorValues[g.OnSampleError] {
		return berr("on_sample_error không hợp lệ: %s", g.OnSampleError)
	}
	return nil
}

func openModelThreadGroupElement(spec *OpenModelThreadGroupSpec) *xmlutil.Elem {
	name := spec.Name
	if name == "" {
		name = "Open Model Thread Group"
	}
	tg := xmlutil.New("OpenModelThreadGroup",
		xmlutil.Attr{Name: "guiclass", Value: "OpenModelThreadGroupGui"},
		xmlutil.Attr{Name: "testclass", Value: "OpenModelThreadGroup"},
		xmlutil.Attr{Name: "testname", Value: name},
		xmlutil.Attr{Name: "enabled", Value: "true"})
	prop(tg, "stringProp", "ThreadGroup.on_sample_error", spec.OnSampleError)
	lc := xmlutil.Sub(tg, "elementProp",
		xmlutil.Attr{Name: "name", Value: "ThreadGroup.main_controller"},
		xmlutil.Attr{Name: "elementType", Value: "LoopController"},
		xmlutil.Attr{Name: "guiclass", Value: "LoopControlPanel"},
		xmlutil.Attr{Name: "testclass", Value: "LoopController"},
		xmlutil.Attr{Name: "testname", Value: "Loop Controller"},
		xmlutil.Attr{Name: "enabled", Value: "true"})
	prop(lc, "intProp", "LoopController.loops", 1)
	prop(lc, "boolProp", "LoopController.continue_forever", "false")
	prop(tg, "stringProp", "OpenModelThreadGroup.schedule", spec.Schedule)
	prop(tg, "stringProp", "OpenModelThreadGroup.random_seed", spec.RandomSeed)
	return tg
}

// ConcurrencyThreadGroupSpec configures a jpgc-casutg Concurrency Thread Group:
// staged closed-model ramp (target level + steps + hold). Go-only extension;
// not emitted by the Python reference implementation.
type ConcurrencyThreadGroupSpec struct {
	Name          string
	TargetLevel   int64
	RampUpSec     int64
	Steps         int64
	HoldSec       int64
	Iterations    int64  // 0 = run until Hold completes
	Unit          string // "S" | "M"
	OnSampleError string
}

// Validate validates the concurrency thread group spec (equivalent to __post_init__).
func (g *ConcurrencyThreadGroupSpec) Validate() error {
	if g.TargetLevel < 1 {
		return berr("target_level phải >= 1.")
	}
	if g.RampUpSec < 0 {
		return berr("ramp_up_sec phải >= 0.")
	}
	if g.Steps < 1 {
		return berr("steps phải >= 1.")
	}
	if g.Steps > g.RampUpSec && g.RampUpSec > 0 {
		return berr("steps (%d) không được lớn hơn ramp_up_sec (%d).", g.Steps, g.RampUpSec)
	}
	if g.HoldSec < 0 {
		return berr("hold_sec phải >= 0.")
	}
	if g.Iterations < 0 {
		return berr("iterations phải >= 0.")
	}
	if g.Unit != "S" && g.Unit != "M" {
		return berr("unit phải là 'S' hoặc 'M'.")
	}
	if !OnSampleErrorValues[g.OnSampleError] {
		return berr("on_sample_error không hợp lệ: %s", g.OnSampleError)
	}
	return nil
}

func concurrencyThreadGroupElement(spec *ConcurrencyThreadGroupSpec) *xmlutil.Elem {
	name := spec.Name
	if name == "" {
		name = "Concurrency Thread Group"
	}
	tg := xmlutil.New("com.blazemeter.jmeter.threads.concurrency.ConcurrencyThreadGroup",
		xmlutil.Attr{Name: "guiclass", Value: "com.blazemeter.jmeter.threads.concurrency.ConcurrencyThreadGroupGui"},
		xmlutil.Attr{Name: "testclass", Value: "com.blazemeter.jmeter.threads.concurrency.ConcurrencyThreadGroup"},
		xmlutil.Attr{Name: "testname", Value: name},
		xmlutil.Attr{Name: "enabled", Value: "true"})
	prop(tg, "stringProp", "ThreadGroup.on_sample_error", spec.OnSampleError)
	lc := xmlutil.Sub(tg, "elementProp",
		xmlutil.Attr{Name: "name", Value: "ThreadGroup.main_controller"},
		xmlutil.Attr{Name: "elementType", Value: "LoopController"},
		xmlutil.Attr{Name: "guiclass", Value: "LoopControlPanel"},
		xmlutil.Attr{Name: "testclass", Value: "LoopController"},
		xmlutil.Attr{Name: "testname", Value: "Loop Controller"},
		xmlutil.Attr{Name: "enabled", Value: "true"})
	// casutg controls thread lifetime via the embedded controller's loops:
	// N>0 runs N iterations per thread before exiting (TG respawns to hold target);
	// the Iterations prop only mirrors the GUI field.
	loops := int64(-1)
	if spec.Iterations > 0 {
		loops = spec.Iterations
	}
	prop(lc, "stringProp", "LoopController.loops", loops)
	prop(lc, "boolProp", "LoopController.continue_forever", "false")
	prop(tg, "stringProp", "TargetLevel", spec.TargetLevel)
	prop(tg, "stringProp", "RampUp", spec.RampUpSec)
	prop(tg, "stringProp", "Steps", spec.Steps)
	prop(tg, "stringProp", "Hold", spec.HoldSec)
	prop(tg, "stringProp", "LogFilename", "")
	iterations := ""
	if spec.Iterations > 0 {
		iterations = strconv.FormatInt(spec.Iterations, 10)
	}
	prop(tg, "stringProp", "Iterations", iterations)
	prop(tg, "stringProp", "Unit", spec.Unit)
	return tg
}

func transactionControllerElement(name string, parent, includeTimers bool) *xmlutil.Elem {
	tc := xmlutil.New("TransactionController",
		xmlutil.Attr{Name: "guiclass", Value: "TransactionControllerGui"},
		xmlutil.Attr{Name: "testclass", Value: "TransactionController"},
		xmlutil.Attr{Name: "testname", Value: name},
		xmlutil.Attr{Name: "enabled", Value: "true"})
	prop(tc, "boolProp", "TransactionController.parent", boolText(parent))
	prop(tc, "boolProp", "TransactionController.includeTimers", boolText(includeTimers))
	return tc
}

// LogicControllerSpec configures a logic controller wrapping a group of samplers.
type LogicControllerSpec struct {
	Kind          string // if|while|once|throughput|parallel
	Requests      []*HttpRequest
	Name          *string
	Condition     *string
	EvaluateAll   bool
	UseExpression bool
	Style         string
	Throughput    float64
	PerThread     bool
	// parallel (bzm-parallel): caps concurrent child branches; 0 = unlimited.
	CountLimit     int64
	GenerateParent bool
}

// Validate validates the logic controller spec (equivalent to __post_init__).
func (c *LogicControllerSpec) Validate() error {
	if c.Kind != "if" && c.Kind != "while" && c.Kind != "once" && c.Kind != "throughput" && c.Kind != "parallel" {
		return berr("kind không hợp lệ: %q. Chọn: if / while / once / throughput / parallel.", c.Kind)
	}
	if c.Kind == "parallel" && c.CountLimit < 0 {
		return berr("count_limit không được âm.")
	}
	if len(c.Requests) == 0 {
		return berr("Logic controller %q rỗng — không bọc sampler nào thì nó không làm gì.", c.Kind)
	}
	if c.Kind == "if" || c.Kind == "while" {
		if c.Condition == nil || (c.Kind == "if" && strings.TrimSpace(*c.Condition) == "") {
			return berr("Controller %q cần 'condition'.", c.Kind)
		}
	}
	if c.Kind == "throughput" {
		if _, ok := ThroughputStyles[c.Style]; !ok {
			return berr("style không hợp lệ: %q. Chọn: %s", c.Style, sortedKeys(ThroughputStyles))
		}
		if math.IsNaN(c.Throughput) || math.IsInf(c.Throughput, 0) {
			return berr("throughput phải là số, nhận %v.", c.Throughput)
		}
		if c.Throughput < 0 {
			return berr("throughput không được âm, nhận %v.", c.Throughput)
		}
		if c.Style == "percent" && c.Throughput > 100 {
			return berr("style='percent' thì throughput là %%, tối đa 100, nhận %v.", c.Throughput)
		}
	}
	return nil
}

func logicControllerElement(spec *LogicControllerSpec) (*xmlutil.Elem, error) {
	name := func(def string) string {
		if spec.Name != nil {
			return *spec.Name
		}
		return def
	}
	switch spec.Kind {
	case "if":
		c := xmlutil.New("IfController",
			xmlutil.Attr{Name: "guiclass", Value: "IfControllerPanel"},
			xmlutil.Attr{Name: "testclass", Value: "IfController"},
			xmlutil.Attr{Name: "testname", Value: name("If Controller")},
			xmlutil.Attr{Name: "enabled", Value: "true"})
		var cond string
		if spec.Condition != nil {
			cond = *spec.Condition
		}
		prop(c, "stringProp", "IfController.condition", cond)
		prop(c, "boolProp", "IfController.evaluateAll", boolText(spec.EvaluateAll))
		prop(c, "boolProp", "IfController.useExpression", boolText(spec.UseExpression))
		return c, nil
	case "while":
		c := xmlutil.New("WhileController",
			xmlutil.Attr{Name: "guiclass", Value: "WhileControllerGui"},
			xmlutil.Attr{Name: "testclass", Value: "WhileController"},
			xmlutil.Attr{Name: "testname", Value: name("While Controller")},
			xmlutil.Attr{Name: "enabled", Value: "true"})
		var cond string
		if spec.Condition != nil {
			cond = *spec.Condition
		}
		prop(c, "stringProp", "WhileController.condition", cond)
		return c, nil
	case "once":
		return xmlutil.New("OnceOnlyController",
			xmlutil.Attr{Name: "guiclass", Value: "OnceOnlyControllerGui"},
			xmlutil.Attr{Name: "testclass", Value: "OnceOnlyController"},
			xmlutil.Attr{Name: "testname", Value: name("Once Only Controller")},
			xmlutil.Attr{Name: "enabled", Value: "true"}), nil
	case "throughput":
		c := xmlutil.New("ThroughputController",
			xmlutil.Attr{Name: "guiclass", Value: "ThroughputControllerGui"},
			xmlutil.Attr{Name: "testclass", Value: "ThroughputController"},
			xmlutil.Attr{Name: "testname", Value: name("Throughput Controller")},
			xmlutil.Attr{Name: "enabled", Value: "true"})
		prop(c, "intProp", "ThroughputController.style", ThroughputStyles[spec.Style])
		prop(c, "boolProp", "ThroughputController.perThread", boolText(spec.PerThread))
		countVal := int64(1)
		if spec.Style == "count" {
			countVal = int64(spec.Throughput)
		}
		prop(c, "intProp", "ThroughputController.maxThroughput", countVal)
		pctVal := 100.0
		if spec.Style == "percent" {
			pctVal = spec.Throughput
		}
		fp := xmlutil.Sub(c, "FloatProperty")
		xmlutil.Sub(fp, "name").Text = "ThroughputController.percentThroughput"
		xmlutil.Sub(fp, "value").Text = floatText(pctVal)
		xmlutil.Sub(fp, "savedValue").Text = "0.0"
		return c, nil
	case "parallel":
		// bzm-parallel (Parallel Controller & Sampler): runs children concurrently.
		// count_limit>0 sets LIMIT_MAX_THREAD_NUMBER + MAX_THREAD_NUMBER;
		// count_limit=0 means unlimited (LIMIT=false, MAX keeps GUI default = 6).
		c := xmlutil.New("com.blazemeter.jmeter.controller.ParallelSampler",
			xmlutil.Attr{Name: "guiclass", Value: "com.blazemeter.jmeter.controller.ParallelControllerGui"},
			xmlutil.Attr{Name: "testclass", Value: "com.blazemeter.jmeter.controller.ParallelSampler"},
			xmlutil.Attr{Name: "testname", Value: name("bzm - Parallel Controller")},
			xmlutil.Attr{Name: "enabled", Value: "true"})
		maxThreads := spec.CountLimit
		if maxThreads <= 0 {
			maxThreads = 6
		}
		prop(c, "intProp", "MAX_THREAD_NUMBER", maxThreads)
		prop(c, "boolProp", "LIMIT_MAX_THREAD_NUMBER", boolText(spec.CountLimit > 0))
		prop(c, "boolProp", "PARENT_SAMPLE", boolText(spec.GenerateParent))
		return c, nil
	}
	return nil, berr("kind không hợp lệ: %q", spec.Kind)
}

// ScenarioGroupSpec configures a workload group with its own flow and config.
type ScenarioGroupSpec struct {
	Group                    any // *ThreadGroupSpec | *OpenModelThreadGroupSpec
	Requests                 []*HttpRequest
	LogicControllers         []*LogicControllerSpec
	DefaultHeaders           map[string]string
	Timers                   []*TimerSpec
	UserVariables            map[string]string
	Assertions               []*AssertionSpec
	CsvDataSets              []*CsvDataSetSpec
	CookieManager            *CookieManagerSpec
	CacheManager             *CacheManagerSpec
	AuthManager              *AuthManagerSpec
	DnsCacheManager          *DnsCacheManagerSpec
	TransactionName          *string
	TransactionParent        bool
	TransactionIncludeTimers bool
}

// GroupName returns the group's name (used for naming its HeaderManager).
func (s *ScenarioGroupSpec) GroupName() string {
	switch g := s.Group.(type) {
	case *ThreadGroupSpec:
		return g.Name
	case *OpenModelThreadGroupSpec:
		return g.Name
	case *ConcurrencyThreadGroupSpec:
		return g.Name
	}
	return ""
}

// Validate validates the scenario group spec (equivalent to __post_init__).
func (s *ScenarioGroupSpec) Validate() error {
	switch s.Group.(type) {
	case *ThreadGroupSpec, *OpenModelThreadGroupSpec, *ConcurrencyThreadGroupSpec:
	default:
		return berr("scenario group phải dùng ThreadGroupSpec, OpenModelThreadGroupSpec hoặc ConcurrencyThreadGroupSpec.")
	}
	hasRequests := len(s.Requests) > 0
	if !hasRequests {
		for _, c := range s.LogicControllers {
			if len(c.Requests) > 0 {
				hasRequests = true
				break
			}
		}
	}
	if !hasRequests {
		return berr("Mỗi scenario group cần ít nhất một HTTP request.")
	}
	var rateTimers []*TimerSpec
	for _, t := range s.Timers {
		if t.Kind == "throughput" || t.Kind == "precise" || t.Kind == "throughput_shaping" || t.Kind == "sync" {
			rateTimers = append(rateTimers, t)
		}
	}
	if len(rateTimers) > 1 {
		names := make([]string, len(rateTimers))
		for i, t := range rateTimers {
			names[i] = t.Kind
		}
		return berr("Scenario group không dùng đồng thời nhiều rate/cadence timer: %s.", strings.Join(names, ", "))
	}
	if _, isOpen := s.Group.(*OpenModelThreadGroupSpec); isOpen && len(rateTimers) > 0 {
		return berr("Open Model scenario đã điều khiển arrival rate; không đặt thêm timer %q "+
			"trong cùng group (sync gom thread bắn cùng lúc cũng làm lệch arrival cadence).",
			rateTimers[0].Kind)
	}
	return nil
}
