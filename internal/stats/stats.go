// Package stats computes metrics from JTL samples, matching JMeter semantics.
//
// 1. Percentiles use commons-math3 LEGACY (JMeter's default).
// 2. Duration = max(timeStamp + elapsed) - min(timeStamp).
// 3. Per-label throughput divides by that label's own time span.
package stats

import (
	"errors"
	"math"
	"sort"

	"github.com/neko-labs-hq/mcp-jmeter/internal/jtl"
	"github.com/neko-labs-hq/mcp-jmeter/internal/percentile"
)

// DefaultPercentiles matches aggregate_rpt_pct1/2/3 = 90/95/99.
var DefaultPercentiles = []float64{90.0, 95.0, 99.0}

// round mirrors Python's round(v, digits) using half-to-even (banker's) rounding,
// unlike math.Round (half-away), which differs on exactly representable x.xx5 values.
func round(v float64, digits int) float64 {
	p := math.Pow(10, float64(digits))
	return math.RoundToEven(v*p) / p
}

// LabelStats holds metrics for a single label (sampler), matching an Aggregate Report row.
type LabelStats struct {
	Label            string
	SampleCount      int
	ErrorCount       int
	ErrorPct         float64
	MeanMs           float64
	MedianMs         float64
	MinMs            int64
	MaxMs            int64
	Percentiles      map[string]float64
	ThroughputPerSec float64
	DurationSec      float64
	ReceivedKbPerSec float64
	SentKbPerSec     float64
	MeanLatencyMs    *float64
	MeanConnectMs    *float64
}

// AsDict returns a JSON-ready map matching Python's as_dict().
func (s *LabelStats) AsDict() map[string]any {
	pcts := make(map[string]any, len(s.Percentiles))
	for k, v := range s.Percentiles {
		pcts[k] = round(v, 2)
	}
	var meanLat, meanConn any
	if s.MeanLatencyMs != nil {
		meanLat = round(*s.MeanLatencyMs, 2)
	}
	if s.MeanConnectMs != nil {
		meanConn = round(*s.MeanConnectMs, 2)
	}
	return map[string]any{
		"label":                s.Label,
		"sampleCount":          s.SampleCount,
		"errorCount":           s.ErrorCount,
		"errorPct":             round(s.ErrorPct, 4),
		"meanResTime":          round(s.MeanMs, 2),
		"medianResTime":        round(s.MedianMs, 2),
		"minResTime":           s.MinMs,
		"maxResTime":           s.MaxMs,
		"percentiles":          pcts,
		"throughputPerSec":     round(s.ThroughputPerSec, 4),
		"durationSec":          round(s.DurationSec, 3),
		"receivedKBytesPerSec": round(s.ReceivedKbPerSec, 3),
		"sentKBytesPerSec":     round(s.SentKbPerSec, 3),
		"meanLatencyMs":        meanLat,
		"meanConnectMs":        meanConn,
	}
}

// RunStats holds aggregate run metrics along with per-label breakdowns.
type RunStats struct {
	Total         *LabelStats
	ByLabel       []*LabelStats
	StartMs       int64
	EndMs         int64
	MaxAllThreads *int64
	ErrorCodes    map[string]int
}

// AsDict returns a JSON-ready map matching Python's as_dict().
func (r *RunStats) AsDict() map[string]any {
	byLabel := make([]any, len(r.ByLabel))
	for i, s := range r.ByLabel {
		byLabel[i] = s.AsDict()
	}
	var maxThreads any
	if r.MaxAllThreads != nil {
		maxThreads = *r.MaxAllThreads
	}
	return map[string]any{
		"total":            r.Total.AsDict(),
		"byLabel":          byLabel,
		"startMs":          r.StartMs,
		"endMs":            r.EndMs,
		"maxActiveThreads": maxThreads,
		"errorCodes":       r.ErrorCodes,
	}
}

