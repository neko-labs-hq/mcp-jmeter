package server

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/neko-labs-hq/mcp-jmeter/internal/jmx"
)

// --- workload helpers ---

func intField(w map[string]any, key string, def *int64) (*int64, error) {
	v, ok := w[key]
	if !ok || v == nil {
		return def, nil
	}
	n, err := strictInt(v, "workload."+key)
	if err != nil {
		return nil, err
	}
	return &n, nil
}

func floatField(w map[string]any, key string) (*float64, error) {
	v, ok := w[key]
	if !ok || v == nil {
		return nil, nil
	}
	f, err := pyFloatStrict(v)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return nil, fmt.Errorf("workload.%s phải là số hữu hạn.", key)
	}
	return &f, nil
}

func int64Ptr(v int64) *int64 { return &v }

// --- mode dispatch ---

func prepareWorkload(planArgs, target, workload map[string]any, mode string,
	st *prepareState) (map[string]any, map[string]any, error) {

	pathPrefix, _ := planArgs["__path_prefix"].(string)
	validateWorkloadFields(workload, mode, st)

	switch mode {
	case "mixed":
		return prepareMixedMode(planArgs, target, workload, st)
	}

	// single-journey modes require target.requests
	requests, err := normalizeRequests(target["requests"], pathPrefix, st, "target.requests")
	if err != nil {
		return nil, nil, err
	}
	if len(requests) == 0 {
		st.missing("target.requests",
			"Cần ít nhất một HTTP request.",
			"Provide target.requests[] với name/method/path (+ expected_status).")
	}

	switch mode {
	case "closed":
		wl, norm, werr := mapClosedArgs(workload, st, false, len(requests))
		return finishSingle(planArgs, requests, wl, norm, werr)
	case "smoke":
		wl, norm, werr := mapClosedArgs(workload, st, true, len(requests))
		return finishSingle(planArgs, requests, wl, norm, werr)
	case "open":
		if tt := pyIntOr(0, mget(planArgs, "think_time_ms", int64(0))) +
			pyIntOr(0, mget(planArgs, "think_time_range_ms", int64(0))); tt > 0 {
			st.conflict("OPEN_MODEL_THINK_TIME", "target.think_time_ms",
				"Open model không nhận think_time ở cấp plan — timer làm lệch arrival rate.",
				"You requested arrival rate and think time. Should the plan prioritize journey arrivals or paced users? Ask the user; preserve both requirements until they choose.")
		}
		wl, norm, werr := mapOpenArgs(workload, st)
		return finishSingle(planArgs, requests, wl, norm, werr)
	case "concurrency":
		return finishConcurrency(planArgs, requests, workload, st)
	}
	return nil, nil, fmt.Errorf("unreachable")
}

// validateWorkloadFields prevents a weak model from silently selecting one
// model while sending fields that belong to another model. The low-level
// builder is intentionally permissive for backwards compatibility; this
// planner should be explicit because it is the recommended entry point.
func validateWorkloadFields(w map[string]any, mode string, st *prepareState) {
	allowed := map[string]bool{"mode": true}
	switch mode {
	case "closed", "smoke":
		for _, k := range []string{"users", "ramp_sec", "duration_sec", "loops", "think_time_ms", "think_time_range_ms", "think_time_distribution", "target_rps", "rps_basis"} {
			allowed[k] = true
		}
	case "open":
		for _, k := range []string{"rps", "ramp_sec", "ramp_start_rps", "duration_sec", "distribution", "random_seed", "on_sample_error"} {
			allowed[k] = true
		}
	case "concurrency":
		for _, k := range []string{"users", "ramp_sec", "duration_sec", "hold_sec", "steps", "iterations", "unit", "on_sample_error", "think_time_ms", "think_time_range_ms", "think_time_distribution"} {
			allowed[k] = true
		}
	case "mixed":
		allowed["journeys"] = true
	}
	// These fields receive a more specific conflict from mapOpenArgs.
	if mode == "open" {
		for _, k := range []string{"users", "think_time_ms", "think_time_range_ms"} {
			allowed[k] = true
		}
	}
	for k, v := range w {
		if v == nil || allowed[k] {
			continue
		}
		code := "FIELD_NOT_ALLOWED"
		fix := fmt.Sprintf("Remove workload.%s or choose the workload mode that owns it.", k)
		if k == "rps" && (mode == "closed" || mode == "smoke" || mode == "concurrency") {
			code = "USERS_AND_RPS"
			fix = "workload.rps is the open-model arrival rate and conflicts with fixed users here. For fixed users plus a throughput goal use workload.target_rps (+ rps_basis) in closed/smoke mode; for a pure arrival rate use mode=open without users. Preserve both requirements and ask the user if the intent is unclear."
		}
		st.conflict(code, "workload."+k,
			fmt.Sprintf("workload.%s is not valid for mode %q and would otherwise be ignored.", k, mode),
			fix)
	}
}

