package server

import (
	"fmt"
	"sort"
	"strings"

	"github.com/neko-labs-hq/mcp-jmeter/internal/jtl"
	"github.com/neko-labs-hq/mcp-jmeter/internal/policy"
	"github.com/neko-labs-hq/mcp-jmeter/internal/stats"
)

// CheckSlo evaluates results against SLO thresholds and returns PASS/FAIL.
func CheckSlo(args map[string]any) map[string]any {
	out, err := checkSloImpl(args)
	if err != nil {
		return errDict(err)
	}
	return out
}

func checkSloImpl(a map[string]any) (map[string]any, error) {
	path, err := policy.Safe(pyStr(mustKeyOr(a, "jtl_file")), true)
	if err != nil {
		return nil, err
	}
	samples, err := jtl.LoadSamples(path, jtl.MaxBytesDefault, false)
	if err != nil {
		return nil, err
	}
	rs, err := stats.Compute(samples, []float64{90, 95, 99})
	if err != nil {
		return nil, err
	}
	thresholds := map[string]any{
		"p95Ms":            a["max_p95_ms"],
		"p99Ms":            a["max_p99_ms"],
		"errorPct":         a["max_error_pct"],
		"throughputPerSec": a["min_throughput_per_sec"],
		"meanMs":           a["max_mean_ms"],
	}
	anySet := false
	for _, v := range thresholds {
		if v != nil {
			anySet = true
		}
	}
	if !anySet {
		return map[string]any{
			"ok": false,
			"error": "Chưa truyền ngưỡng nào. Đặt ít nhất một trong max_p95_ms, " +
				"max_p99_ms, max_error_pct, min_throughput_per_sec, max_mean_ms.",
		}, nil
	}

	evaluate := func(st *stats.LabelStats) []map[string]any {
		rows := []map[string]any{}
		spec := []struct {
			metric string
			pkey   string
			limit  any
			op     string
		}{
			{"p95", "p95", thresholds["p95Ms"], "<="},
			{"p99", "p99", thresholds["p99Ms"], "<="},
			{"errorPct", "", thresholds["errorPct"], "<="},
			{"throughputPerSec", "", thresholds["throughputPerSec"], ">="},
			{"meanResTime", "", thresholds["meanMs"], "<="},
		}
		for _, s := range spec {
			if s.limit == nil {
				continue
			}
			limit, err := pyFloat(s.limit)
			if err != nil {
				continue
			}
			var actual float64
			var haveActual bool
			if s.pkey != "" {
				if v, ok := st.Percentiles[s.pkey]; ok {
					actual = v
					haveActual = true
				}
			} else {
				switch s.metric {
				case "errorPct":
					actual, haveActual = st.ErrorPct, true
				case "throughputPerSec":
					actual, haveActual = st.ThroughputPerSec, true
				default:
					actual, haveActual = st.MeanMs, true
				}
			}
			if !haveActual {
				continue
			}
			ok := actual <= limit
			if s.op == ">=" {
				ok = actual >= limit
			}
			rows = append(rows, map[string]any{
				"label":     st.Label,
				"metric":    s.metric,
				"actual":    round(actual, 4),
				"operator":  s.op,
				"threshold": limit,
				"passed":    ok,
			})
		}
		return rows
	}

	checks := evaluate(rs.Total)
	if pyBool(mget(a, "per_label", false)) {
		for _, st := range rs.ByLabel {
			checks = append(checks, evaluate(st)...)
		}
	}
	var failed []map[string]any
	for _, c := range checks {
		if !c["passed"].(bool) {
			failed = append(failed, c)
		}
	}
	if failed == nil {
		failed = []map[string]any{}
	}
	out := map[string]any{
		"ok":           true,
		"passed":       len(failed) == 0,
		"checks":       checks,
		"failedChecks": failed,
		"sampleCount":  rs.Total.SampleCount,
	}
	var notes []string
	if rs.Total.ErrorPct == 0.0 && rs.Total.SampleCount > 0 {
		hasAssertMsg := false
		for _, s := range samples {
			if s.FailureMessage != "" {
				hasAssertMsg = true
				break
			}
		}
		if !hasAssertMsg {
			notes = append(notes,
				"errorPct = 0.00% và JTL không có failureMessage nào. Nếu test "+
					"plan không có assertion kiểm nội dung thì con số này chỉ nói "+
					"'server trả HTTP 2xx', không nói 'nghiệp vụ đúng'.")
		}
	}
	if len(failed) > 0 {
		notes = append(notes,
			"Có ngưỡng không đạt. Cách xử lý đúng là điều tra nguyên nhân, "+
				"không phải nới ngưỡng cho đến khi PASS.")
	}
	if notes == nil {
		notes = []string{}
	}
	out["notes"] = notes
	return out, nil
}

// ListFailedSamples groups failed samples by (label, code, message).
func ListFailedSamples(args map[string]any) map[string]any {
	out, err := listFailedSamplesImpl(args)
	if err != nil {
		return errDict(err)
	}
	return out
}