func mean(values []float64) float64 {
	if len(values) == 0 {
		return 0.0
	}
	sum := 0.0
	for _, v := range values {
		sum += v
	}
	return sum / float64(len(values))
}

func statsFor(label string, samples []*jtl.Sample, ps []float64) (*LabelStats, error) {
	times := make([]float64, len(samples))
	for i, s := range samples {
		times[i] = float64(s.ElapsedMs)
	}
	ordered := append([]float64(nil), times...)
	sort.Float64s(ordered)
	n := len(times)
	errors := 0
	for _, s := range samples {
		if !s.Success {
			errors++
		}
	}

	start := samples[0].TimestampMs
	end := samples[0].EndMs()
	for _, s := range samples[1:] {
		if s.TimestampMs < start {
			start = s.TimestampMs
		}
		if s.EndMs() > end {
			end = s.EndMs()
		}
	}
	durationMs := end - start
	// Single sample or all samples with elapsed=0 -> duration 0.
	if durationMs <= 0 {
		maxT := int64(0)
		for _, s := range samples {
			if s.ElapsedMs > maxT {
				maxT = s.ElapsedMs
			}
		}
		if maxT > 0 {
			durationMs = maxT
		} else {
			durationMs = 1
		}
	}
	durationSec := float64(durationMs) / 1000.0

	pct := make(map[string]float64, len(ps))
	for _, p := range ps {
		v, err := percentile.SafeLegacy(ordered, p)
		if err != nil {
			return nil, err
		}
		pct["p"+percentile.Fmt(p)] = v
	}

	var recv, sent, lat, conn []float64
	for _, s := range samples {
		if s.BytesReceived != nil {
			recv = append(recv, float64(*s.BytesReceived))
		}
		if s.SentBytes != nil {
			sent = append(sent, float64(*s.SentBytes))
		}
		if s.LatencyMs != nil {
			lat = append(lat, float64(*s.LatencyMs))
		}
		if s.ConnectMs != nil {
			conn = append(conn, float64(*s.ConnectMs))
		}
	}

	var meanLat, meanConn *float64
	if len(lat) > 0 {
		v := mean(lat)
		meanLat = &v
	}
	if len(conn) > 0 {
		v := mean(conn)
		meanConn = &v
	}

	var recvKB, sentKB float64
	if len(recv) > 0 {
		var sum float64
		for _, v := range recv {
			sum += v
		}
		recvKB = sum / 1024.0 / durationSec
	}
	if len(sent) > 0 {
		var sum float64
		for _, v := range sent {
			sum += v
		}
		sentKB = sum / 1024.0 / durationSec
	}

	var errPct float64
	if n > 0 {
		errPct = float64(errors) / float64(n) * 100.0
	}

	return &LabelStats{
		Label:            label,
		SampleCount:      n,
		ErrorCount:       errors,
		ErrorPct:         errPct,
		MeanMs:           mean(times),
		MedianMs:         percentile.Legacy(ordered, 50.0),
		MinMs:            int64(ordered[0]),
		MaxMs:            int64(ordered[len(ordered)-1]),
		Percentiles:      pct,
		ThroughputPerSec: float64(n) / durationSec,
		DurationSec:      durationSec,
		ReceivedKbPerSec: recvKB,
		SentKbPerSec:     sentKB,
		MeanLatencyMs:    meanLat,
		MeanConnectMs:    meanConn,
	}, nil
}

