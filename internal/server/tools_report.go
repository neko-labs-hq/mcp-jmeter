package server

import (
	"context"
	"fmt"
	"math"
	"path/filepath"
	"strings"

	"github.com/neko-labs-hq/mcp-jmeter/internal/loadmodel"
	"github.com/neko-labs-hq/mcp-jmeter/internal/policy"
	"github.com/neko-labs-hq/mcp-jmeter/internal/runner"
	"github.com/neko-labs-hq/mcp-jmeter/internal/throughput"
)

// CheckThroughputProfile verifies sample RPS / Open Model arrivals match the target profile.
func CheckThroughputProfile(args map[string]any) map[string]any {
	out, err := checkThroughputProfileImpl(args)
	if err != nil {
		return errDict(err)
	}
	return out
}

func checkThroughputProfileImpl(a map[string]any) (map[string]any, error) {
	jmxPath, err := policy.Safe(pyStr(mustKeyOr(a, "jmx_file")), true)
	if err != nil {
		return nil, err
	}
	jtlPath, err := policy.Safe(pyStr(mustKeyOr(a, "jtl_file")), true)
	if err != nil {
		return nil, err
	}
	bucket, err := strictInt(mget(a, "bucket_sec", int64(10)), "bucket_sec")
	if err != nil {
		return nil, err
	}
	tolerance, err := pyFloat(mget(a, "tolerance_pct", 10.0))
	if err != nil {
		return nil, fmt.Errorf("tolerance_pct phải là số hữu hạn.")
	}
	var marker *string
	if v, ok := a["arrival_marker_label"]; ok && v != nil {
		s := pyStr(v)
		marker = &s
	}
	return throughput.CheckFiles(jmxPath, jtlPath, bucket, tolerance, marker)
}

// checkWorkloadAttainment compares actual load (JTL) against the profile
// requested in JMX — the "workload" section of run_test_suite. Status values:
//
//	MET          — achieved matches requested profile within tolerance.
//	NOT_MET      — profile is measurable, but actual load deviated from request.
//	NOT_EVALUATED— plan has no measurable profile (plain closed, concurrency)
//	               or mixes multiple profiles.
//	ERROR        — failed to read/parse JMX or JTL.
func checkWorkloadAttainment(jmxPath, jtlPath string) map[string]any {
	kind, err := throughput.ProfileKind(jmxPath)
	if err != nil {
		return map[string]any{"status": "ERROR", "kind": "unknown",
			"error": err.Error()}
	}
	switch kind {
	case "none":
		return map[string]any{"status": "NOT_EVALUATED", "kind": kind,
			"reason": "plan has no measurable arrival profile (plain closed " +
				"scheduler or concurrency hold); achieved-vs-requested load " +
				"cannot be confirmed from JTL alone"}
	case "mixed":
		return map[string]any{"status": "NOT_EVALUATED", "kind": kind,
			"reason": "plan mixes multiple workload profiles; per-profile " +
				"attainment is not supported yet"}
	}
	checkArgs := map[string]any{
		"jmx_file": jmxPath, "jtl_file": jtlPath,
	}
	if kind == "open" {
		// Evaluator requires arrival_marker_label = testname of the first HTTP
		// sampler in the open group (journey-start marker); infer from JMX
		// instead of requiring caller input — valid only with a single open group.
		marker, merr := throughput.OpenArrivalMarker(jmxPath)
		if merr != nil {
			return map[string]any{"status": "ERROR", "kind": kind,
				"error": merr.Error()}
		}
		checkArgs["arrival_marker_label"] = *marker
	}
	res, err := checkThroughputProfileImpl(checkArgs)
	if err != nil {
		return map[string]any{"status": "ERROR", "kind": kind,
			"error": err.Error()}
	}
	if res["ok"] != true {
		return map[string]any{"status": "ERROR", "kind": kind,
			"error": pyStr(mget(res, "error", "check_throughput_profile failed"))}
	}
	var achievedRps any
	if total, terr := pyFloat(res["totalDurationSec"]); terr == nil && total > 0 {
		if achieved, aerr := pyFloat(res["achievedCount"]); aerr == nil && achieved > 0 {
			achievedRps = achieved / total
		}
	}
	status := "NOT_MET"
	if res["passed"] == true {
		status = "MET"
	}
	return map[string]any{
		"status":            status,
		"kind":              kind,
		"passed":            res["passed"],
		"profileName":       res["profileName"],
		"targetUnit":        res["targetUnit"],
		"peakRps":           res["peakRps"],
		"totalDurationSec":  res["totalDurationSec"],
		"requestedCount":    res["requestedCount"],
		"achievedCount":     res["achievedCount"],
		"achievedRps":       achievedRps,
		"deviationPct":      res["deviationPct"],
		"failedBucketCount": res["failedBucketCount"],
		"bucketSec":         res["bucketSec"],
		"tolerancePct":      res["tolerancePct"],
	}
}

