// Package server implements 22 MCP tools ported from server.py (including planner/suite/async).
//
// This file provides conversion helpers matching exact Python semantics:
// str(), bool(), isinstance checks, and int() without silent truncation. MCP
// JSON clients may send numbers as floats (5000.0) or strings — handle them
// identically to Python to preserve the contract.
package server

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// pyStr mimics Python str() for JSON values.
func pyStr(v any) string {
	switch t := v.(type) {
	case nil:
		return "None"
	case string:
		return t
	case bool:
		if t {
			return "True"
		}
		return "False"
	case float64:
		if t == math.Trunc(t) && math.Abs(t) < 1e15 {
			return strconv.FormatFloat(t, 'f', -1, 64)
		}
		return strconv.FormatFloat(t, 'g', -1, 64)
	case int64:
		return strconv.FormatInt(t, 10)
	case int:
		return strconv.Itoa(t)
	default:
		return fmt.Sprintf("%v", t)
	}
}

// pyBool implements Python truthiness for JSON values.
// bool("false") == True in Python — preserve as-is, do not "fix".
func pyBool(v any) bool {
	switch t := v.(type) {
	case nil:
		return false
	case bool:
		return t
	case string:
		return t != ""
	case float64:
		return t != 0
	case int64:
		return t != 0
	case int:
		return t != 0
	case []any:
		return len(t) > 0
	case map[string]any:
		return len(t) > 0
	default:
		return true
	}
}

// strictInt matches Python's _strict_int: never silently truncates floats.
func strictInt(v any, field string) (int64, error) {
	switch t := v.(type) {
	case nil:
		return 0, fmt.Errorf("%s phải là số nguyên, nhận None.", field)
	case bool:
		return 0, fmt.Errorf("%s phải là số nguyên, nhận %v.", field, t)
	case int:
		return int64(t), nil
	case int64:
		return t, nil
	case float64:
		if t != math.Trunc(t) {
			return 0, fmt.Errorf("%s phải là số nguyên, nhận %v.", field, t)
		}
		return int64(t), nil
	case string:
		n, err := strconv.ParseInt(strings.TrimSpace(t), 10, 64)
		if err != nil {
			return 0, fmt.Errorf("%s không đọc được thành số nguyên: %q", field, t)
		}
		return n, nil
	default:
		return 0, fmt.Errorf("%s có kiểu không hỗ trợ: %T", field, v)
	}
}

// optInt matches _opt_int: None and "" both mean "empty" (unbounded in JMeter).
func optInt(v any) (*int64, error) {
	if v == nil {
		return nil, nil
	}
	if s, ok := v.(string); ok && s == "" {
		return nil, nil
	}
	n, err := strictInt(v, "timeout")
	if err != nil {
		return nil, err
	}
	return &n, nil
}

// pyFloat mimics Python float() for JSON values.
func pyFloat(v any) (float64, error) {
	switch t := v.(type) {
	case nil:
		return 0, fmt.Errorf("không phải số: None")
	case bool:
		if t {
			return 1.0, nil
		}
		return 0.0, nil
	case float64:
		return t, nil
	case int64:
		return float64(t), nil
	case int:
		return float64(t), nil
	case string:
		return strconv.ParseFloat(strings.TrimSpace(t), 64)
	default:
		return 0, fmt.Errorf("không phải số: %T", v)
	}
}

// pyFloatStrict is pyFloat but rejects bool. Python checks isinstance(bool)
// before accepting numbers: float(True) == 1.0 is a footgun, not intended
// configuration (ThroughputShapingStep.__post_init__).
func pyFloatStrict(v any) (float64, error) {
	if _, ok := v.(bool); ok {
		return 0, fmt.Errorf("bool")
	}
	return pyFloat(v)
}

// getMap extracts an object field; nil/absent -> nil. Errors if not an object.
func getMap(m map[string]any, key string) (map[string]any, error) {
	v, ok := m[key]
	if !ok || v == nil {
		return nil, nil
	}
	d, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s phải là object.", key)
	}
	return d, nil
}

// getList extracts a list field; nil/absent -> nil. Errors if not a list.
func getList(m map[string]any, key string) ([]any, error) {
	v, ok := m[key]
	if !ok || v == nil {
		return nil, nil
	}
	l, ok := v.([]any)
	if !ok {
		return nil, fmt.Errorf("%s phải là danh sách.", key)
	}
	return l, nil
}

// strMap converts dict entries to string:string for params/headers/user_variables.
func strMap(v any, field string) (map[string]string, error) {
	if v == nil {
		return map[string]string{}, nil
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s phải là object.", field)
	}
	out := make(map[string]string, len(m))
	for k, val := range m {
		out[pyStr(k)] = pyStr(val)
	}
	return out, nil
}

// strPtr returns *string for nullable string fields (spec names).
func strPtr(v any) *string {
	if v == nil {
		return nil
	}
	s := pyStr(v)
	return &s
}

// mget implements m.get(key, default) for JSON maps.
func mget(m map[string]any, key string, def any) any {
	if v, ok := m[key]; ok {
		return v
	}
	return def
}

// pyNumStr mimics Python str(float) for JSON float64 values:
// whole numbers format as "20.0" rather than "20".
func pyNumStr(v float64) string {
	if v == math.Trunc(v) && !math.IsInf(v, 0) {
		return strconv.FormatFloat(v, 'f', 1, 64)
	}
	return strconv.FormatFloat(v, 'g', -1, 64)
}

// mustKey requires m[key], returning a KeyError-style error if missing.
func mustKey(m map[string]any, key string) (any, error) {
	if v, ok := m[key]; ok {
		return v, nil
	}
	return nil, fmt.Errorf("'%s'", key)
}