// Compute calculates total and per-label metrics, failing if samples is empty.
func Compute(samples []*jtl.Sample, ps []float64) (*RunStats, error) {
	if len(samples) == 0 {
		return nil, errors.New("Không có sample nào để tính.")
	}
	if ps == nil {
		ps = DefaultPercentiles
	}

	groups := map[string][]*jtl.Sample{}
	var order []string
	for _, s := range samples {
		if _, ok := groups[s.Label]; !ok {
			order = append(order, s.Label)
		}
		groups[s.Label] = append(groups[s.Label], s)
	}
	byLabel := make([]*LabelStats, 0, len(groups))
	for _, lbl := range order {
		st, err := statsFor(lbl, groups[lbl], ps)
		if err != nil {
			return nil, err
		}
		byLabel = append(byLabel, st)
	}
	sort.SliceStable(byLabel, func(i, j int) bool {
		if byLabel[i].SampleCount != byLabel[j].SampleCount {
			return byLabel[i].SampleCount > byLabel[j].SampleCount
		}
		return byLabel[i].Label < byLabel[j].Label
	})

	codes := map[string]int{}
	start := samples[0].TimestampMs
	end := samples[0].EndMs()
	var maxThreads *int64
	for _, s := range samples {
		if s.TimestampMs < start {
			start = s.TimestampMs
		}
		if s.EndMs() > end {
			end = s.EndMs()
		}
		if !s.Success {
			key := s.ResponseCode
			if key == "" {
				key = "(no code)"
			}
			codes[key]++
		}
		if s.AllThreads != nil && (maxThreads == nil || *s.AllThreads > *maxThreads) {
			v := *s.AllThreads
			maxThreads = &v
		}
	}

	total, err := statsFor("TOTAL", samples, ps)
	if err != nil {
		return nil, err
	}
	return &RunStats{
		Total:         total,
		ByLabel:       byLabel,
		StartMs:       start,
		EndMs:         end,
		MaxAllThreads: maxThreads,
		ErrorCodes:    codes,
	}, nil
}

// TimeSeries groups samples into time buckets.
// Default granularity 60000ms matches jmeter.reportgenerator.overall_granularity.
func TimeSeries(samples []*jtl.Sample, granularityMs int64, ps []float64) ([]map[string]any, error) {
	if len(samples) == 0 {
		return nil, nil
	}
	if granularityMs <= 0 {
		return nil, errors.New("granularity_ms phải > 0")
	}
	if ps == nil {
		ps = []float64{95.0}
	}

	base := samples[0].TimestampMs
	for _, s := range samples[1:] {
		if s.TimestampMs < base {
			base = s.TimestampMs
		}
	}
	buckets := map[int64][]*jtl.Sample{}
	var idxs []int64
	for _, s := range samples {
		idx := (s.TimestampMs - base) / granularityMs
		if _, ok := buckets[idx]; !ok {
			idxs = append(idxs, idx)
		}
		buckets[idx] = append(buckets[idx], s)
	}
	sort.Slice(idxs, func(i, j int) bool { return idxs[i] < idxs[j] })

	out := make([]map[string]any, 0, len(idxs))
	for _, idx := range idxs {
		grp := buckets[idx]
		times := make([]float64, len(grp))
		errs := 0
		var maxThreads *int64
		for i, s := range grp {
			times[i] = float64(s.ElapsedMs)
			if !s.Success {
				errs++
			}
			if s.AllThreads != nil && (maxThreads == nil || *s.AllThreads > *maxThreads) {
				v := *s.AllThreads
				maxThreads = &v
			}
		}
		sort.Float64s(times)
		row := map[string]any{
			"bucketStartMs":    base + idx*granularityMs,
			"offsetSec":        float64(idx*granularityMs) / 1000.0,
			"sampleCount":      len(grp),
			"errorCount":       errs,
			"errorPct":         round(float64(errs)/float64(len(grp))*100.0, 4),
			"meanResTime":      round(mean(times), 2),
			"throughputPerSec": round(float64(len(grp))/(float64(granularityMs)/1000.0), 4),
		}
		if maxThreads != nil {
			row["maxActiveThreads"] = *maxThreads
		} else {
			row["maxActiveThreads"] = nil
		}
		for _, p := range ps {
			v, err := percentile.SafeLegacy(times, p)
			if err != nil {
				return nil, err
			}
			row["p"+percentile.Fmt(p)] = round(v, 2)
		}
		out = append(out, row)
	}
	return out, nil
}
