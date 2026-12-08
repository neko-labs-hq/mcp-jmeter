package stats

import (
	"fmt"
	"testing"

	"github.com/neko-labs-hq/mcp-jmeter/internal/jtl"
)

func samp(ts, el int64, label, code string, ok bool) *jtl.Sample {
	return &jtl.Sample{
		TimestampMs: ts, ElapsedMs: el, Label: label,
		ResponseCode: code, Success: ok,
	}
}

func TestComputeEmpty(t *testing.T) {
	if _, err := Compute(nil, nil); err == nil {
		t.Fatal("không có sample phải báo lỗi")
	}
}

func TestComputeBasic(t *testing.T) {
	samples := []*jtl.Sample{
		samp(1000, 100, "A", "200", true),
		samp(1100, 200, "A", "200", true),
		samp(1200, 300, "B", "500", false),
	}
	rs, err := Compute(samples, []float64{90, 95, 99})
	if err != nil {
		t.Fatal(err)
	}
	if rs.Total.SampleCount != 3 || rs.Total.ErrorCount != 1 {
		t.Fatalf("tổng sai: %+v", rs.Total)
	}
	// duration = max(ts+el) - min(ts) = 1500-1000 = 500ms = 0.5s
	if rs.Total.DurationSec != 0.5 {
		t.Fatalf("duration = %v, kỳ vọng 0.5", rs.Total.DurationSec)
	}
	// throughput = 3 / 0.5 = 6
	if rs.Total.ThroughputPerSec != 6.0 {
		t.Fatalf("throughput = %v", rs.Total.ThroughputPerSec)
	}
	// byLabel: A has 2 samples, B has 1 -> A comes first (higher count)
	if len(rs.ByLabel) != 2 || rs.ByLabel[0].Label != "A" {
		t.Fatalf("byLabel sai: %+v", rs.ByLabel)
	}
	if rs.ErrorCodes["500"] != 1 {
		t.Fatalf("errorCodes sai: %+v", rs.ErrorCodes)
	}
	// label A: duration = 1300-1000 = 300ms = 0.3s; throughput = 2/0.3
	a := rs.ByLabel[0]
	if a.DurationSec != 0.3 {
		t.Fatalf("A duration = %v", a.DurationSec)
	}
}

func TestComputeSingleSample(t *testing.T) {
	// duration 0 -> fall back to elapsed as denominator
	rs, err := Compute([]*jtl.Sample{samp(1000, 250, "A", "200", true)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if rs.Total.DurationSec != 0.25 {
		t.Fatalf("duration = %v, kỳ vọng 0.25 (elapsed fallback)", rs.Total.DurationSec)
	}
}

func TestTimeSeries(t *testing.T) {
	samples := []*jtl.Sample{
		samp(1000, 100, "A", "200", true),
		samp(2000, 200, "A", "200", true),
		samp(62000, 300, "A", "500", false),
	}
	rows, err := TimeSeries(samples, 60000, []float64{95})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("kỳ vọng 2 bucket, nhận %d", len(rows))
	}
	if rows[0]["sampleCount"] != 2 || rows[1]["sampleCount"] != 1 {
		t.Fatalf("phân bucket sai: %+v", rows)
	}
	if rows[1]["errorCount"] != 1 {
		t.Fatalf("bucket 1 phải có 1 lỗi: %+v", rows[1])
	}
}

// --- Port of tests/test_stats.py ---

const statsBase = 1_700_000_000_000

func sp(offsetMs, elapsed int64, label string, success bool, code string,
	threads, latency, recv, sent *int64) *jtl.Sample {
	return &jtl.Sample{
		TimestampMs:   statsBase + offsetMs,
		ElapsedMs:     elapsed,
		Label:         label,
		ResponseCode:  code,
		Success:       success,
		LatencyMs:     latency,
		AllThreads:    threads,
		GrpThreads:    threads,
		BytesReceived: recv,
		SentBytes:     sent,
	}
}

func i64p2(v int64) *int64 { return &v }

func dictOf(t *testing.T, v any) map[string]any {
	t.Helper()
	m, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("không phải map: %T %v", v, v)
	}
	return m
}

