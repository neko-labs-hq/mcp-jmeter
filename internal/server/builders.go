package server

import (
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"

	"github.com/neko-labs-hq/mcp-jmeter/internal/jmx"
	"github.com/neko-labs-hq/mcp-jmeter/internal/loadmodel"
	"github.com/neko-labs-hq/mcp-jmeter/internal/policy"
)

// checkRunGate is the single run-permission check for every path that can
// start JMeter: local run/validate/report and async submit.
func checkRunGate() error {
	if !policy.RunAllowed() {
		return fmt.Errorf("Việc chạy test đã bị tắt (JMETER_MCP_ALLOW_RUN=0).")
	}
	return nil
}

// authorizeRun reads a JMX file and applies the same execution policy as the
// local runner: the run gate plus the fail-closed target allow-list. Async
// submit calls this before uploading so JMETER_MCP_ALLOW_RUN=0 and
// JMETER_MCP_ALLOWED_HOSTS cannot be bypassed by delegating to a worker.
func authorizeRun(jmxPath string) ([]byte, error) {
	if err := checkRunGate(); err != nil {
		return nil, err
	}
	data, err := os.ReadFile(jmxPath)
	if err != nil {
		return nil, err
	}
	if err := checkJmxTargets(string(data)); err != nil {
		return nil, err
	}
	return data, nil
}

// checkJmxTargets performs a fail-closed host check for existing JMX files when an allow-list is set.
func checkJmxTargets(xmlText string) error {
	if policy.AllowedHosts() == nil {
		return nil
	}
	hosts, unprovable, err := jmx.ExtractHttpTargets(xmlText)
	if err != nil {
		return err
	}
	if len(unprovable) > 0 {
		uniq := map[string]bool{}
		var list []string
		for _, u := range unprovable {
			if !uniq[u] {
				uniq[u] = true
				list = append(list, u)
			}
		}
		sort.Strings(list)
		return fmt.Errorf(
			"JMX có domain HTTP dạng biến, không chứng minh được bằng allow-list "+
				"tĩnh: %s. Dùng host dạng literal hoặc gỡ biến trước khi chạy.",
			strings.Join(list, ", "))
	}
	uniq := map[string]bool{}
	var list []string
	for _, h := range hosts {
		if !uniq[h] {
			uniq[h] = true
			list = append(list, h)
		}
	}
	sort.Strings(list)
	for _, host := range list {
		if err := policy.CheckHost(host); err != nil {
			return err
		}
	}
	return nil
}

// buildAssertions — _build_assertions.
func buildAssertions(items []any) ([]*jmx.AssertionSpec, error) {
	var out []*jmx.AssertionSpec
	for index, raw := range items {
		a, ok := raw.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("assertions[%d] phải là object.", index)
		}
		patternsRaw := mget(a, "patterns", []any{})
		patternsList, _ := patternsRaw.([]any)
		var patterns []string
		for _, p := range patternsList {
			patterns = append(patterns, pyStr(p))
		}
		durMs, err := strictInt(mget(a, "duration_ms", int64(0)), fmt.Sprintf("assertions[%d].duration_ms", index))
		if err != nil {
			return nil, err
		}
		sizeBytes, err := strictInt(mget(a, "size_bytes", int64(0)), fmt.Sprintf("assertions[%d].size_bytes", index))
		if err != nil {
			return nil, err
		}
		var expected *string
		if v, ok := a["expected_value"]; ok && v != nil {
			s := pyStr(v)
			expected = &s
		}
		fieldName := pyStr(mget(a, "field", mget(a, "field_name", "body")))
		out = append(out, &jmx.AssertionSpec{
			Kind:          pyStr(mget(a, "kind", "response")),
			Name:          strPtr(a["name"]),
			FieldName:     fieldName,
			Match:         pyStr(mget(a, "match", "contains")),
			Patterns:      patterns,
			Negate:        pyBool(mget(a, "negate", false)),
			OrLogic:       pyBool(mget(a, "or_logic", false)),
			AssumeSuccess: pyBool(mget(a, "assume_success", false)),
			DurationMs:    durMs,
			SizeBytes:     sizeBytes,
			SizeOperator:  pyStr(mget(a, "size_operator", ">")),
			JsonPath:      pyStr(mget(a, "json_path", "$")),
			ExpectedValue: expected,
			ExpectNull:    pyBool(mget(a, "expect_null", false)),
			Invert:        pyBool(mget(a, "invert", false)),
			IsRegex:       pyBool(mget(a, "is_regex", false)),
		})
	}
	return out, nil
}

// buildExtractors — _build_extractors.
func buildExtractors(items []any) ([]*jmx.ExtractorSpec, error) {
	var out []*jmx.ExtractorSpec
	for index, raw := range items {
		e, ok := raw.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("extractors[%d] phải là object.", index)
		}
		mn, err := strictInt(mget(e, "match_number", int64(1)), fmt.Sprintf("extractors[%d].match_number", index))
		if err != nil {
			return nil, err
		}
		var refName string
		if v, ok := e["ref_name"]; ok {
			refName = pyStr(v)
		}
		out = append(out, &jmx.ExtractorSpec{
			Kind:          pyStr(mget(e, "kind", "json")),
			RefName:       refName,
			Name:          strPtr(e["name"]),
			JsonPath:      pyStr(mget(e, "json_path", "$")),
			Regex:         pyStr(mget(e, "regex", "")),
			Template:      pyStr(mget(e, "template", "$1$")),
			LeftBoundary:  pyStr(mget(e, "left_boundary", "")),
			RightBoundary: pyStr(mget(e, "right_boundary", "")),
			MatchNumber:   mn,
			DefaultValue:  pyStr(mget(e, "default_value", "NOT_FOUND")),
		})
	}
	return out, nil
}