// BuildHtmlReport generates an HTML dashboard from an existing JTL file.
func BuildHtmlReport(args map[string]any) map[string]any {
	return BuildHtmlReportContext(context.Background(), args)
}

// BuildHtmlReportContext passes the MCP request context to the report JVM.
func BuildHtmlReportContext(ctx context.Context, args map[string]any) map[string]any {
	if err := checkRunGate(); err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	release, err := acquireRunAdmission()
	if err != nil {
		return errDict(err)
	}
	defer release()
	out, err := buildHtmlReportImpl(ctx, args)
	if err != nil {
		return errDict(err)
	}
	return out
}

func buildHtmlReportImpl(ctx context.Context, a map[string]any) (map[string]any, error) {
	jtlPath, err := policy.Safe(pyStr(mustKeyOr(a, "jtl_file")), true)
	if err != nil {
		return nil, err
	}
	var rd string
	if rv, ok := a["report_dir_name"]; ok && rv != nil && pyStr(rv) != "" {
		rd, err = policy.Safe(pyStr(rv), false)
		if err != nil {
			return nil, err
		}
	} else {
		rd = strings.TrimSuffix(jtlPath, filepath.Ext(jtlPath)) + "_report"
	}
	var heap *int64
	if hv, ok := a["heap_mb"]; ok && hv != nil {
		h, err := strictInt(hv, "heap_mb")
		if err != nil {
			return nil, err
		}
		heap = &h
	}
	res, err := runner.GenerateReportContext(ctx, jtlPath, rd, "", 600, heap)
	if err != nil {
		return nil, err
	}
	out := res.AsDict()
	out["ok"] = res.Returncode == 0 && !res.TimedOut
	out["indexHtml"] = filepath.Join(rd, "index.html")
	return out, nil
}

// PlanLoadProfile calculates thread count and ramp-up for a target RPS (Little's law).
func PlanLoadProfile(args map[string]any) map[string]any {
	out, err := planLoadProfileImpl(args)
	if err != nil {
		return errDict(err)
	}
	return out
}

