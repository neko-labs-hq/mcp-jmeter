// Package jmx generates valid JMX files for JMeter 5.6.3.
//
// All property names are verified against JMeter 5.6.3 (see VERIFICATION.md):
// calcMode ordinals, the "Asserion.test_strings" typo, and element+hashTree structure.
package jmx

import (
	"fmt"
	"math"
	"os"
	"sort"
	"strconv"
	"strings"

	"github.com/neko-labs-hq/mcp-jmeter/internal/xmlutil"
)

// VersionAttr is the version written in the jmeterTestPlan jmeter attribute.
const VersionAttr = "5.6.3"

// BuildError is the Go equivalent of JmxBuildError.
type BuildError struct{ Msg string }

func (e *BuildError) Error() string { return e.Msg }

func berr(format string, args ...any) *BuildError {
	return &BuildError{Msg: fmt.Sprintf(format, args...)}
}

// MaxThreads reads the per-group num_threads cap from the environment (default
// 500, evaluated on each call). Invalid or <= 0 values fall back to 500,
// matching internal/policy conventions rather than clamping to 1.
func MaxThreads() int {
	const defaultMax = 500
	v, err := strconv.Atoi(strings.TrimSpace(os.Getenv("JMETER_MCP_MAX_THREADS")))
	if err != nil || v <= 0 {
		return defaultMax
	}
	return v
}

// CalcModes maps human-readable names to Mode enum ordinals.
var CalcModes = map[string]int{
	"this thread only":                                    0,
	"all active threads":                                  1,
	"all active threads in current thread group":          2,
	"all active threads (shared)":                         3,
	"all active threads in current thread group (shared)": 4,
}

// OnSampleErrorValues lists valid on_sample_error values.
var OnSampleErrorValues = map[string]bool{
	"continue": true, "startnextloop": true, "stopthread": true,
	"stoptest": true, "stoptestnow": true,
}

// ResponseAssertion test_type bits (bytecode ResponseAssertion).
const (
	raMatch     = 1
	raContains  = 2
	raNot       = 4
	raEquals    = 8
	raSubstring = 16
	raOr        = 32
)

// AssertFields maps field names to valid Assertion.test_field values.
var AssertFields = map[string]string{
	"body":            "Assertion.response_data",
	"code":            "Assertion.response_code",
	"message":         "Assertion.response_message",
	"headers":         "Assertion.response_headers",
	"request_headers": "Assertion.request_headers",
	"request_data":    "Assertion.request_data",
	"url":             "Assertion.sample_label",
	"document":        "Assertion.response_data_as_document",
}

// SizeOperators — SizeAssertion.operator.
var SizeOperators = map[string]int{
	"==": 1, "!=": 2, ">": 3, "<": 4, ">=": 5, "<=": 6,
}

// ShareModes — CSVDataSet.shareMode.
var ShareModes = map[string]string{
	"all": "shareMode.all", "group": "shareMode.group", "thread": "shareMode.thread",
}

// CookiePolicies lists valid CookieManager.policy values (httpclient CookieSpecs constants).
var CookiePolicies = map[string]bool{
	"standard": true, "standard-strict": true, "netscape": true,
	"rfc2109": true, "rfc2965": true, "best-match": true,
	"compatibility": true, "default": true, "ignoreCookies": true,
}

// SecretHeaders lists headers whose literal values expose secrets.
var SecretHeaders = map[string]bool{
	"authorization": true, "cookie": true, "x-api-key": true,
	"api-key": true, "x-auth-token": true, "proxy-authorization": true,
}

// ThroughputStyles — ThroughputController.style.
var ThroughputStyles = map[string]int{"count": 0, "percent": 1}