// buildRequest (_build_request): request inherits plan-level defaults.
func buildRequest(r map[string]any, connectTimeoutMs, responseTimeoutMs *int64,
	followRedirects, autoRedirects, useKeepalive bool) (*jmx.HttpRequest, error) {
	var name string
	if v, ok := r["name"]; ok {
		name = pyStr(v)
	}
	var body *string
	if v, ok := r["body"]; ok && v != nil {
		s := pyStr(v)
		body = &s
	}
	params, err := strMap(mget(r, "params", map[string]any{}), "params")
	if err != nil {
		return nil, err
	}
	headers, err := strMap(mget(r, "headers", map[string]any{}), "headers")
	if err != nil {
		return nil, err
	}
	assertItems, _ := r["assertions"].([]any)
	assertions, err := buildAssertions(assertItems)
	if err != nil {
		return nil, err
	}
	extItems, _ := r["extractors"].([]any)
	extractors, err := buildExtractors(extItems)
	if err != nil {
		return nil, err
	}
	ct, err := optInt(mget(r, "connect_timeout_ms", connPtrOrNil(connectTimeoutMs)))
	if err != nil {
		return nil, err
	}
	rt, err := optInt(mget(r, "response_timeout_ms", connPtrOrNil(responseTimeoutMs)))
	if err != nil {
		return nil, err
	}
	var dummy *jmx.DummySamplerSpec
	if kind := strings.ToLower(pyStr(mget(r, "type", "http"))); kind != "http" {
		if kind != "dummy" {
			return nil, fmt.Errorf("Sampler %q: type không hợp lệ %q. Chọn: http / dummy.", name, kind)
		}
		rtime, err := strictIntOrNil(mget(r, "response_time_ms", int64(50)), "response_time_ms")
		if err != nil {
			return nil, err
		}
		latency, err := strictIntOrNil(mget(r, "latency_ms", int64(10)), "latency_ms")
		if err != nil {
			return nil, err
		}
		connect, err := strictIntOrNil(mget(r, "connect_ms", int64(5)), "connect_ms")
		if err != nil {
			return nil, err
		}
		dummy = &jmx.DummySamplerSpec{
			Waiting:         pyBool(mget(r, "is_waiting", true)),
			Successful:      pyBool(mget(r, "success", true)),
			ResponseCode:    pyStr(mget(r, "response_code", "200")),
			ResponseMessage: pyStr(mget(r, "response_message", "OK")),
			ResponseTime:    rtime,
			Latency:         latency,
			Connect:         connect,
			RequestData:     pyStr(mget(r, "request_data", "")),
			ResponseData:    pyStr(mget(r, "response_data", "")),
			URL:             pyStr(mget(r, "url", "")),
		}
	}
	req := &jmx.HttpRequest{
		Name:              name,
		Path:              pyStr(mget(r, "path", "/")),
		Method:            pyStr(mget(r, "method", "GET")),
		Body:              body,
		Params:            params,
		Headers:           headers,
		Assertions:        assertions,
		Extractors:        extractors,
		ConnectTimeoutMs:  ct,
		ResponseTimeoutMs: rt,
		FollowRedirects:   pyBool(mget(r, "follow_redirects", followRedirects)),
		AutoRedirects:     pyBool(mget(r, "auto_redirects", autoRedirects)),
		UseKeepalive:      pyBool(mget(r, "use_keepalive", useKeepalive)),
		Dummy:             dummy,
	}
	if err := req.Validate(); err != nil {
		return nil, err
	}
	return req, nil
}

func connPtrOrNil(p *int64) any {
	if p == nil {
		return nil
	}
	return *p
}

// buildCacheManager — _build_cache_manager.
func buildCacheManager(d map[string]any) (*jmx.CacheManagerSpec, error) {
	if d == nil {
		return nil, nil
	}
	maxSize, err := strictInt(mget(d, "max_size", int64(5000)), "cache_manager.max_size")
	if err != nil {
		return nil, err
	}
	spec := &jmx.CacheManagerSpec{
		Name:                    strPtr(d["name"]),
		ClearEachIteration:      pyBool(mget(d, "clear_each_iteration", false)),
		UseExpires:              pyBool(mget(d, "use_expires", true)),
		ControlledByThreadGroup: pyBool(mget(d, "controlled_by_thread_group", false)),
		MaxSize:                 maxSize,
	}
	if err := spec.Validate(); err != nil {
		return nil, err
	}
	return spec, nil
}