func TestDefaultPercentilesMatchJMeterAggregateConfig(t *testing.T) {
	want := []float64{90, 95, 99}
	if len(DefaultPercentiles) != 3 {
		t.Fatalf("DefaultPercentiles=%v", DefaultPercentiles)
	}
	for i := range want {
		if DefaultPercentiles[i] != want[i] {
			t.Fatalf("DefaultPercentiles=%v", DefaultPercentiles)
		}
	}
}

func TestTotalCountsAndErrorRate(t *testing.T) {
	samples := []*jtl.Sample{
		sp(0, 100, "A", true, "200", nil, nil, nil, nil),
		sp(100, 200, "A", false, "500", nil, nil, nil, nil),
		sp(200, 300, "A", true, "200", nil, nil, nil, nil),
		sp(300, 400, "A", false, "503", nil, nil, nil, nil),
	}
	rs, err := Compute(samples, nil)
	if err != nil {
		t.Fatal(err)
	}
	d := rs.AsDict()
	total := dictOf(t, d["total"])
	if total["sampleCount"] != 4 || total["errorCount"] != 2 {
		t.Fatalf("total=%v", total)
	}
	if total["errorPct"] != 50.0 {
		t.Fatalf("errorPct=%v", total["errorPct"])
	}
	if total["minResTime"] != int64(100) || total["maxResTime"] != int64(400) {
		t.Fatalf("min/max=%v/%v", total["minResTime"], total["maxResTime"])
	}
	if total["meanResTime"] != 250.0 {
		t.Fatalf("mean=%v", total["meanResTime"])
	}
	codes := d["errorCodes"].(map[string]int)
	if codes["500"] != 1 || codes["503"] != 1 {
		t.Fatalf("errorCodes=%v", codes)
	}
}

func TestDurationUsesStartPlusElapsed(t *testing.T) {
	samples := []*jtl.Sample{
		sp(0, 100, "A", true, "200", nil, nil, nil, nil),
		sp(1000, 500, "A", true, "200", nil, nil, nil, nil),
	}
	rs, err := Compute(samples, nil)
	if err != nil {
		t.Fatal(err)
	}
	d := rs.AsDict()
	if d["startMs"] != int64(statsBase) || d["endMs"] != int64(statsBase+1500) {
		t.Fatalf("start/end=%v/%v", d["startMs"], d["endMs"])
	}
	total := dictOf(t, d["total"])
	if total["durationSec"] != 1.5 {
		t.Fatalf("durationSec=%v", total["durationSec"])
	}
	if total["throughputPerSec"] != 1.3333 {
		t.Fatalf("throughput=%v", total["throughputPerSec"])
	}
}

func TestPercentilesAreComputedOnSortedInput(t *testing.T) {
	values := []int64{23, 1, 20, 3, 15, 2, 10, 5, 8, 7}
	var samples []*jtl.Sample
	for i, v := range values {
		samples = append(samples, sp(int64(i)*10, v, "A", true, "200", nil, nil, nil, nil))
	}
	rs, err := Compute(samples, []float64{50, 90, 95})
	if err != nil {
		t.Fatal(err)
	}
	total := dictOf(t, rs.AsDict()["total"])
	pcts := dictOf(t, total["percentiles"])
	// Cross-checked against Java commons-math3 LEGACY on this exact sequence.
	if pcts["p50"] != 7.5 || pcts["p90"] != 22.7 || pcts["p95"] != 23.0 {
		t.Fatalf("percentiles=%v", pcts)
	}
}

func TestMedianEqualsP50(t *testing.T) {
	var samples []*jtl.Sample
	for i, v := range []int64{10, 20, 30, 40} {
		samples = append(samples, sp(int64(i)*10, v, "A", true, "200", nil, nil, nil, nil))
	}
	rs, err := Compute(samples, []float64{50})
	if err != nil {
		t.Fatal(err)
	}
	total := dictOf(t, rs.AsDict()["total"])
	if total["medianResTime"] != 25.0 {
		t.Fatalf("median=%v", total["medianResTime"])
	}
	pcts := dictOf(t, total["percentiles"])
	if pcts["p50"] != 25.0 {
		t.Fatalf("p50=%v", pcts["p50"])
	}
}