// AuthMechanisms — Authorization.mechanism.
var AuthMechanisms = map[string]bool{
	"BASIC": true, "DIGEST": true, "KERBEROS": true, "BASIC_DIGEST": true,
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// javaHash computes Java's String.hashCode(), used as element names in collectionProp.
func javaHash(s string) int32 {
	var h int32
	for _, ch := range s {
		h = h*31 + ch
	}
	return h
}

// javaListHash computes Java's ArrayList.hashCode() for each load_profile row name.
func javaListHash(values []string) int32 {
	var h int32 = 1
	for _, v := range values {
		h = 31*h + javaHash(v)
	}
	return h
}

// numberText formats a number for JMX without turning integers into "1.0".
func numberText(v float64) string {
	if v == math.Trunc(v) {
		return strconv.FormatInt(int64(v), 10)
	}
	return strconv.FormatFloat(v, 'g', -1, 64)
}

// floatText matches Python's str(float(v)): "5.0" rather than "5".
// Used for float-typed JMeter properties (doubleProp, FloatProperty,
// RandomTimer.range) to match Python's str(float(x)) output.
func floatText(v float64) string {
	s := strconv.FormatFloat(v, 'f', -1, 64)
	if !strings.ContainsAny(s, ".eE") {
		s += ".0"
	}
	return s
}

// pyStr formats scalar JMX values like Python's str().
func pyStr(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case int:
		return strconv.Itoa(t)
	case int64:
		return strconv.FormatInt(t, 10)
	case float64:
		return strconv.FormatFloat(t, 'g', -1, 64)
	case bool:
		if t {
			return "true"
		}
		return "false"
	default:
		return fmt.Sprintf("%v", t)
	}
}

func prop(parent *xmlutil.Elem, kind, name string, value any) *xmlutil.Elem {
	e := xmlutil.Sub(parent, kind, xmlutil.Attr{Name: "name", Value: name})
	if value != nil {
		e.Text = pyStr(value)
	} else {
		e.Text = ""
	}
	return e
}

// --- Specs -----------------------------------------------------------------

// HttpRequest describes an HTTP sampler.
type HttpRequest struct {
	Name              string
	Path              string
	Method            string
	Body              *string
	Params            map[string]string
	Headers           map[string]string
	Assertions        []*AssertionSpec
	Extractors        []*ExtractorSpec
	ConnectTimeoutMs  *int64
	ResponseTimeoutMs *int64
	FollowRedirects   bool
	AutoRedirects     bool
	UseKeepalive      bool
	// Dummy != nil emits a jpgc-dummy DummySampler instead of HTTPSamplerProxy
	// (Go-only extension; synthetic samples for CI/smoke without a backend).
	Dummy *DummySamplerSpec
}

// DummySamplerSpec configures a jpgc-dummy sampler returning a synthetic
// response (configurable code/message/data/timing). Property keys follow the
// plugin's DummyElement, including the `SUCCESFULL` typo (not isSucessfull).
type DummySamplerSpec struct {
	Waiting         bool   // WAITING — simulates delay based on ResponseTime
	Successful      bool   // SUCCESFULL (sic, plugin typo)
	ResponseCode    string // "200"
	ResponseMessage string // "OK"
	ResponseTime    int64  // ms
	Latency         int64  // ms
	Connect         int64  // ms
	RequestData     string
	ResponseData    string
	URL             string
}

// Validate validates the spec (equivalent to __post_init__).
func (d *DummySamplerSpec) Validate() error {
	if strings.TrimSpace(d.ResponseCode) == "" {
		return berr("Dummy sampler: response_code không được rỗng.")
	}
	if d.ResponseTime < 0 || d.Latency < 0 || d.Connect < 0 {
		return berr("Dummy sampler: response_time_ms/latency_ms/connect_ms phải >= 0.")
	}
	return nil
}