func pyIntOr(def int64, v any) int64 {
	switch t := v.(type) {
	case int64:
		return t
	case int:
		return int64(t)
	case float64:
		return int64(t)
	}
	return def
}

// finishSingle assigns requests and workload args into planArgs (legacy path).
func finishSingle(planArgs map[string]any, requests []any,
	wl map[string]any, norm map[string]any, err error) (map[string]any, map[string]any, error) {
	if err != nil {
		return nil, nil, err
	}
	for k, v := range wl {
		planArgs[k] = v
	}
	planArgs["requests"] = requests
	delete(planArgs, "__path_prefix")
	return planArgs, norm, nil
}

// mapClosedArgs — closed/smoke → {num_threads, ramp_time_sec, duration_sec|loops}.
func mapClosedArgs(w map[string]any, st *prepareState, smoke bool, sampleCount int) (map[string]any, map[string]any, error) {
	var usersDef, rampDef, durDef *int64
	if smoke {
		usersDef, rampDef, durDef = int64Ptr(2), int64Ptr(1), int64Ptr(15)
		if w["loops"] != nil && w["duration_sec"] == nil {
			durDef = nil
		}
	} else {
		rampDef = int64Ptr(10)
	}
	users, err := intField(w, "users", usersDef)
	if err != nil {
		return nil, nil, err
	}
	ramp, err := intField(w, "ramp_sec", rampDef)
	if err != nil {
		return nil, nil, err
	}
	dur, err := intField(w, "duration_sec", durDef)
	if err != nil {
		return nil, nil, err
	}
	loops, err := intField(w, "loops", nil)
	if err != nil {
		return nil, nil, err
	}

	args := map[string]any{}
	for _, k := range []string{"think_time_ms", "think_time_range_ms", "think_time_distribution"} {
		if v, ok := w[k]; ok && v != nil {
			args[k] = v
		}
	}
	norm := map[string]any{"model": "closed"}
	if smoke {
		norm["model"] = "smoke"
		st.assume("smoke preset: tải nhỏ (mặc định 2 users, 15s); override bằng workload.users/ramp_sec/duration_sec.")
	}
	if users == nil || *users < 1 {
		st.missing("workload.users",
			"Closed model cần số users/threads.",
			"How many concurrent users should the test simulate?")
	} else {
		if *users > int64(jmx.MaxThreads()) {
			st.conflict("PEAK_THREADS_EXCEEDS_CAP", "workload.users",
				fmt.Sprintf("users=%d vượt trần %d threads (JMETER_MCP_MAX_THREADS mặc định 500).",
					*users, jmx.MaxThreads()),
				"Giảm users hoặc nâng JMETER_MCP_MAX_THREADS có chủ đích.")
		}
		args["num_threads"] = *users
		norm["users"] = *users
	}
	if ramp == nil {
		def := int64(10)
		ramp = &def
		st.assume("ramp_sec mặc định 10s (không truyền).")
	}
	if *ramp < 0 {
		st.invalid("workload.ramp_sec", "ramp_sec không được âm.", "Set ramp_sec >= 0.")
	}
	args["ramp_time_sec"] = *ramp
	norm["ramp_sec"] = *ramp

	if dur != nil {
		if *dur <= *ramp {
			st.conflict("DURATION_WITHIN_RAMP", "workload.duration_sec",
				fmt.Sprintf("duration_sec=%d không vượt ramp_sec=%d — test kết thúc "+
					"trước khi đạt đủ users.", *dur, *ramp),
				"Set duration_sec > ramp_sec (cần thời gian ramp + hold).")
		}
		args["duration_sec"] = *dur
		args["loops"] = int64(-1)
		norm["duration_sec"] = *dur
		if loops != nil {
			st.warn("loops=%d bị bỏ qua vì duration_sec được đặt (scheduler duration thắng).", *loops)
		}
	} else if loops != nil {
		if *loops < 1 {
			st.invalid("workload.loops", "loops phải >= 1 khi không dùng duration_sec.", "Set loops >= 1 or provide duration_sec.")
		}
		args["loops"] = *loops
		norm["loops"] = *loops
		st.warn("Closed model với loops hữu hạn: số sample ≈ users*loops*số request; " +
			"thời lượng thực tế phụ thuộc response time, không cố định.")
	} else {
		st.missing("workload.duration_sec",
			"Load test cần thời lượng hữu hạn.",
			"How long should the test run (duration_sec), or how many iterations per user (loops)?")
	}

	// target_rps — throughput goal with fixed users: Throughput Shaping Timer
	// at current scope (plan-level for single journey, group-level for
	// journey in mixed). This is a shaping target, not a guarantee —
	// actual attainment is verified by run_test_suite.
	targetRps := w["target_rps"]
	if w["rps_basis"] != nil && targetRps == nil {
		st.invalid("workload.rps_basis",
			"rps_basis requires a non-null workload.target_rps.",
			"What positive throughput target should be used with this rps_basis?")
	}
	if targetRps != nil {
		rate, err := floatField(w, "target_rps")
		if err != nil {
			return nil, nil, err
		}
		basis := "requests"
		if bv, ok := w["rps_basis"]; ok && bv != nil {
			basis = strings.ToLower(pyStr(bv))
		}
		if basis != "requests" && basis != "journeys" {
			return nil, nil, fmt.Errorf("workload.rps_basis phải là 'requests' hoặc 'journeys', nhận %q.", basis)
		}
		if rate == nil || *rate <= 0 || math.IsNaN(*rate) || math.IsInf(*rate, 0) {
			st.invalid("workload.target_rps",
				"target_rps phải là số > 0 hữu hạn.",
				"Set target_rps to a positive number (HTTP request/s or journey/s per rps_basis).")
		} else if dur == nil {
			st.conflict("TARGET_RPS_NEEDS_DURATION", "workload.duration_sec",
				"target_rps shaping cần thời lượng hữu hạn — loops-only không có profile để đối chiếu.",
				"Set workload.duration_sec (or remove target_rps to keep loops-only).")
		} else {
			sampleRate := *rate
			if basis == "journeys" {
				sampleRate = *rate * float64(sampleCount)
			}
			args["throughput_shaping_schedule"] = []any{
				map[string]any{
					"start_rps": sampleRate, "end_rps": sampleRate,
					"duration_sec": *dur,
				},
			}
			norm["target_rps"] = *rate
			norm["rps_basis"] = basis
			if basis == "journeys" {
				norm["sample_rate_rps"] = sampleRate
				st.assume("Journey/s is converted to an approximate sample-rate target using the configured requests per journey. TST attainment measures sample starts; journey starts and completions are unverified.")
			}
			st.assume("Actual throughput depends on users, response times and think time. run_test_suite checks the sample-start profile for a single TestPlan-scope TST.")
			if tt := pyIntOr(0, w["think_time_ms"]) +
				pyIntOr(0, w["think_time_range_ms"]); tt > 0 {
				st.warn("think_time kết hợp target_rps có thể khiến tải thực tế thấp hơn mục tiêu — kiểm chứng bằng workload attainment.")
			}
		}
	}
	return args, norm, nil
}