func listFailedSamplesImpl(a map[string]any) (map[string]any, error) {
	path, err := policy.Safe(pyStr(mustKeyOr(a, "jtl_file")), true)
	if err != nil {
		return nil, err
	}
	samples, err := jtl.LoadSamples(path, jtl.MaxBytesDefault, false)
	if err != nil {
		return nil, err
	}
	maxGroups, err := strictInt(mget(a, "max_groups", int64(20)), "max_groups")
	if err != nil {
		return nil, err
	}
	maxExamples, err := strictInt(mget(a, "max_examples_per_group", int64(3)), "max_examples_per_group")
	if err != nil {
		return nil, err
	}
	total := len(samples)
	type key struct {
		label, code, msg string
	}
	groups := map[key][]*jtl.Sample{}
	var order []key
	for _, s := range samples {
		if s.Success {
			continue
		}
		k := key{s.Label, s.ResponseCode, s.FailureMessage}
		if _, ok := groups[k]; !ok {
			order = append(order, k)
		}
		groups[k] = append(groups[k], s)
	}
	var failed []*jtl.Sample
	for _, s := range samples {
		if !s.Success {
			failed = append(failed, s)
		}
	}

	type groupRow struct {
		k     key
		items []*jtl.Sample
	}
	var rows []groupRow
	for _, k := range order {
		rows = append(rows, groupRow{k, groups[k]})
	}
	sort.SliceStable(rows, func(i, j int) bool {
		return len(rows[i].items) > len(rows[j].items)
	})
	var outRows []map[string]any
	for _, gr := range rows {
		var firstTs, lastTs int64 = gr.items[0].TimestampMs, gr.items[0].TimestampMs
		var examples []int64
		for _, it := range gr.items {
			if it.TimestampMs < firstTs {
				firstTs = it.TimestampMs
			}
			if it.TimestampMs > lastTs {
				lastTs = it.TimestampMs
			}
		}
		for i, it := range gr.items {
			if int64(i) >= maxExamples {
				break
			}
			examples = append(examples, it.ElapsedMs)
		}
		if examples == nil {
			examples = []int64{}
		}
		var pct float64
		if total > 0 {
			pct = round(float64(len(gr.items))/float64(total)*100.0, 4)
		}
		outRows = append(outRows, map[string]any{
			"label":            gr.k.label,
			"responseCode":     gr.k.code,
			"failureMessage":   gr.k.msg,
			"count":            len(gr.items),
			"pctOfAllSamples":  pct,
			"firstTimestampMs": firstTs,
			"lastTimestampMs":  lastTs,
			"exampleElapsedMs": examples,
		})
	}
	if int64(len(outRows)) > maxGroups {
		outRows = outRows[:maxGroups]
	}

	var notes []string
	assertionFails := 0
	httpOkButFailed := 0
	for _, s := range failed {
		if s.FailureMessage != "" {
			assertionFails++
			if strings.HasPrefix(s.ResponseCode, "2") {
				httpOkButFailed++
			}
		}
	}
	if httpOkButFailed > 0 {
		notes = append(notes,
			fmt.Sprintf("%d sample trả HTTP 2xx nhưng FAIL vì "+
				"assertion. Nếu không có assertion, những sample này đã bị đếm là "+
				"thành công và báo cáo sẽ hiển thị 0%% lỗi.", httpOkButFailed))
	}
	if len(failed) > 0 && assertionFails == 0 {
		notes = append(notes,
			"Mọi lỗi đều ở mức giao thức (timeout/connection/HTTP 5xx), không "+
				"có lỗi assertion nào. Kiểm tra xem test plan có assertion kiểm nội "+
				"dung hay chưa.")
	}
	var errorPct float64
	if total > 0 {
		errorPct = round(float64(len(failed))/float64(total)*100.0, 4)
	}
	if outRows == nil {
		outRows = []map[string]any{}
	}
	if notes == nil {
		notes = []string{}
	}
	return map[string]any{
		"ok":            true,
		"totalSamples":  total,
		"failedSamples": len(failed),
		"errorPct":      errorPct,
		"groupCount":    len(groups),
		"groups":        outRows,
		"notes":         notes,
	}, nil
}

// CompareRuns compares two runs and highlights regressed labels.
func CompareRuns(args map[string]any) map[string]any {
	out, err := compareRunsImpl(args)
	if err != nil {
		return errDict(err)
	}
	return out
}