// Validate validates the request spec (equivalent to __post_init__).
func (r *HttpRequest) Validate() error {
	if r.Dummy != nil {
		if strings.TrimSpace(r.Name) == "" {
			return berr("Tên sampler không được rỗng (sẽ thành label rỗng trong JTL).")
		}
		return r.Dummy.Validate()
	}
	if r.Body != nil && *r.Body != "" && len(r.Params) > 0 {
		return berr("Sampler %q: không dùng đồng thời body và params — JMeter chỉ gửi một trong hai.", r.Name)
	}
	if strings.TrimSpace(r.Name) == "" {
		return berr("Tên sampler không được rỗng (sẽ thành label rỗng trong JTL).")
	}
	if !strings.HasPrefix(r.Path, "/") || strings.HasPrefix(r.Path, "//") {
		return berr("Sampler %q: path phải là đường dẫn tương đối bắt đầu bằng đúng một '/', nhận %q. "+
			"Host/protocol phải truyền qua cấu hình riêng để không vượt JMETER_MCP_ALLOWED_HOSTS.", r.Name, r.Path)
	}
	for _, pair := range [][2]any{
		{"connect_timeout_ms", r.ConnectTimeoutMs},
		{"response_timeout_ms", r.ResponseTimeoutMs},
	} {
		if v, ok := pair[1].(*int64); ok && v != nil {
			if *v < 1 {
				return berr("Sampler %q: %s=%d không hợp lệ. Đặt >= 1, hoặc để None nếu thật sự muốn vô hạn.",
					r.Name, pair[0], *v)
			}
		}
	}
	if r.FollowRedirects && r.AutoRedirects {
		return berr("Sampler %q: follow_redirects và auto_redirects loại trừ nhau "+
			"(JMeter GUI để chúng ở dạng radio button). Chọn một: follow_redirects gộp "+
			"cả chuỗi redirect thành MỘT sample, auto_redirects tách mỗi chặng thành "+
			"một sample riêng.", r.Name)
	}
	return nil
}

// ThreadGroupSpec configures a closed-model Thread Group.
type ThreadGroupSpec struct {
	Name                    string
	NumThreads              int64
	RampTimeSec             int64
	Loops                   int64
	DurationSec             *int64
	StartupDelaySec         int64
	SameUserOnNextIteration bool
	OnSampleError           string
}

// Validate validates the thread group spec (equivalent to __post_init__).
func (g *ThreadGroupSpec) Validate() error {
	if g.NumThreads < 1 {
		return berr("num_threads phải >= 1.")
	}
	if g.NumThreads > int64(MaxThreads()) {
		return berr("num_threads=%d vượt trần %d (env JMETER_MCP_MAX_THREADS). "+
			"Mỗi thread JMeter là một user-được-mô-phỏng với bộ đệm riêng; trần này "+
			"chặn dựng vô tốp một nhóm nghìn thread làm sập máy. Nếu bài test thật "+
			"sự cần nhiều hơn, đặt JMETER_MCP_MAX_THREADS cao hơn có chủ đích.",
			g.NumThreads, MaxThreads())
	}
	if g.RampTimeSec < 0 {
		return berr("ramp_time_sec không được âm.")
	}
	if g.StartupDelaySec < 0 {
		return berr("startup_delay_sec không được âm.")
	}
	if g.Loops == 0 || g.Loops < -1 {
		return berr("loops phải >= 1 hoặc bằng -1 (vô hạn).")
	}
	if g.Loops == -1 && g.DurationSec == nil {
		return berr("loops=-1 (vô hạn) mà không có duration_sec thì test chạy mãi. Đặt duration_sec để bật Scheduler.")
	}
	if g.DurationSec != nil && *g.DurationSec < 1 {
		return berr("duration_sec phải >= 1.")
	}
	if !OnSampleErrorValues[g.OnSampleError] {
		return berr("on_sample_error không hợp lệ: %s", g.OnSampleError)
	}
	return nil
}

// ThreadGapSec returns the startup interval between consecutive threads.
func (g *ThreadGroupSpec) ThreadGapSec() float64 {
	return float64(g.RampTimeSec) / float64(g.NumThreads)
}

// LastThreadStartSec returns the start time of the last thread.
func (g *ThreadGroupSpec) LastThreadStartSec() float64 {
	if g.NumThreads == 1 {
		return 0.0
	}
	return float64(g.RampTimeSec) * float64(g.NumThreads-1) / float64(g.NumThreads)
}

// ThroughputShapingStep defines a linear segment of a Throughput Shaping Timer.
type ThroughputShapingStep struct {
	StartRps    float64
	EndRps      float64
	DurationSec int64
}