// mapOpenArgs — open → {open_model_profile: [...], open_model_random_seed?, ...}.
func mapOpenArgs(w map[string]any, st *prepareState) (map[string]any, map[string]any, error) {
	rpsF, err := floatField(w, "rps")
	if err != nil {
		return nil, nil, err
	}
	if usersV, ok := w["users"]; ok && usersV != nil {
		st.conflict("USERS_AND_RPS", "workload.users",
			"Open model dùng arrival rate (rps), không dùng users/threads.",
			"workload.rps is the open-model arrival rate; users cannot be combined with it here. For fixed users plus a throughput goal use mode=closed with workload.target_rps (+ rps_basis); for a pure arrival rate drop users only after the user confirms. Preserve both requirements and ask if the intent is unclear.")
	}
	dur, err := intField(w, "duration_sec", nil)
	if err != nil {
		return nil, nil, err
	}
	ramp, err := intField(w, "ramp_sec", int64Ptr(0))
	if err != nil {
		return nil, nil, err
	}
	if rpsF == nil || *rpsF <= 0 {
		st.missing("workload.rps",
			"Open model cần arrival rate.",
			"Provide workload.rps (journey iterations started per second, not aggregate HTTP request RPS).")
	}
	if dur == nil {
		st.missing("workload.duration_sec",
			"Open model cần thời lượng hữu hạn.",
			"How long should the test run (duration_sec)?")
	} else if *dur <= 0 {
		st.invalid("workload.duration_sec", "duration_sec phải > 0.", "Set duration_sec > 0.")
	} else if ramp != nil && *ramp > 0 && *dur <= *ramp {
		st.conflict("DURATION_WITHIN_RAMP", "workload.duration_sec",
			fmt.Sprintf("duration_sec=%d không vượt ramp_sec=%d.", *dur, *ramp),
			"Set duration_sec > ramp_sec.")
	}
	if tt, ok := w["think_time_ms"]; ok && tt != nil {
		st.conflict("OPEN_MODEL_THINK_TIME", "workload.think_time_ms",
			"Open model không nhận think_time ở cấp plan — timer làm lệch arrival rate.",
			"You requested arrival rate and think time. Should the plan prioritize journey arrivals or paced users? Ask the user; preserve both requirements until they choose.")
	}
	if tt, ok := w["think_time_range_ms"]; ok && tt != nil {
		st.conflict("OPEN_MODEL_THINK_TIME", "workload.think_time_range_ms",
			"Open model không nhận think_time ở cấp plan — timer làm lệch arrival rate.",
			"You requested arrival rate and randomized think time. Should the plan prioritize journey arrivals or paced users? Ask the user; preserve both requirements until they choose.")
	}
	if ramp != nil && *ramp < 0 {
		st.invalid("workload.ramp_sec", "ramp_sec không được âm.", "Set ramp_sec >= 0.")
	}
	if len(st.issues) > 0 {
		return nil, nil, nil
	}
	dist := "random"
	if v, ok := w["distribution"]; ok && v != nil {
		dist = strings.ToLower(pyStr(v))
	}
	if dist != "random" && dist != "even" {
		return nil, nil, fmt.Errorf("workload.distribution phải là 'random' hoặc 'even', nhận %q.", dist)
	}
	rampStart := 0.0
	if rs, ok := w["ramp_start_rps"]; ok && rs != nil {
		f, err := pyFloatStrict(rs)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) || f < 0 {
			return nil, nil, fmt.Errorf("workload.ramp_start_rps phải là số >= 0.")
		}
		rampStart = f
	}
	var phases []any
	if ramp != nil && *ramp > 0 {
		phases = append(phases,
			map[string]any{"start_rps": rampStart, "end_rps": *rpsF,
				"duration_sec": *ramp, "distribution": dist},
			map[string]any{"start_rps": *rpsF, "end_rps": *rpsF,
				"duration_sec": *dur - *ramp, "distribution": dist})
	} else {
		phases = append(phases, map[string]any{
			"start_rps": *rpsF, "end_rps": *rpsF,
			"duration_sec": *dur, "distribution": dist})
	}
	args := map[string]any{"open_model_profile": phases}
	if v, ok := w["random_seed"]; ok && v != nil {
		args["open_model_random_seed"] = v
	}
	if v, ok := w["on_sample_error"]; ok && v != nil {
		args["open_model_on_sample_error"] = v
	}
	norm := map[string]any{
		"model":        "open",
		"rps":          *rpsF,
		"duration_sec": *dur,
		"phases":       phases,
	}
	if ramp != nil && *ramp > 0 {
		norm["ramp_sec"] = *ramp
	}
	st.assume("Open model tự tăng threads để giữ arrival rate; peak threads động, không ước tính tĩnh.")
	norm["rate_unit"] = "journey iterations per second"
	st.assume("Open-model rps counts journey starts, not total HTTP requests when a journey has multiple requests.")
	return args, norm, nil
}

