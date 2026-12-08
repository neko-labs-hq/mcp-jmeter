package server

// prepare_test_plan — high-level planner: short schema -> create_test_plan
// args -> JMX. Does not parse natural language; the model maps chat input
// into this object, and the server normalizes, validates, and builds the plan.
//
// This tool does NOT run the test — it only creates the plan and returns `next`
// pointing to run_test_suite. create_test_plan remains the escape hatch for advanced args.

import (
	"fmt"
	"math"
	"net/url"
	"strconv"
	"strings"
)

// prepareIssue represents a structured validation error for clients to display or re-prompt accurately.
type prepareIssue struct {
	Code   string `json:"code"`
	Field  string `json:"field"`
	Reason string `json:"reason"`
	Fix    string `json:"fix,omitempty"`
}

// PrepareTestPlan — entrypoint tool.
func PrepareTestPlan(args map[string]any) map[string]any {
	out, err := prepareTestPlanImpl(args)
	if err != nil {
		return errDict(err)
	}
	return out
}

type prepareState struct {
	issues      []prepareIssue
	questions   []string
	warnings    []string
	assumptions []string
}

func (s *prepareState) missing(field, reason, fix string) {
	s.issues = append(s.issues, prepareIssue{
		Code: "MISSING_FIELD", Field: field, Reason: reason, Fix: fix})
	s.questions = append(s.questions, fix)
}

func (s *prepareState) conflict(code, field, reason, fix string) {
	s.issues = append(s.issues, prepareIssue{
		Code: code, Field: field, Reason: reason, Fix: fix})
	s.questions = append(s.questions, fix)
}

func (s *prepareState) invalid(field, reason, fix string) {
	s.conflict("INVALID_VALUE", field, reason, fix)
}

func (s *prepareState) warn(format string, a ...any) {
	s.warnings = append(s.warnings, fmt.Sprintf(format, a...))
}

func (s *prepareState) assume(format string, a ...any) {
	s.assumptions = append(s.assumptions, fmt.Sprintf(format, a...))
}

func optObject(a map[string]any, key string) map[string]any {
	if v, ok := a[key]; ok && v != nil {
		if m, ok := v.(map[string]any); ok {
			return m
		}
	}
	return nil
}