// Validate validates the step (equivalent to __post_init__).
func (s *ThroughputShapingStep) Validate() error {
	for _, pair := range [][2]any{{"start_rps", s.StartRps}, {"end_rps", s.EndRps}} {
		v := pair[1].(float64)
		if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
			return berr("%s phải hữu hạn và >= 0, nhận %v.", pair[0], v)
		}
	}
	if s.DurationSec <= 0 {
		return berr("duration_sec phải là số nguyên > 0, nhận %d.", s.DurationSec)
	}
	return nil
}

// TimerSpec configures a timer; Kind determines which fields apply.
type TimerSpec struct {
	Kind                   string // constant|uniform|gaussian|throughput|precise|throughput_shaping|sync
	Name                   *string
	DelayMs                int64
	RangeMs                int64
	ThroughputPerMin       float64
	CalcMode               string
	ThroughputPerSec       float64
	ThroughputPeriodSec    int64
	ThroughputShapingSteps []*ThroughputShapingStep
	GroupSize              int64
	TimeoutMs              int64
}

// Validate validates the timer spec (equivalent to __post_init__).
func (t *TimerSpec) Validate() error {
	if t.Kind == "throughput" {
		if _, ok := CalcModes[t.CalcMode]; !ok {
			return berr("calc_mode không hợp lệ: %q. Chọn một trong: %s", t.CalcMode, sortedKeys(CalcModes))
		}
		if t.ThroughputPerMin <= 0 {
			return berr("throughput_per_min phải > 0.")
		}
	}
	if (t.Kind == "constant" || t.Kind == "uniform" || t.Kind == "gaussian") && t.DelayMs < 0 {
		return berr("delay_ms không được âm.")
	}
	if t.Kind == "precise" {
		if math.IsNaN(t.ThroughputPerSec) || math.IsInf(t.ThroughputPerSec, 0) || t.ThroughputPerSec <= 0 {
			return berr("throughput_per_sec phải hữu hạn và > 0.")
		}
		if t.ThroughputPeriodSec <= 0 {
			return berr("throughput_period_sec phải là số nguyên > 0.")
		}
	}
	if t.Kind == "sync" {
		if t.GroupSize < 0 {
			return berr("group_size phải >= 0.")
		}
		if t.TimeoutMs < 0 {
			return berr("timeout_ms phải >= 0.")
		}
	}
	if t.Kind == "throughput_shaping" {
		if len(t.ThroughputShapingSteps) == 0 {
			return berr("throughput_shaping_steps không được rỗng.")
		}
		positive := false
		for _, s := range t.ThroughputShapingSteps {
			if err := s.Validate(); err != nil {
				return err
			}
			if s.StartRps > 0 || s.EndRps > 0 {
				positive = true
			}
		}
		if !positive {
			return berr("Throughput Shaping Timer phải có ít nhất một target RPS > 0.")
		}
	}
	return nil
}

// TstClassName is the FQCN of the jpgc-tst plugin (shared with plugins.JPGC_TST).
const TstClassName = "kg.apc.jmeter.timers.VariableThroughputTimer"