func planLoadProfileImpl(a map[string]any) (map[string]any, error) {
	targetRps, err := pyFloat(mustKeyOr(a, "target_rps"))
	if err != nil {
		return nil, fmt.Errorf("target_rps phải > 0.")
	}
	if targetRps <= 0 {
		return nil, fmt.Errorf("target_rps phải > 0.")
	}
	durationSec, err := strictInt(mget(a, "duration_sec", int64(600)), "duration_sec")
	if err != nil || durationSec < 1 {
		return nil, fmt.Errorf("duration_sec phải là số nguyên >= 1.")
	}
	avgResp, err := pyFloat(mustKeyOr(a, "avg_response_time_ms"))
	if err != nil {
		return nil, fmt.Errorf("avg_response_time_ms phải là số.")
	}
	thinkTime, err := strictInt(mget(a, "think_time_ms", int64(0)), "think_time_ms")
	if err != nil {
		return nil, err
	}
	if avgResp < 0 || thinkTime < 0 {
		return nil, fmt.Errorf("Thời gian không được âm.")
	}
	rampShare, err := pyFloat(mget(a, "ramp_share", 0.2))
	if err != nil {
		return nil, fmt.Errorf("ramp_share phải là số.")
	}
	if !(rampShare > 0 && rampShare < 1) {
		return nil, fmt.Errorf("ramp_share phải trong khoảng (0, 1).")
	}

	cycleSec := (avgResp + float64(thinkTime)) / 1000.0
	if cycleSec <= 0 {
		return nil, fmt.Errorf("cycle_time = 0. Cần avg_response_time_ms hoặc think_time_ms > 0.")
	}
	threadsMin := int64(math.Max(1, math.Ceil(targetRps*cycleSec)))
	rampUp := int64(math.Max(1, float64(int64(float64(durationSec)*rampShare))))
	gap := float64(rampUp) / float64(threadsMin)
	steady := float64(durationSec) - float64(rampUp)*float64(threadsMin-1)/float64(threadsMin)

	notes := []string{
		fmt.Sprintf("cycle_time = (%v + %v) ms = %.3f s", avgResp, thinkTime, cycleSec),
		fmt.Sprintf("threads_min = ceil(%v * %.3f) = %d", targetRps, cycleSec, threadsMin),
		fmt.Sprintf("thread_gap = %d / %d = %.3f s", rampUp, threadsMin, gap),
	}
	if thinkTime == 0 {
		notes = append(notes,
			"think_time = 0 nên mỗi thread bắn liên tục. Số thread tính ra là "+
				"mức tối thiểu tuyệt đối; thêm think time thì cần nhiều thread hơn.")
	}
	if steady < float64(durationSec)*0.5 {
		notes = append(notes,
			fmt.Sprintf("Chỉ còn ~%.0fs ở trạng thái đủ tải trong %ds. "+
				"Giảm ramp_share hoặc tăng duration_sec.", steady, durationSec))
	}
	notes = append(notes,
		"avg_response_time thường TĂNG theo tải. Chạy thử ở mức nhỏ để lấy số "+
			"thật rồi tính lại, thay vì dùng số ở tải thấp.")

	return map[string]any{
		"ok":                      true,
		"cycleTimeSec":            round(cycleSec, 4),
		"threadsMin":              threadsMin,
		"rampUpSec":               rampUp,
		"threadGapSec":            round(gap, 4),
		"lastThreadStartSec":      round(float64(rampUp)*float64(threadsMin-1)/float64(threadsMin), 3),
		"maxAchievableRps":        round(float64(threadsMin)/cycleSec, 3),
		"estimatedSteadyStateSec": round(math.Max(0, steady), 1),
		"notes":                   notes,
	}, nil
}

// PlanClosedModelCurve builds a closed-model ramp curve using multiple Thread Groups.
func PlanClosedModelCurve(args map[string]any) map[string]any {
	out, err := planClosedModelCurveImpl(args)
	if err != nil {
		return errDict(err)
	}
	return out
}