func prepareTestPlanImpl(a map[string]any) (map[string]any, error) {
	name := strings.TrimSpace(pyStr(mget(a, "name", "")))
	if name == "" {
		return nil, fmt.Errorf("name là bắt buộc (tên plan/test).")
	}
	target := optObject(a, "target")
	if target == nil {
		return nil, fmt.Errorf("target là bắt buộc (chứa base_url/host và requests).")
	}
	workload := optObject(a, "workload")
	if workload == nil {
		return nil, fmt.Errorf("workload là bắt buộc (chứa mode và thông số tải).")
	}
	acceptance := optObject(a, "acceptance")
	if acceptance == nil {
		acceptance = map[string]any{}
	}

	st := &prepareState{}
	if v := a["acceptance"]; v != nil {
		if _, ok := v.(map[string]any); !ok {
			st.invalid("acceptance", "acceptance must be an object.", "Provide an object containing SLO thresholds.")
		}
	}
	validateAcceptance(acceptance, st)

	// --- target → host/protocol/port + plan-level args ---
	planArgs, info, err := prepareTarget(target, st)
	if err != nil {
		return nil, err
	}

	fileName := strings.TrimSpace(pyStr(mget(a, "file_name", "")))
	if fileName == "" {
		fileName = name + ".jmx"
	}
	planArgs["file_name"] = fileName
	planArgs["host"] = info.host

	mode := strings.ToLower(strings.TrimSpace(pyStr(mget(workload, "mode", ""))))
	var normalized map[string]any
	var createArgs map[string]any
	switch mode {
	case "closed", "open", "concurrency", "smoke", "mixed":
		createArgs, normalized, err = prepareWorkload(planArgs, target, workload, mode, st)
	default:
		return nil, fmt.Errorf("workload.mode không hợp lệ %q. Chọn: closed / open / concurrency / mixed / smoke.", mode)
	}
	if err != nil {
		return nil, err
	}

	// --- state-changing methods ---
	stateChanging := collectStateChangingMethods(createArgs)
	allowStateChanging, _ := a["allow_state_changing_requests"].(bool)
	if v := a["allow_state_changing_requests"]; v != nil {
		if _, ok := v.(bool); !ok {
			st.invalid("allow_state_changing_requests", "Expected a boolean; strings such as false are not consent.", "Use true or false.")
		}
	}
	if len(stateChanging) > 0 && !allowStateChanging {
		st.warn("Plan có method thay đổi state (%s): smoke validation của "+
			"run_test_suite sẽ chặn chúng trừ khi allow_state_changing_requests=true. "+
			"Chỉ bật cho hệ thống test/dữ liệu được phép mutate.",
			strings.Join(stateChanging, ", "))
	}

	if len(st.issues) > 0 {
		missing := []map[string]any{}
		conflicts := []map[string]any{}
		for _, is := range st.issues {
			env := map[string]any{
				"code": is.Code, "field": is.Field, "reason": is.Reason,
			}
			if is.Fix != "" {
				env["fix"] = is.Fix
			}
			if is.Code == "MISSING_FIELD" {
				missing = append(missing, env)
			} else {
				conflicts = append(conflicts, env)
			}
		}
		questions := st.questions
		if questions == nil {
			questions = []string{}
		}
		warnings := st.warnings
		if warnings == nil {
			warnings = []string{}
		}
		return map[string]any{
			"ok":              true,
			"ready":           false,
			"missing":         missing,
			"conflicts":       conflicts,
			"questions":       questions,
			"warnings":        warnings,
			"normalized_plan": normalized,
		}, nil
	}

	// --- build JMX via existing builder ---
	created := CreateTestPlan(createArgs)
	if ok, _ := created["ok"].(bool); !ok {
		return created, nil
	}

	// --- next step ---
	nextArgs := map[string]any{"jmx_file": created["path"]}
	for _, k := range []string{
		"max_p95_ms", "max_p99_ms", "max_error_pct",
		"min_throughput_per_sec", "max_mean_ms", "per_label",
	} {
		if v, ok := acceptance[k]; ok && v != nil {
			nextArgs[k] = v
		}
	}
	if allowStateChanging {
		nextArgs["allow_state_changing_requests"] = true
	}

	warnings := append([]string{}, st.warnings...)
	if w, ok := created["warnings"].([]string); ok {
		warnings = append(warnings, w...)
	}
	if warnings == nil {
		warnings = []string{}
	}
	assumptions := st.assumptions
	if assumptions == nil {
		assumptions = []string{}
	}

	return map[string]any{
		"ok":              true,
		"ready":           true,
		"jmx_file":        created["path"],
		"normalized_plan": normalized,
		"assumptions":     assumptions,
		"warnings":        warnings,
		"requiredPlugins": created["requiredPlugins"],
		"derived":         created["derived"],
		"next": map[string]any{
			"tool":      "run_test_suite",
			"arguments": nextArgs,
		},
	}, nil
}

// Validate SLO values before writing a plan; malformed values must not be
// forwarded to an evaluator that could skip them.
func validateAcceptance(a map[string]any, st *prepareState) {
	for k, v := range a {
		if k == "per_label" {
			if _, ok := v.(bool); !ok {
				st.invalid("acceptance."+k, "per_label must be a boolean.", "Use true or false.")
			}
			continue
		}
		switch k {
		case "max_p95_ms", "max_p99_ms", "max_error_pct", "min_throughput_per_sec", "max_mean_ms":
			if v == nil {
				continue
			}
			f, err := pyFloatStrict(v)
			if err != nil || math.IsNaN(f) || math.IsInf(f, 0) || f < 0 || (k == "max_error_pct" && f > 100) {
				st.invalid("acceptance."+k, "Threshold must be a finite non-negative number (error percent <= 100).", "Correct the threshold value.")
			}
		default:
			st.conflict("UNKNOWN_SLO_FIELD", "acceptance."+k, "Unknown SLO field would be ignored.", "Use max_p95_ms, max_p99_ms, max_mean_ms, max_error_pct or min_throughput_per_sec.")
		}
	}
}

