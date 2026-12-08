// Package loadmodel provides typed helpers for JMeter's Open Model Thread Group.
//
// The Open Model DSL is stored as a string in JMX because that is what JMeter
// consumes. This package gives MCP a typed, validated, deterministic
// representation for common ramp/hold/pause profiles.
package loadmodel

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
)

// Error mirrors Python's OpenModelError.
type Error struct{ Msg string }

func (e *Error) Error() string { return e.Msg }

func oerr(format string, args ...any) *Error {
	return &Error{Msg: fmt.Sprintf(format, args...)}
}

var (
	numPat  = `[+]?(?:\d+(?:\.\d*)?|\.\d+)`
	unitPat = `milliseconds?|ms|seconds?|sec|s|minutes?|min|m|hours?|hour|h|days?|day|d`

	rateRe = regexp.MustCompile(
		`rate\(\s*(?P<rate_value>` + numPat + `)\s*` +
			`(?:/\s*(?P<rate_unit>` + unitPat + `))?\s*\)`)

	actionRe = regexp.MustCompile(
		`(?P<action_kind>random_arrivals|even_arrivals|pause)\(\s*` +
			`(?P<action_value>` + numPat + `)\s*` +
			`(?P<action_unit>` + unitPat + `)\s*\)`)

	rateReFull   = regexp.MustCompile(`^` + rateRe.String() + `$`)
	actionReFull = regexp.MustCompile(`^` + actionRe.String() + `$`)

	tokenRe = regexp.MustCompile(
		`(?P<rate>` + rateRe.String() + `)|(?P<action>` + actionRe.String() + `)`)

	blockCommentRe = regexp.MustCompile(`(?s)/\*.*?\*/`)
	lineCommentRe  = regexp.MustCompile(`//[^\r\n]*`)
)

var rateDivisor = map[string]float64{
	"millisecond": 0.001, "milliseconds": 0.001, "ms": 0.001,
	"second": 1.0, "seconds": 1.0, "sec": 1.0, "s": 1.0,
	"minute": 60.0, "minutes": 60.0, "min": 60.0, "m": 60.0,
	"hour": 3600.0, "hours": 3600.0, "h": 3600.0,
	"day": 86400.0, "days": 86400.0, "d": 86400.0,
}

var durationMultiplier = rateDivisor // same table

// Step represents a linear arrival-rate phase.
type Step struct {
	StartRps     float64
	EndRps       float64
	DurationSec  int64
	Distribution string // random | even | pause
}

// NewStep validates a step matching OpenModelStep.__post_init__.
func NewStep(startRps, endRps float64, durationSec int64, distribution string) (*Step, error) {
	for name, v := range map[string]float64{"start_rps": startRps, "end_rps": endRps} {
		if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
			return nil, oerr("%s phải là số hữu hạn >= 0.", name)
		}
	}
	if durationSec <= 0 {
		return nil, oerr("duration_sec phải là số nguyên > 0.")
	}
	if distribution != "random" && distribution != "even" && distribution != "pause" {
		return nil, oerr("distribution phải là 'random', 'even' hoặc 'pause'.")
	}
	if distribution == "pause" && (startRps != 0 || endRps != 0) {
		return nil, oerr("distribution='pause' chỉ dùng cho phase 0 RPS.")
	}
	return &Step{StartRps: startRps, EndRps: endRps, DurationSec: durationSec, Distribution: distribution}, nil
}

func number(v float64) string {
	if v == math.Trunc(v) {
		return strconv.FormatInt(int64(v), 10)
	}
	return strconv.FormatFloat(v, 'g', 12, 64)
}