// buildAuthManager — _build_auth_manager.
func buildAuthManager(d map[string]any) (*jmx.AuthManagerSpec, error) {
	if d == nil {
		return nil, nil
	}
	var auths []*jmx.AuthorizationSpec
	if list, _ := d["authorizations"].([]any); list != nil {
		for _, raw := range list {
			a, ok := raw.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("auth_manager.authorizations phải là object.")
			}
			var url string
			if v, ok := a["url"]; ok {
				url = pyStr(v)
			}
			auths = append(auths, &jmx.AuthorizationSpec{
				Url:       url,
				Username:  pyStr(mget(a, "username", "")),
				Password:  pyStr(mget(a, "password", "")),
				Domain:    pyStr(mget(a, "domain", "")),
				Realm:     pyStr(mget(a, "realm", "")),
				Mechanism: pyStr(mget(a, "mechanism", "BASIC")),
			})
		}
	}
	spec := &jmx.AuthManagerSpec{
		Authorizations:          auths,
		Name:                    strPtr(d["name"]),
		ClearEachIteration:      pyBool(mget(d, "clear_each_iteration", false)),
		ControlledByThreadGroup: pyBool(mget(d, "controlled_by_thread_group", false)),
	}
	if err := spec.Validate(); err != nil {
		return nil, err
	}
	return spec, nil
}

// buildDnsCacheManager — _build_dns_cache_manager.
func buildDnsCacheManager(d map[string]any) (*jmx.DnsCacheManagerSpec, error) {
	if d == nil {
		return nil, nil
	}
	var hosts []*jmx.StaticHostSpec
	if list, _ := d["static_hosts"].([]any); list != nil {
		for _, raw := range list {
			h, ok := raw.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("dns_cache_manager.static_hosts phải là object.")
			}
			hosts = append(hosts, &jmx.StaticHostSpec{
				Name:    pyStr(h["name"]),
				Address: pyStr(h["address"]),
			})
		}
	}
	spec := &jmx.DnsCacheManagerSpec{
		StaticHosts:        hosts,
		Name:               strPtr(d["name"]),
		ClearEachIteration: pyBool(mget(d, "clear_each_iteration", false)),
	}
	if err := spec.Validate(); err != nil {
		return nil, err
	}
	return spec, nil
}

// buildLogicControllers — _build_logic_controllers.
func buildLogicControllers(items []any, connectTimeoutMs, responseTimeoutMs *int64,
	followRedirects, autoRedirects, useKeepalive bool) ([]*jmx.LogicControllerSpec, error) {
	var out []*jmx.LogicControllerSpec
	for _, raw := range items {
		lc, ok := raw.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("logic_controllers phải là object.")
		}
		var reqs []*jmx.HttpRequest
		reqList, _ := lc["requests"].([]any)
		for _, rr := range reqList {
			rm, ok := rr.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("logic_controllers.requests phải là object.")
			}
			req, err := buildRequest(rm, connectTimeoutMs, responseTimeoutMs,
				followRedirects, autoRedirects, useKeepalive)
			if err != nil {
				return nil, err
			}
			reqs = append(reqs, req)
		}
		var cond *string
		if v, ok := lc["condition"]; ok && v != nil {
			s := pyStr(v)
			cond = &s
		}
		tput, err := pyFloat(mget(lc, "throughput", 100.0))
		if err != nil {
			return nil, fmt.Errorf("logic controller throughput không phải số: %v", err)
		}
		countLimit, err := strictIntOrNil(mget(lc, "count_limit", int64(0)), "count_limit")
		if err != nil {
			return nil, err
		}
		spec := &jmx.LogicControllerSpec{
			Kind:           pyStr(mget(lc, "kind", "if")),
			Requests:       reqs,
			Name:           strPtr(lc["name"]),
			Condition:      cond,
			EvaluateAll:    pyBool(mget(lc, "evaluate_all", false)),
			UseExpression:  pyBool(mget(lc, "use_expression", true)),
			Style:          pyStr(mget(lc, "style", "percent")),
			Throughput:     tput,
			PerThread:      pyBool(mget(lc, "per_thread", false)),
			CountLimit:     countLimit,
			GenerateParent: pyBool(mget(lc, "generate_parent_sample", false)),
		}
		if err := spec.Validate(); err != nil {
			return nil, err
		}
		out = append(out, spec)
	}
	return out, nil
}

// authSecretWarnings — _auth_secret_warnings.
func authSecretWarnings(spec *jmx.AuthManagerSpec) []string {
	if spec == nil {
		return nil
	}
	var out []string
	for _, a := range spec.Authorizations {
		var leaked []string
		if a.Username != "" && !strings.Contains(a.Username, "${") {
			leaked = append(leaked, "username")
		}
		if a.Password != "" && !strings.Contains(a.Password, "${") {
			leaked = append(leaked, "password")
		}
		if len(leaked) > 0 {
			out = append(out, fmt.Sprintf(
				"Authorization cho %s ghi %s dạng literal. "+
					"JMX là plaintext và hay bị commit — dùng ${__P(pw,)} rồi truyền "+
					"-Jpw=... khi chạy.", pyRepr(a.Url), strings.Join(leaked, ", ")))
		}
	}
	return out
}