// --- target parsing ---

type prepareHostInfo struct {
	host string
}

// prepareTarget parses base_url or host/protocol/port and builds plan-level args.
// pathPrefix from base_url is applied to each request.path later (see
// normalizeRequests).
func prepareTarget(target map[string]any, st *prepareState) (map[string]any, prepareHostInfo, error) {
	args := map[string]any{}
	info := prepareHostInfo{}
	pathPrefix := ""

	for _, k := range []string{
		"headers", "assertions", "user_variables", "csv_data_sets",
		"cache_manager", "auth_manager", "dns_cache_manager",
		"use_cookie_manager", "cookie_clear_each_iteration", "parameterize",
	} {
		if v, ok := target[k]; ok && v != nil {
			args[k] = v
		}
	}
	// Explicit null timeouts mean infinite in create_test_plan; preserve them.
	for _, k := range []string{"connect_timeout_ms", "response_timeout_ms"} {
		if v, ok := target[k]; ok {
			args[k] = v
		}
	}
	for _, k := range []string{
		"think_time_ms", "think_time_range_ms", "think_time_distribution",
		"follow_redirects", "auto_redirects", "use_keepalive",
		"overwrite",
	} {
		if v, ok := target[k]; ok && v != nil {
			args[k] = v
		}
	}

	baseURL := strings.TrimSpace(pyStr(mget(target, "base_url", "")))
	if baseURL != "" {
		if host := strings.TrimSpace(pyStr(mget(target, "host", ""))); host != "" {
			st.conflict("BASE_URL_AND_HOST", "target.host",
				"Provide either target.base_url or target.host, not both.",
				"Remove target.host and keep the absolute target.base_url.")
		}
		u, err := url.Parse(baseURL)
		if err != nil || u.Host == "" {
			return nil, info, fmt.Errorf("target.base_url không parse được: %q", baseURL)
		}
		scheme := strings.ToLower(u.Scheme)
		if scheme != "http" && scheme != "https" {
			return nil, info, fmt.Errorf("target.base_url scheme phải là http hoặc https, nhận %q.", u.Scheme)
		}
		if u.User != nil {
			return nil, info, fmt.Errorf("target.base_url chứa userinfo (credentials). " +
				"Credential trong URL là rò rỉ vĩnh viễn — dùng headers/authorization.")
		}
		info.host = u.Hostname()
		if info.host == "" {
			return nil, info, fmt.Errorf("target.base_url thiếu host: %q", baseURL)
		}
		args["protocol"] = scheme
		if portStr := u.Port(); portStr != "" {
			p, err := strconv.ParseInt(portStr, 10, 64)
			if err != nil || p < 1 || p > 65535 {
				return nil, info, fmt.Errorf("target.base_url port không hợp lệ: %q", portStr)
			}
			args["port"] = p
		}
		if u.RawQuery != "" || u.Fragment != "" {
			st.warn("target.base_url có query/fragment; phần này bị bỏ qua — " +
				"đưa query vào từng request nếu cần.")
		}
		if p := strings.Trim(u.EscapedPath(), "/"); p != "" {
			pathPrefix = "/" + p
		}
	} else {
		host := strings.TrimSpace(pyStr(mget(target, "host", "")))
		if host == "" {
			st.missing("target.host",
				"Cần host đích của test.",
				"Provide target.base_url (vd http://localhost:8080) hoặc target.host.")
		} else {
			info.host = host
		}
		if v, ok := target["protocol"]; ok && v != nil {
			args["protocol"] = strings.ToLower(pyStr(v))
		}
		if pv, ok := target["port"]; ok && pv != nil {
			p, err := strictInt(pv, "target.port")
			if err != nil {
				return nil, info, err
			}
			args["port"] = p
		}
	}
	// pathPrefix is applied to request.path in prepareWorkload.
	if pathPrefix != "" {
		args["__path_prefix"] = pathPrefix
	}
	return args, info, nil
}