func timerElement(spec *TimerSpec) (*xmlutil.Elem, error) {
	name := func(def string) string {
		if spec.Name != nil {
			return *spec.Name
		}
		return def
	}
	switch spec.Kind {
	case "constant":
		t := xmlutil.New("ConstantTimer",
			xmlutil.Attr{Name: "guiclass", Value: "ConstantTimerGui"},
			xmlutil.Attr{Name: "testclass", Value: "ConstantTimer"},
			xmlutil.Attr{Name: "testname", Value: name("Constant Timer")},
			xmlutil.Attr{Name: "enabled", Value: "true"})
		prop(t, "stringProp", "ConstantTimer.delay", spec.DelayMs)
		return t, nil

	case "uniform", "gaussian":
		cls, gui, def := "UniformRandomTimer", "UniformRandomTimerGui", "Uniform Random Timer"
		if spec.Kind == "gaussian" {
			cls, gui, def = "GaussianRandomTimer", "GaussianRandomTimerGui", "Gaussian Random Timer"
		}
		t := xmlutil.New(cls,
			xmlutil.Attr{Name: "guiclass", Value: gui},
			xmlutil.Attr{Name: "testclass", Value: cls},
			xmlutil.Attr{Name: "testname", Value: name(def)},
			xmlutil.Attr{Name: "enabled", Value: "true"})
		prop(t, "stringProp", "ConstantTimer.delay", spec.DelayMs)
		prop(t, "stringProp", "RandomTimer.range", floatText(float64(spec.RangeMs)))
		return t, nil

	case "throughput":
		t := xmlutil.New("ConstantThroughputTimer",
			xmlutil.Attr{Name: "guiclass", Value: "TestBeanGUI"},
			xmlutil.Attr{Name: "testclass", Value: "ConstantThroughputTimer"},
			xmlutil.Attr{Name: "testname", Value: name("Constant Throughput Timer")},
			xmlutil.Attr{Name: "enabled", Value: "true"})
		dp := xmlutil.Sub(t, "doubleProp")
		xmlutil.Sub(dp, "name").Text = "throughput"
		xmlutil.Sub(dp, "value").Text = floatText(spec.ThroughputPerMin)
		xmlutil.Sub(dp, "savedValue").Text = "0.0"
		prop(t, "intProp", "calcMode", CalcModes[spec.CalcMode])
		return t, nil

	case "precise":
		t := xmlutil.New("PreciseThroughputTimer",
			xmlutil.Attr{Name: "guiclass", Value: "TestBeanGUI"},
			xmlutil.Attr{Name: "testclass", Value: "PreciseThroughputTimer"},
			xmlutil.Attr{Name: "testname", Value: name("Precise Throughput Timer")},
			xmlutil.Attr{Name: "enabled", Value: "true"})
		prop(t, "doubleProp", "throughput", floatText(spec.ThroughputPerSec))
		prop(t, "intProp", "throughputPeriod", spec.ThroughputPeriodSec)
		prop(t, "longProp", "duration", spec.ThroughputPeriodSec)
		prop(t, "intProp", "batchSize", 1)
		prop(t, "intProp", "batchThreadDelay", 0)
		prop(t, "longProp", "randomSeed", 0)
		return t, nil

	case "throughput_shaping":
		t := xmlutil.New(TstClassName,
			xmlutil.Attr{Name: "guiclass", Value: "kg.apc.jmeter.timers.VariableThroughputTimerGui"},
			xmlutil.Attr{Name: "testclass", Value: TstClassName},
			xmlutil.Attr{Name: "testname", Value: name("jp@gc - Throughput Shaping Timer")},
			xmlutil.Attr{Name: "enabled", Value: "true"})
		profile := xmlutil.Sub(t, "collectionProp", xmlutil.Attr{Name: "name", Value: "load_profile"})
		for _, step := range spec.ThroughputShapingSteps {
			values := []string{
				numberText(step.StartRps),
				numberText(step.EndRps),
				strconv.FormatInt(step.DurationSec, 10),
			}
			row := xmlutil.Sub(profile, "collectionProp",
				xmlutil.Attr{Name: "name", Value: strconv.FormatInt(int64(javaListHash(values)), 10)})
			for _, v := range values {
				prop(row, "stringProp", strconv.FormatInt(int64(javaHash(v)), 10), v)
			}
		}
		return t, nil

	case "sync":
		t := xmlutil.New("SyncTimer",
			xmlutil.Attr{Name: "guiclass", Value: "TestBeanGUI"},
			xmlutil.Attr{Name: "testclass", Value: "SyncTimer"},
			xmlutil.Attr{Name: "testname", Value: name("Synchronizing Timer")},
			xmlutil.Attr{Name: "enabled", Value: "true"})
		prop(t, "intProp", "groupSize", spec.GroupSize)
		prop(t, "longProp", "timeoutInMs", spec.TimeoutMs)
		return t, nil
	}
	return nil, berr("Loại timer chưa hỗ trợ: %s", spec.Kind)
}

// Var is an ordered key-value pair; variable order affects elementProp order
// in the JMX output (matching Python dict insertion order).
type Var struct {
	K string
	V string
}