// configuredPeakThreads — _configured_peak_threads.
//
// A group without a scheduler has no statically known end point and is treated
// as active until the end of the calculation. End events are processed before
// start events at the same timestamp.
func configuredPeakThreads(groups []*jmx.ThreadGroupSpec) int64 {
	type event struct {
		at    float64
		delta int64
	}
	var events []event
	for _, g := range groups {
		start := float64(g.StartupDelaySec)
		events = append(events, event{start, g.NumThreads})
		if g.DurationSec != nil {
			events = append(events, event{start + float64(*g.DurationSec), -g.NumThreads})
		}
	}
	sort.SliceStable(events, func(i, j int) bool {
		if events[i].at != events[j].at {
			return events[i].at < events[j].at
		}
		// delta < 0 (end) before delta > 0 (start) — Python key: (t, delta > 0)
		return events[i].delta < 0 && events[j].delta >= 0
	})
	var active, peak int64
	for _, e := range events {
		active += e.delta
		if active > peak {
			peak = active
		}
	}
	return peak
}

// scenarioPeakThreads — configuredPeakThreads + casutg groups: each casutg
// holds target_level over [0, rampUp+hold) (no startup delay).
func scenarioPeakThreads(groups []*jmx.ThreadGroupSpec, concs []*jmx.ConcurrencyThreadGroupSpec) int64 {
	type event struct {
		at    float64
		delta int64
	}
	var events []event
	for _, g := range groups {
		start := float64(g.StartupDelaySec)
		events = append(events, event{start, g.NumThreads})
		if g.DurationSec != nil {
			events = append(events, event{start + float64(*g.DurationSec), -g.NumThreads})
		}
	}
	for _, g := range concs {
		events = append(events, event{0, g.TargetLevel})
		events = append(events, event{float64(g.RampUpSec + g.HoldSec), -g.TargetLevel})
	}
	sort.SliceStable(events, func(i, j int) bool {
		if events[i].at != events[j].at {
			return events[i].at < events[j].at
		}
		return events[i].delta < 0 && events[j].delta >= 0
	})
	var active, peak int64
	for _, e := range events {
		active += e.delta
		if active > peak {
			peak = active
		}
	}
	return peak
}

// csvFilenameAllowedExpression — _csv_filename_allowed_expression.
// Every ${...} segment must be __P(key,default); all other functions fail closed.
func csvFilenameAllowedExpression(filename string) bool {
	idx := 0
	for idx < len(filename) {
		start := strings.Index(filename[idx:], "${")
		if start < 0 {
			return true
		}
		start += idx
		end := strings.Index(filename[start:], "}")
		if end < 0 {
			return true
		}
		end += start
		segment := filename[start+2 : end]
		if !strings.HasPrefix(strings.TrimLeft(segment, " \t"), "__P") {
			return false
		}
		idx = end + 1
	}
	return true
}

// buildCsvDataSets — _build_csv_data_sets.
func buildCsvDataSets(items []any) ([]*jmx.CsvDataSetSpec, error) {
	var specs []*jmx.CsvDataSetSpec
	for index, raw := range items {
		item, ok := raw.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("csv_data_sets[%d] phải là object.", index)
		}
		if _, ok := item["filename"]; !ok {
			return nil, fmt.Errorf("csv_data_sets[%d] thiếu field: filename.", index)
		}
		filename := pyStr(item["filename"])
		if strings.Contains(filename, "${") {
			if !csvFilenameAllowedExpression(filename) {
				return nil, fmt.Errorf(
					"csv_data_sets[%d].filename chứa JMeter function ngoài __P: %q. "+
						"__groovy/__BeanShell/__javaScript/__jexl trong đường dẫn CSV "+
						"có thể đọc/ghi file ngoài sandbox khi JMeter chạy. Dùng "+
						"${__P(key,)} rồi truyền -Jkey=... lúc chạy.", index, filename)
			}
		} else {
			safe, err := policy.Safe(filename, false)
			if err != nil {
				return nil, err
			}
			filename = safe
		}
		spec := &jmx.CsvDataSetSpec{
			Filename:        filename,
			VariableNames:   pyStr(mget(item, "variable_names", "")),
			Name:            strPtr(item["name"]),
			Delimiter:       pyStr(mget(item, "delimiter", ",")),
			FileEncoding:    pyStr(mget(item, "file_encoding", "UTF-8")),
			QuotedData:      pyBool(mget(item, "quoted_data", false)),
			Recycle:         pyBool(mget(item, "recycle", true)),
			StopThread:      pyBool(mget(item, "stop_thread", false)),
			ShareMode:       pyStr(mget(item, "share_mode", "all")),
			IgnoreFirstLine: pyBool(mget(item, "ignore_first_line", false)),
		}
		if err := spec.Validate(); err != nil {
			return nil, err
		}
		specs = append(specs, spec)
	}
	return specs, nil
}

// timerOptions holds parameters for _build_timer_specs.
type timerOptions struct {
	ThinkTimeMs               any
	ThinkTimeRangeMs          any
	ThinkTimeDistribution     string
	ThroughputPerMin          any // nil if unset
	CalcMode                  string
	PreciseThroughputPerSec   any
	PrecisePeriodSec          any
	ThroughputShapingSchedule any
	SyncGroupSize             any
	SyncTimeoutMs             any
	OpenModel                 bool
}

