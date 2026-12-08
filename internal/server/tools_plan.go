package server

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/neko-labs-hq/mcp-jmeter/internal/jmx"
	"github.com/neko-labs-hq/mcp-jmeter/internal/loadmodel"
	"github.com/neko-labs-hq/mcp-jmeter/internal/plugins"
	"github.com/neko-labs-hq/mcp-jmeter/internal/policy"
)

// CreateTestPlan generates a .jmx file inside workdir along with config warnings.
func CreateTestPlan(args map[string]any) map[string]any {
	if err := policy.CheckHost(pyStr(args["host"])); err != nil {
		return errDict(err)
	}
	out, err := createTestPlanImpl(args)
	if err != nil {
		return errDict(err)
	}
	return out
}

func createTestPlanImpl(a map[string]any) (map[string]any, error) {
	fileName := pyStr(mustKeyOr(a, "file_name"))
	host := pyStr(mustKeyOr(a, "host"))

	// --- scenario_groups mode ---
	if sgRaw, ok := a["scenario_groups"]; ok && sgRaw != nil {
		var legacy []string
		if v := a["requests"]; v != nil {
			if l, ok := v.([]any); ok && len(l) > 0 {
				legacy = append(legacy, "requests")
			}
		}
		if v := a["logic_controllers"]; v != nil {
			if l, ok := v.([]any); ok && len(l) > 0 {
				legacy = append(legacy, "logic_controllers")
			}
		}
		if a["transaction_name"] != nil {
			legacy = append(legacy, "transaction_name")
		}
		if a["stages"] != nil {
			legacy = append(legacy, "stages")
		}
		if a["open_model_schedule"] != nil {
			legacy = append(legacy, "open_model_schedule")
		}
		if a["open_model_profile"] != nil {
			legacy = append(legacy, "open_model_profile")
		}
		if a["parameterize"] != nil && pyBool(a["parameterize"]) {
			legacy = append(legacy, "parameterize=True")
		}
		if num, _ := strictInt(mget(a, "num_threads", int64(10)), "num_threads"); num != 10 {
			legacy = append(legacy, "num_threads")
		}
		if ramp, _ := strictInt(mget(a, "ramp_time_sec", int64(10)), "ramp_time_sec"); ramp != 10 {
			legacy = append(legacy, "ramp_time_sec")
		}
		if loops, _ := strictInt(mget(a, "loops", int64(1)), "loops"); loops != 1 {
			legacy = append(legacy, "loops")
		}
		if a["duration_sec"] != nil {
			legacy = append(legacy, "duration_sec")
		}
		if len(legacy) > 0 {
			return nil, fmt.Errorf("scenario_groups không được trộn với legacy fields: %s. "+
				"Đặt model và thông số trong từng group.", strings.Join(legacy, ", "))
		}
		var planScopeThink []string
		if v := a["think_time_ms"]; v != nil {
			if n, _ := strictInt(v, "think_time_ms"); n != 0 {
				planScopeThink = append(planScopeThink, "think_time_ms")
			}
		}
		if v := a["think_time_range_ms"]; v != nil {
			if n, _ := strictInt(v, "think_time_range_ms"); n != 0 {
				planScopeThink = append(planScopeThink, "think_time_range_ms")
			}
		}
		if len(planScopeThink) > 0 {
			return nil, fmt.Errorf("scenario_groups không nhận think_time ở mức plan (%s): "+
				"đây là timer TestPlan-scope áp cho mọi sampler trong mọi group, kể cả "+
				"open model, làm lệch arrival rate. Đặt "+
				"think_time_ms/think_time_range_ms trong từng group.",
				strings.Join(planScopeThink, ", "))
		}
		return createScenarioPlan(a, fileName, host)
	}

	if _, ok := a["requests"]; !ok || a["requests"] == nil {
		return nil, fmt.Errorf("requests là bắt buộc khi scenario_groups không được truyền.")
	}
	return createLegacyPlan(a, fileName, host)
}

func mustKeyOr(a map[string]any, k string) any { return a[k] }

func getOptFloat(a map[string]any, key string) *float64 {
	v, ok := a[key]
	if !ok || v == nil {
		return nil
	}
	f, err := pyFloat(v)
	if err != nil {
		return nil
	}
	return &f
}

func getOptInt(a map[string]any, key string) (*int64, error) {
	v, ok := a[key]
	if !ok || v == nil {
		return nil, nil
	}
	return optInt(v)
}

// getOptIntDef implements Python's Optional[int] = def: absent -> def, null -> nil.
func getOptIntDef(a map[string]any, key string, def int64) (*int64, error) {
	v, ok := a[key]
	if !ok {
		return &def, nil
	}
	if v == nil {
		return nil, nil
	}
	return optInt(v)
}

