package server

import (
	"fmt"
	"os"
	"strings"

	"github.com/neko-labs-hq/mcp-jmeter/internal/jtl"
	"github.com/neko-labs-hq/mcp-jmeter/internal/policy"
	"github.com/neko-labs-hq/mcp-jmeter/internal/stats"
)

// AnalyzeResults computes the Aggregate Report from a JTL file.
func AnalyzeResults(args map[string]any) map[string]any {
	out, err := analyzeResultsImpl(args)
	if err != nil {
		return errDict(err)
	}
	return out
}

func analyzeResultsImpl(a map[string]any) (map[string]any, error) {
	path, err := policy.Safe(pyStr(mustKeyOr(a, "jtl_file")), true)
	if err != nil {
		return nil, err
	}
	samples, err := jtl.LoadSamples(path, jtl.MaxBytesDefault, false)
	if err != nil {
		return nil, err
	}
	ps := stats.DefaultPercentiles
	if pv, ok := a["percentiles"]; ok && pv != nil {
		list, ok := pv.([]any)
		if ok && len(list) > 0 {
			var parsed []float64
			for _, item := range list {
				f, err := pyFloat(item)
				if err != nil {
					return nil, fmt.Errorf("percentiles phải là danh sách số.")
				}
				parsed = append(parsed, f)
			}
			ps = parsed
		}
	}
	rs, err := stats.Compute(samples, ps)
	if err != nil {
		return nil, err
	}
	data := rs.AsDict()
	maxLabels, err := strictInt(mget(a, "max_labels", int64(30)), "max_labels")
	if err != nil {
		return nil, err
	}
	if bl, ok := data["byLabel"].([]any); ok && int64(len(bl)) > maxLabels {
		data["byLabel"] = bl[:maxLabels]
	}
	data["ok"] = true
	data["percentileAlgorithm"] = "commons-math3 LEGACY (mặc định của JMeter)"
	data["note"] = "throughputPerSec của mỗi label chia cho khoảng thời gian của riêng " +
		"label đó, không chia cho tổng thời lượng test."
	// Go-only opt-in: pass log_file to attach a run health verdict
	// (generator_limited/sut_limited/clean/inconclusive). When omitted,
	// output matches the Python oracle (strict-key parity).
	if lv, ok := a["log_file"]; ok && lv != nil && strings.TrimSpace(pyStr(lv)) != "" {
		logPath, err := policy.Safe(pyStr(lv), true)
		if err != nil {
			return nil, err
		}
		data["assessment"] = assessRunHealth(data, logPath)
	}
	return data, nil
}

// generatorLimitedPatterns detects signs in jmeter.log that the JMeter load
// generator itself was constrained: metrics after this point are skewed or lost.
var generatorLimitedPatterns = [][2]string{
	{"OutOfMemoryError", "JVM hết heap — samples mất/sai sau điểm này."},
	{"Java heap space", "Hết heap — thường do listener ghi data hoặc quá nhiều thread."},
	{"GC overhead limit", "GC chiếm gần hết CPU — timing méo nặng."},
	{"Dumping heap", "JVM đã dump heap trước khi chết."},
	{"Too many open files", "Hết file descriptor của máy generator."},
	{"java.net.BindException", "Cổng bị chiếm — có thể 2 instance JMeter tranh nhau."},
	{"Address already in use", "Cổng bị chiếm — có thể 2 instance JMeter tranh nhau."},
}

// assessRunHealth returns a verdict for a test run. Semantics:
//
//	generator_limited — JMeter generator hit a bottleneck (heap/GC/FD/port):
//	  metrics are skewed or incomplete, NOT reflecting target system limits.
//	sut_limited — errors come primarily from target (errorPct >= 5): generator
//	  has headroom; target system reached its limit.
//	inconclusive — too few samples to conclude.
//	clean — no issues detected.
func assessRunHealth(data map[string]any, logPath string) map[string]any {
	var reasons []string
	genLimited := false
	logChecked := false
	if raw, err := os.ReadFile(logPath); err == nil {
		logChecked = true
		text := string(raw)
		for _, p := range generatorLimitedPatterns {
			if strings.Contains(text, p[0]) {
				genLimited = true
				reasons = append(reasons, p[0]+": "+p[1])
			}
		}
	} else {
		reasons = append(reasons, "không đọc được log_file: "+err.Error())
	}
	total, _ := data["total"].(map[string]any)
	sampleCount, _ := jnumTotal(total["sampleCount"])
	errorPct, _ := jnumTotal(total["errorPct"])
	verdict := "clean"
	switch {
	case genLimited:
		verdict = "generator_limited"
	case errorPct >= 5:
		verdict = "sut_limited"
		reasons = append(reasons, fmt.Sprintf("errorPct=%.2f%% — lỗi chủ yếu phía target.", errorPct))
	case sampleCount < 10:
		verdict = "inconclusive"
		reasons = append(reasons, fmt.Sprintf("chỉ %d samples — quá ít để kết luận.", int64(sampleCount)))
	}
	if reasons == nil {
		reasons = []string{}
	}
	return map[string]any{
		"verdict":          verdict,
		"generatorLimited": genLimited,
		"logChecked":       logChecked,
		"reasons":          reasons,
	}
}

// jnumTotal reads an integer/float value from a stats dict (int/int64/float64).
func jnumTotal(v any) (float64, bool) {
	switch n := v.(type) {
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case float64:
		return n, true
	}
	return 0, false
}

// ResultsOverTime aggregates samples into time-series buckets.
func ResultsOverTime(args map[string]any) map[string]any {
	out, err := resultsOverTimeImpl(args)
	if err != nil {
		return errDict(err)
	}
	return out
}

func resultsOverTimeImpl(a map[string]any) (map[string]any, error) {
	path, err := policy.Safe(pyStr(mustKeyOr(a, "jtl_file")), true)
	if err != nil {
		return nil, err
	}
	samples, err := jtl.LoadSamples(path, jtl.MaxBytesDefault, false)
	if err != nil {
		return nil, err
	}
	granularity, err := strictInt(mget(a, "granularity_sec", int64(60)), "granularity_sec")
	if err != nil {
		return nil, err
	}
	var ps []float64
	if pv, ok := a["percentiles"]; ok && pv != nil {
		if list, ok := pv.([]any); ok && len(list) > 0 {
			for _, item := range list {
				f, err := pyFloat(item)
				if err != nil {
					return nil, fmt.Errorf("percentiles phải là danh sách số.")
				}
				ps = append(ps, f)
			}
		}
	}
	rows, err := stats.TimeSeries(samples, granularity*1000, ps)
	if err != nil {
		return nil, err
	}
	if rows == nil {
		rows = []map[string]any{}
	}
	return map[string]any{
		"ok":             true,
		"granularitySec": granularity,
		"bucketCount":    len(rows),
		"buckets":        rows,
	}, nil
}