// buildTimerSpecs (_build_timer_specs) returns (timers, shapingSteps, error).
func buildTimerSpecs(o timerOptions) ([]*jmx.TimerSpec, []*jmx.ThroughputShapingStep, error) {
	var timers []*jmx.TimerSpec

	thinkTime, err := strictIntOrNil(o.ThinkTimeMs, "think_time_ms")
	if err != nil {
		return nil, nil, err
	}
	thinkRange, err := strictIntOrNil(o.ThinkTimeRangeMs, "think_time_range_ms")
	if err != nil {
		return nil, nil, err
	}
	if thinkTime < 0 || thinkRange < 0 {
		return nil, nil, fmt.Errorf("think_time_ms và think_time_range_ms phải >= 0.")
	}
	if thinkTime > 0 {
		kind := "constant"
		if thinkRange > 0 {
			dist := strings.ToLower(strings.TrimSpace(o.ThinkTimeDistribution))
			if dist != "uniform" && dist != "gaussian" {
				return nil, nil, fmt.Errorf(
					"think_time_distribution phải là 'uniform' hoặc 'gaussian', nhận %q.",
					o.ThinkTimeDistribution)
			}
			kind = dist
		}
		timers = append(timers, &jmx.TimerSpec{
			Kind: kind, DelayMs: thinkTime, RangeMs: thinkRange,
		})
	} else if thinkRange > 0 {
		return nil, nil, fmt.Errorf(
			"think_time_range_ms > 0 mà think_time_ms = 0: JMeter tính delay = " +
				"offset + range, offset 0 nghĩa là có lúc think time gần bằng 0. " +
				"Đặt think_time_ms làm mức sàn.")
	}

	var rateControls []string
	if o.ThroughputPerMin != nil {
		rateControls = append(rateControls, "throughput_per_min")
	}
	if o.PreciseThroughputPerSec != nil {
		rateControls = append(rateControls, "precise_throughput_per_sec")
	}
	if o.ThroughputShapingSchedule != nil {
		rateControls = append(rateControls, "throughput_shaping_schedule")
	}
	if o.OpenModel {
		rateControls = append(rateControls, "open_model_schedule")
	}
	if len(rateControls) > 1 {
		return nil, nil, fmt.Errorf(
			"Không dùng đồng thời nhiều cơ chế điều khiển arrival rate: %s. "+
				"Chúng chồng lên nhau nên throughput thực tế không còn khớp "+
				"mục tiêu của bất kỳ cơ chế nào.", strings.Join(rateControls, ", "))
	}

	var shapingSteps []*jmx.ThroughputShapingStep
	if o.ThroughputShapingSchedule != nil {
		list, ok := o.ThroughputShapingSchedule.([]any)
		if !ok {
			return nil, nil, fmt.Errorf("throughput_shaping_schedule phải là một danh sách.")
		}
		for index, raw := range list {
			m, ok := raw.(map[string]any)
			if !ok {
				return nil, nil, fmt.Errorf("throughput_shaping_schedule[%d] phải là object.", index)
			}
			var missing []string
			for _, k := range []string{"start_rps", "end_rps", "duration_sec"} {
				if _, ok := m[k]; !ok {
					missing = append(missing, k)
				}
			}
			if len(missing) > 0 {
				sort.Strings(missing)
				return nil, nil, fmt.Errorf("throughput_shaping_schedule[%d] thiếu field: %s.",
					index, strings.Join(missing, ", "))
			}
			startRps, err := pyFloatStrict(m["start_rps"])
			if err != nil {
				return nil, nil, fmt.Errorf("throughput_shaping_schedule[%d].start_rps không phải số.", index)
			}
			endRps, err := pyFloatStrict(m["end_rps"])
			if err != nil {
				return nil, nil, fmt.Errorf("throughput_shaping_schedule[%d].end_rps không phải số.", index)
			}
			dur, err := strictInt(m["duration_sec"], fmt.Sprintf("throughput_shaping_schedule[%d].duration_sec", index))
			if err != nil {
				return nil, nil, err
			}
			step := &jmx.ThroughputShapingStep{StartRps: startRps, EndRps: endRps, DurationSec: dur}
			shapingSteps = append(shapingSteps, step)
		}
		timers = append(timers, &jmx.TimerSpec{
			Kind:                   "throughput_shaping",
			ThroughputShapingSteps: shapingSteps,
		})
	}
	if o.ThroughputPerMin != nil {
		v, err := pyFloat(o.ThroughputPerMin)
		if err != nil {
			return nil, nil, fmt.Errorf("throughput_per_min không phải số.")
		}
		timers = append(timers, &jmx.TimerSpec{
			Kind: "throughput", ThroughputPerMin: v, CalcMode: o.CalcMode,
		})
	}
	if o.PreciseThroughputPerSec != nil {
		v, err := pyFloat(o.PreciseThroughputPerSec)
		if err != nil {
			return nil, nil, fmt.Errorf("precise_throughput_per_sec không phải số.")
		}
		period, err := strictIntOrNil(o.PrecisePeriodSec, "precise_period_sec")
		if err != nil {
			return nil, nil, err
		}
		if period <= 0 {
			return nil, nil, fmt.Errorf("precise_period_sec phải là số nguyên > 0.")
		}
		timers = append(timers, &jmx.TimerSpec{
			Kind: "precise", ThroughputPerSec: v, ThroughputPeriodSec: period,
		})
	}
	if o.SyncGroupSize != nil {
		gs, err := strictIntOrNil(o.SyncGroupSize, "sync_group_size")
		if err != nil {
			return nil, nil, err
		}
		tm, err := strictIntOrNil(o.SyncTimeoutMs, "sync_timeout_ms")
		if err != nil {
			return nil, nil, err
		}
		timers = append(timers, &jmx.TimerSpec{
			Kind: "sync", GroupSize: gs, TimeoutMs: tm,
		})
	}
	for _, t := range timers {
		if err := t.Validate(); err != nil {
			return nil, nil, err
		}
	}
	return timers, shapingSteps, nil
}