// ParseProfile converts JSON rows into validated typed steps.
// rows must be []any containing map[string]any (already JSON-decoded).
func ParseProfile(rows []any) ([]*Step, error) {
	if len(rows) == 0 {
		return nil, oerr("open_model_profile phải là danh sách không rỗng.")
	}
	steps := make([]*Step, 0, len(rows))
	for index, raw := range rows {
		m, ok := raw.(map[string]any)
		if !ok {
			return nil, oerr("open_model_profile[%d] phải là object.", index)
		}
		var missing []string
		for _, k := range []string{"start_rps", "end_rps", "duration_sec"} {
			if _, ok := m[k]; !ok {
				missing = append(missing, k)
			}
		}
		if len(missing) > 0 {
			return nil, oerr("open_model_profile[%d] thiếu field: %s.", index, strings.Join(missing, ", "))
		}
		startRps, err := asFloat(m["start_rps"])
		if err != nil {
			return nil, oerr("open_model_profile[%d]: start_rps phải là số hữu hạn >= 0.", index)
		}
		endRps, err := asFloat(m["end_rps"])
		if err != nil {
			return nil, oerr("open_model_profile[%d]: end_rps phải là số hữu hạn >= 0.", index)
		}
		dur, err := asInt(m["duration_sec"])
		if err != nil {
			return nil, oerr("open_model_profile[%d]: duration_sec phải là số nguyên > 0.", index)
		}
		dist := "random"
		if v, ok := m["distribution"]; ok {
			dist = strings.ToLower(strings.TrimSpace(fmt.Sprintf("%v", v)))
		}
		step, err := NewStep(startRps, endRps, dur, dist)
		if err != nil {
			return nil, oerr("open_model_profile[%d]: %s", index, err.Error())
		}
		if len(steps) > 0 && step.StartRps != steps[len(steps)-1].EndRps {
			return nil, oerr(
				"open_model_profile[%d] start_rps=%v không nối với end_rps=%v của phase trước.",
				index, step.StartRps, steps[len(steps)-1].EndRps)
		}
		steps = append(steps, step)
	}
	ok := false
	for _, s := range steps {
		if s.StartRps > 0 || s.EndRps > 0 {
			ok = true
			break
		}
	}
	if !ok {
		return nil, oerr("Open Model profile phải có ít nhất một phase > 0 RPS.")
	}
	return steps, nil
}

func asFloat(v any) (float64, error) {
	switch t := v.(type) {
	case float64:
		return t, nil
	case int64:
		return float64(t), nil
	case int:
		return float64(t), nil
	case bool:
		return 0, fmt.Errorf("bool")
	case string:
		return strconv.ParseFloat(strings.TrimSpace(t), 64)
	default:
		return 0, fmt.Errorf("không phải số")
	}
}

func asInt(v any) (int64, error) {
	switch t := v.(type) {
	case int64:
		return t, nil
	case int:
		return int64(t), nil
	case float64:
		if t == math.Trunc(t) {
			return int64(t), nil
		}
		return 0, fmt.Errorf("float không nguyên")
	case string:
		return strconv.ParseInt(strings.TrimSpace(t), 10, 64)
	default:
		return 0, fmt.Errorf("không phải int")
	}
}

// CompileProfile compiles typed phases into the JMeter Open Model DSL.
func CompileProfile(steps []*Step) (string, error) {
	if len(steps) == 0 {
		return "", oerr("open_model_profile phải là danh sách không rỗng.")
	}
	var tokens []string
	for i, step := range steps {
		if i == 0 {
			tokens = append(tokens, "rate("+number(step.StartRps)+"/sec)")
		} else if step.StartRps != steps[i-1].EndRps {
			tokens = append(tokens, "rate("+number(step.StartRps)+"/sec)")
		}
		if step.Distribution == "pause" {
			tokens = append(tokens, fmt.Sprintf("pause(%d sec)", step.DurationSec))
		} else {
			tokens = append(tokens, fmt.Sprintf("%s_arrivals(%d sec)", step.Distribution, step.DurationSec))
		}
		tokens = append(tokens, "rate("+number(step.EndRps)+"/sec)")
	}
	return strings.Join(tokens, " "), nil
}

func withoutComments(schedule string) (string, error) {
	if strings.Count(schedule, "/*") != strings.Count(schedule, "*/") {
		return "", oerr("Open Model schedule có block comment chưa đóng.")
	}
	if strings.Contains(blockCommentRe.ReplaceAllString(schedule, ""), "/*") {
		return "", oerr("Open Model schedule không hỗ trợ block comment lồng nhau.")
	}
	noBlocks := blockCommentRe.ReplaceAllString(schedule, " ")
	return lineCommentRe.ReplaceAllString(noBlocks, " "), nil
}

type tok struct {
	kind string // "rate" | "action"
	text string
}