func arguments(parent *xmlutil.Elem, name string, values []Var, gui string) *xmlutil.Elem {
	if gui == "" {
		gui = "ArgumentsPanel"
	}
	ep := xmlutil.Sub(parent, "elementProp",
		xmlutil.Attr{Name: "name", Value: name},
		xmlutil.Attr{Name: "elementType", Value: "Arguments"},
		xmlutil.Attr{Name: "guiclass", Value: gui},
		xmlutil.Attr{Name: "testclass", Value: "Arguments"},
		xmlutil.Attr{Name: "testname", Value: "User Defined Variables"},
		xmlutil.Attr{Name: "enabled", Value: "true"})
	coll := xmlutil.Sub(ep, "collectionProp", xmlutil.Attr{Name: "name", Value: "Arguments.arguments"})
	for _, kv := range values {
		item := xmlutil.Sub(coll, "elementProp",
			xmlutil.Attr{Name: "name", Value: kv.K},
			xmlutil.Attr{Name: "elementType", Value: "Argument"})
		prop(item, "stringProp", "Argument.name", kv.K)
		prop(item, "stringProp", "Argument.value", kv.V)
		prop(item, "stringProp", "Argument.metadata", "=")
	}
	return ep
}

func httpSampler(req *HttpRequest) *xmlutil.Elem {
	s := xmlutil.New("HTTPSamplerProxy",
		xmlutil.Attr{Name: "guiclass", Value: "HttpTestSampleGui"},
		xmlutil.Attr{Name: "testclass", Value: "HTTPSamplerProxy"},
		xmlutil.Attr{Name: "testname", Value: req.Name},
		xmlutil.Attr{Name: "enabled", Value: "true"})

	if req.Body != nil && *req.Body != "" {
		prop(s, "boolProp", "HTTPSampler.postBodyRaw", "true")
		ep := xmlutil.Sub(s, "elementProp",
			xmlutil.Attr{Name: "name", Value: "HTTPsampler.Arguments"},
			xmlutil.Attr{Name: "elementType", Value: "Arguments"})
		coll := xmlutil.Sub(ep, "collectionProp", xmlutil.Attr{Name: "name", Value: "Arguments.arguments"})
		item := xmlutil.Sub(coll, "elementProp",
			xmlutil.Attr{Name: "name", Value: ""},
			xmlutil.Attr{Name: "elementType", Value: "HTTPArgument"})
		prop(item, "boolProp", "HTTPArgument.always_encode", "false")
		prop(item, "stringProp", "Argument.value", *req.Body)
		prop(item, "stringProp", "Argument.metadata", "=")
	} else {
		ep := xmlutil.Sub(s, "elementProp",
			xmlutil.Attr{Name: "name", Value: "HTTPsampler.Arguments"},
			xmlutil.Attr{Name: "elementType", Value: "Arguments"},
			xmlutil.Attr{Name: "guiclass", Value: "HTTPArgumentsPanel"},
			xmlutil.Attr{Name: "testclass", Value: "Arguments"},
			xmlutil.Attr{Name: "testname", Value: "User Defined Variables"},
			xmlutil.Attr{Name: "enabled", Value: "true"})
		coll := xmlutil.Sub(ep, "collectionProp", xmlutil.Attr{Name: "name", Value: "Arguments.arguments"})
		for _, k := range sortedKeys(req.Params) {
			item := xmlutil.Sub(coll, "elementProp",
				xmlutil.Attr{Name: "name", Value: k},
				xmlutil.Attr{Name: "elementType", Value: "HTTPArgument"})
			prop(item, "boolProp", "HTTPArgument.always_encode", "false")
			prop(item, "stringProp", "Argument.name", k)
			prop(item, "stringProp", "Argument.value", req.Params[k])
			prop(item, "stringProp", "Argument.metadata", "=")
			prop(item, "boolProp", "HTTPArgument.use_equals", "true")
		}
	}

	prop(s, "stringProp", "HTTPSampler.path", req.Path)
	prop(s, "stringProp", "HTTPSampler.method", strings.ToUpper(req.Method))
	// Empty string means infinite, matching JMeter's template format.
	var conn, resp any
	if req.ConnectTimeoutMs != nil {
		conn = *req.ConnectTimeoutMs
	} else {
		conn = ""
	}
	if req.ResponseTimeoutMs != nil {
		resp = *req.ResponseTimeoutMs
	} else {
		resp = ""
	}
	prop(s, "stringProp", "HTTPSampler.connect_timeout", conn)
	prop(s, "stringProp", "HTTPSampler.response_timeout", resp)
	prop(s, "boolProp", "HTTPSampler.follow_redirects", boolText(req.FollowRedirects))
	prop(s, "boolProp", "HTTPSampler.auto_redirects", boolText(req.AutoRedirects))
	prop(s, "boolProp", "HTTPSampler.use_keepalive", boolText(req.UseKeepalive))
	prop(s, "boolProp", "HTTPSampler.DO_MULTIPART_POST", "false")
	return s
}