// strictIntOrNil behaves like strictInt, but bool yields a "must be integer" error (matching
// Python's isinstance check before int check).
func strictIntOrNil(v any, field string) (int64, error) {
	if v == nil {
		return 0, nil
	}
	if _, ok := v.(bool); ok {
		return 0, fmt.Errorf("%s phải là số nguyên >= 0.", field)
	}
	n, err := strictInt(v, field)
	if err != nil {
		return 0, fmt.Errorf("%s phải là số nguyên >= 0.", field)
	}
	return n, nil
}

// buildScenarioGroup (_build_scenario_group) returns (spec, info, error).
func buildScenarioGroup(raw map[string]any, connectTimeoutMs, responseTimeoutMs *int64,
	followRedirects, autoRedirects, useKeepalive bool) (*jmx.ScenarioGroupSpec, map[string]any, error) {
	nameV, ok := raw["name"]
	name, isStr := nameV.(string)
	if !ok || !isStr || strings.TrimSpace(name) == "" {
		return nil, nil, fmt.Errorf("Mỗi scenario group cần name là chuỗi không rỗng.")
	}
	model := strings.ToLower(strings.TrimSpace(pyStr(mget(raw, "model", ""))))
	if model != "closed" && model != "open" && model != "concurrency" {
		return nil, nil, fmt.Errorf("Scenario group %q: model phải là 'closed', 'open' hoặc 'concurrency'.", name)
	}

	var groupCT, groupRT *int64
	if v, ok := raw["connect_timeout_ms"]; ok {
		p, err := optInt(v)
		if err != nil {
			return nil, nil, err
		}
		groupCT = p
	} else {
		groupCT = connectTimeoutMs
	}
	if v, ok := raw["response_timeout_ms"]; ok {
		p, err := optInt(v)
		if err != nil {
			return nil, nil, err
		}
		groupRT = p
	} else {
		groupRT = responseTimeoutMs
	}
	groupFR := pyBool(mget(raw, "follow_redirects", followRedirects))
	groupAR := pyBool(mget(raw, "auto_redirects", autoRedirects))
	groupKA := pyBool(mget(raw, "use_keepalive", useKeepalive))

	requestRows, _ := raw["requests"].([]any)
	var requests []*jmx.HttpRequest
	for _, rr := range requestRows {
		rm, ok := rr.(map[string]any)
		if !ok {
			return nil, nil, fmt.Errorf("Scenario group %q: requests phải là danh sách object.", name)
		}
		req, err := buildRequest(rm, groupCT, groupRT, groupFR, groupAR, groupKA)
		if err != nil {
			return nil, nil, err
		}
		requests = append(requests, req)
	}
	lcItems, _ := raw["logic_controllers"].([]any)
	controllers, err := buildLogicControllers(lcItems, groupCT, groupRT, groupFR, groupAR, groupKA)
	if err != nil {
		return nil, nil, err
	}

	var typedOpenSteps []*loadmodel.Step
	var schedule *string
	var group any
	if model == "concurrency" {
		// jpgc-casutg: staged closed-model ramp (Go-only extension).
		var rejected []string
		for _, k := range []string{"num_threads", "ramp_time_sec", "loops", "duration_sec",
			"startup_delay_sec", "same_user_on_next_iteration",
			"open_model_schedule", "open_model_profile", "open_model_random_seed",
			"open_model_on_sample_error"} {
			if _, ok := raw[k]; ok {
				rejected = append(rejected, k)
			}
		}
		sort.Strings(rejected)
		if len(rejected) > 0 {
			return nil, nil, fmt.Errorf("Concurrency scenario %q không nhận fields của model khác: %s.",
				name, strings.Join(rejected, ", "))
		}
		target, err := strictIntOrNil(raw["target_level"], "target_level")
		if err != nil {
			return nil, nil, err
		}
		if raw["target_level"] == nil {
			return nil, nil, fmt.Errorf("Concurrency scenario %q cần target_level.", name)
		}
		rampUp, err := strictIntOrNil(mget(raw, "ramp_up_sec", int64(60)), "ramp_up_sec")
		if err != nil {
			return nil, nil, err
		}
		steps, err := strictIntOrNil(mget(raw, "steps", int64(10)), "steps")
		if err != nil {
			return nil, nil, err
		}
		hold, err := strictIntOrNil(mget(raw, "hold_sec", int64(60)), "hold_sec")
		if err != nil {
			return nil, nil, err
		}
		iterations, err := strictIntOrNil(mget(raw, "iterations", int64(0)), "iterations")
		if err != nil {
			return nil, nil, err
		}
		cg := &jmx.ConcurrencyThreadGroupSpec{
			Name:          name,
			TargetLevel:   target,
			RampUpSec:     rampUp,
			Steps:         steps,
			HoldSec:       hold,
			Iterations:    iterations,
			Unit:          pyStr(mget(raw, "unit", "S")),
			OnSampleError: pyStr(mget(raw, "on_sample_error", "continue")),
		}
		if err := cg.Validate(); err != nil {
			return nil, nil, err
		}
		group = cg
	} else if model == "closed" {
		var openOnly []string
		for _, k := range []string{"open_model_schedule", "open_model_profile", "open_model_random_seed", "open_model_on_sample_error"} {
			if _, ok := raw[k]; ok {
				openOnly = append(openOnly, k)
			}
		}
		sort.Strings(openOnly)
		if len(openOnly) > 0 {
			return nil, nil, fmt.Errorf("Closed scenario %q không nhận open-only fields: %s.",
				name, strings.Join(openOnly, ", "))
		}
		numThreads, err := strictIntOrNil(mget(raw, "num_threads", int64(10)), "num_threads")
		if err != nil {
			return nil, nil, err
		}
		rampTime, err := strictIntOrNil(mget(raw, "ramp_time_sec", int64(10)), "ramp_time_sec")
		if err != nil {
			return nil, nil, err
		}
		loops, err := strictIntOrNil(mget(raw, "loops", int64(1)), "loops")
		if err != nil {
			return nil, nil, err
		}
		var duration *int64
		if v, ok := raw["duration_sec"]; ok && v != nil {
			d, err := strictInt(v, "duration_sec")
			if err != nil {
				return nil, nil, err
			}
			duration = &d
		}
		delay, err := strictIntOrNil(mget(raw, "startup_delay_sec", int64(0)), "startup_delay_sec")
		if err != nil {
			return nil, nil, err
		}
		tg := &jmx.ThreadGroupSpec{
			Name:                    name,
			NumThreads:              numThreads,
			RampTimeSec:             rampTime,
			Loops:                   loops,
			DurationSec:             duration,
			StartupDelaySec:         delay,
			SameUserOnNextIteration: pyBool(mget(raw, "same_user_on_next_iteration", true)),
			OnSampleError:           pyStr(mget(raw, "on_sample_error", "continue")),
		}
		if err := tg.Validate(); err != nil {
			return nil, nil, err
		}
		group = tg
	} else {
		var closedOnly []string
		for _, k := range []string{"num_threads", "ramp_time_sec", "loops", "duration_sec",
			"startup_delay_sec", "same_user_on_next_iteration", "on_sample_error"} {
			if _, ok := raw[k]; ok {
				closedOnly = append(closedOnly, k)
			}
		}
		sort.Strings(closedOnly)
		if len(closedOnly) > 0 {
			return nil, nil, fmt.Errorf("Open scenario %q không nhận closed-only fields: %s.",
				name, strings.Join(closedOnly, ", "))
		}
		scheduleValue, hasSchedule := raw["open_model_schedule"]
		profileValue, hasProfile := raw["open_model_profile"]
		if hasSchedule && scheduleValue != nil && hasProfile && profileValue != nil {
			return nil, nil, fmt.Errorf("Open scenario %q: open_model_schedule và open_model_profile loại trừ nhau.", name)
		}
		if hasProfile && profileValue != nil {
			rows, ok := profileValue.([]any)
			if !ok {
				return nil, nil, fmt.Errorf("open_model_profile phải là danh sách không rỗng.")
			}
			steps, err := loadmodel.ParseProfile(rows)
			if err != nil {
				return nil, nil, err
			}
			typedOpenSteps = steps
			s, err := loadmodel.CompileProfile(steps)
			if err != nil {
				return nil, nil, err
			}
			schedule = &s
		} else if hasSchedule && scheduleValue != nil {
			s := pyStr(scheduleValue)
			if _, err := loadmodel.ValidateSchedule(s); err != nil {
				return nil, nil, err
			}
			schedule = &s
		} else {
			return nil, nil, fmt.Errorf("Open scenario %q cần open_model_schedule hoặc open_model_profile.", name)
		}
		seed, err := strictIntOrNil(mget(raw, "open_model_random_seed", int64(0)), "open_model_random_seed")
		if err != nil {
			return nil, nil, err
		}
		og := &jmx.OpenModelThreadGroupSpec{
			Name:          name,
			Schedule:      *schedule,
			RandomSeed:    seed,
			OnSampleError: pyStr(mget(raw, "open_model_on_sample_error", "continue")),
		}
		if err := og.Validate(); err != nil {
			return nil, nil, err
		}
		group = og
	}

	timers, shapingSteps, err := buildTimerSpecs(timerOptions{
		ThinkTimeMs:               mget(raw, "think_time_ms", int64(0)),
		ThinkTimeRangeMs:          mget(raw, "think_time_range_ms", int64(0)),
		ThinkTimeDistribution:     pyStr(mget(raw, "think_time_distribution", "uniform")),
		ThroughputPerMin:          raw["throughput_per_min"],
		CalcMode:                  pyStr(mget(raw, "calc_mode", "all active threads (shared)")),
		PreciseThroughputPerSec:   raw["precise_throughput_per_sec"],
		PrecisePeriodSec:          mget(raw, "precise_period_sec", int64(3600)),
		ThroughputShapingSchedule: raw["throughput_shaping_schedule"],
		SyncGroupSize:             raw["sync_group_size"],
		SyncTimeoutMs:             mget(raw, "sync_timeout_ms", int64(0)),
		OpenModel:                 model == "open",
	})
	if err != nil {
		return nil, nil, err
	}

	var cookie *jmx.CookieManagerSpec
	if pyBool(mget(raw, "use_cookie_manager", false)) {
		cookie = &jmx.CookieManagerSpec{
			ClearEachIteration: pyBool(mget(raw, "cookie_clear_each_iteration", false)),
			Policy:             "standard",
		}
		if err := cookie.Validate(); err != nil {
			return nil, nil, err
		}
	}
	assertItems, _ := raw["assertions"].([]any)
	assertions, err := buildAssertions(assertItems)
	if err != nil {
		return nil, nil, err
	}
	csvItems, _ := raw["csv_data_sets"].([]any)
	csvSpecs, err := buildCsvDataSets(csvItems)
	if err != nil {
		return nil, nil, err
	}
	defaultHeaders, err := strMap(mget(raw, "headers", map[string]any{}), "headers")
	if err != nil {
		return nil, nil, err
	}
	userVars, err := strMap(mget(raw, "user_variables", map[string]any{}), "user_variables")
	if err != nil {
		return nil, nil, err
	}
	cacheMgr, err := buildCacheManager(mustMap(raw, "cache_manager"))
	if err != nil {
		return nil, nil, err
	}
	authMgr, err := buildAuthManager(mustMap(raw, "auth_manager"))
	if err != nil {
		return nil, nil, err
	}
	dnsMgr, err := buildDnsCacheManager(mustMap(raw, "dns_cache_manager"))
	if err != nil {
		return nil, nil, err
	}

	scenario := &jmx.ScenarioGroupSpec{
		Group:                    group,
		Requests:                 requests,
		LogicControllers:         controllers,
		DefaultHeaders:           defaultHeaders,
		Timers:                   timers,
		UserVariables:            userVars,
		Assertions:               assertions,
		CsvDataSets:              csvSpecs,
		CookieManager:            cookie,
		CacheManager:             cacheMgr,
		AuthManager:              authMgr,
		DnsCacheManager:          dnsMgr,
		TransactionName:          strPtr(raw["transaction_name"]),
		TransactionParent:        pyBool(mget(raw, "transaction_parent", false)),
		TransactionIncludeTimers: pyBool(mget(raw, "transaction_include_timers", false)),
	}
	if err := scenario.Validate(); err != nil {
		return nil, nil, err
	}

	var controllerRequests []*jmx.HttpRequest
	for _, c := range controllers {
		controllerRequests = append(controllerRequests, c.Requests...)
	}
	allRequests := append(append([]*jmx.HttpRequest{}, requests...), controllerRequests...)
	var sched any
	if schedule != nil {
		sched = *schedule
	}
	info := map[string]any{
		"name":                       name,
		"model":                      model,
		"requests":                   requests,
		"controllers":                controllers,
		"all_requests":               allRequests,
		"assertions":                 assertions,
		"csv_specs":                  csvSpecs,
		"shaping_steps":              shapingSteps,
		"typed_open_steps":           typedOpenSteps,
		"schedule":                   sched,
		"think_time_ms":              mget(raw, "think_time_ms", int64(0)),
		"precise_throughput_per_sec": raw["precise_throughput_per_sec"],
		"sync_group_size":            raw["sync_group_size"],
		"sync_timeout_ms":            mget(raw, "sync_timeout_ms", int64(0)),
	}
	return scenario, info, nil
}

// mustMap returns the object field or nil for absent/nil.
func mustMap(m map[string]any, key string) map[string]any {
	v, ok := m[key]
	if !ok || v == nil {
		return nil
	}
	if d, ok := v.(map[string]any); ok {
		return d
	}
	return nil
}

// pyRepr mimics Python repr() for strings in messages: prefers single quotes,
// switching to double quotes when containing single quotes to preserve message parity with the oracle.
func pyRepr(s string) string {
	if strings.Contains(s, "'") && !strings.Contains(s, `"`) {
		return strconv.Quote(s)
	}
	r := strings.NewReplacer(`\`, `\\`, "'", `\'`, "\n", `\n`, "\r", `\r`, "\t", `\t`)
	return "'" + r.Replace(s) + "'"
}

func prefixed(groupName, message string) string {
	return fmt.Sprintf("Scenario %s: %s", pyRepr(groupName), message)
}