func createLegacyPlan(a map[string]any, fileName, host string) (map[string]any, error) {
	var typedOpenSteps []*loadmodel.Step
	var openModelSchedule *string

	if v, ok := a["open_model_profile"]; ok && v != nil {
		if s, ok := a["open_model_schedule"]; ok && s != nil {
			return nil, fmt.Errorf("open_model_profile và open_model_schedule loại trừ nhau.")
		}
		rows, ok := v.([]any)
		if !ok {
			return nil, fmt.Errorf("open_model_profile phải là danh sách không rỗng.")
		}
		steps, err := loadmodel.ParseProfile(rows)
		if err != nil {
			return nil, err
		}
		typedOpenSteps = steps
		s, err := loadmodel.CompileProfile(steps)
		if err != nil {
			return nil, err
		}
		openModelSchedule = &s
	} else if v, ok := a["open_model_schedule"]; ok && v != nil {
		s := pyStr(v)
		if _, err := loadmodel.ValidateSchedule(s); err != nil {
			return nil, err
		}
		openModelSchedule = &s
	}

	connectTimeout, err := getOptIntDef(a, "connect_timeout_ms", 5000)
	if err != nil {
		return nil, err
	}
	responseTimeout, err := getOptIntDef(a, "response_timeout_ms", 30000)
	if err != nil {
		return nil, err
	}
	followRedirects := pyBool(mget(a, "follow_redirects", true))
	autoRedirects := pyBool(mget(a, "auto_redirects", false))
	useKeepalive := pyBool(mget(a, "use_keepalive", true))

	var reqs []*jmx.HttpRequest
	reqList, _ := a["requests"].([]any)
	for _, rr := range reqList {
		rm, ok := rr.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("requests phải là danh sách object.")
		}
		req, err := buildRequest(rm, connectTimeout, responseTimeout,
			followRedirects, autoRedirects, useKeepalive)
		if err != nil {
			return nil, err
		}
		reqs = append(reqs, req)
	}
	assertItems, _ := a["assertions"].([]any)
	planAssertions, err := buildAssertions(assertItems)
	if err != nil {
		return nil, err
	}
	csvItems, _ := a["csv_data_sets"].([]any)
	csvSpecs, err := buildCsvDataSets(csvItems)
	if err != nil {
		return nil, err
	}

	var omtg []*jmx.OpenModelThreadGroupSpec
	var tgs []*jmx.ThreadGroupSpec
	var tg *jmx.ThreadGroupSpec // "representative" group for derived (matches Python)

	if openModelSchedule != nil && a["stages"] != nil {
		return nil, fmt.Errorf("open_model_schedule và stages loại trừ nhau; không được để Open " +
			"Model âm thầm bỏ qua các closed stage.")
	}
	if openModelSchedule != nil {
		var closedOverrides []string
		if num, _ := strictInt(mget(a, "num_threads", int64(10)), "num_threads"); num != 10 {
			closedOverrides = append(closedOverrides, "num_threads")
		}
		if ramp, _ := strictInt(mget(a, "ramp_time_sec", int64(10)), "ramp_time_sec"); ramp != 10 {
			closedOverrides = append(closedOverrides, "ramp_time_sec")
		}
		if loops, _ := strictInt(mget(a, "loops", int64(1)), "loops"); loops != 1 {
			closedOverrides = append(closedOverrides, "loops")
		}
		if a["duration_sec"] != nil {
			closedOverrides = append(closedOverrides, "duration_sec")
		}
		if len(closedOverrides) > 0 {
			return nil, fmt.Errorf("Open Model không dùng các tham số closed model: %s. "+
				"Bỏ chúng hoặc dùng stages/scenario_groups thay vì để giá trị bị bỏ qua.",
				strings.Join(closedOverrides, ", "))
		}
		if strings.TrimSpace(*openModelSchedule) == "" {
			return nil, fmt.Errorf("open_model_schedule không được rỗng.")
		}
		seed, err := strictIntOrNil(mget(a, "open_model_random_seed", int64(0)), "open_model_random_seed")
		if err != nil {
			return nil, err
		}
		og := &jmx.OpenModelThreadGroupSpec{
			Name:          "Open Model Thread Group",
			Schedule:      *openModelSchedule,
			RandomSeed:    seed,
			OnSampleError: pyStr(mget(a, "open_model_on_sample_error", "continue")),
		}
		if err := og.Validate(); err != nil {
			return nil, err
		}
		omtg = append(omtg, og)
		tg = &jmx.ThreadGroupSpec{Name: "unused", NumThreads: 1, RampTimeSec: 1, Loops: 1,
			SameUserOnNextIteration: true, OnSampleError: "continue"}
	} else if v, ok := a["stages"]; ok && v != nil {
		stages, ok := v.([]any)
		if !ok || len(stages) == 0 {
			return nil, fmt.Errorf("stages phải là danh sách không rỗng.")
		}
		for i, raw := range stages {
			st, ok := raw.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("stages[%d] phải là object.", i)
			}
			if _, ok := st["num_threads"]; !ok {
				return nil, fmt.Errorf("stages[%d] thiếu num_threads.", i)
			}
			var duration *int64
			if dv, ok := st["duration_sec"]; ok && dv != nil {
				d, err := strictInt(dv, fmt.Sprintf("stages[%d].duration_sec", i))
				if err != nil {
					return nil, err
				}
				duration = &d
			}
			var stageLoops int64
			if lv, ok := st["loops"]; ok && lv != nil {
				l, err := strictInt(lv, fmt.Sprintf("stages[%d].loops", i))
				if err != nil {
					return nil, err
				}
				stageLoops = l
			} else {
				if duration != nil {
					stageLoops = -1
				} else {
					stageLoops = 1
				}
			}
			nt, err := strictInt(st["num_threads"], fmt.Sprintf("stages[%d].num_threads", i))
			if err != nil {
				return nil, err
			}
			rt, err := strictInt(mget(st, "ramp_time_sec", int64(1)), fmt.Sprintf("stages[%d].ramp_time_sec", i))
			if err != nil {
				return nil, err
			}
			sd, err := strictInt(mget(st, "startup_delay_sec", int64(0)), fmt.Sprintf("stages[%d].startup_delay_sec", i))
			if err != nil {
				return nil, err
			}
			name := fmt.Sprintf("Stage %d", i+1)
			if nv, ok := st["name"]; ok && nv != nil && pyStr(nv) != "" {
				name = pyStr(nv)
			}
			tgSpec := &jmx.ThreadGroupSpec{
				Name:                    name,
				NumThreads:              nt,
				RampTimeSec:             rt,
				Loops:                   stageLoops,
				DurationSec:             duration,
				StartupDelaySec:         sd,
				SameUserOnNextIteration: true,
				OnSampleError:           "continue",
			}
			if err := tgSpec.Validate(); err != nil {
				return nil, err
			}
			tgs = append(tgs, tgSpec)
		}
		tg = tgs[0]
	} else {
		nt, err := strictInt(mget(a, "num_threads", int64(10)), "num_threads")
		if err != nil {
			return nil, err
		}
		rt, err := strictInt(mget(a, "ramp_time_sec", int64(10)), "ramp_time_sec")
		if err != nil {
			return nil, err
		}
		loops, err := strictInt(mget(a, "loops", int64(1)), "loops")
		if err != nil {
			return nil, err
		}
		var duration *int64
		if dv, ok := a["duration_sec"]; ok && dv != nil {
			d, err := strictInt(dv, "duration_sec")
			if err != nil {
				return nil, err
			}
			duration = &d
		}
		tg = &jmx.ThreadGroupSpec{
			Name:                    "Thread Group",
			NumThreads:              nt,
			RampTimeSec:             rt,
			Loops:                   loops,
			DurationSec:             duration,
			OnSampleError:           "continue",
			SameUserOnNextIteration: true,
		}
		if err := tg.Validate(); err != nil {
			return nil, err
		}
		tgs = []*jmx.ThreadGroupSpec{tg}
	}

	var effectiveParameterize bool
	if pv, ok := a["parameterize"]; !ok || pv == nil {
		effectiveParameterize = len(tgs) == 1 && len(omtg) == 0
	} else {
		effectiveParameterize = pyBool(pv)
	}
	if effectiveParameterize && len(tgs) != 1 {
		return nil, fmt.Errorf("parameterize=True chỉ hỗ trợ đúng một closed Thread Group; với " +
			"stages/mixed group, dùng giá trị literal để không chỉ sửa stage đầu.")
	}

	thinkTime, err := strictIntOrNil(mget(a, "think_time_ms", int64(0)), "think_time_ms")
	if err != nil {
		return nil, err
	}
	thinkRange, err := strictIntOrNil(mget(a, "think_time_range_ms", int64(0)), "think_time_range_ms")
	if err != nil {
		return nil, err
	}
	var timers []*jmx.TimerSpec
	if thinkTime > 0 {
		kind := "constant"
		if thinkRange > 0 {
			dist := strings.ToLower(strings.TrimSpace(pyStr(mget(a, "think_time_distribution", "uniform"))))
			if dist != "uniform" && dist != "gaussian" {
				return nil, fmt.Errorf("think_time_distribution phải là 'uniform' hoặc 'gaussian', nhận %q.",
					pyStr(mget(a, "think_time_distribution", "uniform")))
			}
			kind = dist
		}
		timers = append(timers, &jmx.TimerSpec{Kind: kind, DelayMs: thinkTime, RangeMs: thinkRange})
	} else if thinkRange > 0 {
		return nil, fmt.Errorf("think_time_range_ms > 0 mà think_time_ms = 0: JMeter tính delay = " +
			"offset + range, offset 0 nghĩa là có lúc think time gần bằng 0. " +
			"Đặt think_time_ms làm mức sàn.")
	}

	var rateControls []string
	if a["throughput_per_min"] != nil {
		rateControls = append(rateControls, "throughput_per_min")
	}
	if a["precise_throughput_per_sec"] != nil {
		rateControls = append(rateControls, "precise_throughput_per_sec")
	}
	if a["throughput_shaping_schedule"] != nil {
		rateControls = append(rateControls, "throughput_shaping_schedule")
	}
	if openModelSchedule != nil {
		rateControls = append(rateControls, "open_model_schedule")
	}
	if len(rateControls) > 1 {
		return nil, fmt.Errorf("Không dùng đồng thời nhiều cơ chế điều khiển arrival rate: %s. "+
			"Chúng chồng lên nhau nên throughput thực tế không còn khớp mục tiêu của bất kỳ cơ chế nào.",
			strings.Join(rateControls, ", "))
	}

	var shapingSteps []*jmx.ThroughputShapingStep
	if v, ok := a["throughput_shaping_schedule"]; ok && v != nil {
		list, ok := v.([]any)
		if !ok {
			return nil, fmt.Errorf("throughput_shaping_schedule phải là một danh sách.")
		}
		for i, raw := range list {
			m, ok := raw.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("throughput_shaping_schedule[%d] phải là object.", i)
			}
			var missing []string
			for _, k := range []string{"start_rps", "end_rps", "duration_sec"} {
				if _, ok := m[k]; !ok {
					missing = append(missing, k)
				}
			}
			if len(missing) > 0 {
				sort.Strings(missing)
				return nil, fmt.Errorf("throughput_shaping_schedule[%d] thiếu field: %s.", i, strings.Join(missing, ", "))
			}
			sr, err := pyFloatStrict(m["start_rps"])
			if err != nil {
				return nil, fmt.Errorf("throughput_shaping_schedule[%d].start_rps không phải số.", i)
			}
			er, err := pyFloatStrict(m["end_rps"])
			if err != nil {
				return nil, fmt.Errorf("throughput_shaping_schedule[%d].end_rps không phải số.", i)
			}
			du, err := strictInt(m["duration_sec"], fmt.Sprintf("throughput_shaping_schedule[%d].duration_sec", i))
			if err != nil {
				return nil, err
			}
			step := &jmx.ThroughputShapingStep{StartRps: sr, EndRps: er, DurationSec: du}
			if err := step.Validate(); err != nil {
				return nil, err
			}
			shapingSteps = append(shapingSteps, step)
		}
		timers = append(timers, &jmx.TimerSpec{Kind: "throughput_shaping", ThroughputShapingSteps: shapingSteps})
	}
	if a["throughput_per_min"] != nil {
		v, err := pyFloat(a["throughput_per_min"])
		if err != nil {
			return nil, fmt.Errorf("throughput_per_min không phải số.")
		}
		timers = append(timers, &jmx.TimerSpec{
			Kind: "throughput", ThroughputPerMin: v,
			CalcMode: pyStr(mget(a, "calc_mode", "all active threads (shared)")),
		})
	}
	if a["precise_throughput_per_sec"] != nil {
		v, err := pyFloat(a["precise_throughput_per_sec"])
		if err != nil {
			return nil, fmt.Errorf("precise_throughput_per_sec không phải số.")
		}
		if v <= 0 {
			return nil, fmt.Errorf("precise_throughput_per_sec phải > 0.")
		}
		period, err := strictIntOrNil(mget(a, "precise_period_sec", int64(3600)), "precise_period_sec")
		if err != nil {
			return nil, err
		}
		if period <= 0 {
			return nil, fmt.Errorf("precise_period_sec phải là số nguyên > 0.")
		}
		timers = append(timers, &jmx.TimerSpec{Kind: "precise", ThroughputPerSec: v, ThroughputPeriodSec: period})
	}
	if a["sync_group_size"] != nil {
		gs, err := strictIntOrNil(a["sync_group_size"], "sync_group_size")
		if err != nil {
			return nil, err
		}
		if gs < 0 {
			return nil, fmt.Errorf("sync_group_size phải >= 0 (0 = gom toàn bộ thread của nhóm).")
		}
		tm, err := strictIntOrNil(mget(a, "sync_timeout_ms", int64(0)), "sync_timeout_ms")
		if err != nil {
			return nil, err
		}
		if tm < 0 {
			return nil, fmt.Errorf("sync_timeout_ms phải là số nguyên >= 0.")
		}
		timers = append(timers, &jmx.TimerSpec{Kind: "sync", GroupSize: gs, TimeoutMs: tm})
	}
	for _, t := range timers {
		if err := t.Validate(); err != nil {
			return nil, err
		}
	}

	var cookie *jmx.CookieManagerSpec
	if pyBool(mget(a, "use_cookie_manager", false)) {
		cookie = &jmx.CookieManagerSpec{
			ClearEachIteration: pyBool(mget(a, "cookie_clear_each_iteration", false)),
			Policy:             "standard",
		}
	}
	cacheMgr, err := buildCacheManager(mustMap(a, "cache_manager"))
	if err != nil {
		return nil, err
	}
	authMgr, err := buildAuthManager(mustMap(a, "auth_manager"))
	if err != nil {
		return nil, err
	}
	dnsMgr, err := buildDnsCacheManager(mustMap(a, "dns_cache_manager"))
	if err != nil {
		return nil, err
	}
	lcItems, _ := a["logic_controllers"].([]any)
	controllers, err := buildLogicControllers(lcItems, connectTimeout, responseTimeout,
		followRedirects, autoRedirects, useKeepalive)
	if err != nil {
		return nil, err
	}
	var controllerRequests []*jmx.HttpRequest
	for _, c := range controllers {
		controllerRequests = append(controllerRequests, c.Requests...)
	}
	allRequests := append(append([]*jmx.HttpRequest{}, reqs...), controllerRequests...)

	defaultHeaders, err := strMap(mget(a, "headers", map[string]any{}), "headers")
	if err != nil {
		return nil, err
	}
	userVars, err := strMap(mget(a, "user_variables", map[string]any{}), "user_variables")
	if err != nil {
		return nil, err
	}
	var port *int64
	if pv, ok := a["port"]; ok && pv != nil {
		p, err := strictInt(pv, "port")
		if err != nil {
			return nil, err
		}
		port = &p
	}

	xmlText, err := jmx.BuildTestPlan(&jmx.BuildTestPlanOptions{
		PlanName:         stem(fileName),
		Host:             host,
		ThreadGroups:     tgs,
		Requests:         reqs,
		Protocol:         pyStr(mget(a, "protocol", "https")),
		Port:             port,
		DefaultHeaders:   defaultHeaders,
		Timers:           timers,
		UserVariables:    userVars,
		Parameterize:     effectiveParameterize,
		Assertions:       planAssertions,
		CsvDataSets:      csvSpecs,
		CookieManager:    cookie,
		CacheManager:     cacheMgr,
		AuthManager:      authMgr,
		DnsCacheManager:  dnsMgr,
		LogicControllers: controllers,
		OpenModelGroups:  omtg,
		TransactionName:  strPtr(a["transaction_name"]),
	})
	if err != nil {
		return nil, err
	}
	// Policy caps (opt-in): block before writing file.
	{
		var durBound *int64
		var durUnbounded bool
		var maxEnd int64
		for _, g := range tgs {
			if g.DurationSec == nil {
				if g.Loops == -1 {
					durUnbounded = true
				}
				continue
			}
			end := g.StartupDelaySec + *g.DurationSec
			if end > maxEnd {
				maxEnd = end
			}
		}
		if maxEnd > 0 {
			durBound = &maxEnd
		}
		if err := checkLoadCaps(configuredPeakThreads(tgs), len(omtg) > 0,
			durBound, durUnbounded); err != nil {
			return nil, err
		}
	}
	path, err := policy.Safe(fileName, false)
	if err != nil {
		return nil, err
	}
	if strings.ToLower(filepath.Ext(path)) != ".jmx" {
		return nil, fmt.Errorf("file_name phải kết thúc .jmx, nhận: %s", filepath.Base(path))
	}
	written, err := jmx.WriteTestPlan(path, xmlText, pyBool(mget(a, "overwrite", false)))
	if err != nil {
		return nil, err
	}

	// --- derived + warnings ---
	gap := tg.ThreadGapSec()
	hasDynamicController := false
	for _, c := range controllers {
		if c.Kind == "while" {
			hasDynamicController = true
		}
	}
	derived := map[string]any{
		"configuredSamplerCount": len(allRequests),
	}
	var warnings []string
	if hasDynamicController {
		derived["samplersPerIterationIsDynamic"] = true
	} else {
		derived["samplersPerIteration"] = len(allRequests)
		if len(controllers) > 0 {
			derived["samplersPerIterationIsUpperBound"] = true
		}
	}

	if openModelSchedule != nil {
		derived["model"] = "open (arrival rate)"
		derived["schedule"] = *openModelSchedule
		if len(typedOpenSteps) > 0 {
			var prof []map[string]any
			for _, s := range typedOpenSteps {
				prof = append(prof, map[string]any{
					"startRps": s.StartRps, "endRps": s.EndRps,
					"durationSec": s.DurationSec, "distribution": s.Distribution,
				})
			}
			derived["openModelProfile"] = prof
			for k, v := range loadmodel.ProfileSummary(typedOpenSteps) {
				derived[k] = v
			}
		}
		warnings = append(warnings,
			"Open Model Thread Group: số thread KHÔNG cố định. JMeter tự tạo "+
				"thread để giữ đúng arrival rate, nên khi hệ thống chậm lại số "+
				"thread sẽ tăng — hãy theo dõi RAM của máy chạy JMeter.")
	} else {
		derived["model"] = "closed (fixed threads)"
		derived["threadGapSec"] = round(gap, 4)
		derived["lastThreadStartSec"] = round(tg.LastThreadStartSec(), 4)
		var groupRows []map[string]any
		for _, t := range tgs {
			var dur any
			if t.DurationSec != nil {
				dur = *t.DurationSec
			}
			groupRows = append(groupRows, map[string]any{
				"name":            t.Name,
				"numThreads":      t.NumThreads,
				"rampTimeSec":     t.RampTimeSec,
				"durationSec":     dur,
				"startupDelaySec": t.StartupDelaySec,
				"threadGapSec":    round(t.ThreadGapSec(), 4),
			})
		}
		derived["threadGroups"] = groupRows
		derived["peakThreads"] = configuredPeakThreads(tgs)
	}

	if len(shapingSteps) > 0 {
		var sched []map[string]any
		var shapingDuration int64
		var shapingPeak float64
		for _, s := range shapingSteps {
			sched = append(sched, map[string]any{
				"startRps": s.StartRps, "endRps": s.EndRps, "durationSec": s.DurationSec,
			})
			shapingDuration += s.DurationSec
			if s.StartRps > shapingPeak {
				shapingPeak = s.StartRps
			}
			if s.EndRps > shapingPeak {
				shapingPeak = s.EndRps
			}
		}
		derived["throughputShaping"] = map[string]any{
			"schedule":         sched,
			"totalDurationSec": shapingDuration,
			"peakRps":          shapingPeak,
			"targetUnit":       "sample starts per second",
		}
		warnings = append(warnings,
			"Throughput Shaping Timer chỉ LÀM CHẬM sample để giữ đường RPS; "+
				"nó không tạo thêm thread. Nếu concurrency không đủ, RPS thực tế "+
				"sẽ thấp hơn mục tiêu mà JMeter không báo lỗi. Hãy đối chiếu "+
				"throughput thực tế sau khi chạy.")
		warnings = append(warnings,
			"Target của Throughput Shaping Timer là sample starts/giây, không "+
				"phải business iterations/giây. Một iteration có nhiều HTTP sampler "+
				"sẽ tiêu thụ nhiều lượt trong cùng profile.")
		var finiteGroups []string
		for _, g := range tgs {
			if g.Loops != -1 {
				finiteGroups = append(finiteGroups, g.Name)
			}
		}
		if len(finiteGroups) > 0 {
			warnings = append(warnings,
				"Throughput Shaping Timer không giữ thread group sống đến hết "+
					"profile. Các group dùng loop hữu hạn "+
					fmt.Sprintf("(%s) có thể hết request sớm; dùng ", strings.Join(finiteGroups, ", "))+
					"loops=-1 kèm duration_sec phủ toàn bộ profile rồi kiểm lại bằng "+
					"check_throughput_profile.")
		}
		var closedDuration *int64
		if len(tgs) > 0 {
			allHaveDur := true
			var maxEnd int64
			for _, t := range tgs {
				if t.DurationSec == nil {
					allHaveDur = false
					break
				}
				if t.StartupDelaySec+*t.DurationSec > maxEnd {
					maxEnd = t.StartupDelaySec + *t.DurationSec
				}
			}
			if allHaveDur {
				closedDuration = &maxEnd
			}
		}
		if closedDuration != nil && *closedDuration != shapingDuration {
			warnings = append(warnings,
				fmt.Sprintf("Throughput shaping kéo dài %ds nhưng các thread "+
					"group kết thúc ở %ds. Phần dài hơn sẽ không chạy; "+
					"phần ngắn hơn làm test tiếp tục ngoài profile đã định.",
					shapingDuration, *closedDuration))
		}
		peakThreads := configuredPeakThreads(tgs)
		if thinkTime > 0 {
			theoreticalCeiling := float64(peakThreads) / (float64(thinkTime) / 1000.0)
			if theoreticalCeiling < shapingPeak {
				warnings = append(warnings,
					fmt.Sprintf("Peak profile là %v RPS, nhưng %d "+
						"thread với think_time %dms chỉ đạt tối đa "+
						"%.2f sample/s ngay cả khi response time "+
						"bằng 0. Cần tăng concurrency hoặc giảm target.",
						shapingPeak, peakThreads, thinkTime, theoreticalCeiling))
			}
		}
	}

	var requestAssertions []*jmx.AssertionSpec
	for _, r := range allRequests {
		requestAssertions = append(requestAssertions, r.Assertions...)
	}
	totalAssertions := len(planAssertions) + len(requestAssertions)
	if totalAssertions == 0 {
		warnings = append(warnings,
			"KHÔNG CÓ ASSERTION NÀO. Cột 'success' trong JTL chỉ phản ánh HTTP "+
				"status: một API trả 200 kèm body {\"error\":\"...\"} vẫn được đếm là "+
				"THÀNH CÔNG. Khi đó errorPct ra 0.00% dù 100% giao dịch nghiệp vụ "+
				"thất bại, và p95 đo được là p95 của response lỗi — thường NHANH hơn "+
				"response thật, nên báo cáo còn đẹp hơn thực tế. Thêm ít nhất một "+
				"assertion kiểm nội dung, ví dụ "+
				"{'kind':'response','field':'body','patterns':['\"status\":\"ok\"']}.")
	}
	for _, as := range append(append([]*jmx.AssertionSpec{}, planAssertions...), requestAssertions...) {
		if as.AssumeSuccess {
			name := as.Kind
			if as.Name != nil {
				name = *as.Name
			}
			warnings = append(warnings,
				fmt.Sprintf("Assertion %q bật assume_success=True: JMeter "+
					"sẽ ép sample thành thành công BẤT KỂ assertion fail. Nó vô hiệu "+
					"hoá đúng thứ bạn vừa thêm vào.", name))
		}
		if as.Kind == "response" && as.FieldName == "code" && as.Match == "contains" {
			warnings = append(warnings,
				"Assertion trên response code dùng match='contains': '200' sẽ "+
					"khớp cả '200' và '1200'. Dùng match='equals' cho response code.")
		}
	}

	if len(defaultHeaders) > 0 {
		warnings = append(warnings, jmx.SecretHeaderWarnings(defaultHeaders)...)
	}
	for _, r := range reqs {
		warnings = append(warnings, jmx.SecretHeaderWarnings(r.Headers)...)
	}
	for _, lc := range controllers {
		for _, r := range lc.Requests {
			warnings = append(warnings, jmx.SecretHeaderWarnings(r.Headers)...)
		}
	}
	warnings = append(warnings, authSecretWarnings(authMgr)...)

	for _, c := range csvSpecs {
		if !c.Recycle && !c.StopThread {
			warnings = append(warnings,
				fmt.Sprintf("CSV %q: recycle=False và stop_thread=False. Hết dữ "+
					"liệu thì JMeter giữ nguyên giá trị dòng CUỐI và mọi thread bắn "+
					"trùng nhau — cache server sẽ làm p95 đẹp giả.", c.Filename))
		}
		if !filepath.IsAbs(c.Filename) {
			warnings = append(warnings,
				fmt.Sprintf("CSV %q là đường dẫn tương đối. JMeter resolve theo "+
					"THƯ MỤC CHỨA FILE JMX, không theo cwd — để file CSV cùng thư mục "+
					"với .jmx.", c.Filename))
		}
	}

	loopsVal := tg.Loops
	var durationSecVal *int64 = tg.DurationSec
	numThreads := tg.NumThreads
	rampTimeSec := tg.RampTimeSec

	if openModelSchedule == nil && loopsVal > 0 && a["stages"] == nil {
		if hasDynamicController {
			derived["totalSamplesIsDynamic"] = true
			warnings = append(warnings,
				"While Controller có thể chạy request 0, 1 hoặc nhiều lần trong "+
					"mỗi iteration; không thể tính samplersPerIteration hay tổng sample "+
					"hữu hạn chỉ từ cấu hình.")
		} else if len(controllers) > 0 {
			derived["totalSamplesUpperBound"] = numThreads * loopsVal * int64(len(allRequests))
			warnings = append(warnings,
				"Logic controller có thể skip hoặc chỉ chạy một phần request; "+
					"totalSamplesUpperBound là trần cấu hình, không phải số sample "+
					"chắc chắn.")
		} else {
			derived["totalSamplesExpected"] = numThreads * loopsVal * int64(len(allRequests))
		}
	}
	if a["throughput_per_min"] != nil {
		tpm, _ := pyFloat(a["throughput_per_min"])
		perSec := tpm / 60.0
		derived["targetPerSec"] = round(perSec, 4)
		calcMode := pyStr(mget(a, "calc_mode", "all active threads (shared)"))
		if calcMode == "this thread only" {
			warnings = append(warnings,
				fmt.Sprintf("calc_mode='this thread only': mỗi thread tự nhắm "+
					"%v/phút, nên tổng thực tế là "+
					"%v/phút với %d thread. "+
					"Dùng 'all active threads (shared)' nếu bạn muốn con số nhập vào "+
					"là tổng của cả test.", tpm, tpm*float64(numThreads), numThreads))
		}
	}
	if openModelSchedule == nil && durationSecVal != nil && gap > 0 {
		if tg.LastThreadStartSec() >= float64(*durationSecVal) {
			warnings = append(warnings,
				fmt.Sprintf("ramp_time_sec=%d khiến thread cuối bắt đầu ở giây "+
					"%.1f, nhưng duration_sec=%d. "+
					"Sẽ không bao giờ đủ tải đồng thời. Giảm ramp hoặc tăng duration.",
					rampTimeSec, tg.LastThreadStartSec(), *durationSecVal))
		} else if tg.LastThreadStartSec() > float64(*durationSecVal)*0.5 {
			warnings = append(warnings,
				fmt.Sprintf("Ramp chiếm %.0f%% "+
					"thời lượng test — phần steady-state còn rất ngắn.",
					tg.LastThreadStartSec()/float64(*durationSecVal)*100))
		}
	}
	if loopsVal == -1 && durationSecVal == nil {
		warnings = append(warnings, "loops=-1 mà không có duration_sec: test chạy vô hạn.")
	}
	if thinkTime == 0 && len(rateControls) == 0 {
		warnings = append(warnings,
			"Không có think time và không giới hạn throughput: thread sẽ bắn "+
				"liên tục hết sức. Đo được giới hạn hạ tầng, không phải hành vi "+
				"người dùng thật.")
	}

	if a["sync_group_size"] != nil && openModelSchedule == nil {
		gs, _ := strictIntOrNil(a["sync_group_size"], "sync_group_size")
		syncTimeout, _ := strictIntOrNil(mget(a, "sync_timeout_ms", int64(0)), "sync_timeout_ms")
		if gs > 0 {
			peak := configuredPeakThreads(tgs)
			if gs > peak {
				if syncTimeout <= 0 {
					warnings = append(warnings,
						fmt.Sprintf("Synchronizing Timer: group_size=%d lớn hơn "+
							"tổng số thread (%d) và timeout=0 (chờ vô hạn). Nhóm này "+
							"SẼ KHÔNG BAO GIỜ ĐỦ, nên mọi thread đứng chờ mãi và test treo "+
							"cho tới khi bị kill — JMeter không báo lỗi, JTL rỗng. Đặt "+
							"group_size <= %d hoặc cho sync_timeout_ms > 0.", gs, peak, peak))
				} else {
					warnings = append(warnings,
						fmt.Sprintf("Synchronizing Timer: group_size=%d > tổng số "+
							"thread (%d). Mỗi batch phải chờ hết "+
							"%dms rồi mới bắn, nên timer thành 'delay cố "+
							"định' chứ không còn gom burst.", gs, peak, syncTimeout))
				}
			} else if peak%gs != 0 {
				msg := fmt.Sprintf("Synchronizing Timer: %d thread không chia hết cho "+
					"group_size=%d, còn dư %d "+
					"thread. Phần dư phải chờ hết timeout", peak, gs, peak%gs)
				if syncTimeout <= 0 {
					msg += " (đang là chờ vô hạn — sẽ treo)."
				} else {
					msg += fmt.Sprintf(" (%dms).", syncTimeout)
				}
				warnings = append(warnings, msg)
			}
		}
	}

	if a["precise_throughput_per_sec"] != nil && openModelSchedule == nil {
		precise, _ := pyFloat(a["precise_throughput_per_sec"])
		peak := configuredPeakThreads(tgs)
		if thinkTime > 0 {
			ceiling := float64(peak) / (float64(thinkTime) / 1000.0)
			if ceiling < precise {
				warnings = append(warnings,
					fmt.Sprintf("Precise Throughput Timer nhắm "+
						"%v iteration/s, nhưng "+
						"%d thread với think_time %dms chỉ đạt tối đa "+
						"%.2f/s KHI response time = 0. Response time thật > 0 "+
						"nên con số thật còn thấp hơn. Timer chỉ biết LÀM CHẬM, không "+
						"tạo thêm thread: thiếu thread thì tốc độ thật thấp hơn mục "+
						"tiêu mà JMeter vẫn báo thành công. Dùng plan_load_profile để "+
						"tính số thread cần.", precise, peak, thinkTime, ceiling))
			}
		} else {
			warnings = append(warnings,
				fmt.Sprintf("Precise Throughput Timer đang bật nhưng không có think time: "+
					"không tính được %d thread có đủ giữ "+
					"%v/s hay không. Nếu thiếu thread, "+
					"tốc độ thật sẽ thấp hơn mục tiêu và JMeter KHÔNG báo lỗi — hãy "+
					"đối chiếu throughput trong analyze_results với mục tiêu sau khi "+
					"chạy.", peak, precise))
		}
	}

	pluginIDs := map[string]bool{}
	if len(shapingSteps) > 0 {
		pluginIDs[plugins.JPGC_TST.PluginID] = true
	}
	for _, c := range controllers {
		if c.Kind == "parallel" {
			pluginIDs[plugins.BZM_PARALLEL.PluginID] = true
		}
	}
	for _, r := range allRequests {
		if r.Dummy != nil {
			pluginIDs[plugins.JPGC_DUMMY.PluginID] = true
		}
	}
	requiredPlugins := []string{}
	for _, req := range plugins.Requirements() {
		if pluginIDs[req.PluginID] {
			requiredPlugins = append(requiredPlugins, req.PluginID)
		}
	}
	if warnings == nil {
		warnings = []string{}
	}
	return map[string]any{
		"ok":              true,
		"path":            written,
		"derived":         derived,
		"requiredPlugins": requiredPlugins,
		"warnings":        warnings,
	}, nil
}