func TestPerLabelThroughputUsesOwnSpanNotTotal(t *testing.T) {
	samples := []*jtl.Sample{
		sp(0, 100, "A", true, "200", nil, nil, nil, nil),
		sp(9000, 100, "A", true, "200", nil, nil, nil, nil),
		sp(1000, 100, "B", true, "200", nil, nil, nil, nil),
		sp(2000, 100, "B", true, "200", nil, nil, nil, nil),
	}
	rs, err := Compute(samples, nil)
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]map[string]any{}
	for _, row := range rs.AsDict()["byLabel"].([]any) {
		m := dictOf(t, row)
		by[m["label"].(string)] = m
	}
	// B: 1000..2100 → 1.1s, 2 samples → ~1.818/s
	if by["B"]["durationSec"] != 1.1 {
		t.Fatalf("B duration=%v", by["B"]["durationSec"])
	}
	if by["B"]["throughputPerSec"] != 1.8182 {
		t.Fatalf("B throughput=%v", by["B"]["throughputPerSec"])
	}
	if by["A"]["durationSec"] != 9.1 {
		t.Fatalf("A duration=%v", by["A"]["durationSec"])
	}
	if by["A"]["throughputPerSec"] != 0.2198 {
		t.Fatalf("A throughput=%v", by["A"]["throughputPerSec"])
	}
	total := dictOf(t, rs.AsDict()["total"])
	if total["durationSec"] != 9.1 {
		t.Fatalf("total duration=%v", total["durationSec"])
	}
}

func TestLabelsAreSeparated(t *testing.T) {
	samples := []*jtl.Sample{
		sp(0, 100, "GET /a", true, "200", nil, nil, nil, nil),
		sp(10, 900, "GET /b", true, "200", nil, nil, nil, nil),
	}
	rs, err := Compute(samples, nil)
	if err != nil {
		t.Fatal(err)
	}
	rows := rs.AsDict()["byLabel"].([]any)
	if len(rows) != 2 {
		t.Fatalf("byLabel=%v", rows)
	}
	for _, r := range rows {
		if dictOf(t, r)["sampleCount"] != 1 {
			t.Fatalf("row=%v", r)
		}
	}
}