// joinPathPrefix prepends the base_url prefix to the request path.
func joinPathPrefix(prefix, p string) string {
	if prefix == "" {
		return p
	}
	p = "/" + strings.TrimLeft(p, "/")
	if p == "/" {
		return prefix + "/"
	}
	return prefix + p
}

// normalizeRequests copies request dicts, applies pathPrefix, and converts expected_status
// into a response-code assertion if the request lacks an assertion with field=code.
func normalizeRequests(raw any, prefix string, st *prepareState, fieldPath string) ([]any, error) {
	rows, ok := raw.([]any)
	if !ok || len(rows) == 0 {
		return nil, nil
	}
	out := make([]any, 0, len(rows))
	for i, rr := range rows {
		rm, ok := rr.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("requests[%d] phải là object.", i)
		}
		cp := make(map[string]any, len(rm)+2)
		for k, v := range rm {
			cp[k] = v
		}
		if prefix != "" {
			p, ok := cp["path"].(string)
			if !ok || !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//") {
				return nil, fmt.Errorf("requests[%d].path must start with exactly one / before applying the base_url prefix.", i)
			}
			cp["path"] = joinPathPrefix(prefix, p)
		}
		if es, ok := cp["expected_status"]; ok && es != nil {
			delete(cp, "expected_status")
			code, valid := expectedStatusCode(es)
			if !valid {
				st.invalid(fieldPath+"["+strconv.Itoa(i)+"].expected_status",
					fmt.Sprintf("expected_status phải là một HTTP status code hợp lệ (100-599), nhận %s.", pyStr(es)),
					"Provide a single status as an integer or numeric string (e.g. 200 or \"201\"). "+
						"For multiple acceptable codes, add explicit assertions[] instead.")
			} else {
				hasCodeAssert := false
				if asserts, ok := cp["assertions"].([]any); ok {
					for _, as := range asserts {
						if am, ok := as.(map[string]any); ok &&
							pyStr(mget(am, "field", mget(am, "field_name", ""))) == "code" {
							hasCodeAssert = true
							break
						}
					}
				}
				if !hasCodeAssert {
					asserts, _ := cp["assertions"].([]any)
					cp["assertions"] = append(asserts, map[string]any{
						"kind": "response", "field": "code",
						"match": "equals", "patterns": []any{code},
					})
				}
			}
		}
		out = append(out, cp)
	}
	return out, nil
}

// expectedStatusCode validates expected_status: exactly one HTTP status
// code (100-599) as an integer or numeric string. Composite strings
// ("101 or 200"), booleans, arrays, non-integral numbers and out-of-range
// values are rejected so a bad pattern never reaches the JMX.
func expectedStatusCode(v any) (string, bool) {
	var n int64
	switch t := v.(type) {
	case string:
		parsed, err := strconv.ParseInt(strings.TrimSpace(t), 10, 64)
		if err != nil {
			return "", false
		}
		n = parsed
	case bool:
		return "", false
	case float64:
		if math.IsNaN(t) || math.IsInf(t, 0) || t != math.Trunc(t) {
			return "", false
		}
		n = int64(t)
	case int64:
		n = t
	case int:
		n = int64(t)
	default:
		return "", false
	}
	if n < 100 || n > 599 {
		return "", false
	}
	return strconv.FormatInt(n, 10), true
}

func collectStateChangingMethods(createArgs map[string]any) []string {
	var out []string
	seen := map[string]bool{}
	scan := func(requests any) {
		rows, _ := requests.([]any)
		for _, rr := range rows {
			if rm, ok := rr.(map[string]any); ok {
				m := strings.ToUpper(pyStr(mget(rm, "method", "GET")))
				switch m {
				case "POST", "PUT", "PATCH", "DELETE":
					if !seen[m] {
						seen[m] = true
						out = append(out, m)
					}
				}
			}
		}
	}
	scan(createArgs["requests"])
	if groups, ok := createArgs["scenario_groups"].([]any); ok {
		for _, g := range groups {
			if gm, ok := g.(map[string]any); ok {
				scan(gm["requests"])
			}
		}
	}
	return out
}