// finishConcurrency — concurrency → scenario_groups 1 group (jpgc-casutg).
func finishConcurrency(planArgs map[string]any, requests []any,
	w map[string]any, st *prepareState) (map[string]any, map[string]any, error) {

	users, err := intField(w, "users", nil)
	if err != nil {
		return nil, nil, err
	}
	if users == nil || *users < 1 {
		st.missing("workload.users",
			"Concurrency model cần target_level (số user đồng thời giữ).",
			"How many concurrent users should be held (users)?")
	} else if *users > int64(jmx.MaxThreads()) {
		st.conflict("PEAK_THREADS_EXCEEDS_CAP", "workload.users",
			fmt.Sprintf("users=%d vượt trần %d threads.", *users, jmx.MaxThreads()),
			"Giảm users hoặc nâng JMETER_MCP_MAX_THREADS.")
	}
	ramp, err := intField(w, "ramp_sec", int64Ptr(60))
	if err != nil {
		return nil, nil, err
	}
	steps, err := intField(w, "steps", int64Ptr(10))
	if err != nil {
		return nil, nil, err
	}
	hold, err := intField(w, "hold_sec", nil)
	if err != nil {
		return nil, nil, err
	}
	if hold == nil {
		if d, err := intField(w, "duration_sec", nil); err != nil {
			return nil, nil, err
		} else if d != nil {
			unit := "S"
			if v, ok := w["unit"]; ok && v != nil {
				unit = strings.ToUpper(pyStr(v))
			}
			if unit != "S" {
				st.missing("workload.hold_sec",
					"unit='M' tính hold bằng phút; duration_sec (giây) không đổi trực tiếp.",
					"Provide workload.hold_sec (theo unit).")
			} else {
				hold = d
				st.assume("duration_sec được hiểu là hold_sec (unit=S).")
			}
		}
	}
	if hold == nil {
		st.missing("workload.hold_sec",
			"Concurrency model cần thời gian giữ mức tải (hold).",
			"How long should the test hold the target level (hold_sec)?")
	}
	iterations, err := intField(w, "iterations", int64Ptr(1))
	if err != nil {
		return nil, nil, err
	}
	unit := "S"
	if v, ok := w["unit"]; ok && v != nil {
		unit = strings.ToUpper(pyStr(v))
	}
	if unit != "S" && unit != "M" {
		return nil, nil, fmt.Errorf("workload.unit phải là 'S' hoặc 'M'.")
	}
	if ramp != nil && *ramp < 0 {
		st.invalid("workload.ramp_sec", "ramp_sec không được âm.", "Set ramp_sec >= 0.")
	}
	if steps != nil && *steps < 1 {
		st.invalid("workload.steps", "steps phải >= 1.", "Set steps >= 1.")
	}
	if hold != nil && *hold < 0 {
		st.invalid("workload.hold_sec", "hold_sec không được âm.", "Set hold_sec >= 0.")
	}
	if iterations != nil && *iterations < 1 {
		st.invalid("workload.iterations", "Concurrency needs finite iterations so active threads can drain after hold.", "Set iterations >= 1; the planner defaults to 1.")
	}
	if ramp != nil && steps != nil && *ramp > 0 && *steps > *ramp {
		st.invalid("workload.steps", "steps không được lớn hơn ramp_sec.", "Giảm steps hoặc tăng ramp_sec.")
	}
	if len(st.issues) > 0 {
		return planArgs, nil, nil
	}
	if w["iterations"] == nil {
		st.assume("Concurrency defaults to 1 iteration per thread; CASUTG replaces completed threads during ramp/hold, and drains them when the schedule ends.")
	}

	group := map[string]any{
		"name":         "main",
		"model":        "concurrency",
		"target_level": *users,
		"ramp_up_sec":  *ramp,
		"steps":        *steps,
		"hold_sec":     *hold,
		"iterations":   *iterations,
		"unit":         unit,
		"requests":     requests,
	}
	if v, ok := w["on_sample_error"]; ok && v != nil {
		group["on_sample_error"] = v
	}
	// plan-level think_time is forbidden with scenario_groups -> move into group
	// (prefer workload-level, fall back to plan-level).
	for _, k := range []string{"think_time_ms", "think_time_range_ms", "think_time_distribution"} {
		if v, ok := w[k]; ok && v != nil {
			group[k] = v
		} else if v, ok := planArgs[k]; ok && v != nil {
			group[k] = v
		}
		delete(planArgs, k)
	}
	norm := map[string]any{
		"model":      "concurrency",
		"users":      *users,
		"ramp_sec":   *ramp,
		"hold_sec":   *hold,
		"steps":      *steps,
		"iterations": *iterations,
		"unit":       unit,
	}
	planArgs["scenario_groups"] = []any{group}
	delete(planArgs, "__path_prefix")
	return planArgs, norm, nil
}