func stem(path string) string {
	base := filepath.Base(path)
	return strings.TrimSuffix(base, filepath.Ext(base))
}

// checkLoadCaps enforces opt-in env policy caps before generating JMX.
// peakUnbounded means peak cannot be bounded statically (open model) — when
// MAX_THREADS is set, it cannot be proven -> reject (fail-closed).
// dur==nil && durUnbounded means the plan may run indefinitely.
func checkLoadCaps(peak int64, peakUnbounded bool, dur *int64, durUnbounded bool) error {
	if mt := policy.MaxThreads(); mt > 0 {
		if peakUnbounded {
			return fmt.Errorf("JMETER_MCP_MAX_THREADS=%d: plan có open model (peak threads "+
				"động, không giới hạn được statically). Giảm scope hoặc bỏ cap.", mt)
		}
		if peak > mt {
			return fmt.Errorf("JMETER_MCP_MAX_THREADS=%d: plan cấu hình peak %d threads.", mt, peak)
		}
	}
	if md := policy.MaxDurationSec(); md > 0 {
		if durUnbounded {
			return fmt.Errorf("JMETER_MCP_MAX_DURATION_SEC=%d: plan chạy vô hạn "+
				"(loops=-1 không duration_sec). Đặt duration_sec hoặc bỏ cap.", md)
		}
		if dur != nil && *dur > md {
			return fmt.Errorf("JMETER_MCP_MAX_DURATION_SEC=%d: plan chạy %ds.", md, *dur)
		}
	}
	return nil
}