func boolText(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

func headerManager(headers map[string]string, name string) *xmlutil.Elem {
	hm := xmlutil.New("HeaderManager",
		xmlutil.Attr{Name: "guiclass", Value: "HeaderPanel"},
		xmlutil.Attr{Name: "testclass", Value: "HeaderManager"},
		xmlutil.Attr{Name: "testname", Value: name},
		xmlutil.Attr{Name: "enabled", Value: "true"})
	coll := xmlutil.Sub(hm, "collectionProp", xmlutil.Attr{Name: "name", Value: "HeaderManager.headers"})
	for _, k := range sortedKeys(headers) {
		item := xmlutil.Sub(coll, "elementProp",
			xmlutil.Attr{Name: "name", Value: ""},
			xmlutil.Attr{Name: "elementType", Value: "Header"})
		prop(item, "stringProp", "Header.name", k)
		prop(item, "stringProp", "Header.value", headers[k])
	}
	return hm
}

func dummySamplerElement(spec *DummySamplerSpec, name string) *xmlutil.Elem {
	s := xmlutil.New("kg.apc.jmeter.samplers.DummySampler",
		xmlutil.Attr{Name: "guiclass", Value: "kg.apc.jmeter.samplers.DummySamplerGui"},
		xmlutil.Attr{Name: "testclass", Value: "kg.apc.jmeter.samplers.DummySampler"},
		xmlutil.Attr{Name: "testname", Value: name},
		xmlutil.Attr{Name: "enabled", Value: "true"})
	// Keys must match the plugin's DummyElement.* (UPPER_SNAKE); wrong keys
	// cause the plugin to fall back to defaults (empty responseCode, success=false).
	prop(s, "boolProp", "WAITING", boolText(spec.Waiting))
	prop(s, "boolProp", "SUCCESFULL", boolText(spec.Successful))
	prop(s, "stringProp", "RESPONSE_CODE", spec.ResponseCode)
	prop(s, "stringProp", "RESPONSE_MESSAGE", spec.ResponseMessage)
	prop(s, "stringProp", "REQUEST_DATA", spec.RequestData)
	prop(s, "stringProp", "RESPONSE_DATA", spec.ResponseData)
	prop(s, "stringProp", "RESPONSE_TIME", strconv.FormatInt(spec.ResponseTime, 10))
	prop(s, "stringProp", "LATENCY", strconv.FormatInt(spec.Latency, 10))
	prop(s, "stringProp", "CONNECT", strconv.FormatInt(spec.Connect, 10))
	prop(s, "stringProp", "URL", spec.URL)
	return s
}

// SecretHeaderWarnings warns about secret headers with literal values.
func SecretHeaderWarnings(headers map[string]string) []string {
	var out []string
	for _, k := range sortedKeys(headers) {
		v := headers[k]
		if SecretHeaders[strings.ToLower(k)] && !strings.Contains(v, "${") {
			out = append(out, fmt.Sprintf(
				"Header %q ghi giá trị trực tiếp. JMX là plaintext và hay bị "+
					"commit — dùng ${__P(token,)} rồi truyền -Jtoken=... khi chạy.", k))
		}
	}
	return out
}