func TestSingleSampleDurationFallsBackToElapsed(t *testing.T) {
	rs, err := Compute([]*jtl.Sample{
		sp(0, 250, "A", true, "200", nil, nil, nil, nil)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	total := dictOf(t, rs.AsDict()["total"])
	if total["durationSec"] != 0.25 || total["throughputPerSec"] != 4.0 {
		t.Fatalf("total=%v", total)
	}
}

func TestMaxActiveThreads(t *testing.T) {
	samples := []*jtl.Sample{
		sp(0, 10, "A", true, "200", i64p2(3), nil, nil, nil),
		sp(10, 10, "A", true, "200", i64p2(7), nil, nil, nil),
		sp(20, 10, "A", true, "200", i64p2(5), nil, nil, nil),
	}
	rs, err := Compute(samples, nil)
	if err != nil {
		t.Fatal(err)
	}
	if rs.AsDict()["maxActiveThreads"] != int64(7) {
		t.Fatalf("maxActiveThreads=%v", rs.AsDict()["maxActiveThreads"])
	}
}

func TestLatencyNoneWhenColumnAbsent(t *testing.T) {
	rs, err := Compute([]*jtl.Sample{
		sp(0, 100, "A", true, "200", nil, nil, nil, nil),
		sp(10, 100, "A", true, "200", nil, nil, nil, nil)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	total := dictOf(t, rs.AsDict()["total"])
	if total["meanLatencyMs"] != nil {
		t.Fatalf("meanLatencyMs=%v", total["meanLatencyMs"])
	}
}

func TestLatencyMeanWhenPresent(t *testing.T) {
	rs, err := Compute([]*jtl.Sample{
		sp(0, 100, "A", true, "200", nil, i64p2(80), nil, nil),
		sp(10, 200, "A", true, "200", nil, i64p2(120), nil, nil)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	total := dictOf(t, rs.AsDict()["total"])
	if total["meanLatencyMs"] != 100.0 {
		t.Fatalf("meanLatencyMs=%v", total["meanLatencyMs"])
	}
}

func TestThroughputKBUses1024(t *testing.T) {
	r1, s1 := int64(1024), int64(512)
	samples := []*jtl.Sample{
		sp(0, 1000, "A", true, "200", nil, nil, &r1, &s1),
		sp(0, 1000, "A", true, "200", nil, nil, &r1, &s1),
	}
	rs, err := Compute(samples, nil)
	if err != nil {
		t.Fatal(err)
	}
	total := dictOf(t, rs.AsDict()["total"])
	if total["receivedKBytesPerSec"] != 2.0 {
		t.Fatalf("received=%v", total["receivedKBytesPerSec"])
	}
	if total["sentKBytesPerSec"] != 1.0 {
		t.Fatalf("sent=%v", total["sentKBytesPerSec"])
	}
}

func TestTimeSeriesDefaultGranularityMatchesReportGenerator(t *testing.T) {
	var samples []*jtl.Sample
	for _, off := range []int64{0, 59_999, 60_000, 125_000} {
		samples = append(samples, sp(off, 100, "A", true, "200", nil, nil, nil, nil))
	}
	// Python time_series() default granularity=60000 (jmeter.reportgenerator.
	// overall_granularity); Go requires a positive value — caller passes 60000.
	rows, err := TimeSeries(samples, 60_000, nil)
	if err != nil {
		t.Fatal(err)
	}
	var offsets []any
	var counts []any
	for _, r := range rows {
		offsets = append(offsets, r["offsetSec"])
		counts = append(counts, r["sampleCount"])
	}
	if fmt.Sprint(offsets) != "[0 60 120]" || fmt.Sprint(counts) != "[2 1 1]" {
		t.Fatalf("offsets=%v counts=%v", offsets, counts)
	}
}

func TestTimeSeriesBucketFields(t *testing.T) {
	samples := []*jtl.Sample{
		sp(0, 100, "A", true, "200", i64p2(2), nil, nil, nil),
		sp(500, 300, "A", false, "500", i64p2(4), nil, nil, nil),
	}
	rows, err := TimeSeries(samples, 1000, []float64{95})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("rows=%v", rows)
	}
	b := rows[0]
	if b["bucketStartMs"] != int64(statsBase) || b["sampleCount"] != 2 ||
		b["errorCount"] != 1 || b["errorPct"] != 50.0 ||
		b["meanResTime"] != 200.0 || b["throughputPerSec"] != 2.0 ||
		b["maxActiveThreads"] != int64(4) {
		t.Fatalf("bucket=%v", b)
	}
	if _, ok := b["p95"]; !ok {
		t.Fatalf("bucket thiếu p95: %v", b)
	}
}

func TestTimeSeriesSkipsEmptyBuckets(t *testing.T) {
	samples := []*jtl.Sample{
		sp(0, 100, "A", true, "200", nil, nil, nil, nil),
		sp(300_000, 100, "A", true, "200", nil, nil, nil, nil),
	}
	rows, err := TimeSeries(samples, 60_000, nil)
	if err != nil {
		t.Fatal(err)
	}
	var offsets []any
	for _, r := range rows {
		offsets = append(offsets, r["offsetSec"])
	}
	if fmt.Sprint(offsets) != "[0 300]" {
		t.Fatalf("offsets=%v", offsets)
	}
}

func TestTimeSeriesPercentileOnSortedInput(t *testing.T) {
	values := []int64{23, 1, 20, 3, 15, 2, 10, 5, 8, 7}
	var samples []*jtl.Sample
	for i, v := range values {
		samples = append(samples, sp(int64(i), v, "A", true, "200", nil, nil, nil, nil))
	}
	rows, err := TimeSeries(samples, 60_000, []float64{90})
	if err != nil {
		t.Fatal(err)
	}
	if rows[0]["p90"] != 22.7 {
		t.Fatalf("p90=%v", rows[0]["p90"])
	}
}