// prepareMixedMode compiles mixed mode into scenario_groups from journeys[].
func prepareMixedMode(planArgs, target, workload map[string]any,
	st *prepareState) (map[string]any, map[string]any, error) {

	if v, ok := target["requests"]; ok && v != nil {
		if rows, _ := v.([]any); len(rows) > 0 {
			st.conflict("MIXED_WITH_PLAN_REQUESTS", "target.requests",
				"Mixed mode: requests thuộc về từng journey, không đặt ở target.",
				"Move target.requests into each journey.requests.")
		}
	}
	// plan-level think_time is rejected by createScenarioPlan -> require per-journey.
	if tt := pyIntOr(0, mget(planArgs, "think_time_ms", int64(0))) +
		pyIntOr(0, mget(planArgs, "think_time_range_ms", int64(0))); tt > 0 {
		st.conflict("PLAN_THINK_TIME_WITH_MIXED", "target.think_time_ms",
			"scenario_groups không nhận think_time ở mức plan (áp cho mọi group).",
			"Đặt think_time_ms/think_time_range_ms trong từng journey.workload.")
	}

	journeysRaw, ok := workload["journeys"].([]any)
	if !ok || len(journeysRaw) == 0 {
		st.missing("workload.journeys",
			"Mixed mode cần danh sách user journeys.",
			"Provide workload.journeys[] — mỗi journey có name, requests và workload riêng.")
		return planArgs, nil, nil
	}

	pathPrefix, _ := planArgs["__path_prefix"].(string)
	var groups []any
	var norms []any
	peakSum := int64(0)
	hasOpen := false
	for i, jr := range journeysRaw {
		jm, ok := jr.(map[string]any)
		if !ok {
			return nil, nil, fmt.Errorf("workload.journeys[%d] phải là object.", i)
		}
		jname := strings.TrimSpace(pyStr(mget(jm, "name", "")))
		if jname == "" {
			return nil, nil, fmt.Errorf("workload.journeys[%d].name là bắt buộc.", i)
		}
		jw, ok := jm["workload"].(map[string]any)
		if !ok {
			return nil, nil, fmt.Errorf("workload.journeys[%d].workload là bắt buộc.", i)
		}
		jmode := strings.ToLower(strings.TrimSpace(pyStr(mget(jw, "mode", ""))))
		if jmode != "closed" && jmode != "open" && jmode != "concurrency" {
			return nil, nil, fmt.Errorf("journey %q: workload.mode phải là closed/open/concurrency (không hỗ trợ mixed lồng).", jname)
		}
		jreqs, err := normalizeRequests(jm["requests"], pathPrefix, st, fmt.Sprintf("workload.journeys[%d].requests", i))
		if err != nil {
			return nil, nil, err
		}
		if len(jreqs) == 0 {
			st.missing(fmt.Sprintf("workload.journeys[%d].requests", i),
				fmt.Sprintf("Journey %q cần ít nhất một request.", jname),
				fmt.Sprintf("Provide requests[] for journey %q.", jname))
			continue
		}
		group, norm, gerr := mapJourneyGroup(jname, jmode, jw, jreqs, st)
		if gerr != nil {
			return nil, nil, gerr
		}
		// per-journey think_time -> group scope (plan scope is forbidden with
		// scenario_groups).
		for _, k := range []string{"think_time_ms", "think_time_range_ms", "think_time_distribution"} {
			if v, ok := jw[k]; ok && v != nil {
				group[k] = v
			}
		}
		groups = append(groups, group)
		norms = append(norms, norm)
		if jmode == "open" {
			hasOpen = true
		} else if u, ok := norm["users"].(int64); ok {
			peakSum += u
		}
	}
	if len(st.issues) > 0 {
		return planArgs, nil, nil
	}
	planArgs["scenario_groups"] = groups
	delete(planArgs, "__path_prefix")
	norm := map[string]any{
		"model":    "mixed",
		"journeys": norms,
	}
	if hasOpen {
		st.assume("Mixed có open model: peak threads động, không ước tính tĩnh.")
	}
	if peakSum > int64(jmx.MaxThreads()) {
		st.conflict("PEAK_THREADS_EXCEEDS_CAP", "workload.journeys",
			fmt.Sprintf("Tổng peak threads (upper bound, song song) = %d > trần %d.",
				peakSum, jmx.MaxThreads()),
			"Giảm users ở các journey hoặc nâng JMETER_MCP_MAX_THREADS.")
		return planArgs, nil, nil
	}
	return planArgs, norm, nil
}