func planClosedModelCurveImpl(a map[string]any) (map[string]any, error) {
	peakThreads, err := strictInt(mustKeyOr(a, "peak_threads"), "peak_threads")
	if err != nil || peakThreads < 1 {
		return nil, fmt.Errorf("peak_threads phải >= 1.")
	}
	durationSec, err := strictInt(mget(a, "duration_sec", int64(600)), "duration_sec")
	if err != nil || durationSec < 1 {
		return nil, fmt.Errorf("duration_sec phải >= 1.")
	}
	steps, err := strictInt(mget(a, "steps", int64(5)), "steps")
	if err != nil || steps < 1 {
		return nil, fmt.Errorf("steps phải >= 1.")
	}
	rampTimeSec, err := strictInt(mget(a, "ramp_time_sec", int64(30)), "ramp_time_sec")
	if err != nil || rampTimeSec < 0 {
		return nil, fmt.Errorf("ramp_time_sec không được âm.")
	}
	holdTimeSec, err := strictInt(mget(a, "hold_time_sec", int64(60)), "hold_time_sec")
	if err != nil || holdTimeSec < 0 {
		return nil, fmt.Errorf("hold_time_sec không được âm.")
	}
	namePrefix := pyStr(mget(a, "name_prefix", "Stage"))

	actualSteps := steps
	if peakThreads < actualSteps {
		actualSteps = peakThreads
	}
	base := peakThreads / actualSteps
	remainder := peakThreads % actualSteps

	var stages []map[string]any
	var timeline []map[string]any
	var cumulative int64
	for idx := int64(0); idx < actualSteps; idx++ {
		threads := base
		if idx < remainder {
			threads++
		}
		delay := idx * holdTimeSec
		cumulative += threads
		stageName := fmt.Sprintf("%s %d", namePrefix, idx+1)
		stageDuration := durationSec + (actualSteps-1-idx)*holdTimeSec
		stages = append(stages, map[string]any{
			"name":              stageName,
			"num_threads":       threads,
			"ramp_time_sec":     rampTimeSec,
			"loops":             int64(-1),
			"duration_sec":      stageDuration,
			"startup_delay_sec": delay,
		})
		var lastThreadStart float64
		if threads > 1 {
			lastThreadStart = float64(rampTimeSec) * float64(threads-1) / float64(threads)
		}
		timeline = append(timeline, map[string]any{
			"name":              stageName,
			"startSec":          delay,
			"rampEndSec":        round(float64(delay)+lastThreadStart, 3),
			"endSec":            delay + stageDuration,
			"addedThreads":      threads,
			"cumulativeThreads": cumulative,
			"threadGapSec":      round(float64(rampTimeSec)/float64(threads), 4),
		})
	}

	totalWindow := (actualSteps-1)*holdTimeSec + durationSec
	notes := []string{
		"Closed model: RPS không được điều khiển trực tiếp; RPS xấp xỉ " +
			"active_threads / (response_time + think_time).",
		"Dùng output stages này làm tham số stages của create_test_plan.",
	}
	if actualSteps < steps {
		notes = append(notes,
			fmt.Sprintf("steps được giảm từ %d xuống %d vì peak_threads "+
				"nhỏ hơn số bậc yêu cầu.", steps, actualSteps))
	}
	if holdTimeSec < rampTimeSec && actualSteps > 1 {
		notes = append(notes,
			"hold_time_sec nhỏ hơn ramp_time_sec nên các bậc ramp chồng lên nhau; "+
				"đường cong sẽ mượt hơn nhưng khó tách từng plateau.")
	}
	if totalWindow == durationSec {
		notes = append(notes, "Chỉ có một bậc nên không có ramp curve nhiều plateau.")
	}

	return map[string]any{
		"ok":             true,
		"model":          "closed (fixed threads)",
		"peakThreads":    peakThreads,
		"steps":          actualSteps,
		"totalWindowSec": totalWindow,
		"stages":         stages,
		"timeline":       timeline,
		"notes":          notes,
	}, nil
}

// PlanOpenModelCurve compiles a typed arrival-rate profile into Open Model DSL.
func PlanOpenModelCurve(args map[string]any) map[string]any {
	out, err := planOpenModelCurveImpl(args)
	if err != nil {
		return errDict(err)
	}
	return out
}

func planOpenModelCurveImpl(a map[string]any) (map[string]any, error) {
	rows, ok := a["phases"].([]any)
	if !ok {
		return nil, fmt.Errorf("open_model_profile phải là danh sách không rỗng.")
	}
	steps, err := loadmodel.ParseProfile(rows)
	if err != nil {
		return nil, err
	}
	schedule, err := loadmodel.CompileProfile(steps)
	if err != nil {
		return nil, err
	}
	var profile []map[string]any
	for _, s := range steps {
		profile = append(profile, map[string]any{
			"start_rps":    s.StartRps,
			"end_rps":      s.EndRps,
			"duration_sec": s.DurationSec,
			"distribution": s.Distribution,
		})
	}
	out := map[string]any{
		"ok":       true,
		"model":    "open (arrival rate)",
		"profile":  profile,
		"schedule": schedule,
		"notes": []string{
			"Open Model điều khiển iteration arrivals, không phải tổng số HTTP " +
				"sampler starts khi một flow có nhiều request.",
			"JMeter tự tăng thread khi latency tăng; theo dõi RAM của load generator.",
		},
	}
	for k, v := range loadmodel.ProfileSummary(steps) {
		out[k] = v
	}
	return out, nil
}
