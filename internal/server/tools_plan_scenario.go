package server

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/neko-labs-hq/mcp-jmeter/internal/jmx"
	"github.com/neko-labs-hq/mcp-jmeter/internal/loadmodel"
	"github.com/neko-labs-hq/mcp-jmeter/internal/plugins"
	"github.com/neko-labs-hq/mcp-jmeter/internal/policy"
)

// createScenarioPlan — _create_scenario_plan.
func createScenarioPlan(a map[string]any, fileName, host string) (map[string]any, error) {
	rawGroups, ok := a["scenario_groups"].([]any)
	if !ok || len(rawGroups) == 0 {
		return nil, fmt.Errorf("scenario_groups phải là danh sách không rỗng.")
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

	var typedGroups []*jmx.ScenarioGroupSpec
	var infos []map[string]any
	names := map[string]bool{}
	for index, raw := range rawGroups {
		m, ok := raw.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("scenario_groups[%d] phải là object.", index)
		}
		scenario, info, err := buildScenarioGroup(m, connectTimeout, responseTimeout,
			followRedirects, autoRedirects, useKeepalive)
		if err != nil {
			return nil, err
		}
		normalized := strings.TrimSpace(info["name"].(string))
		if names[normalized] {
			return nil, fmt.Errorf("Tên scenario group bị trùng: %q.", normalized)
		}
		names[normalized] = true
		typedGroups = append(typedGroups, scenario)
		infos = append(infos, info)
	}

	sharedTimers, sharedShaping, err := buildTimerSpecs(timerOptions{
		ThinkTimeMs:               mget(a, "think_time_ms", int64(0)),
		ThinkTimeRangeMs:          mget(a, "think_time_range_ms", int64(0)),
		ThinkTimeDistribution:     pyStr(mget(a, "think_time_distribution", "uniform")),
		ThroughputPerMin:          a["throughput_per_min"],
		CalcMode:                  pyStr(mget(a, "calc_mode", "all active threads (shared)")),
		PreciseThroughputPerSec:   a["precise_throughput_per_sec"],
		PrecisePeriodSec:          mget(a, "precise_period_sec", int64(3600)),
		ThroughputShapingSchedule: a["throughput_shaping_schedule"],
		SyncGroupSize:             a["sync_group_size"],
		SyncTimeoutMs:             mget(a, "sync_timeout_ms", int64(0)),
	})
	if err != nil {
		return nil, err
	}
	assertItems, _ := a["assertions"].([]any)
	planAssertions, err := buildAssertions(assertItems)
	if err != nil {
		return nil, err
	}
	csvItems, _ := a["csv_data_sets"].([]any)
	planCSV, err := buildCsvDataSets(csvItems)
	if err != nil {
		return nil, err
	}
	var planCookie *jmx.CookieManagerSpec
	if pyBool(mget(a, "use_cookie_manager", false)) {
		planCookie = &jmx.CookieManagerSpec{
			ClearEachIteration: pyBool(mget(a, "cookie_clear_each_iteration", false)),
			Policy:             "standard",
		}
	}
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

	xmlText, err := jmx.BuildTestPlan(&jmx.BuildTestPlanOptions{
		PlanName:        stem(fileName),
		Host:            host,
		Protocol:        pyStr(mget(a, "protocol", "https")),
		Port:            port,
		DefaultHeaders:  defaultHeaders,
		Timers:          sharedTimers,
		UserVariables:   userVars,
		Parameterize:    false,
		Assertions:      planAssertions,
		CsvDataSets:     planCSV,
		CookieManager:   planCookie,
		CacheManager:    cacheMgr,
		AuthManager:     authMgr,
		DnsCacheManager: dnsMgr,
		ScenarioGroups:  typedGroups,
	})
	if err != nil {
		return nil, err
	}
	// Policy caps (opt-in): groups run in parallel -> total duration = max.
	{
		var capClosed []*jmx.ThreadGroupSpec
		var capConc []*jmx.ConcurrencyThreadGroupSpec
		var maxEnd int64
		var durBound *int64
		peakUnbounded := false
		durUnbounded := false
		for i, scenario := range typedGroups {
			switch g := scenario.Group.(type) {
			case *jmx.ThreadGroupSpec:
				capClosed = append(capClosed, g)
				if g.DurationSec == nil {
					if g.Loops == -1 {
						durUnbounded = true
					}
				} else if end := g.StartupDelaySec + *g.DurationSec; end > maxEnd {
					maxEnd = end
				}
			case *jmx.ConcurrencyThreadGroupSpec:
				capConc = append(capConc, g)
				if end := g.RampUpSec + g.HoldSec; end > maxEnd {
					maxEnd = end
				}
			default:
				peakUnbounded = true
				// open: typed profiles can be summed; raw DSL cannot be parsed.
				if steps, ok := infos[i]["typed_open_steps"].([]*loadmodel.Step); ok && len(steps) > 0 {
					var total int64
					for _, s := range steps {
						total += s.DurationSec
					}
					if total > maxEnd {
						maxEnd = total
					}
				} else {
					durUnbounded = true
				}
			}
		}
		if maxEnd > 0 {
			durBound = &maxEnd
		}
		if err := checkLoadCaps(scenarioPeakThreads(capClosed, capConc), peakUnbounded,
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

	models := map[string]bool{}
	for _, info := range infos {
		models[info["model"].(string)] = true
	}
	var closedGroups []*jmx.ThreadGroupSpec
	var concGroups []*jmx.ConcurrencyThreadGroupSpec
	for _, scenario := range typedGroups {
		if g, ok := scenario.Group.(*jmx.ThreadGroupSpec); ok {
			closedGroups = append(closedGroups, g)
		}
		if g, ok := scenario.Group.(*jmx.ConcurrencyThreadGroupSpec); ok {
			concGroups = append(concGroups, g)
		}
	}
	var derivedGroups []map[string]any
	var warnings []string
	pluginIDs := map[string]bool{}
	if len(sharedShaping) > 0 {
		pluginIDs[plugins.JPGC_TST.PluginID] = true
	}

	for i, scenario := range typedGroups {
		info := infos[i]
		allRequests := info["all_requests"].([]*jmx.HttpRequest)
		controllers := info["controllers"].([]*jmx.LogicControllerSpec)
		dynamic := false
		for _, c := range controllers {
			if c.Kind == "while" {
				dynamic = true
			}
			if c.Kind == "parallel" {
				pluginIDs[plugins.BZM_PARALLEL.PluginID] = true
			}
		}
		for _, r := range allRequests {
			if r.Dummy != nil {
				pluginIDs[plugins.JPGC_DUMMY.PluginID] = true
			}
		}
		if _, ok := scenario.Group.(*jmx.ConcurrencyThreadGroupSpec); ok {
			pluginIDs[plugins.JPGC_CASUTG.PluginID] = true
		}
		item := map[string]any{
			"name":                   info["name"],
			"model":                  info["model"],
			"configuredSamplerCount": len(allRequests),
		}
		if dynamic {
			item["samplersPerIterationIsDynamic"] = true
		} else {
			item["samplersPerIteration"] = len(allRequests)
			if len(controllers) > 0 {
				item["samplersPerIterationIsUpperBound"] = true
			}
		}
		if group, ok := scenario.Group.(*jmx.ThreadGroupSpec); ok {
			var dur any
			if group.DurationSec != nil {
				dur = *group.DurationSec
			}
			item["numThreads"] = group.NumThreads
			item["rampTimeSec"] = group.RampTimeSec
			item["loops"] = group.Loops
			item["durationSec"] = dur
			item["startupDelaySec"] = group.StartupDelaySec
			item["threadGapSec"] = round(group.ThreadGapSec(), 4)
			item["lastThreadStartSec"] = round(group.LastThreadStartSec(), 4)
			if group.Loops > 0 {
				if dynamic {
					item["totalSamplesIsDynamic"] = true
				} else {
					total := group.NumThreads * group.Loops * int64(len(allRequests))
					if group.DurationSec == nil {
						item["totalSamples"] = total
					} else {
						item["totalSamplesUpperBound"] = total
					}
				}
			}
		} else if group, ok := scenario.Group.(*jmx.ConcurrencyThreadGroupSpec); ok {
			item["targetLevel"] = group.TargetLevel
			item["rampUpSec"] = group.RampUpSec
			item["steps"] = group.Steps
			item["holdSec"] = group.HoldSec
			if group.Iterations > 0 {
				item["iterations"] = group.Iterations
				item["totalSamplesUpperBound"] = group.TargetLevel * group.Iterations * int64(len(allRequests))
			}
		} else {
			if sched, ok := info["schedule"].(*string); ok && sched != nil {
				item["schedule"] = *sched
			} else if s, ok := info["schedule"].(string); ok {
				item["schedule"] = s
			}
			if steps, ok := info["typed_open_steps"].([]*loadmodel.Step); ok && len(steps) > 0 {
				var prof []map[string]any
				for _, s := range steps {
					prof = append(prof, map[string]any{
						"startRps": s.StartRps, "endRps": s.EndRps,
						"durationSec": s.DurationSec, "distribution": s.Distribution,
					})
				}
				item["openModelProfile"] = prof
				for k, v := range loadmodel.ProfileSummary(steps) {
					item[k] = v
				}
			}
			warnings = append(warnings, prefixed(info["name"].(string),
				"Open Model tự tăng số thread để giữ arrival rate; theo dõi RAM "+
					"của máy chạy JMeter khi hệ thống đích chậm."))
		}

		if steps, ok := info["shaping_steps"].([]*jmx.ThroughputShapingStep); ok && len(steps) > 0 {
			pluginIDs[plugins.JPGC_TST.PluginID] = true
			var sched []map[string]any
			var totalDur int64
			var peak float64
			for _, s := range steps {
				sched = append(sched, map[string]any{
					"startRps": s.StartRps, "endRps": s.EndRps, "durationSec": s.DurationSec,
				})
				totalDur += s.DurationSec
				if s.StartRps > peak {
					peak = s.StartRps
				}
				if s.EndRps > peak {
					peak = s.EndRps
				}
			}
			item["throughputShaping"] = map[string]any{
				"schedule":         sched,
				"totalDurationSec": totalDur,
				"peakRps":          peak,
				"targetUnit":       "sample starts per second",
			}
			warnings = append(warnings, prefixed(info["name"].(string),
				"Throughput Shaping Timer throttle sample starts, không tạo thêm thread."))
		}

		var requestAssertions []*jmx.AssertionSpec
		for _, r := range allRequests {
			requestAssertions = append(requestAssertions, r.Assertions...)
		}
		scenarioAssertions, _ := info["assertions"].([]*jmx.AssertionSpec)
		allAssertions := append(append(append([]*jmx.AssertionSpec{}, planAssertions...), scenarioAssertions...), requestAssertions...)
		if len(allAssertions) == 0 {
			warnings = append(warnings, prefixed(info["name"].(string),
				"KHÔNG CÓ ASSERTION; HTTP 200 chứa business error vẫn bị tính là thành công."))
		}
		for _, as := range allAssertions {
			if as.AssumeSuccess {
				name := as.Kind
				if as.Name != nil {
					name = *as.Name
				}
				warnings = append(warnings, prefixed(info["name"].(string),
					fmt.Sprintf("Assertion %q bật assume_success=True.", name)))
			}
		}
		for _, headerMap := range []map[string]string{defaultHeaders, scenario.DefaultHeaders} {
			for _, w := range jmx.SecretHeaderWarnings(headerMap) {
				warnings = append(warnings, prefixed(info["name"].(string), w))
			}
		}
		for _, r := range allRequests {
			for _, w := range jmx.SecretHeaderWarnings(r.Headers) {
				warnings = append(warnings, prefixed(info["name"].(string), w))
			}
		}
		for _, w := range authSecretWarnings(scenario.AuthManager) {
			warnings = append(warnings, prefixed(info["name"].(string), w))
		}
		csvSpecs, _ := info["csv_specs"].([]*jmx.CsvDataSetSpec)
		for _, c := range append(append([]*jmx.CsvDataSetSpec{}, planCSV...), csvSpecs...) {
			if !c.Recycle && !c.StopThread {
				warnings = append(warnings, prefixed(info["name"].(string),
					fmt.Sprintf("CSV %q: recycle=False và stop_thread=False "+
						"sẽ tái dùng dòng cuối khi hết dữ liệu.", c.Filename)))
			}
		}
		if group, ok := scenario.Group.(*jmx.ThreadGroupSpec); ok {
			if gsv, ok := info["sync_group_size"]; ok && gsv != nil {
				gs, _ := strictIntOrNil(gsv, "sync_group_size")
				syncTimeout, _ := strictIntOrNil(mget(info, "sync_timeout_ms", int64(0)), "sync_timeout_ms")
				if gs > 0 && group.NumThreads%gs != 0 {
					warnings = append(warnings, prefixed(info["name"].(string),
						fmt.Sprintf("Synchronizing Timer group_size=%d không chia hết "+
							"%d thread; phần dư chờ timeout=%dms.", gs, group.NumThreads, syncTimeout)))
				}
			}
			if pv, ok := info["precise_throughput_per_sec"]; ok && pv != nil {
				precise, _ := pyFloat(pv)
				thinkTime, _ := strictIntOrNil(mget(info, "think_time_ms", int64(0)), "think_time_ms")
				if thinkTime > 0 {
					ceiling := float64(group.NumThreads) / (float64(thinkTime) / 1000.0)
					if ceiling < precise {
						warnings = append(warnings, prefixed(info["name"].(string),
							fmt.Sprintf("Precise target %v/s vượt trần %.2f/s "+
								"ngay cả khi response time bằng 0.", precise, ceiling)))
					}
				} else {
					warnings = append(warnings, prefixed(info["name"].(string),
						"Precise Throughput Timer không có think time; cần kiểm "+
							"throughput đạt được sau khi chạy."))
				}
			}
		}
		derivedGroups = append(derivedGroups, item)
	}

	model := "mixed"
	if len(models) == 1 {
		for m := range models {
			model = m
		}
	}
	var totalSamplers int
	for _, info := range infos {
		totalSamplers += len(info["all_requests"].([]*jmx.HttpRequest))
	}
	derived := map[string]any{
		"model":                  model,
		"scenarioGroupCount":     len(typedGroups),
		"configuredSamplerCount": totalSamplers,
		"scenarioGroups":         derivedGroups,
	}
	if len(closedGroups) > 0 || len(concGroups) > 0 {
		peak := scenarioPeakThreads(closedGroups, concGroups)
		if models["open"] {
			derived["closedPeakThreads"] = peak
		} else {
			derived["peakThreads"] = peak
		}
	}
	if models["open"] {
		derived["openConcurrencyIsDynamic"] = true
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