// mapJourneyGroup uses the same workload mapping as standalone plans. Issues
// are collected locally so an incomplete earlier journey cannot suppress later
// validation, and field paths identify the journey that needs correction.
func mapJourneyGroup(name, mode string, w map[string]any, requests []any,
	st *prepareState) (map[string]any, map[string]any, error) {
	local := &prepareState{}
	validateWorkloadFields(w, mode, local)
	group := map[string]any{"name": name, "requests": requests, "model": mode}
	var mapped, norm map[string]any
	var err error
	switch mode {
	case "closed":
		mapped, norm, err = mapClosedArgs(w, local, false, len(requests))
		for k, v := range mapped {
			group[k] = v
		}
	case "open":
		mapped, norm, err = mapOpenArgs(w, local)
		for k, v := range mapped {
			group[k] = v
		}
	case "concurrency":
		var plan map[string]any
		plan, norm, err = finishConcurrency(map[string]any{}, requests, w, local)
		if groups, ok := plan["scenario_groups"].([]any); ok && len(groups) == 1 {
			group = groups[0].(map[string]any)
			group["name"] = name
		}
	default:
		return nil, nil, fmt.Errorf("journey %q: mode không hỗ trợ.", name)
	}
	if err != nil {
		return nil, nil, fmt.Errorf("journey %q: %w", name, err)
	}
	for _, issue := range local.issues {
		issue.Field = "journey " + strconv.Quote(name) + "." + issue.Field
		st.issues = append(st.issues, issue)
	}
	st.questions = append(st.questions, local.questions...)
	for _, warning := range local.warnings {
		st.warn("Journey %q: %s", name, warning)
	}
	for _, assumption := range local.assumptions {
		st.assume("Journey %q: %s", name, assumption)
	}
	if norm != nil {
		norm["name"] = name
	}
	return group, norm, nil
}