func scanTokens(schedule string) ([]tok, error) {
	clean, err := withoutComments(schedule)
	if err != nil {
		return nil, err
	}
	var tokens []tok
	position := 0
	for _, m := range tokenRe.FindAllStringIndex(clean, -1) {
		if strings.TrimSpace(clean[position:m[0]]) != "" {
			return nil, oerr("Open Model schedule có token không hợp lệ gần: %q.",
				strings.TrimSpace(clean[position:m[0]])[:min(40, len(strings.TrimSpace(clean[position:m[0]])))])
		}
		text := clean[m[0]:m[1]]
		kind := "action"
		if rateReFull.MatchString(text) {
			kind = "rate"
		}
		tokens = append(tokens, tok{kind: kind, text: text})
		position = m[1]
	}
	if strings.TrimSpace(clean[position:]) != "" {
		rest := strings.TrimSpace(clean[position:])
		return nil, oerr("Open Model schedule có token không hợp lệ gần: %q.", rest[:min(40, len(rest))])
	}
	return tokens, nil
}

// Phase is a normalized phase returned by ValidateSchedule.
type Phase struct {
	StartRps     float64
	EndRps       float64
	DurationSec  float64
	Distribution string
}

// ValidateSchedule safely validates the DSL and returns normalized phases.
func ValidateSchedule(schedule string) ([]Phase, error) {
	if strings.TrimSpace(schedule) == "" {
		return nil, oerr("schedule không được rỗng.")
	}
	tokens, err := scanTokens(schedule)
	if err != nil {
		return nil, err
	}
	if len(tokens) == 0 {
		return nil, oerr("schedule phải có ít nhất một arrival action.")
	}

	var phases []Phase
	currentRps := 0.0
	pendingPhase := -1
	for _, t := range tokens {
		if t.kind == "rate" {
			m := rateReFull.FindStringSubmatch(t.text)
			if m == nil {
				return nil, oerr("rate token không hợp lệ: %q", t.text)
			}
			groups := map[string]string{}
			for i, name := range rateReFull.SubexpNames() {
				if name != "" && i < len(m) {
					groups[name] = m[i]
				}
			}
			value, _ := strconv.ParseFloat(groups["rate_value"], 64)
			unit := groups["rate_unit"]
			var nextRps float64
			if unit == "" {
				if value != 0 {
					return nil, oerr("Chỉ rate(0) được phép bỏ time unit; rate khác 0 cần /sec, /min, ...")
				}
				nextRps = 0.0
			} else {
				nextRps = value / rateDivisor[strings.ToLower(unit)]
			}
			if math.IsInf(nextRps, 0) || math.IsNaN(nextRps) {
				return nil, oerr("rate phải hữu hạn.")
			}
			if pendingPhase >= 0 {
				phases[pendingPhase].EndRps = nextRps
				pendingPhase = -1
			}
			currentRps = nextRps
			continue
		}

		m := actionReFull.FindStringSubmatch(t.text)
		if m == nil {
			return nil, oerr("action token không hợp lệ: %q", t.text)
		}
		groups := map[string]string{}
		for i, name := range actionReFull.SubexpNames() {
			if name != "" && i < len(m) {
				groups[name] = m[i]
			}
		}
		val, _ := strconv.ParseFloat(groups["action_value"], 64)
		duration := val * durationMultiplier[strings.ToLower(groups["action_unit"])]
		if math.IsInf(duration, 0) || math.IsNaN(duration) || duration <= 0 {
			return nil, oerr("arrival duration phải hữu hạn và > 0.")
		}

		pendingPhase = -1
		distribution := strings.ToLower(groups["action_kind"])
		if distribution == "pause" {
			phases = append(phases, Phase{
				StartRps: 0, EndRps: 0, DurationSec: duration, Distribution: distribution,
			})
			continue
		}
		phases = append(phases, Phase{
			StartRps: currentRps, EndRps: currentRps,
			DurationSec: duration, Distribution: distribution,
		})
		pendingPhase = len(phases) - 1
	}

	if len(phases) == 0 {
		return nil, oerr("schedule phải có ít nhất một arrival action với duration hữu hạn.")
	}
	ok := false
	for _, p := range phases {
		if p.StartRps > 0 || p.EndRps > 0 {
			ok = true
			break
		}
	}
	if !ok {
		return nil, oerr("Open Model schedule phải có ít nhất một phase > 0 RPS.")
	}
	return phases, nil
}

// ProfileSummary returns durationSec/peakRps/phaseCount matching Python.
func ProfileSummary(steps []*Step) map[string]any {
	var dur int64
	var peak float64
	for _, s := range steps {
		dur += s.DurationSec
		if s.StartRps > peak {
			peak = s.StartRps
		}
		if s.EndRps > peak {
			peak = s.EndRps
		}
	}
	return map[string]any{
		"durationSec": dur,
		"peakRps":     peak,
		"phaseCount":  len(steps),
	}
}