func compareRunsImpl(a map[string]any) (map[string]any, error) {
	multiplier, err := pyFloat(mget(a, "regression_multiplier", 1.10))
	if err != nil || multiplier <= 1.0 {
		return nil, fmt.Errorf("regression_multiplier phải > 1.0")
	}
	absMs, err := pyFloat(mget(a, "regression_absolute_ms", 20.0))
	if err != nil || absMs < 0 {
		return nil, fmt.Errorf("regression_absolute_ms không được âm.")
	}
	maxLabels, err := strictInt(mget(a, "max_labels", int64(30)), "max_labels")
	if err != nil {
		return nil, err
	}
	basePath, err := policy.Safe(pyStr(mustKeyOr(a, "baseline_jtl")), true)
	if err != nil {
		return nil, err
	}
	candPath, err := policy.Safe(pyStr(mustKeyOr(a, "candidate_jtl")), true)
	if err != nil {
		return nil, err
	}
	baseSamples, err := jtl.LoadSamples(basePath, jtl.MaxBytesDefault, false)
	if err != nil {
		return nil, err
	}
	candSamples, err := jtl.LoadSamples(candPath, jtl.MaxBytesDefault, false)
	if err != nil {
		return nil, err
	}
	base, err := stats.Compute(baseSamples, []float64{95, 99})
	if err != nil {
		return nil, err
	}
	cand, err := stats.Compute(candSamples, []float64{95, 99})
	if err != nil {
		return nil, err
	}
	baseBy := map[string]*stats.LabelStats{}
	for _, s := range base.ByLabel {
		baseBy[s.Label] = s
	}
	candBy := map[string]*stats.LabelStats{}
	for _, s := range cand.ByLabel {
		candBy[s.Label] = s
	}
	labelSet := map[string]bool{}
	for l := range baseBy {
		labelSet[l] = true
	}
	for l := range candBy {
		labelSet[l] = true
	}
	var labels []string
	for l := range labelSet {
		labels = append(labels, l)
	}
	sort.Strings(labels)

	var rows []map[string]any
	for _, label := range labels {
		b := baseBy[label]
		c := candBy[label]
		if b == nil {
			rows = append(rows, map[string]any{"label": label, "status": "new_in_candidate"})
			continue
		}
		if c == nil {
			rows = append(rows, map[string]any{"label": label, "status": "missing_in_candidate"})
			continue
		}
		bp := b.Percentiles["p95"]
		cp := c.Percentiles["p95"]
		delta := cp - bp
		regressed := cp > bp*multiplier && delta > absMs
		improved := cp*multiplier < bp && -delta > absMs
		status := "stable"
		if regressed {
			status = "regressed"
		} else if improved {
			status = "improved"
		}
		var deltaPct any
		if bp != 0 {
			deltaPct = round((cp-bp)/bp*100.0, 2)
		}
		rows = append(rows, map[string]any{
			"label":                label,
			"status":               status,
			"p95Baseline":          round(bp, 2),
			"p95Candidate":         round(cp, 2),
			"p95DeltaMs":           round(delta, 2),
			"p95DeltaPct":          deltaPct,
			"errorPctBaseline":     round(b.ErrorPct, 4),
			"errorPctCandidate":    round(c.ErrorPct, 4),
			"sampleCountBaseline":  b.SampleCount,
			"sampleCountCandidate": c.SampleCount,
		})
	}

	var regressed []map[string]any
	regressedLabels := []string{}
	for _, r := range rows {
		if r["status"] == "regressed" {
			regressed = append(regressed, r)
			regressedLabels = append(regressedLabels, r["label"].(string))
		}
	}
	var notes []string
	bt, ct := base.Total, cand.Total
	if bt.SampleCount > 0 && ct.SampleCount > 0 {
		ratio := float64(ct.SampleCount) / float64(bt.SampleCount)
		if ratio < 0.8 || ratio > 1.25 {
			notes = append(notes,
				fmt.Sprintf("Số sample lệch nhiều (baseline %d vs candidate "+
					"%d). Hai lần chạy có thể khác cấu hình tải — so "+
					"p95 giữa hai mức tải khác nhau thì không kết luận được gì.",
					bt.SampleCount, ct.SampleCount))
		}
	}
	if ct.ErrorPct > bt.ErrorPct+0.5 {
		notes = append(notes,
			fmt.Sprintf("Tỉ lệ lỗi tăng từ %.2f%% lên %.2f%%. "+
				"Lỗi thường trả về NHANH hơn, nên p95 có thể trông đẹp hơn trong khi "+
				"chất lượng tệ đi — đọc errorPct trước khi đọc p95.",
				bt.ErrorPct, ct.ErrorPct))
	}
	if int64(len(rows)) > maxLabels {
		rows = rows[:maxLabels]
	}
	if notes == nil {
		notes = []string{}
	}
	return map[string]any{
		"ok": true,
		"regressionRule": fmt.Sprintf("p95_candidate > p95_baseline * %s VÀ "+
			"p95_candidate > p95_baseline + %sms", pyNumStr(multiplier), pyNumStr(absMs)),
		"hasRegression":   len(regressed) > 0,
		"regressedLabels": regressedLabels,
		"total": map[string]any{
			"p95Baseline":         round(bt.Percentiles["p95"], 2),
			"p95Candidate":        round(ct.Percentiles["p95"], 2),
			"errorPctBaseline":    round(bt.ErrorPct, 4),
			"errorPctCandidate":   round(ct.ErrorPct, 4),
			"throughputBaseline":  round(bt.ThroughputPerSec, 4),
			"throughputCandidate": round(ct.ThroughputPerSec, 4),
		},
		"byLabel": rows,
		"notes":   notes,
	}, nil
}
